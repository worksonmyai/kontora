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

func secondaryBoardCard(info web.TicketInfo) web.TicketInfo {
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
	state                            *ticketState              // primary tickets
	board                            map[string]web.TicketInfo // the secondary generation the card came from
	running                          bool
}

func (c *boardCandidate) setProject() string {
	basename := ticketQueryPathBasename(c.info.Path)
	c.project = c.info.Project
	if c.project == "" {
		c.project = basename
	}
	return basename
}

// boardRow is a matching ticket. It keeps only what ordering, grouping,
// continuation checks and building the returned card need.
type boardRow struct {
	id, title, source, column, group, sortTime string
	state                                      *ticketState
	board                                      map[string]web.TicketInfo
	waitingSince, progressTime                 int64
	columnRank, progressRank                   int
	waiting, waitingDated                      bool
}

func newBoardRow(c *boardCandidate) boardRow {
	t := &c.info
	row := boardRow{id: t.ID, title: t.Title, source: c.source, column: c.column, state: c.state, board: c.board,
		sortTime: boardSortTime(c), columnRank: boardStatusRank(t.Status),
		waiting: boardNeedsInput(*t)}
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

// primaryBoardInventory counts the rows a query can see. Archived history can
// outnumber them many times over and must not size the row storage.
func primaryBoardInventory(cfg *config.Config, tickets map[string]*ticketState) int {
	n := 0
	for _, ts := range tickets {
		if primaryBoardVisible(cfg, ts.ticket) {
			n++
		}
	}
	return n
}

func boardNeedsInput(t web.TicketInfo) bool {
	return (t.Source == "" || t.Source == "primary") && t.Kontora && t.WaitingForInput && t.ExecutionActive
}

var boardLegacyFlags = [...]string{"needs-input", "unmerged", "retry", "scheduled"}

func boardFlag(t web.TicketInfo, flag string) bool {
	switch flag {
	case "needs-input":
		return boardNeedsInput(t)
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
	var f boardTodayFilter
	for _, flag := range flags {
		switch flag {
		case "shipped-today", "scheduled-today", "failed-today":
			if f.day.UpdatedAt.IsZero() {
				f.day.UpdatedAt = time.Now()
				f.day.Start, f.day.End = todayDayBounds(f.day.UpdatedAt)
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

type boardTodayTicket struct {
	ticket  *ticket.Ticket // nil for non-Board and secondary rows
	running bool           // daemon reservation, not just status in_progress
}

func (f *boardTodayFilter) matches(flag string, primary boardTodayTicket, waiting bool) bool {
	t := primary.ticket
	if t == nil {
		return false
	}
	switch flag {
	case "shipped-today":
		return t.Status == ticket.StatusDone && todayObserved(f.day, todayTime(t.CompletedAt))
	case "waiting":
		return primary.running && t.Kontora && waiting || t.Status == ticket.StatusHumanReview ||
			!primary.running && todayBlockedRun(t) != nil
	case "scheduled-today":
		if t.Status != ticket.StatusOpen || !t.Kontora || t.Kind == ticket.KindEpic ||
			t.HasOwnershipMetadata() || t.HasWorkflowWaitAuthority() || primary.running {
			return false
		}
		at, ok := t.Schedule()
		return ok && f.day.UpdatedAt.Before(at) && at.Before(f.day.End)
	case "failed-today":
		for i, h := range slices.Backward(t.History) {
			if i < t.ImportedHistoryCount {
				break
			}
			if h.Kind == "" && todayRunFailed(h.ExitCode, h.RunOutcome) && todayObserved(f.day, todayTime(h.CompletedAt)) {
				return true
			}
		}
		// Stats synthesizes a legacy standalone failure from a paused run
		// with no corresponding history. Count it only with an actual end.
		return t.Status == ticket.StatusPaused && todayObserved(f.day, todayTime(t.CompletedAt)) && simpleTicketEnded(t)
	case "running":
		return primary.running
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
	case a.waiting && !b.waiting:
		return -1
	case b.waiting && !a.waiting:
		return 1
	case !a.waiting:
		return 0
	}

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

func boardColumnOrder(a, b *boardRow, desktop bool) int {
	if desktop && a.column == "in_progress" {
		if waiting := boardWaitingOrder(a, b); waiting != 0 {
			return waiting
		}
	}
	if a.column == "in_progress" || (desktop && a.column == "done") {
		if rank := cmp.Compare(a.columnRank, b.columnRank); rank != 0 {
			return rank
		}
	}
	return cmp.Or(strings.Compare(b.sortTime, a.sortTime), strings.Compare(a.title, b.title),
		strings.Compare(a.id, b.id), boardIdentityOrder(a, b))
}

func boardGroup(c *boardCandidate, mode string, today time.Time, loc *time.Location) web.BoardGroup {
	if mode == "project" {
		return web.BoardGroup{Key: "project:" + c.project}
	}
	at := boardColumnTime(&c.info)
	if at == nil || at.UnixMilli() == 0 {
		return web.BoardGroup{Key: "undated", Order: -1}
	}
	for _, edge := range []struct {
		days int
		key  string
	}{{0, "today"}, {-1, "yesterday"}, {-6, "week"}} {
		start := today.AddDate(0, 0, edge.days)
		if !at.Before(start) {
			return web.BoardGroup{Key: edge.key, Order: start.UnixMilli()}
		}
	}
	if c.column == "done" {
		local := at.In(loc)
		start := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc).UnixMilli()
		return web.BoardGroup{Key: "month:" + strconv.FormatInt(start, 10), Order: start}
	}
	return web.BoardGroup{Key: "older"}
}

func boardEligible(t *web.TicketInfo) bool {
	if t.Source != "" || !t.Kontora || !t.CanControl || t.ExecutionActive {
		return false
	}
	return t.Status == "human_review" || t.Status == "open" && t.Kind != string(ticket.KindEpic) && t.ScheduledAt == ""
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

func (d *Daemon) BoardActivity() web.BoardActivity {
	cfg := d.config()
	d.mu.Lock()
	defer d.mu.Unlock()
	result := newBoardActivity(len(d.running))
	for _, ts := range d.tickets {
		t := ts.ticket
		if !t.Kontora || !primaryBoardVisible(cfg, t) {
			continue
		}
		_, waiting := d.waiting[t.ID]
		active := t.IsRunning()
		var agent string
		if active {
			agent = app.ResolveViewAgent(cfg, t)
		}
		countBoardActivity(&result, string(t.Status), agent, active, waiting)
	}
	return result
}

func (d *Daemon) boardMachineName() string {
	if d.instanceName == "" {
		return "this machine"
	}
	return d.instanceName
}

func (d *Daemon) fillPrimaryBoardCandidate(c *boardCandidate, cfg *config.Config, ts *ticketState, name string) {
	_, running := d.running[ts.ticket.ID]
	*c = boardCandidate{info: d.primaryBoardInfo(cfg, ts), source: "primary", machine: name, state: ts, running: running}
}

// ConfigRevision lets the web server check for a reload without building the full configuration.
func (d *Daemon) ConfigRevision() int64 {
	return d.configRevision(d.config())
}

func (d *Daemon) QueryBoard(ctx context.Context, q web.BoardQueryRequest) web.BoardQueryResponse {
	if q.Retry {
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
	cfg := d.config()
	name := d.boardMachineName()
	res := web.BoardQueryResponse{
		Windows: []web.BoardPage{}, Statuses: []string{},
		Sources: []web.TicketSourceInfo{{ID: "primary", Name: name, Path: cfg.TicketsDir, Available: true}},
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
	for _, status := range slices.Concat(config.BoardStatusOrder, cfg.Statuses) {
		statusSet[status] = true
		res.Columns[boardColumn(status)] = web.BoardCount{}
	}
	type secondaryBoard struct {
		id, machine string
		board       map[string]web.TicketInfo
	}
	var boards []secondaryBoard
	visible := 0
	// A published board map is never written again, so it can be read after
	// the lock is released, as ticket lookup does.
	d.secondaryMu.Lock()
	for id, catalog := range d.secondary {
		res.Sources = append(res.Sources, catalog.source)
		if catalog.source.Available {
			boards = append(boards, secondaryBoard{id, catalog.source.Name, catalog.board})
			visible += len(catalog.board)
		}
	}
	d.secondaryMu.Unlock()
	slices.SortFunc(res.Sources[1:], func(a, b web.TicketSourceInfo) int { return strings.Compare(a.Path, b.Path) })

	d.mu.Lock()
	defer d.mu.Unlock()
	res.BoardActivity = newBoardActivity(len(d.running))
	if ctx.Err() != nil {
		return res
	}
	visible += primaryBoardInventory(cfg, d.tickets)
	candidates := func(yield func(*boardCandidate) bool) {
		var c boardCandidate
		for _, b := range boards {
			for _, info := range b.board {
				c = boardCandidate{info: info, source: b.id, machine: b.machine, board: b.board}
				if !yield(&c) {
					return
				}
			}
		}
		for _, ts := range d.tickets {
			if !primaryBoardVisible(cfg, ts.ticket) {
				continue
			}
			d.fillPrimaryBoardCandidate(&c, cfg, ts, name)
			if !yield(&c) {
				return
			}
		}
	}
	filterBoardRows(q, &res, visible, candidates, statusSet, cfg.Statuses, func(row *boardRow) web.TicketInfo {
		if row.state != nil {
			return d.buildTicketInfo(cfg, row.state, false)
		}
		return row.board[row.id]
	})
	return res
}

// filterBoardRows counts every candidate and keeps the matching ones. visible
// reserves the row storage; it is the number of candidates.
func filterBoardRows(q web.BoardQueryRequest, res *web.BoardQueryResponse, visible int, candidates iter.Seq[*boardCandidate],
	statuses map[string]bool, custom []string, project func(*boardRow) web.TicketInfo) {
	partitions := newBoardPartitions(&q)
	if q.View == "desktop" {
		res.ProjectStatus = make(map[string]web.BoardProjectStatus)
	}
	filter := newBoardRowFilter(&q)
	// Each row is finished before the next append, so a partition's pointer
	// stays correct even if append moves the storage.
	rows := make([]boardRow, 0, visible)
	for c := range candidates {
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
			rows = append(rows, newBoardRow(c))
			partitions.addMatch(res, c, &rows[len(rows)-1], input)
		}
	}
	slices.Sort(res.Statuses)
	res.Groups = partitions.orderedGroups()
	appendBoardWindows(&q, res, &partitions, custom, project)
}

func countBoardInventory(res *web.BoardQueryResponse, row *boardCandidate, statuses map[string]bool, sourceMatches bool) {
	t := row.info
	if !statuses[t.Status] {
		statuses[t.Status] = true
		res.Statuses = append(res.Statuses, t.Status)
	}
	res.SourceCounts[row.source]++
	if row.state != nil && t.Kontora {
		countBoardActivity(&res.BoardActivity, t.Status, t.Agent, t.ExecutionActive, t.WaitingForInput)
	}
	count := res.Columns[row.column]
	if sourceMatches {
		count.Unfiltered++
	}
	res.Columns[row.column] = count
}

type boardRowFilter struct {
	query           *web.BoardQueryRequest
	text, agentPick string
	today           boardTodayFilter
}

func newBoardRowFilter(q *web.BoardQueryRequest) boardRowFilter {
	return boardRowFilter{query: q, text: archiveLower(q.Text), agentPick: archiveLower(q.AgentPick), today: newBoardTodayFilter(q.Flags)}
}

type boardFacetMatch struct {
	key, name string
	pass      bool
}

// The review queue passes nil to apply the board filters without counting facets.
func (f *boardRowFilter) matchAndCountFacets(res *web.BoardQueryResponse, row *boardCandidate, basename string, input, sourceMatches bool) bool {
	q, t := f.query, row.info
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
	// Keep known facet values visible even when the row fails other filters.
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
			if boardFlag(row.info, flag) {
				counts[flag]++
			}
		}
	}
	var primary boardTodayTicket
	if row.state != nil {
		primary = boardTodayTicket{row.state.ticket, row.running}
	}
	matched := len(f.query.Flags) == 0
	for _, flag := range f.today.flags {
		if f.today.matches(flag, primary, row.info.WaitingForInput) {
			matched = true
			if count {
				counts[flag]++
			}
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
	day, now      time.Time
	loc           *time.Location
	excluded      map[string]bool
}

func newBoardPartitions(q *web.BoardQueryRequest) boardPartitions {
	p := boardPartitions{
		columns: make(map[string][]*boardRow), groups: make(map[string]web.BoardGroup),
		view: q.View, groupBy: q.GroupBy, now: time.Now(), excluded: make(map[string]bool, len(q.Excluded)),
	}
	if q.GroupBy == "day" {
		p.day, p.loc, _ = q.LocalDay()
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
	p.columns[row.column] = append(p.columns[row.column], row)
	switch p.view {
	case "phone-home":
		p.addPhoneProgress(res, c, row, input)
	case "phone-column":
		p.addPhoneGroup(res, c, row)
	}
}

func (p *boardPartitions) addPhoneProgress(res *web.BoardQueryResponse, c *boardCandidate, row *boardRow, input bool) {
	t := c.info
	active := t.Source == "" && t.ExecutionActive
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
	p.columns[key] = append(p.columns[key], row)
	count := res.Columns[key]
	count.Total++
	res.Columns[key] = count
}

func (p *boardPartitions) assignGroup(c *boardCandidate, row *boardRow) {
	group := boardGroup(c, p.groupBy, p.day, p.loc)
	if existing, ok := p.groups[group.Key]; ok {
		group = existing
	}
	row.group = group.Key
	group.Count++
	p.groups[group.Key] = group
}

func (p *boardPartitions) addPhoneGroup(res *web.BoardQueryResponse, c *boardCandidate, row *boardRow) {
	p.assignGroup(c, row)
	if boardEligible(&c.info) {
		p.columns[":eligible"] = append(p.columns[":eligible"], row)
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
	columns     map[string][]*boardRow
	sorted      map[string]bool
	resultOrder []string
	desktop     bool
}

func (o *boardWindowOrder) orderedColumn(key string) []*boardRow {
	rows := o.columns[key]
	if !o.sorted[key] {
		slices.SortFunc(rows, func(a, b *boardRow) int {
			if key == ":progress" || key == ":input" {
				return cmp.Or(cmp.Compare(a.progressRank, b.progressRank), cmp.Compare(b.progressTime, a.progressTime), boardIdentityOrder(a, b))
			}
			return boardColumnOrder(a, b, o.desktop)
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

func (p *boardPartitions) groupCandidates(rows []*boardRow, group string) []*boardRow {
	matching := make([]*boardRow, 0, p.groups[group].Count)
	for _, row := range rows {
		if row.group == group {
			matching = append(matching, row)
		}
	}
	return matching
}

func appendBoardWindows(q *web.BoardQueryRequest, res *web.BoardQueryResponse, partitions *boardPartitions, custom []string, project func(*boardRow) web.TicketInfo) {
	order := boardWindowOrder{
		columns: partitions.columns, sorted: make(map[string]bool), desktop: q.View == "desktop",
		resultOrder: slices.Concat([]string{"open", "in_progress", "human_review"}, custom, []string{"done", "cancelled"}, res.Statuses),
	}
	for _, w := range q.Windows {
		candidates := order.candidates(w.Column)
		group := w.Group
		if group != "" {
			if group == ":first" && len(res.Groups) > 0 {
				group = res.Groups[0].Key
			}
			candidates = partitions.groupCandidates(candidates, group)
		}
		page, ok := boardWindowPage(q, w, group, candidates, project)
		if !ok {
			res.Stale = true
			return
		}
		res.Windows = append(res.Windows, page)
	}
}

func boardWindowPage(q *web.BoardQueryRequest, w web.BoardWindow, group string, candidates []*boardRow, project func(*boardRow) web.TicketInfo) (web.BoardPage, bool) {
	page := web.BoardPage{Column: w.Column, Group: w.Group, Total: len(candidates), Tickets: []web.TicketInfo{}}
	includeGroups := q.View == "phone-column" && w.Column == q.Column && w.Group == ""
	offset, _ := q.PageOffset(w)
	end := min(offset+w.Limit, len(candidates))
	if w.Continue != "" || end < len(candidates) {
		snapshot := boardWindowSnapshot(group, candidates, includeGroups)
		if w.Continue != "" && w.Continue != q.Continuation(w, offset, snapshot) {
			return web.BoardPage{}, false
		}
		if end < len(candidates) {
			page.Continue = q.Continuation(w, end, snapshot)
		}
	}
	for i := offset; i < end; i++ {
		row := candidates[i]
		page.Tickets = append(page.Tickets, project(row))
		if includeGroups {
			page.TicketGroups = append(page.TicketGroups, row.group)
		}
	}
	return page, true
}

func boardWindowSnapshot(group string, rows []*boardRow, includeGroups bool) [sha256.Size]byte {
	h := sha256.New()
	_, _ = io.WriteString(h, group+"\x00")
	for _, row := range rows {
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
