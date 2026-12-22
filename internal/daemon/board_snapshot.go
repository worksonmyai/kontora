package daemon

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

// A board record belongs to one accepted version of a ticket. It retains no
// document or history entries and is never changed after publication.
type boardRecord struct {
	card              app.BoardRecord
	fields            map[string]ticket.PluginFieldNamespace
	fieldRevision     string
	snapshotRevision  string
	supervisor        *web.SupervisorInfo
	parent            *web.TicketRef
	delivery          *deliveryEvidence
	today             *boardTodayEvidence
	release           *pluginReleaseFacts
	filePath          string
	pauseHint         string
	annotationPending bool
	hasGraphState     bool
}

func newBoardEntry(ts *ticketState) boardEntry {
	t := ts.ticket
	// Keep only detached scalar leaves and revision digests. A reload can
	// reinterpret this same record without reading or retaining its document.
	fields, _ := t.PluginFields()
	r := &boardRecord{card: app.NewBoardRecord(t), supervisor: supervisorInfo(t), filePath: ts.filePath,
		fields: fields, fieldRevision: t.PluginFieldRevision(), snapshotRevision: pluginTicketRevision(t),
		pauseHint:         pauseHint(t),
		annotationPending: t.AnnotationReturnStatus != "", hasGraphState: t.GraphState != nil,
		today: newBoardTodayEvidence(t), release: newPluginReleaseFacts(t)}
	if t.Parent != "" {
		r.parent = &web.TicketRef{ID: t.Parent}
	}
	if mergeStateApplies(t) {
		if delivery := mergeDeliveryEvidence(t); delivery != (deliveryEvidence{}) {
			r.delivery = &delivery
		}
	}
	entry := boardEntry{record: r}
	if !ts.modTime.IsZero() {
		entry.updatedAt = new(ts.modTime)
	}
	return entry
}

type boardTodayEvidence struct {
	// The ticket status distinguishes a schedule, completion, or legacy paused failure.
	at       time.Time
	failures []time.Time
	blocked  bool
}

func newBoardTodayEvidence(t *ticket.Ticket) *boardTodayEvidence {
	var e boardTodayEvidence
	switch {
	case t.Status == ticket.StatusDone:
		e.at = todayTime(t.CompletedAt)
	case t.Status == ticket.StatusOpen && t.ScheduledAt != "" && t.Kontora &&
		t.Kind != ticket.KindEpic && !t.HasOwnershipMetadata() && !t.HasWorkflowWaitAuthority():
		e.at, _ = t.Schedule()
	case t.Status == ticket.StatusPaused:
		e.blocked = todayBlockedRun(t) != nil
		if t.CompletedAt != nil && simpleTicketEnded(t) {
			e.at = *t.CompletedAt
		}
	}
	for i := max(0, t.ImportedHistoryCount); i < len(t.History); i++ {
		h := &t.History[i]
		if h.Kind == "" && h.CompletedAt != nil && !h.CompletedAt.IsZero() && todayRunFailed(h.ExitCode, h.RunOutcome) {
			e.failures = append(e.failures, *h.CompletedAt)
		}
	}
	if e.at.IsZero() && len(e.failures) == 0 && !e.blocked {
		return nil
	}
	slices.SortFunc(e.failures, time.Time.Compare)
	return &e
}

// Capture the cached timestamp with the record, even when a write only
// refreshes the timestamp on the existing ticketState.
type boardEntry struct {
	record    *boardRecord
	updatedAt *time.Time
}

func (e boardEntry) isReview() bool {
	return e.record != nil && e.record.card.ID != "" && e.record.card.Status == string(ticket.StatusHumanReview) && !e.record.card.PassiveEpic
}

func (e boardEntry) modTime() *time.Time {
	if e.updatedAt != nil {
		return e.updatedAt
	}
	return resolveTicketModTime(time.Time{}, e.record.filePath)
}

func (r *boardRecord) visible(cfg *config.Config) bool {
	return !r.card.PassiveEpic && (r.card.ExecutionActive || cfg.IsBoardStatus(r.card.Status))
}

type boardSecondarySnapshot struct {
	id, machine string
	board       map[string]web.TicketInfo
}

type boardCardSnapshot struct {
	blockers  []string
	progress  *web.WorkflowCardProgress
	epicChild bool
}

type boardSnapshot struct {
	cfg            *config.Config
	now, waitNow   time.Time
	machine, owner string
	configRevision int64
	running        int
	primary        []boardEntry
	sources        []web.TicketSourceInfo
	secondary      []boardSecondarySnapshot
	visible        int
	waiting        map[string]waitingState
	merge          map[string]mergeStateResult
	reservations   map[string]struct{}
	cards          map[string]boardCardSnapshot
	reviewsPaged   bool
	pluginSnapshot bool
	fieldQuery     *pluginwire.CompiledFieldQuery
	fieldCatalog   pluginwire.TicketFieldCatalog
	schemaRevision string

	// Only the query goroutine fills this cache, after capture.
	projects map[string]boardPathProject
}

type boardPathProject struct {
	name, basename, prefix string
	branchNaming           config.BranchNaming
}

func (d *Daemon) captureBoard(ctx context.Context, q *web.BoardQueryRequest, reviewsOnly bool) boardSnapshot {
	s := boardSnapshot{machine: d.boardMachineName(), pluginSnapshot: q.PluginSnapshot}
	if !reviewsOnly {
		for id, catalog := range d.nonPrimaryBoards() {
			s.sources = append(s.sources, catalog.source)
			if catalog.source.Available {
				// Publication replaces the whole map, including its values.
				s.secondary = append(s.secondary, boardSecondarySnapshot{id, catalog.source.Name, catalog.board})
				s.visible += len(catalog.board)
			}
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	s.cfg, s.now, s.running = d.config(), time.Now(), len(d.running)
	if ctx.Err() != nil {
		return s
	}
	if reviewsOnly && d.ticketIndexes.reviewCount > boardReviewMaxIDs && unfilteredBoardReviews(q) {
		s.reviewsPaged = true
		return s
	}
	s.waiting = maps.Clone(d.waiting)
	primaryMatches := q.Source == "" || q.Source == "primary"
	withCards := !reviewsOnly && primaryMatches && len(q.Windows) != 0
	if withCards {
		s.cards = make(map[string]boardCardSnapshot)
		s.waitNow, s.owner, s.configRevision = d.waitNow(), d.instanceName, d.configRevision(s.cfg)
	}
	if primaryMatches && len(d.running) != 0 && slices.ContainsFunc(q.Flags, func(flag string) bool {
		return flag == "running" || flag == "waiting" || flag == "scheduled-today"
	}) {
		s.reservations = make(map[string]struct{}, len(d.running))
		for id := range d.running {
			s.reservations[id] = struct{}{}
		}
	}
	if !reviewsOnly {
		s.captureMergeStates(ctx, d)
	}
	size := len(d.ticketIndexes.nonarchived)
	if reviewsOnly {
		size = min(d.ticketIndexes.reviewCount, boardReviewMaxIDs)
	}
	s.primary = make([]boardEntry, 0, size)
	for id, entry := range d.ticketIndexes.nonarchived {
		if ctx.Err() != nil {
			break
		}
		r := entry.record
		if !r.visible(s.cfg) || reviewsOnly && !entry.isReview() {
			continue
		}
		s.primary = append(s.primary, entry)
		if withCards && r.card.NeedsCardState() {
			s.captureCard(d, id, d.tickets[id])
		}
	}
	s.visible += len(s.primary)
	return s
}

func (s *boardSnapshot) captureMergeStates(ctx context.Context, d *Daemon) {
	for id, entry := range d.mergeStates {
		if ctx.Err() != nil {
			return
		}
		record := d.ticketIndexes.nonarchived[id].record
		if entry.value == (mergeStateResult{}) || record == nil {
			continue
		}
		t := d.tickets[id].ticket
		if !mergeStateApplies(t) {
			continue
		}
		var delivery deliveryEvidence
		if record.delivery != nil {
			delivery = *record.delivery
		}
		if d.mergeInputsFor(s.cfg, t, delivery) == entry.inputs {
			if s.merge == nil {
				s.merge = make(map[string]mergeStateResult)
			}
			s.merge[id] = entry.value
		}
	}
}

func (s *boardSnapshot) captureCard(d *Daemon, id string, ts *ticketState) {
	t := ts.ticket
	var card boardCardSnapshot
	if len(t.Deps) != 0 {
		card.blockers = d.blockersLocked(t)
	}
	if t.Parent != "" && t.Kind != ticket.KindEpic {
		if parent := d.tickets[t.Parent]; parent != nil {
			card.epicChild = parent.ticket.Kind == ticket.KindEpic
		}
	}
	if t.IsRunning() {
		card.progress = d.workflowCardProgressLocked(ts)
	}
	if len(card.blockers) != 0 || card.epicChild || card.progress != nil {
		s.cards[id] = card
	}
}

func (s *boardSnapshot) project(path string) boardPathProject {
	if s.projects == nil {
		s.projects = make(map[string]boardPathProject)
	}
	if p, ok := s.projects[path]; ok {
		return p
	}
	name, project, _ := s.cfg.ProjectFor(path)
	prefix, naming := s.cfg.BranchSettings(project)
	p := boardPathProject{name: name, basename: ticketQueryPathBasename(path), prefix: prefix, branchNaming: naming}
	s.projects[path] = p
	return p
}

// Compile outside d.mu against the captured configuration. Pin even an
// initially unversioned query before generating any continuation keys.
func (s *boardSnapshot) prepareFields(q *web.BoardQueryRequest) (fieldError string, stale bool) {
	if !q.Active() {
		return "", false
	}
	if q.Source != "" && q.Source != "primary" {
		return "ticket fields require the primary source", false
	}
	catalog := s.cfg.TicketFields
	compiled, err := q.Compile(catalog)
	if err != nil {
		return err.Error(), q.SchemaRevision != "" && q.SchemaRevision != catalog.Revision()
	}
	if q.SchemaRevision == "" {
		for _, w := range q.Windows {
			if w.Continue != "" {
				return "continuing a field query requires schema_revision", false
			}
		}
		q.SchemaRevision = catalog.Revision()
	}
	s.fieldQuery, s.schemaRevision = compiled, q.SchemaRevision
	s.fieldCatalog = make(pluginwire.TicketFieldCatalog)
	for _, key := range q.Keys() {
		s.fieldCatalog[key] = catalog[key]
	}
	return "", false
}

func (s *boardSnapshot) candidates(yield func(*boardCandidate) bool) {
	var c boardCandidate
	for _, source := range s.secondary {
		for _, info := range source.board {
			c = boardCandidate{info: info, source: source.id, machine: source.machine, board: source.board}
			if !yield(&c) {
				return
			}
		}
	}
	for _, entry := range s.primary {
		r := entry.record
		v := &r.card
		project := s.project(v.Path)
		info := s.compactCard(r, project.name, entry.modTime())
		if s.fieldQuery != nil && len(r.fields) != 0 {
			info.Fields, _ = pluginwire.ProjectTicketFields(s.fieldCatalog, r.fields)
		}
		_, reserved := s.reservations[v.ID]
		c = boardCandidate{info: info, source: "primary", machine: s.machine, primary: r,
			basename: project.basename, reserved: reserved}
		if r.hasGraphState {
			c.graph = s.cfg.Pipelines[v.Pipeline].Graph
		}
		if !yield(&c) {
			return
		}
	}
}

func (s *boardSnapshot) compactCard(r *boardRecord, project string, updatedAt *time.Time) web.TicketInfo {
	v := &r.card
	merge := s.merge[v.ID]
	info := web.TicketInfo{
		ID: v.ID, Title: v.Title, Status: v.Status, Kontora: v.Kontora,
		Kind: v.Kind, EpicExecution: v.EpicExecution, Stage: v.Stage, Pipeline: v.Pipeline,
		Path: v.Path, Project: project, Agent: r.card.Agent(s.cfg), Attempt: v.Attempt,
		ExecutionActive: v.ExecutionActive, CanControl: v.OwnershipAllowsMutation,
		CreatedAt: v.CreatedAt, StartedAt: v.StartedAt, FinishedAt: v.FinishedAt, UpdatedAt: updatedAt,
		ScheduledAt: v.ScheduledAt, Branch: v.Branch, Parent: r.parent,
		MergeState: merge.state, MergeTarget: merge.target, MergeViaEpic: merge.viaEpic,
	}
	if v.Kind == string(ticket.KindEpic) && v.EpicExecution == ticket.EpicExecutionAgent && v.Pipeline == "" {
		info.Stage = "default"
	}
	if w, ok := s.waiting[v.ID]; ok {
		info.WaitingForInput, info.WaitingSince = true, new(w.Since)
	}
	return info
}

func (s *boardSnapshot) card(row *boardRow) web.TicketInfo {
	r := row.primary
	if r == nil {
		return withoutBoardFields(row.board[row.id])
	}
	selectFields := func(info *web.TicketInfo) {
		if s.fieldQuery != nil {
			info.Fields = s.fieldQuery.Select(row.fields)
			info.FieldRevision, info.SchemaRevision = r.fieldRevision, s.schemaRevision
		}
	}
	if s.pluginSnapshot {
		info := s.compactCard(r, s.project(r.card.Path).name, row.updatedAt)
		info.CanEdit = info.CanControl
		info.SnapshotRevision = r.snapshotRevision
		selectFields(&info)
		return info
	}
	v := r.card.View(s.cfg)
	info := web.TicketInfoFromView(v)
	info.PauseHint = r.pauseHint
	selectFields(&info)
	live := s.cards[v.ID]
	info.CanEdit, info.CanControl = v.OwnershipAllowsMutation, v.OwnershipAllowsMutation
	info.CanAnnotate = v.Status == string(annotateStatus) && v.ActionRun == nil &&
		annotationRefusal(s.cfg, v.Pipeline, ticket.Status(v.Status), v.GraphExecution != nil, r.annotationPending) == nil
	info.Blockers, info.Ready, info.EpicChild = live.blockers, len(live.blockers) == 0, live.epicChild
	info.WorkflowCardProgress = live.progress
	info.PluginRelease = r.release.info(s.cfg, s.owner, s.configRevision, s.waitNow)
	info.UpdatedAt = row.updatedAt
	project := s.project(v.Path)
	info.Project = project.name
	if strings.TrimSpace(info.Branch) == "" {
		info.AutoBranch = autoBranchName(project.prefix, project.branchNaming, v.ID, func() string { return v.Title })
	}
	if r.supervisor != nil {
		supervisor := *r.supervisor
		supervisor.Branch = strings.TrimSpace(info.Branch)
		if supervisor.Branch == "" {
			supervisor.Branch = info.AutoBranch
		}
		info.Supervisor = &supervisor
	}
	merge := s.merge[v.ID]
	info.MergeState, info.MergeTarget, info.MergeViaEpic = merge.state, merge.target, merge.viaEpic
	if w, ok := s.waiting[v.ID]; ok {
		info.WaitingForInput, info.WaitingSince = true, new(w.Since)
		info.WaitingTool, info.WaitingQuestion = w.Tool, w.Question
	}
	return info
}

func (s *boardSnapshot) ticketSources() []web.TicketSourceInfo {
	slices.SortFunc(s.sources, func(a, b web.TicketSourceInfo) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Path, b.Path), strings.Compare(a.ID, b.ID))
	})
	return append([]web.TicketSourceInfo{{ID: "primary", Name: s.machine, Path: s.cfg.TicketsDir, Available: true}}, s.sources...)
}
