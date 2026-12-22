package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"io"
	"iter"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) primaryBoardInfo(cfg *config.Config, ts *ticketState) web.TicketInfo {
	t := ts.ticket
	info := web.TicketInfo{
		ID: t.ID, Title: t.Title(), Status: string(t.Status), Kontora: t.Kontora,
		Kind: string(t.Kind), EpicExecution: t.EpicExecution, Stage: t.Stage, Pipeline: t.Pipeline,
		Path: t.Path, Agent: app.ResolveViewAgent(cfg, t), Attempt: t.Attempt,
		ExecutionActive: t.IsRunning() && !t.IsPassiveEpic(), CanControl: !t.HasOwnershipMetadata(),
		CreatedAt: t.Created, StartedAt: t.StartedAt, FinishedAt: app.FinishedAt(t), UpdatedAt: ticketModTime(ts),
		ScheduledAt: t.ScheduledAt, Branch: t.Branch,
	}
	if t.IsAgentEpic() && t.Pipeline == "" {
		info.Stage = "default"
	}
	if t.Parent != "" {
		info.Parent = &web.TicketRef{ID: t.Parent}
	}
	merge := d.ticketMergeState(t)
	info.MergeState, info.MergeTarget, info.MergeViaEpic = merge.state, merge.target, merge.viaEpic
	info.Project, _, _ = cfg.ProjectFor(t.Path)
	if w, ok := d.waiting[t.ID]; ok {
		info.WaitingForInput = true
		info.WaitingSince = new(w.Since)
	}
	return info
}

func pauseHint(t *ticket.Ticket) string {
	if t.Status != ticket.StatusPaused {
		return ""
	}
	hint := strings.TrimSpace(t.LastError)
	if h := currentPausedRun(t); h != nil && (h.RunOutcome == ticket.RunOutcomeBlocked || h.RunOutcome == ticket.RunOutcomeWaiting) {
		if next := strings.TrimSpace(h.NextStep); next != "" {
			hint = next
		} else if reason := strings.TrimSpace(h.OutcomeReason); reason != "" {
			hint = reason
		}
	}
	return truncate(hint, 240, "…")
}

func withoutBoardFields(info web.TicketInfo) web.TicketInfo {
	info.Fields, info.FieldRevision, info.SchemaRevision, info.SnapshotRevision = nil, "", "", ""
	return info
}

func secondaryBoardCard(info web.TicketInfo) web.TicketInfo {
	info = withoutBoardFields(info)
	info.Body, info.Description, info.DescriptionTail, info.EditRevision = "", nil, nil, ""
	info.History, info.Notes, info.Blocks, info.Children = nil, nil, nil, nil
	info.LastError, info.LastLog, info.Summary, info.FinalSummary = "", "", "", ""
	return info
}

func thinSecondaryBoardCard(info web.TicketInfo) web.TicketInfo {
	info = secondaryBoardCard(info)
	if info.GraphExecution != nil {
		graph := *info.GraphExecution
		graph.Transitions, graph.WaitHistory, graph.PreviousExecutions = nil, nil, nil
		info.GraphExecution = &graph
	}
	return info
}

// boardCandidate is a visible ticket while the query filters and counts it.
type boardCandidate struct {
	info                             web.TicketInfo
	source, machine, column, project string
	primary                          *boardRecord
	graph                            *config.WorkflowGraph
	board                            map[string]web.TicketInfo // the secondary generation the card came from
	basename                         string
	reserved                         bool
}

func (c *boardCandidate) setProject() string {
	if c.primary == nil {
		c.basename = ticketQueryPathBasename(c.info.Path)
	}
	c.project = c.info.Project
	if c.project == "" {
		c.project = c.basename
	}
	return c.basename
}

// boardRow is a matching ticket. It keeps only what ordering, grouping,
// continuation checks and building the returned card need.
type boardRow struct {
	id, title, source, column, group, sortTime string
	fields                                     map[string]any
	primary                                    *boardRecord
	board                                      map[string]web.TicketInfo
	updatedAt                                  *time.Time
	waitingSince, progressTime                 int64
	columnRank, progressRank                   int
	waiting, waitingDated                      bool
}

func newBoardRow(c *boardCandidate) boardRow {
	t := &c.info
	row := boardRow{id: t.ID, title: t.Title, source: c.source, column: c.column, primary: c.primary, board: c.board,
		updatedAt: t.UpdatedAt, sortTime: boardSortTime(c), columnRank: boardStatusRank(t.Status),
		waiting: boardNeedsInput(*t), fields: t.Fields}
	if t.WaitingSince != nil {
		row.waitingSince, row.waitingDated = t.WaitingSince.UnixMilli(), true
	}
	return row
}

func boardColumn(status string) string {
	switch status {
	case "todo", "paused":
		return "in_progress"
	default:
		return status
	}
}

func primaryBoardVisible(cfg *config.Config, t *ticket.Ticket) bool {
	return !t.IsPassiveEpic() && t.Status != ticket.StatusArchived && (cfg.IsBoardStatus(string(t.Status)) || t.IsRunning())
}

func boardExecutionSource(source string) bool {
	return source == "" || source == "primary" || strings.HasPrefix(source, "server-")
}

func boardNeedsInput(t web.TicketInfo) bool {
	return t.Kontora && t.WaitingForInput && t.ExecutionActive && boardExecutionSource(t.Source)
}

// Ticket lookup also uses these flags to decide when to search other sources.
var boardLegacyFlags = [...]string{"needs-input", "unmerged", "retry", "scheduled", "running"}

func boardFlag(t web.TicketInfo, flag string) bool {
	switch flag {
	case "needs-input":
		return boardNeedsInput(t)
	case "running":
		// Local runs require a daemon reservation. Servers report active runs on their cards.
		return strings.HasPrefix(t.Source, "server-") && t.Kontora && t.ExecutionActive
	case "unmerged":
		return t.Status == "done" && t.MergeState == "unmerged"
	case "retry":
		return t.Attempt > 0
	case "scheduled":
		return t.Status == "open" && t.ScheduledAt != ""
	default:
		return false
	}
}

// Today flags narrow to primary Board rows, even in an all-sources read.
// Share Today's calendar and evidence predicates without taking its snapshot
// lock or walking its sidecars. Day bounds are only needed for date flags.
type boardTodayFilter struct {
	flags []string
	day   web.TodayInfo
}

func newBoardTodayFilter(flags []string) boardTodayFilter {
	return newBoardTodayFilterAt(flags, time.Now())
}

func newBoardTodayFilterAt(flags []string, now time.Time) boardTodayFilter {
	var f boardTodayFilter
	for _, flag := range flags {
		switch flag {
		case "shipped-today", "scheduled-today", "failed-today":
			if f.day.UpdatedAt.IsZero() {
				f.day.UpdatedAt = now
				f.day.Start, f.day.End = todayDayBounds(now)
			}
		case "waiting", "running":
		default:
			continue
		}
		if !slices.Contains(f.flags, flag) {
			f.flags = append(f.flags, flag)
		}
	}
	return f
}

func (f *boardTodayFilter) matches(flag string, r *boardRecord, reserved, waiting bool) bool {
	if r == nil {
		return false
	}
	e := r.today
	status := ticket.Status(r.card.Status)
	switch flag {
	case "shipped-today":
		return status == ticket.StatusDone && e != nil && todayObserved(f.day, e.at)
	case "waiting":
		return reserved && r.card.Kontora && waiting || status == ticket.StatusHumanReview ||
			!reserved && e != nil && e.blocked
	case "scheduled-today":
		return !reserved && status == ticket.StatusOpen && e != nil && f.day.UpdatedAt.Before(e.at) && e.at.Before(f.day.End)
	case "failed-today":
		if e == nil {
			return false
		}
		if status == ticket.StatusPaused && todayObserved(f.day, e.at) {
			return true
		}
		i, _ := slices.BinarySearchFunc(e.failures, f.day.Start, time.Time.Compare)
		return i < len(e.failures) && todayObserved(f.day, e.failures[i])
	case "running":
		return reserved
	default:
		return false
	}
}

func boardMatchesToken(tokens []web.BoardToken, field, folded string, exactCase bool) bool {
	return len(tokens) == 0 || slices.ContainsFunc(tokens, func(token web.BoardToken) bool {
		return ticketQueryTermMatches(field, folded, token.Value, token.Exact, exactCase)
	})
}

func boardColumnTime(t *web.TicketInfo) *time.Time {
	for _, at := range [...]*time.Time{t.FinishedAt, t.UpdatedAt, t.CreatedAt} {
		if at != nil {
			return at
		}
	}
	return nil
}

func boardSortTime(c *boardCandidate) string {
	at := c.info.CreatedAt
	if c.column == "human_review" {
		at = boardColumnTime(&c.info)
	} else if c.info.ExecutionActive && c.info.StartedAt != nil {
		at = c.info.StartedAt
	}
	if at == nil {
		return ""
	}
	return at.Format(time.RFC3339Nano)
}

func boardStatusRank(status string) int {
	switch status {
	case "in_progress":
		return 0
	case "paused":
		return 1
	case "todo":
		return 2
	default:
		return 99
	}
}

// Keep counts and section order in sync with cardStateKey in ui/card_state.js.
func boardCardState(t *web.TicketInfo, waiting bool, now time.Time) string {
	switch {
	case waiting:
		return "waiting"
	case t.ExecutionActive && t.Status != "done" && t.Status != "cancelled":
		return "running"
	}
	switch t.Status {
	case "open":
		if t.ScheduledAt != "" {
			return "scheduled"
		}
		return "open"
	case "todo":
		return "queued"
	case "paused":
		return "paused"
	case "in_progress":
		return "idle"
	case "human_review":
		if at := boardColumnTime(t); at != nil && now.Sub(*at) > 7*24*time.Hour {
			return "stale"
		}
		return "review"
	case "done":
		if t.Branch != "" && t.MergeTarget != "" && (t.MergeState == "unmerged" || t.MergeState == "merged") {
			return t.MergeState
		}
		return "done"
	case "cancelled":
		return "cancelled"
	default:
		return "other"
	}
}

func (row *boardRow) setSectionRank(state string) {
	// Keep the status rank as the tie-breaker for equal waiting times.
	switch state {
	case "running", "unmerged":
		row.columnRank = 0
	case "queued", "done":
		row.columnRank = 1
	case "paused", "merged":
		row.columnRank = 2
	case "idle":
		row.columnRank = 3
	}
}

func boardIdentityOrder(a, b *boardRow) int {
	return cmp.Or(strings.Compare(a.source, b.source), strings.Compare(a.id, b.id))
}

func boardWaitingOrder(a, b *boardRow) int {
	switch {
	case a.waitingDated && b.waitingDated:
		// Match the browser's Date.parse precision before falling back to rank.
		return cmp.Compare(a.waitingSince, b.waitingSince)
	case a.waitingDated:
		return -1
	case b.waitingDated:
		return 1
	default:
		return 0
	}
}

func boardColumnOrder(a, b *boardRow, desktop bool, fields *pluginwire.CompiledFieldQuery) int {
	// Keep sections intact, but use the field before the usual within-section order.
	waiting := desktop && a.column == "in_progress" && (a.waiting || b.waiting)
	if waiting {
		if !a.waiting {
			return 1
		}
		if !b.waiting {
			return -1
		}
	} else if a.column == "in_progress" || (desktop && a.column == "done") {
		if rank := cmp.Compare(a.columnRank, b.columnRank); rank != 0 {
			return rank
		}
	}
	if n := fields.Compare(a.fields, b.fields); n != 0 {
		return n
	}
	if waiting {
		if n := cmp.Or(boardWaitingOrder(a, b), cmp.Compare(a.columnRank, b.columnRank)); n != 0 {
			return n
		}
	}
	return cmp.Or(strings.Compare(b.sortTime, a.sortTime), strings.Compare(a.title, b.title),
		strings.Compare(a.id, b.id), boardIdentityOrder(a, b))
}

func (p *boardPartitions) boardGroup(c *boardCandidate) web.BoardGroup {
	if p.groupBy == "project" {
		return web.BoardGroup{Key: "project:" + c.project}
	}
	at := boardColumnTime(&c.info)
	if at == nil || at.UnixMilli() == 0 {
		return web.BoardGroup{Key: "undated", Order: -1}
	}
	for i, key := range [...]string{"today", "yesterday", "week"} {
		if start := p.dayStarts[i]; !at.Before(start) {
			return web.BoardGroup{Key: key, Order: start.UnixMilli()}
		}
	}
	if c.column == "done" {
		local := at.In(p.loc)
		month := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, time.UTC)
		start := web.LocalDayStart(month, p.loc).UnixMilli()
		return web.BoardGroup{Key: "month:" + strconv.FormatInt(start, 10), Order: start}
	}
	return web.BoardGroup{Key: "older"}
}

func boardEligible(c *boardCandidate) bool {
	t := &c.info
	if t.Source != "" || !t.Kontora || !t.CanControl || t.ExecutionActive {
		return false
	}
	if t.Status == "human_review" {
		return true
	}
	if t.Status != "open" || t.Kind == string(ticket.KindEpic) || t.ScheduledAt != "" {
		return false
	}
	if c.graph != nil {
		node, _ := c.graph.Node(t.Stage)
		return node.Type != "end"
	}
	return true
}

func newBoardActivity(running int) web.BoardActivity {
	return web.BoardActivity{
		RunningAgents: running,
		StatusCounts:  map[string]int{"in_progress": 0, "todo": 0, "paused": 0, "done": 0, "needsInput": 0},
		AgentRunning:  map[string]int{},
	}
}

func countBoardActivity(res *web.BoardActivity, status, agent string, active, waiting bool) {
	if active {
		res.StatusCounts["in_progress"]++
		if agent != "" {
			res.AgentRunning[agent]++
		}
	} else if _, ok := res.StatusCounts[status]; ok && status != "in_progress" && status != "needsInput" {
		res.StatusCounts[status]++
	}
	if waiting {
		res.StatusCounts["needsInput"]++
		if active {
			res.GlobalNeedsInput++
		}
	}
}

func countBoardCardActivity(res *web.BoardActivity, source string, t *web.TicketInfo) {
	if !t.Kontora || !boardExecutionSource(source) {
		return
	}
	// The agent picker and Settings show only sessions on this machine.
	var agent string
	if source == "primary" {
		agent = t.Agent
	}
	countBoardActivity(res, t.Status, agent, t.ExecutionActive, t.WaitingForInput)
}

func (d *Daemon) BoardActivity() web.BoardActivity {
	cfg := d.config()
	d.mu.Lock()
	result := newBoardActivity(len(d.running))
	for _, entry := range d.ticketIndexes.nonarchived {
		r := entry.record
		v := &r.card
		if !v.Kontora || !r.visible(cfg) {
			continue
		}
		_, waiting := d.waiting[v.ID]
		var agent string
		if v.ExecutionActive {
			agent = r.card.Agent(cfg)
		}
		countBoardActivity(&result, v.Status, agent, v.ExecutionActive, waiting)
	}
	d.mu.Unlock()
	for _, b := range d.remoteBoards() {
		if !b.source.Available {
			continue
		}
		for _, card := range b.board {
			countBoardCardActivity(&result, b.source.ID, &card)
		}
	}
	return result
}

func (d *Daemon) boardMachineName() string {
	if d.instanceName == "" {
		return "this machine"
	}
	return d.instanceName
}

// ConfigRevision lets the web server check for a reload without building the full configuration.
func (d *Daemon) ConfigRevision() int64 {
	return d.configRevision(d.config())
}

type nonPrimaryBoard struct {
	source web.TicketSourceInfo
	board  map[string]web.TicketInfo
}

// Queries and lookups can read the immutable maps after releasing the locks.
// Keep offline sources visible, but exclude their last cards from live results.
func (d *Daemon) nonPrimaryBoards() map[string]nonPrimaryBoard {
	servers := d.remoteBoards()
	d.secondaryMu.Lock()
	boards := make(map[string]nonPrimaryBoard, len(d.secondary)+len(servers))
	add := func(id string, source web.TicketSourceInfo, board map[string]web.TicketInfo) {
		if !source.Available {
			board = nil
		}
		boards[id] = nonPrimaryBoard{source, board}
	}
	for id, catalog := range d.secondary {
		add(id, catalog.source, catalog.board)
	}
	d.secondaryMu.Unlock()
	for _, b := range servers {
		add(b.source.ID, b.source, b.board)
	}
	return boards
}

func (d *Daemon) QueryBoard(ctx context.Context, q web.BoardQueryRequest) web.BoardQueryResponse {
	return d.queryBoard(ctx, q, nil)
}

func (d *Daemon) queryBoard(ctx context.Context, q web.BoardQueryRequest, afterCapture func(time.Time)) web.BoardQueryResponse {
	if q.Retry {
		d.retryRemote(q.Source)
		generations := make([]*secondaryGeneration, 0)
		for _, source := range d.ListTicketSources() {
			if q.Source == "" || q.Source == source.ID {
				generations = append(generations, d.requestSecondaryObservation(source.ID))
			}
		}
		for _, g := range generations {
			select {
			case <-g.done:
			case <-ctx.Done():
				return web.BoardQueryResponse{}
			}
		}
	}
	s := d.captureBoard(ctx, &q, false)
	if afterCapture != nil {
		afterCapture(s.now)
	}
	if msg, stale := s.prepareFields(&q); msg != "" {
		return web.BoardQueryResponse{FieldError: msg, Stale: stale}
	}
	res := web.BoardQueryResponse{
		SchemaRevision: s.schemaRevision,
		Windows:        []web.BoardPage{}, Statuses: []string{},
		Sources: s.ticketSources(), BoardActivity: newBoardActivity(s.running),
		Columns: map[string]web.BoardCount{}, SourceCounts: map[string]int{},
		Facets: map[string]map[string]int{},
	}
	for _, key := range []string{"project", "agent", "machine", "epic", "is", "project_pick"} {
		res.Facets[key] = map[string]int{}
	}
	if q.ActivityFacets != nil {
		counts := make(map[string]int, len(q.ActivityFacets))
		for key := range q.ActivityFacets {
			counts[key] = 0
		}
		res.Facets["active"] = counts
	}
	statusSet := make(map[string]bool)
	for _, status := range slices.Concat(config.BoardStatusOrder, s.cfg.Statuses) {
		statusSet[status] = true
		res.Columns[boardColumn(status)] = web.BoardCount{}
	}
	if ctx.Err() == nil {
		filterBoardRows(ctx, q, &res, s.now, s.visible, s.candidates, statusSet, s.cfg.Statuses, s.fieldQuery, s.card)
	}
	return res
}

// filterBoardRows counts every candidate and keeps the matching ones. visible
// reserves the row storage; it is the number of candidates.
func filterBoardRows(ctx context.Context, q web.BoardQueryRequest, res *web.BoardQueryResponse, now time.Time, visible int, candidates iter.Seq[*boardCandidate],
	statuses map[string]bool, custom []string, fields *pluginwire.CompiledFieldQuery, project func(*boardRow) web.TicketInfo) {
	partitions := newBoardPartitions(&q, now)
	if q.View == "desktop" {
		res.ProjectStatus = make(map[string]web.BoardProjectStatus)
	}
	filter := newBoardRowFilter(&q, now, fields)
	var rows []boardRow
	if len(q.Windows) != 0 {
		rows = make([]boardRow, 0, visible)
	}
	var countOnlyRow boardRow
	for c := range candidates {
		if ctx.Err() != nil {
			return
		}
		c.column = boardColumn(c.info.Status)
		basename := c.setProject()
		sourceMatches := q.Source == "" || q.Source == c.source
		countBoardInventory(res, c, statuses, sourceMatches)
		if res.ProjectStatus != nil && c.project != "" && c.info.ExecutionActive {
			status := res.ProjectStatus[c.project]
			status.HasRunning = true
			res.ProjectStatus[c.project] = status
		}
		input := boardNeedsInput(c.info)
		if q.StatePick != "" && boardCardState(&c.info, input, partitions.now) != q.StatePick {
			continue
		}
		if filter.matchAndCountFacets(res, c, basename, input, sourceMatches) {
			if len(q.Windows) != 0 {
				rows = append(rows, newBoardRow(c))
				partitions.addMatch(res, c, &rows[len(rows)-1], input)
			} else {
				countOnlyRow = boardRow{id: c.info.ID, column: c.column}
				partitions.addMatch(res, c, &countOnlyRow, input)
			}
		}
	}
	if ctx.Err() == nil {
		slices.Sort(res.Statuses)
		res.Groups = partitions.orderedGroups()
		appendBoardWindows(ctx, &q, res, &partitions, custom, fields, project)
	}
}

func countBoardInventory(res *web.BoardQueryResponse, row *boardCandidate, statuses map[string]bool, sourceMatches bool) {
	t := &row.info
	if !statuses[t.Status] {
		statuses[t.Status] = true
		res.Statuses = append(res.Statuses, t.Status)
	}
	res.SourceCounts[row.source]++
	countBoardCardActivity(&res.BoardActivity, row.source, t)
	count := res.Columns[row.column]
	if sourceMatches {
		count.Unfiltered++
	}
	res.Columns[row.column] = count
}

type boardRowFilter struct {
	query           *web.BoardQueryRequest
	fields          *pluginwire.CompiledFieldQuery
	text, agentPick string
	today           boardTodayFilter
}

func newBoardRowFilter(q *web.BoardQueryRequest, now time.Time, fields *pluginwire.CompiledFieldQuery) boardRowFilter {
	return boardRowFilter{query: q, fields: fields, text: archiveLower(q.Text), agentPick: archiveLower(q.AgentPick), today: newBoardTodayFilterAt(q.Flags, now)}
}

type boardFacetMatch struct {
	key, name string
	pass      bool
}

// The review queue passes nil to apply the board filters without counting facets.
func (f *boardRowFilter) matchAndCountFacets(res *web.BoardQueryResponse, row *boardCandidate, basename string, input, sourceMatches bool) bool {
	q, t := f.query, row.info
	// A secondary row isn't a primary ticket with absent values, even if
	// it shares the ID of one. Never include it in a typed query.
	if f.fields != nil && (row.primary == nil || !f.fields.Matches(t.Fields)) {
		return false
	}
	epicID := ticketQueryEpicID(t)
	epic, machine, agent := archiveLower(epicID), archiveLower(row.machine), archiveLower(t.Agent)
	projectTerm := len(q.Project) == 0 || boardMatchesToken(q.Project, row.project, archiveLower(row.project), true)
	facets := [...]boardFacetMatch{
		{"project", row.project, projectTerm},
		{"agent", agent, boardMatchesToken(q.Agent, t.Agent, agent, false)},
		{"machine", machine, t.Status == string(ticket.StatusOpen) || boardMatchesToken(q.Machine, row.machine, machine, false)},
		{"epic", epic, boardMatchesToken(q.Epic, epicID, epic, false)},
		{"project_pick", row.project, q.ProjectPick == "" || q.ProjectPick == row.project},
	}
	failed := registerBoardFacets(res, facets[:])
	if !sourceMatches || q.Column != "" && q.Column != row.column || q.NeedsInput && !input ||
		f.agentPick != "" && f.agentPick != agent || failed > 1 {
		return false
	}
	activityPass := q.MatchesActivity(t)
	activityCandidate := res != nil && failed == 0 && len(q.ActivityFacets) > 0
	if !activityPass && !activityCandidate || !ticketQueryTextMatches(t, basename, f.text) {
		return false
	}
	if res == nil {
		return failed == 0 && f.matchAndCountFlags(nil, row, false)
	}
	flagsPass := f.matchAndCountFlags(res.Facets["is"], row, failed == 0 && activityPass)
	if activityCandidate && flagsPass {
		countBoardActivityFacets(res.Facets["active"], q.ActivityFacets, t.LastActivity())
	}
	if !activityPass {
		return false
	}
	if !flagsPass {
		failed++
	}
	countBoardFacets(res, facets[:], failed, &row.info)
	return failed == 0
}

// Keep known facet values visible even when the row fails other filters.
func registerBoardFacets(res *web.BoardQueryResponse, facets []boardFacetMatch) int {
	failed := 0
	for _, facet := range facets {
		if !facet.pass {
			failed++
		}
		if res != nil && facet.name != "" {
			if _, ok := res.Facets[facet.key][facet.name]; !ok {
				res.Facets[facet.key][facet.name] = 0
			}
		}
	}
	return failed
}

func countBoardActivityFacets(counts map[string]int, ranges map[string]web.MillisRange, latest *time.Time) {
	if latest == nil {
		return
	}
	ms := latest.UnixMilli()
	for key, r := range ranges {
		if r.Contains(ms) {
			counts[key]++
		}
	}
}

func (f *boardRowFilter) matchAndCountFlags(counts map[string]int, row *boardCandidate, count bool) bool {
	// Only compute Today facets for requested flags, notably to avoid
	// scanning ticket history whenever the ordinary Board is refreshed.
	if count {
		for _, flag := range boardLegacyFlags {
			// Like the local Running facet, count server runs only when requested.
			if flag == "running" && !slices.Contains(f.today.flags, flag) {
				continue
			}
			if boardFlag(row.info, flag) {
				counts[flag]++
			}
		}
	}
	matched := len(f.query.Flags) == 0
	for _, flag := range f.today.flags {
		if f.today.matches(flag, row.primary, row.reserved, row.info.WaitingForInput) {
			if count {
				counts[flag]++
			}
			matched = true
		}
	}
	return matched || slices.ContainsFunc(f.query.Flags, func(flag string) bool { return boardFlag(row.info, flag) })
}

func countBoardProjectStatus(counts map[string]web.BoardProjectStatus, name string, t *web.TicketInfo) {
	status := counts[name]
	switch {
	case t.ExecutionActive:
		status.Running++
	case t.Status == string(ticket.StatusOpen):
		status.Open++
	case t.Status == string(ticket.StatusHumanReview):
		status.HumanReview++
	default:
		return
	}
	counts[name] = status
}

func countBoardFacets(res *web.BoardQueryResponse, facets []boardFacetMatch, failed int, t *web.TicketInfo) {
	// Each facet counts rows that pass all filters other than its own.
	for _, f := range facets {
		if failed > 1 || failed == 1 && f.pass {
			continue
		}
		if f.name != "" {
			res.Facets[f.key][f.name]++
			if f.key == "project" && res.ProjectStatus != nil {
				countBoardProjectStatus(res.ProjectStatus, f.name, t)
			}
		}
		if f.key == "project_pick" {
			res.ProjectPickTotal++
		}
	}
}

type boardPartitions struct {
	columns       map[string][]*boardRow
	groups        map[string]web.BoardGroup
	view, groupBy string
	now           time.Time
	dayStarts     [3]time.Time
	loc           *time.Location
	excluded      map[string]bool
	keepRows      bool
}

func newBoardPartitions(q *web.BoardQueryRequest, now time.Time) boardPartitions {
	p := boardPartitions{
		columns: make(map[string][]*boardRow), groups: make(map[string]web.BoardGroup),
		view: q.View, groupBy: q.GroupBy, now: now, excluded: make(map[string]bool, len(q.Excluded)), keepRows: len(q.Windows) != 0,
	}
	if q.GroupBy == "day" {
		p.dayStarts[0], p.loc, _ = q.LocalDay()
		y, m, d := p.dayStarts[0].Date()
		date := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		p.dayStarts[1] = web.LocalDayStart(date.AddDate(0, 0, -1), p.loc)
		p.dayStarts[2] = web.LocalDayStart(date.AddDate(0, 0, -6), p.loc)
	}
	for _, id := range q.Excluded {
		p.excluded[id] = true
	}
	return p
}

func (p *boardPartitions) addMatch(res *web.BoardQueryResponse, c *boardCandidate, row *boardRow, input bool) {
	count := res.Columns[row.column]
	count.Total++
	desktop := p.view == "desktop" && (row.column == "open" || row.column == "in_progress" || row.column == "human_review" || row.column == "done")
	if desktop || p.view == "phone-home" {
		state := boardCardState(&c.info, input, p.now)
		if count.States == nil {
			count.States = make(map[string]int)
		}
		count.States[state]++
		if desktop {
			row.setSectionRank(state)
		}
	}
	if row.column == "done" && c.info.MergeState == "unmerged" {
		count.Unmerged++
	}
	if row.column == "human_review" {
		if at := boardColumnTime(&c.info); at != nil && (count.Oldest == nil || at.Before(*count.Oldest)) {
			count.Oldest = at
		}
	}
	res.Columns[row.column] = count
	res.Total++
	if input {
		res.NeedsInput++
	}
	if p.keepRows {
		p.columns[row.column] = append(p.columns[row.column], row)
	}
	switch p.view {
	case "phone-home":
		p.addPhoneProgress(res, c, row, input)
	case "phone-column":
		p.addPhoneGroup(res, c, row)
	}
}

func (p *boardPartitions) addPhoneProgress(res *web.BoardQueryResponse, c *boardCandidate, row *boardRow, input bool) {
	t := c.info
	active := t.ExecutionActive && boardExecutionSource(t.Source)
	if !input && row.column != "in_progress" && !active {
		return
	}
	key := ":progress"
	if input {
		key = ":input"
	}
	row.progressRank = boardStatusRank(t.Status) + 1
	if input || t.ExecutionActive {
		row.progressRank = 0
		if t.StartedAt != nil {
			row.progressTime = t.StartedAt.UnixMilli()
		}
	} else if t.Status == "in_progress" {
		row.progressRank = 4
	}
	if p.keepRows {
		p.columns[key] = append(p.columns[key], row)
	}
	count := res.Columns[key]
	count.Total++
	res.Columns[key] = count
}

func (p *boardPartitions) assignGroup(c *boardCandidate, row *boardRow) {
	group := p.boardGroup(c)
	if existing, ok := p.groups[group.Key]; ok {
		group = existing
	}
	row.group = group.Key
	group.Count++
	p.groups[group.Key] = group
}

func (p *boardPartitions) addPhoneGroup(res *web.BoardQueryResponse, c *boardCandidate, row *boardRow) {
	p.assignGroup(c, row)
	if boardEligible(c) {
		if p.keepRows {
			p.columns[":eligible"] = append(p.columns[":eligible"], row)
		}
		res.Eligible++
		// Report exclusions without removing rows from the eligible window.
		if id := row.id; p.excluded[id] {
			res.EligibleExcluded = append(res.EligibleExcluded, id)
		}
	}
}

func (p *boardPartitions) orderedGroups() []web.BoardGroup {
	if len(p.groups) == 0 {
		return nil
	}
	groups := make([]web.BoardGroup, 0, len(p.groups))
	for _, group := range p.groups {
		groups = append(groups, group)
	}
	slices.SortFunc(groups, func(a, b web.BoardGroup) int {
		return cmp.Or(cmp.Compare(b.Order, a.Order), strings.Compare(boardGroupLabel(a.Key), boardGroupLabel(b.Key)), strings.Compare(a.Key, b.Key))
	})
	return groups
}

type boardWindowOrder struct {
	fields      *pluginwire.CompiledFieldQuery
	ctx         context.Context
	columns     map[string][]*boardRow
	sorted      map[string]bool
	resultOrder []string
	desktop     bool
}

func (o *boardWindowOrder) orderedColumn(key string) []*boardRow {
	if o.ctx.Err() != nil {
		return nil
	}
	rows := o.columns[key]
	if !o.sorted[key] {
		slices.SortFunc(rows, func(a, b *boardRow) int {
			if key == ":progress" || key == ":input" {
				return cmp.Or(cmp.Compare(a.progressRank, b.progressRank), o.fields.Compare(a.fields, b.fields), cmp.Compare(b.progressTime, a.progressTime), boardIdentityOrder(a, b))
			}
			return boardColumnOrder(a, b, o.desktop, o.fields)
		})
		o.sorted[key] = true
	}
	return rows
}

func (o *boardWindowOrder) candidates(key string) []*boardRow {
	if key != ":results" {
		return o.orderedColumn(key)
	}
	var rows []*boardRow
	for _, col := range o.resultOrder {
		rows = append(rows, o.orderedColumn(col)...)
	}
	return rows
}

func (p *boardPartitions) groupCandidates(ctx context.Context, rows []*boardRow, group string) []*boardRow {
	matching := make([]*boardRow, 0, p.groups[group].Count)
	for _, row := range rows {
		if ctx.Err() != nil {
			return nil
		}
		if row.group == group {
			matching = append(matching, row)
		}
	}
	return matching
}

func appendBoardWindows(ctx context.Context, q *web.BoardQueryRequest, res *web.BoardQueryResponse, partitions *boardPartitions, custom []string, fields *pluginwire.CompiledFieldQuery, project func(*boardRow) web.TicketInfo) {
	order := boardWindowOrder{
		fields: fields, ctx: ctx, columns: partitions.columns, sorted: make(map[string]bool), desktop: q.View == "desktop",
		resultOrder: slices.Concat([]string{"open", "in_progress", "human_review"}, custom, []string{"done", "cancelled"}, res.Statuses),
	}
	for _, w := range q.Windows {
		if ctx.Err() != nil {
			return
		}
		candidates := order.candidates(w.Column)
		group := w.Group
		if group != "" {
			if group == ":first" && len(res.Groups) > 0 {
				group = res.Groups[0].Key
			}
			candidates = partitions.groupCandidates(ctx, candidates, group)
		}
		page, ok := boardWindowPage(ctx, q, w, group, candidates, project)
		if ctx.Err() != nil {
			return
		}
		if !ok {
			res.Stale = true
			return
		}
		res.Windows = append(res.Windows, page)
	}
}

func boardWindowPage(ctx context.Context, q *web.BoardQueryRequest, w web.BoardWindow, group string, candidates []*boardRow, project func(*boardRow) web.TicketInfo) (web.BoardPage, bool) {
	page := web.BoardPage{Column: w.Column, Group: w.Group, Total: len(candidates), Tickets: []web.TicketInfo{}}
	includeGroups := q.View == "phone-column" && w.Column == q.Column && w.Group == ""
	offset, _ := q.PageOffset(w)
	end := min(offset+w.Limit, len(candidates))
	if w.Continue != "" || end < len(candidates) {
		snapshot := boardWindowSnapshot(ctx, group, candidates, includeGroups)
		if ctx.Err() != nil {
			return web.BoardPage{}, false
		}
		if w.Continue != "" && w.Continue != q.Continuation(w, offset, snapshot) {
			return web.BoardPage{}, false
		}
		if end < len(candidates) {
			page.Continue = q.Continuation(w, end, snapshot)
		}
	}
	for i := offset; i < end; i++ {
		if ctx.Err() != nil {
			return web.BoardPage{}, false
		}
		row := candidates[i]
		page.Tickets = append(page.Tickets, project(row))
		if includeGroups {
			page.TicketGroups = append(page.TicketGroups, row.group)
		}
	}
	return page, true
}

func boardWindowSnapshot(ctx context.Context, group string, rows []*boardRow, includeGroups bool) [sha256.Size]byte {
	h := sha256.New()
	_, _ = io.WriteString(h, group+"\x00")
	for _, row := range rows {
		if ctx.Err() != nil {
			return [sha256.Size]byte{}
		}
		_, _ = io.WriteString(h, row.source+"\x00"+row.id+"\x00")
		if includeGroups {
			_, _ = io.WriteString(h, row.group+"\x00")
		}
	}
	return [sha256.Size]byte(h.Sum(nil))
}

func boardGroupLabel(key string) string {
	name := strings.TrimPrefix(key, "project:")
	if name == "" {
		return "no project"
	}
	return strings.ToLower(name)
}
