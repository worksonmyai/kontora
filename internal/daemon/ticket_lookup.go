package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

var _ web.TicketLookupService = (*Daemon)(nil)

func (d *Daemon) LookupTickets(ctx context.Context, req web.TicketLookupRequest) (web.TicketLookupResponse, error) {
	if err := req.Validate(); err != nil {
		return web.TicketLookupResponse{}, fmt.Errorf("%w: %s", web.ErrInvalidState, err)
	}
	if err := ctx.Err(); err != nil {
		return web.TicketLookupResponse{}, err
	}
	switch req.Mode {
	case web.TicketLookupSearch:
		return d.searchTicketLookup(ctx, req)
	case web.TicketLookupRefs:
		return web.TicketLookupResponse{Tickets: d.lookupTicketRefs(req.Refs)}, nil
	case web.TicketLookupAggregates:
		counts, err := d.lookupTicketCounts(ctx)
		return web.TicketLookupResponse{Aggregates: counts}, err
	case web.TicketLookupEpics, web.TicketLookupEpic:
		return d.lookupTicketEpics(ctx, req.EpicID)
	default:
		return web.TicketLookupResponse{}, web.ErrInvalidState
	}
}

// Search and refs expose only what their consumers need. Never return body,
// notes, execution history, detailed graph state, or an actionable revision.
func lookupTicketRow(source string, info web.TicketInfo) web.TicketLookupRow {
	var parent *web.TicketRef
	if info.Parent != nil {
		parent = &web.TicketRef{ID: info.Parent.ID}
	}
	return web.TicketLookupRow{
		Source: source, ID: info.ID, Title: info.Title, Status: info.Status,
		Kind: info.Kind, EpicExecution: info.EpicExecution, Kontora: info.Kontora,
		Stage: info.Stage, Pipeline: info.Pipeline, Agent: info.Agent, Path: info.Path,
		Project: info.Project, Parent: parent, ExecutionActive: info.ExecutionActive,
	}
}

func (d *Daemon) lookupTicketRefs(refs []web.TicketLookupRef) []web.TicketLookupRow {
	// Keep request order while looking up each source independently. There is
	// no fallback from a missing ID to a ticket with that ID in another folder.
	hits := make([]web.TicketLookupRow, len(refs))
	d.mu.Lock()
	cfg := d.config()
	for i, ref := range refs {
		if ts := d.tickets[ref.ID]; ref.Source == "primary" && ts != nil {
			hits[i] = lookupTicketRow(ref.Source, d.primaryBoardInfo(cfg, ts))
		}
	}
	d.mu.Unlock()
	d.secondaryMu.Lock()
	for i, ref := range refs {
		if catalog := d.secondary[ref.Source]; ref.Source != "primary" && catalog != nil && catalog.source.Available {
			if info, ok := catalog.board[ref.ID]; ok {
				hits[i] = lookupTicketRow(ref.Source, info)
			}
		}
	}
	d.secondaryMu.Unlock()
	rows := make([]web.TicketLookupRow, 0, len(refs))
	seen := make(map[web.TicketLookupRef]bool, len(refs))
	for i, hit := range hits {
		if hit.ID != "" && !seen[refs[i]] {
			rows = append(rows, hit)
			seen[refs[i]] = true
		}
	}
	return rows
}

type ticketLookupHit struct {
	info     web.TicketInfo
	exact    bool
	rank     int
	activity time.Time
}

func compareTicketLookupHits(a, b ticketLookupHit) int {
	if a.exact != b.exact {
		if a.exact {
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(a.rank, b.rank), b.activity.Compare(a.activity),
		cmp.Compare(a.info.Title, b.info.Title), cmp.Compare(a.info.ID, b.info.ID), cmp.Compare(a.info.Source, b.info.Source))
}

func (d *Daemon) searchTicketLookup(ctx context.Context, req web.TicketLookupRequest) (web.TicketLookupResponse, error) {
	query := archiveLower(req.Query)
	candidates := req.Scope == web.TicketLookupEpicCandidates
	total := 0
	best := make([]ticketLookupHit, 0, req.Limit)
	today := newBoardTodayFilter(req.Filters.Is)
	consider := func(info web.TicketInfo, source, machine string, primary *boardRecord, reserved bool) {
		if info.Status == string(ticket.StatusArchived) || (candidates && (!info.CanControl || info.Kind == string(ticket.KindEpic) || info.Parent != nil && info.Parent.ID == req.EpicID)) {
			return
		}
		info.Source = source
		var activity time.Time
		if latest := info.LastActivity(); latest != nil {
			activity = *latest
		}
		if !matchesTicketLookup(info, machine, query, req.Filters, activity, func(flag string) bool {
			return boardFlag(info, flag) || today.matches(flag, primary, reserved, info.WaitingForInput)
		}) {
			return
		}
		total++
		rank := 3
		switch {
		case info.IsRunning():
			rank = 0
		case info.Status == string(ticket.StatusPaused):
			rank = 1
		case info.Status == string(ticket.StatusTodo):
			rank = 2
		}
		hit := ticketLookupHit{info: info, exact: query == archiveLower(info.ID), rank: rank, activity: activity}
		at, _ := slices.BinarySearchFunc(best, hit, compareTicketLookupHits)
		if at == req.Limit {
			return
		}
		if len(best) < req.Limit {
			best = append(best, ticketLookupHit{})
		}
		copy(best[at+1:], best[at:])
		best[at] = hit
	}
	if err := d.visitPrimaryLookup(ctx, req.EpicID, len(today.flags) > 0, consider); err != nil {
		return web.TicketLookupResponse{}, err
	}
	// A secondary can only match through a legacy flag in a mixed OR query.
	if req.Scope == web.TicketLookupAllSources && (len(req.Filters.Is) == 0 || slices.ContainsFunc(req.Filters.Is, func(flag string) bool {
		return flag != "needs-input" && slices.Contains(boardLegacyFlags[:], flag)
	})) {
		if err := d.visitSecondaryLookup(ctx, func(info web.TicketInfo, source, machine string) {
			consider(info, source, machine, nil, false)
		}); err != nil {
			return web.TicketLookupResponse{}, err
		}
	}
	out := web.TicketLookupResponse{Tickets: make([]web.TicketLookupRow, 0, len(best)), Total: &total}
	for _, hit := range best {
		out.Tickets = append(out.Tickets, lookupTicketRow(hit.info.Source, hit.info))
	}
	return out, nil
}

func (d *Daemon) visitPrimaryLookup(ctx context.Context, owner string, includeToday bool, visit func(web.TicketInfo, string, string, *boardRecord, bool)) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if owner != "" {
		ts := d.tickets[owner]
		if ts == nil || ts.ticket.Kind != ticket.KindEpic || ts.ticket.Status == ticket.StatusArchived {
			return web.ErrTicketNotFound
		}
		if ts.ticket.HasOwnershipMetadata() {
			return web.ErrInvalidState
		}
	}
	cfg := d.config()
	for id, entry := range d.ticketIndexes.nonarchived {
		if err := ctx.Err(); err != nil {
			return err
		}
		ts := d.tickets[id]
		var primary *boardRecord
		var reserved bool
		if includeToday && entry.record.visible(cfg) {
			_, reserved = d.running[entry.record.card.ID]
			primary = entry.record
		}
		visit(d.primaryBoardInfo(cfg, ts), "primary", d.instanceName, primary, reserved)
	}
	return ctx.Err()
}

func (d *Daemon) visitSecondaryLookup(ctx context.Context, visit func(web.TicketInfo, string, string)) error {
	// Copy immutable map headers, not tickets, so a long search doesn't hold
	// up the observers publishing new generations.
	type sourceSnapshot struct {
		id, name string
		board    map[string]web.TicketInfo
	}
	d.secondaryMu.Lock()
	sources := make([]sourceSnapshot, 0, len(d.secondary))
	for id, catalog := range d.secondary {
		if catalog.source.Available {
			sources = append(sources, sourceSnapshot{id, catalog.source.Name, catalog.board})
		}
	}
	d.secondaryMu.Unlock()
	for _, source := range sources {
		for _, info := range source.board {
			if err := ctx.Err(); err != nil {
				return err
			}
			visit(info, source.id, source.name)
		}
	}
	return nil
}

func matchesTicketLookup(info web.TicketInfo, machine, query string, filters web.TicketLookupFilters, activity time.Time, flagMatches func(string) bool) bool {
	basename := ticketQueryPathBasename(info.Path)
	project := info.Project
	if project == "" {
		project = basename
	}
	if !matchesLookupTerms(filters.Project, project, true) || !matchesLookupTerms(filters.Agent, info.Agent, false) ||
		!matchesLookupTerms(filters.Epic, ticketQueryEpicID(info), false) ||
		(info.Status != string(ticket.StatusOpen) && !matchesLookupTerms(filters.Machine, machine, false)) {
		return false
	}
	if len(filters.Active) > 0 && (activity.IsZero() || !slices.ContainsFunc(filters.Active, func(bounds web.TicketLookupTimeRange) bool {
		ms := activity.UnixMilli()
		return (bounds.Start == nil || ms >= *bounds.Start) && (bounds.End == nil || ms <= *bounds.End)
	})) {
		return false
	}
	return ticketQueryTextMatches(info, basename, query, info.Stage, info.Agent) &&
		(len(filters.Is) == 0 || slices.ContainsFunc(filters.Is, flagMatches))
}

func matchesLookupTerms(terms []web.TicketLookupTerm, field string, exactCase bool) bool {
	if len(terms) == 0 {
		return true
	}
	folded := archiveLower(field)
	return slices.ContainsFunc(terms, func(term web.TicketLookupTerm) bool {
		return ticketQueryTermMatches(field, folded, term.Value, term.Exact, exactCase)
	})
}

func (d *Daemon) lookupTicketCounts(ctx context.Context) (*web.TicketLookupCounts, error) {
	out := &web.TicketLookupCounts{
		Statuses: make(map[string]int), Projects: make(map[string]web.TicketProjectCount), Agents: make(map[string]int),
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg := d.config()
	for id := range d.ticketIndexes.nonarchived {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ts := d.tickets[id]
		t := ts.ticket
		status := string(t.Status)
		active := t.IsRunning() && !t.IsPassiveEpic()
		if !cfg.IsBoardStatus(status) && !active {
			continue
		}
		if t.Kontora {
			out.Statuses[status]++
			if active {
				if info := d.primaryBoardInfo(cfg, ts); info.Agent != "" {
					out.Agents[info.Agent]++
				}
			}
		}
		if project, _, ok := cfg.ProjectFor(t.Path); ok {
			counts := out.Projects[project]
			counts.Total++
			if active {
				counts.Running++
			}
			out.Projects[project] = counts
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *Daemon) lookupTicketEpics(ctx context.Context, id string) (web.TicketLookupResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg := d.config()
	if id != "" {
		ts := d.tickets[id]
		if ts == nil || ts.ticket.Kind != ticket.KindEpic || ts.ticket.Status == ticket.StatusArchived {
			return web.TicketLookupResponse{}, web.ErrTicketNotFound
		}
		group, err := d.lookupEpicGroupLocked(ctx, id, ts.ticket)
		if err != nil {
			return web.TicketLookupResponse{}, err
		}
		epic := d.buildLookupEpic(cfg, id, group, true)
		return web.TicketLookupResponse{Epic: &epic}, nil
	}
	out := web.TicketLookupResponse{Epics: []web.TicketEpicLookup{}}
	for id := range d.ticketIndexes.nonarchived {
		if err := ctx.Err(); err != nil {
			return web.TicketLookupResponse{}, err
		}
		t := d.tickets[id].ticket
		if t.Kind != ticket.KindEpic {
			continue
		}
		group, err := d.lookupEpicGroupLocked(ctx, id, t)
		if err != nil {
			return web.TicketLookupResponse{}, err
		}
		out.Epics = append(out.Epics, d.buildLookupEpic(cfg, id, group, false))
	}
	if err := ctx.Err(); err != nil {
		return web.TicketLookupResponse{}, err
	}
	slices.SortFunc(out.Epics, func(a, b web.TicketEpicLookup) int { return cmp.Compare(a.Ticket.ID, b.Ticket.ID) })
	return out, nil
}

func (d *Daemon) lookupEpicGroupLocked(ctx context.Context, id string, epic *ticket.Ticket) (map[string]*ticket.Ticket, error) {
	children := d.ticketIndexes.children[id]
	group := make(map[string]*ticket.Ticket, len(children)+1)
	group[id] = epic
	for childID := range children {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		child := d.tickets[childID].ticket
		if child.Kind != ticket.KindEpic && child.Status != ticket.StatusArchived {
			group[childID] = child
		}
	}
	return group, ctx.Err()
}

func (d *Daemon) buildLookupEpic(cfg *config.Config, id string, group map[string]*ticket.Ticket, expanded bool) web.TicketEpicLookup {
	const meterCap = 14
	children := ticket.EpicChildren(group, id)
	info := d.primaryBoardInfo(cfg, d.tickets[id])
	info.Source, info.CanEdit = "primary", info.CanControl
	out := web.TicketEpicLookup{Ticket: info, Counts: make(map[string]int), Meter: make([]string, 0, min(len(children), meterCap))}
	if expanded {
		out.Ticket.ChildOrder = slices.Clone(group[id].Children)
		out.Children = make([]web.TicketEpicChild, 0, len(children))
	}
	var running, queued, review, paused *ticket.Ticket
	for _, child := range children {
		status := string(child.Status)
		out.Counts[status]++
		if len(out.Meter) < meterCap {
			out.Meter = append(out.Meter, status)
		}
		if child.IsRunning() {
			out.ActiveCount++
			if running == nil {
				running = child
			}
		}
		switch {
		case child.Status == ticket.StatusTodo && queued == nil:
			queued = child
		case child.Status == ticket.StatusPaused && paused == nil:
			paused = child
		case child.Status == ticket.StatusHumanReview && review == nil:
			review = child
		}
		if expanded {
			out.Children = append(out.Children, d.lookupEpicChild(cfg, child))
		}
	}
	if running == nil {
		running = queued
	}
	if review == nil {
		review = paused
	}
	out.Next, out.Holder = lookupEpicRef(running, expanded), lookupEpicRef(review, expanded)
	return out
}

func lookupEpicRef(child *ticket.Ticket, expanded bool) *web.TicketRef {
	if child == nil {
		return nil
	}
	ref := &web.TicketRef{ID: child.ID}
	if expanded {
		ref.Title, ref.Status, ref.Source = child.Title(), string(child.Status), "primary"
	}
	return ref
}

func (d *Daemon) lookupEpicChild(cfg *config.Config, child *ticket.Ticket) web.TicketEpicChild {
	row := d.primaryBoardInfo(cfg, d.tickets[child.ID])
	row.Source, row.CanEdit = "primary", row.CanControl
	// Match exact reads on lifecycle state but omit bodies and historical traces.
	row.InvocationID, row.ClaimedBy = child.InvocationID, child.ClaimedBy
	row.CanAnnotate = d.annotateRefusal(child) == nil
	if child.GraphState != nil {
		row.GraphExecution = app.BuildView(cfg, child, false).GraphExecution
	}
	detail := childInfo(cfg, child)
	row.StartedAt = detail.StartedAt
	return web.TicketEpicChild{TicketInfo: row, StageIndex: detail.StageIndex,
		StageCount: detail.StageCount, CompletedAt: detail.CompletedAt}
}
