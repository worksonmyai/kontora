package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBoardQueryInProgressWaitingOrder(t *testing.T) {
	wait := time.UnixMilli(-1).UTC()
	oldRun := wait.Add(-time.Hour)
	newRun := oldRun.Add(time.Minute)
	d := &Daemon{
		tickets: map[string]*ticketState{}, waiting: map[string]waitingState{},
		secondary: map[string]*secondaryCatalog{
			"team": {source: web.TicketSourceInfo{ID: "team", Available: true}, board: map[string]web.TicketInfo{
				"remote": {ID: "remote", Source: "team", Title: "Remote", Status: "in_progress", Kontora: true,
					ExecutionActive: true, StartedAt: &newRun, WaitingForInput: true, WaitingSince: new(wait.Add(-time.Second))},
			}},
		},
	}
	d.cfg.Store(&config.Config{})
	add := func(id, title string, status ticket.Status, start time.Time, since *time.Time) {
		d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{
			ID: id, Body: "# " + title, Status: status, Kontora: true, Created: &start, StartedAt: &start,
		}})
		if since != nil {
			d.waiting[id] = waitingState{Since: *since}
		}
	}
	add("run", "Active", ticket.StatusInProgress, newRun, nil)
	add("oldest", "Oldest", ticket.StatusInProgress, oldRun, new(wait.Add(-time.Millisecond)))
	// These four waits land in the same millisecond. Their nanoseconds would
	// put them in the reverse of the desktop fallback order.
	add("newer-run", "Waiting", ticket.StatusInProgress, newRun, new(wait.Add(900*time.Microsecond)))
	add("id-a", "First", ticket.StatusInProgress, oldRun, new(wait.Add(800*time.Microsecond)))
	add("id-b", "First", ticket.StatusInProgress, oldRun, new(wait.Add(700*time.Microsecond)))
	add("id-0", "Last", ticket.StatusInProgress, oldRun, new(wait.Add(600*time.Microsecond)))
	add("paused", "Paused", ticket.StatusPaused, newRun.Add(time.Minute), new(wait.Add(-time.Second)))

	for _, tc := range []struct {
		view, window string
		want         []string
	}{
		{"desktop", "in_progress", []string{"oldest", "newer-run", "id-a", "id-b", "id-0", "run", "remote", "paused"}},
		{"phone-column", "in_progress", []string{"run", "remote", "newer-run", "id-a", "id-b", "id-0", "oldest", "paused"}},
		{"phone-home", ":input", []string{"newer-run", "id-0", "id-a", "id-b", "oldest"}},
	} {
		t.Run(tc.view, func(t *testing.T) {
			q := web.BoardQueryRequest{View: tc.view, Windows: []web.BoardWindow{{Column: tc.window, Limit: 10}}}
			if tc.view == "phone-column" {
				q.Column, q.GroupBy = tc.window, "project"
				q.Windows[0].Group = ":first"
			}
			require.NoError(t, q.Validate())
			res := d.QueryBoard(t.Context(), q)
			require.Len(t, res.Windows, 1)
			var ids []string
			for _, row := range res.Windows[0].Tickets {
				ids = append(ids, row.ID)
			}
			assert.Equal(t, tc.want, ids)
		})
	}
}

func TestBoardQueryServerActivity(t *testing.T) {
	d := boardQueryFixture(1, 0)
	d.installTicketLocked("local", &ticketState{ticket: &ticket.Ticket{ID: "local", Status: ticket.StatusInProgress, Agent: "pi", Kontora: true}})
	d.running["local"] = nil
	source := web.TicketSourceInfo{ID: "server-build", Kind: "server", Name: "Studio", Available: true}
	question := web.TicketInfo{ID: "question", Source: source.ID, Status: "building", Project: "api", Agent: "pi",
		Kontora: true, ExecutionActive: true, WaitingForInput: true}
	run := question
	run.ID, run.WaitingForInput = "run", false
	wait := question
	wait.ID, wait.Status = "wait", "in_progress"
	d.publishRemote(source, map[string]web.TicketInfo{
		question.ID: question, run.ID: run, wait.ID: wait,
		"draft": {ID: "draft", Source: source.ID, Status: "open"},
	})

	activity := d.BoardActivity()
	assert.Equal(t, web.BoardActivity{
		StatusCounts:     map[string]int{"in_progress": 4, "needsInput": 2, "done": 0, "paused": 0, "todo": 0},
		RunningAgents:    1,
		AgentRunning:     map[string]int{"pi": 1},
		GlobalNeedsInput: 2,
	}, activity)
	q := web.BoardQueryRequest{View: "desktop", Machine: []web.BoardToken{{Value: "studio", Exact: true}},
		Windows: []web.BoardWindow{{Column: "building", Limit: 5}, {Column: "in_progress", Limit: 1}}}
	res := d.QueryBoard(t.Context(), q)
	assert.Equal(t, activity, res.BoardActivity)
	assert.Equal(t, []string{"building"}, res.Statuses)
	assert.Equal(t, 2, res.Columns["open"].Total, "machine filters leave all drafts visible")
	assert.Equal(t, 1, res.Columns["in_progress"].Total)
	assert.Equal(t, map[string]int{"waiting": 1}, res.Columns["in_progress"].States)
	assert.Equal(t, 2, res.NeedsInput)
	assert.Equal(t, 2, res.Facets["is"]["needs-input"])
	assert.Equal(t, 4, res.Facets["machine"]["studio"])
	assert.Equal(t, web.BoardProjectStatus{HasRunning: true, Running: 3}, res.ProjectStatus["api"])
	assert.ElementsMatch(t, []web.TicketInfo{question, run}, res.Windows[0].Tickets)
	assert.Equal(t, []web.TicketInfo{wait}, res.Windows[1].Tickets)

	q.Flags = []string{"needs-input"}
	res = d.QueryBoard(t.Context(), q)
	assert.Equal(t, 2, res.Total)
	assert.Equal(t, []web.TicketInfo{question}, res.Windows[0].Tickets)
	q = web.BoardQueryRequest{View: "phone-home", Source: source.ID, Windows: []web.BoardWindow{
		{Column: ":input", Limit: 5}, {Column: ":progress", Limit: 5}, {Column: ":results", Limit: 5},
	}}
	phone := d.QueryBoard(t.Context(), q)
	assert.Equal(t, activity, phone.BoardActivity)
	assert.ElementsMatch(t, []web.TicketInfo{question, wait}, phone.Windows[0].Tickets)
	assert.Equal(t, []web.TicketInfo{run}, phone.Windows[1].Tickets)
	q.NeedsInput = true
	filtered := d.QueryBoard(t.Context(), q)
	assert.Equal(t, 2, filtered.Total)
	assert.ElementsMatch(t, []web.TicketInfo{question, wait}, filtered.Windows[2].Tickets)

	source.Available = false
	d.publishRemote(source, nil)
	offline := d.QueryBoard(t.Context(), q)
	assert.Zero(t, offline.Total)
	assert.Empty(t, offline.Statuses)
	assert.Equal(t, d.BoardActivity(), offline.BoardActivity)
	assert.Equal(t, 1, offline.StatusCounts["in_progress"])
	assert.Zero(t, offline.GlobalNeedsInput)
}

func TestBoardQueryRunningAcrossServers(t *testing.T) {
	d := boardQueryFixture(0, 0)
	d.installTicketLocked("local", &ticketState{ticket: &ticket.Ticket{ID: "local", Status: ticket.StatusInProgress, Kontora: true}})
	d.running["local"] = nil
	d.secondary["team"].board["folder"] = web.TicketInfo{ID: "folder", Source: "team", Status: "in_progress", Kontora: true, ExecutionActive: true}
	source := web.TicketSourceInfo{ID: "server-studio", Kind: "server", Available: true}
	d.publishRemote(source, map[string]web.TicketInfo{
		"remote":   {ID: "remote", Source: source.ID, Status: "in_progress", Kontora: true, ExecutionActive: true},
		"question": {ID: "question", Source: source.ID, Status: "building", Kontora: true, ExecutionActive: true, WaitingForInput: true},
		"idle":     {ID: "idle", Source: source.ID, Status: "in_progress", Kontora: true},
		"external": {ID: "external", Source: source.ID, Status: "in_progress", ExecutionActive: true},
	})

	q := web.BoardQueryRequest{View: "desktop", Flags: []string{"running"}, Windows: []web.BoardWindow{{Column: ":results", Limit: 10}}}
	board := d.QueryBoard(t.Context(), q)
	require.Len(t, board.Windows, 1)
	var ids []string
	for _, row := range board.Windows[0].Tickets {
		ids = append(ids, row.ID)
	}
	assert.ElementsMatch(t, []string{"local", "remote", "question"}, ids)
	assert.Equal(t, d.BoardActivity().StatusCounts["in_progress"], board.Total)
	assert.Equal(t, board.Total, board.Facets["is"]["running"])
	lookup, err := d.LookupTickets(t.Context(), web.TicketLookupRequest{Mode: "search", Scope: "all", Limit: 10,
		Filters: web.TicketLookupFilters{Is: q.Flags}})
	require.NoError(t, err)
	assert.Equal(t, board.Total, *lookup.Total)

	q.Source = source.ID
	assert.Equal(t, 2, d.QueryBoard(t.Context(), q).Total)
	source.Available = false
	d.publishRemote(source, nil)
	assert.Zero(t, d.QueryBoard(t.Context(), q).Total)
}

func TestBoardQueryServerRetry(t *testing.T) {
	d := &Daemon{}
	d.cfg.Store(&config.Config{})
	for _, name := range []string{"studio", "linux"} {
		d.publishRemote(web.TicketSourceInfo{ID: "server-" + name, Kind: "server", Name: name}, nil)
	}
	for _, source := range []string{"primary", "server-studio", ""} {
		d.QueryBoard(t.Context(), web.BoardQueryRequest{View: "desktop", Source: source, Retry: true})
		for _, b := range d.remoteBoards() {
			var requested bool
			select {
			case <-b.retry:
				requested = true
			default:
			}
			assert.Equal(t, source == "" || source == b.source.ID, requested, "source %q, server %q", source, b.source.ID)
		}
	}
}

func TestBoardQueryServerCannotSatisfyLocalDependency(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("dep-a.md", h.depTaskMD("dep-a", "todo", "2026-01-02T00:00:00Z", "dep-b"))
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	source := web.TicketSourceInfo{ID: "server-studio", Kind: "server", Name: "Studio", Available: true}
	d.publishRemote(source, map[string]web.TicketInfo{"dep-b": {ID: "dep-b", Source: source.ID, Status: "done", Kontora: true}})
	d.reconcileSecondaryDependencies()
	res := d.QueryBoard(t.Context(), web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "in_progress", Limit: 5}}})
	assert.Equal(t, 1, res.Columns["done"].Total)
	require.Len(t, res.Windows[0].Tickets, 1)
	assert.False(t, res.Windows[0].Tickets[0].Ready)
	assert.Equal(t, []string{"dep-b"}, res.Windows[0].Tickets[0].Blockers)
	assert.Empty(t, d.queuedIDs())
}

func TestBoardColumnOrderWaitingTimestampFallback(t *testing.T) {
	epoch := time.UnixMilli(0)
	for _, tc := range []struct {
		name                    string
		leftStatus, rightStatus string
		leftSince, rightSince   *time.Time
		rightWaiting            bool
		want                    int
	}{
		{"dated before undated despite rank", "paused", "in_progress", &epoch, nil, true, -1},
		{"undated wait before nonwaiting", "paused", "in_progress", nil, nil, false, -1},
		{"both undated fall back to rank", "paused", "in_progress", nil, nil, true, 1},
		{"equal timestamps fall back to rank", "in_progress", "paused", &epoch, &epoch, true, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := func(status string, since *time.Time, waiting bool) *boardRow {
				return new(newBoardRow(&boardCandidate{column: "in_progress", info: web.TicketInfo{Source: "primary", Status: status,
					Kontora: true, ExecutionActive: true, WaitingForInput: waiting, WaitingSince: since}}))
			}
			left, right := row(tc.leftStatus, tc.leftSince, true), row(tc.rightStatus, tc.rightSince, tc.rightWaiting)
			assert.Equal(t, tc.want, boardColumnOrder(left, right, true, nil))
			assert.Equal(t, -tc.want, boardColumnOrder(right, left, true, nil))
		})
	}
}

func TestBoardQueryAndTicketLookupUnicodeParity(t *testing.T) {
	d := &Daemon{instanceName: "İzmir"}
	d.installTicketLocked("travel", &ticketState{ticket: &ticket.Ticket{
		ID: "travel", Body: "# İstanbul", Status: ticket.StatusDone,
		Agent: "ΟΣ", Path: "/repos/travel", Parent: "ΟΔΟΣ",
	}})
	d.cfg.Store(&config.Config{Projects: map[string]config.Project{"İzmir UI": {Path: "/repos/travel"}}})

	for _, tc := range []struct {
		name, text, key, value string
		exact                  bool
		want                   int
	}{
		{name: "browser-folded text", text: "i\u0307stanbul", want: 1},
		{name: "raw text", text: "İstanbul", want: 1},
		{name: "undotted text is different", text: "istanbul"},
		{name: "significant text space", text: "İstanbul "},
		{name: "exact agent with final sigma", key: "agent", value: "ος", exact: true, want: 1},
		{name: "exact agent with nonfinal sigma", key: "agent", value: "οσ", exact: true},
		{name: "partial agent with final sigma", key: "agent", value: "ος", want: 1},
		{name: "exact epic", key: "epic", value: "ΟΔΟΣ", exact: true, want: 1},
		{name: "partial epic", key: "epic", value: "δος", want: 1},
		{name: "exact machine", key: "machine", value: "i\u0307zmir", exact: true, want: 1},
		{name: "exact project preserves case", key: "project", value: "İzmir UI", exact: true, want: 1},
		{name: "exact project rejects folded case", key: "project", value: "i\u0307zmir ui", exact: true},
		{name: "partial project folds", key: "project", value: "i\u0307zmir", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			board := web.BoardQueryRequest{View: "desktop", Text: tc.text, Windows: []web.BoardWindow{{Column: "done", Limit: 5}}}
			lookup := web.TicketLookupRequest{Mode: "search", Scope: "primary", Query: tc.text, Limit: 5}
			boardTerm := []web.BoardToken{{Value: tc.value, Exact: tc.exact}}
			lookupTerm := []web.TicketLookupTerm{{Value: tc.value, Exact: tc.exact}}
			switch tc.key {
			case "agent":
				board.Agent, lookup.Filters.Agent = boardTerm, lookupTerm
			case "epic":
				board.Epic, lookup.Filters.Epic = boardTerm, lookupTerm
			case "machine":
				board.Machine, lookup.Filters.Machine = boardTerm, lookupTerm
			case "project":
				board.Project, lookup.Filters.Project = boardTerm, lookupTerm
			}
			gotBoard := d.QueryBoard(t.Context(), board)
			require.Len(t, gotBoard.Windows, 1)
			assert.Len(t, gotBoard.Windows[0].Tickets, tc.want)
			gotLookup, err := d.LookupTickets(t.Context(), lookup)
			require.NoError(t, err)
			assert.Len(t, gotLookup.Tickets, tc.want)
		})
	}

	// Agent facets and the phone picker use the browser's lowercase form too.
	board := web.BoardQueryRequest{View: "desktop", AgentPick: "ος", Windows: []web.BoardWindow{{Column: "done", Limit: 1}}}
	got := d.QueryBoard(t.Context(), board)
	assert.Equal(t, 1, got.Total)
	assert.Equal(t, map[string]int{"ος": 1}, got.Facets["agent"])
	assert.Equal(t, map[string]int{"οδος": 1}, got.Facets["epic"])
	assert.Equal(t, map[string]int{"i\u0307zmir": 1}, got.Facets["machine"])
	board.AgentPick = "οσ"
	assert.Zero(t, d.QueryBoard(t.Context(), board).Total)
}

func TestBoardPauseHint(t *testing.T) {
	now := time.Now()
	blocked := ticket.HistoryEntry{Stage: "build", RunOutcome: ticket.RunOutcomeBlocked, NextStep: "Start Docker.", OutcomeReason: "No socket.", CompletedAt: &now}
	for _, tc := range []struct {
		name string
		edit func(*ticket.Ticket)
		want string
	}{
		{"blocked", nil, "Start Docker."},
		{"waiting", func(tk *ticket.Ticket) { tk.History[0].RunOutcome = ticket.RunOutcomeWaiting }, "Start Docker."},
		{"reason only", func(tk *ticket.Ticket) { tk.History[0].NextStep = "" }, "No socket."},
		{"before launch", func(tk *ticket.Ticket) { tk.History, tk.LastError = nil, "No worktree." }, "No worktree."},
		{"running again", func(tk *ticket.Ticket) { tk.Status = ticket.StatusInProgress }, ""},
		{"newer attempt", func(tk *ticket.Ticket) { tk.StartedAt = new(now.Add(time.Second)) }, ""},
		{"another visit", func(tk *ticket.Ticket) { tk.GraphState = &ticket.GraphState{VisitID: "other"} }, ""},
		{"imported", func(tk *ticket.Ticket) { tk.ImportedHistoryCount = 1 }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tk := &ticket.Ticket{ID: "example", Status: ticket.StatusPaused, Stage: "build", History: []ticket.HistoryEntry{blocked}}
			if tc.edit != nil {
				tc.edit(tk)
			}
			d := &Daemon{tickets: map[string]*ticketState{tk.ID: {ticket: tk}}}
			d.cfg.Store(&config.Config{})
			card := d.buildTicketInfo(d.config(), d.tickets[tk.ID], false)
			assert.Equal(t, tc.want, card.PauseHint)
			assert.Empty(t, card.History)
			assert.Empty(t, card.LastError)
			data, err := json.Marshal(pluginTicketInfo(card))
			require.NoError(t, err)
			assert.NotContains(t, string(data), `"pause_hint"`)
		})
	}
}

func TestBoardQueryTodayFlagsMatchTicketLookup(t *testing.T) {
	now := time.Now()
	start, next := todayDayBounds(now)
	if next.Sub(now) < 10*time.Second {
		t.Skip("the server's day is about to roll over")
	}
	later := now.Add(next.Sub(now) / 2)
	d := &Daemon{tickets: make(map[string]*ticketState), running: map[string]context.CancelFunc{
		"question": nil, "running": nil,
	}, waiting: map[string]waitingState{
		"question": {}, "stale-question": {},
	}, secondary: map[string]*secondaryCatalog{
		"team": {source: web.TicketSourceInfo{Name: "Team", Available: true}, board: map[string]web.TicketInfo{
			"shipped": {ID: "shipped", Source: "team", Status: "done", FinishedAt: &start, MergeState: "unmerged"},
			"review":  {ID: "review", Source: "team", Status: "human_review"},
			"running": {ID: "running", Source: "team", Status: "in_progress", ExecutionActive: true, Kontora: true, WaitingForInput: true, Project: "api"},
			"later":   {ID: "later", Source: "team", Status: "open", ScheduledAt: later.Format(time.RFC3339Nano)},
		}},
	}}
	d.cfg.Store(&config.Config{})
	add := func(id string, tk ticket.Ticket) {
		tk.ID, tk.Body, tk.Kontora = id, "# "+id, true
		d.installTicketLocked(id, &ticketState{ticket: &tk, modTime: now})
	}
	add("shipped", ticket.Ticket{Status: ticket.StatusDone, CompletedAt: &start})
	add("only-edited", ticket.Ticket{Status: ticket.StatusDone, Created: &start})
	add("past-completion", ticket.Ticket{Status: ticket.StatusDone, CompletedAt: new(start.Add(-time.Nanosecond)),
		History: []ticket.HistoryEntry{{CompletedAt: &start, Kind: ticket.KindAnnotation}}})
	add("review", ticket.Ticket{Status: ticket.StatusHumanReview})
	add("question", ticket.Ticket{Status: ticket.StatusInProgress})
	add("stale-question", ticket.Ticket{Status: ticket.StatusInProgress})
	add("running", ticket.Ticket{Status: "custom_running", RunningStatus: "custom_running"})
	add("passive", ticket.Ticket{Status: ticket.StatusInProgress, Kind: ticket.KindEpic})
	blocked := ticket.HistoryEntry{Stage: "build", WorkflowExecutionID: "exec-2", NodeVisitID: "visit-2", CompletedAt: &start, RunOutcome: ticket.RunOutcomeBlocked}
	add("blocked", ticket.Ticket{Status: ticket.StatusPaused, Stage: "build", History: []ticket.HistoryEntry{blocked},
		GraphState: &ticket.GraphState{ExecutionID: "exec-2", VisitID: "visit-2"}})
	add("stale-block", ticket.Ticket{Status: ticket.StatusPaused, Stage: "build", History: []ticket.HistoryEntry{blocked},
		GraphState: &ticket.GraphState{ExecutionID: "exec-2", VisitID: "visit-3"}})
	add("retried-block", ticket.Ticket{Status: ticket.StatusPaused, Stage: "build", StartedAt: &now, History: []ticket.HistoryEntry{blocked},
		GraphState: &ticket.GraphState{ExecutionID: "exec-2", VisitID: "visit-2"}})
	add("later", ticket.Ticket{Status: ticket.StatusOpen, ScheduledAt: later.Format(time.RFC3339Nano)})
	add("overdue", ticket.Ticket{Status: ticket.StatusOpen, ScheduledAt: start.Add(-time.Second).Format(time.RFC3339)})
	add("next-day", ticket.Ticket{Status: ticket.StatusOpen, ScheduledAt: next.Format(time.RFC3339)})
	add("already-picked", ticket.Ticket{Status: ticket.StatusTodo, ScheduledAt: later.Format(time.RFC3339Nano)})
	add("malformed", ticket.Ticket{Status: ticket.StatusOpen, ScheduledAt: "in an hour"})
	add("remotely-managed", ticket.Ticket{Status: ticket.StatusOpen, ScheduledAt: later.Format(time.RFC3339Nano), Managed: &ticket.ManagedOwnership{}})
	failure := ticket.HistoryEntry{StartedAt: &start, CompletedAt: &start, RunOutcome: ticket.RunOutcomeFailed}
	futureFailure := failure
	futureFailure.CompletedAt = new(next.Add(time.Hour))
	add("failed", ticket.Ticket{Status: ticket.StatusPaused, History: []ticket.HistoryEntry{futureFailure, failure, futureFailure}})
	add("future-failure", ticket.Ticket{Status: ticket.StatusPaused, History: []ticket.HistoryEntry{futureFailure}})
	add("archived-failure", ticket.Ticket{Status: ticket.StatusArchived, History: []ticket.HistoryEntry{failure}})
	add("hidden-failure", ticket.Ticket{Status: "foreign", History: []ticket.HistoryEntry{failure}})
	add("imported-failure", ticket.Ticket{Status: ticket.StatusPaused, ImportedHistoryCount: 1, History: []ticket.HistoryEntry{failure}})
	add("legacy-failure", ticket.Ticket{Status: ticket.StatusPaused, StartedAt: &start, CompletedAt: &start})

	for _, tc := range []struct {
		flag string
		want []string
	}{
		{"shipped-today", []string{"shipped"}},
		{"waiting", []string{"question", "review", "blocked"}},
		{"running", []string{"question", "running"}},
		{"scheduled-today", []string{"later"}},
		{"failed-today", []string{"failed", "legacy-failure"}},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			board := d.QueryBoard(t.Context(), web.BoardQueryRequest{View: "desktop", Flags: []string{tc.flag},
				Windows: []web.BoardWindow{{Column: ":results", Limit: 30}}})
			require.Len(t, board.Windows, 1)
			assert.Equal(t, len(tc.want), board.Total)
			assert.Equal(t, len(tc.want), board.Facets["is"][tc.flag])
			var ids []string
			for _, hit := range board.Windows[0].Tickets {
				assert.Empty(t, hit.Source)
				ids = append(ids, hit.ID)
			}
			assert.ElementsMatch(t, tc.want, ids)
			lookup, err := d.LookupTickets(t.Context(), web.TicketLookupRequest{Mode: "search", Scope: "all", Limit: 30,
				Filters: web.TicketLookupFilters{Is: []string{tc.flag}}})
			require.NoError(t, err)
			assert.Equal(t, len(tc.want), *lookup.Total)
			ids = nil
			for _, hit := range lookup.Tickets {
				assert.Equal(t, "primary", hit.Source)
				ids = append(ids, hit.ID)
			}
			assert.ElementsMatch(t, tc.want, ids)
		})
	}

	// Same-key flags OR together, but a legacy match does not make the secondary
	// appear in shipped-today's facet count. Duplicate flags do not double count.
	flags := []string{"shipped-today", "shipped-today", "unmerged"}
	board := d.QueryBoard(t.Context(), web.BoardQueryRequest{View: "desktop", Flags: flags})
	assert.Equal(t, 2, board.Total)
	assert.Equal(t, web.BoardProjectStatus{HasRunning: true}, board.ProjectStatus["api"])
	running := d.QueryBoard(t.Context(), web.BoardQueryRequest{View: "desktop", Source: "team"})
	assert.Equal(t, web.BoardProjectStatus{HasRunning: true, Running: 1}, running.ProjectStatus["api"])
	assert.Equal(t, 1, board.Facets["is"]["shipped-today"])
	assert.Equal(t, 1, board.Facets["is"]["unmerged"])
	lookup, err := d.LookupTickets(t.Context(), web.TicketLookupRequest{Mode: "search", Scope: "all", Limit: 30,
		Filters: web.TicketLookupFilters{Is: flags}})
	require.NoError(t, err)
	assert.Equal(t, 2, *lookup.Total)
	assert.NotContains(t, d.QueryBoard(t.Context(), web.BoardQueryRequest{View: "desktop"}).Facets["is"], "failed-today")
}

func TestBoardQueryLocalDayGroups(t *testing.T) {
	for _, tc := range []struct {
		zone, date, start, next string
	}{
		{"America/Santiago", "2026-09-06", "2026-09-06T01:00:00-03:00", "2026-09-07T00:00:00-03:00"},
		{"America/Havana", "2025-11-02", "2025-11-02T00:00:00-04:00", "2025-11-03T00:00:00-05:00"},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			start, err := time.Parse(time.RFC3339, tc.start)
			require.NoError(t, err)
			next, err := time.Parse(time.RFC3339, tc.next)
			require.NoError(t, err)
			d := &Daemon{tickets: map[string]*ticketState{}}
			d.cfg.Store(&config.Config{})
			for id, at := range map[string]time.Time{
				"before": start.Add(-time.Millisecond), "start": start, "last": next.Add(-time.Millisecond), "next": next,
			} {
				d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Kontora: true, Status: ticket.StatusDone, Created: &at}})
			}
			q := web.BoardQueryRequest{View: "phone-column", Column: "done", GroupBy: "day", TimeZone: tc.zone, Day: tc.date,
				Windows: []web.BoardWindow{{Column: "done", Limit: 10}}}
			for _, offset := range []int{0, 1, 6} {
				q.Day = start.AddDate(0, 0, offset).Format(time.DateOnly)
				require.NoError(t, q.Validate())
				res := d.QueryBoard(t.Context(), q)
				require.Len(t, res.Windows, 1)
				page := res.Windows[0]
				require.Len(t, page.TicketGroups, 4)
				groups := make(map[string]string)
				for i, row := range page.Tickets {
					groups[row.ID] = page.TicketGroups[i]
				}
				key := map[int]string{0: "today", 1: "yesterday", 6: "week"}[offset]
				assert.Equal(t, key, groups["start"])
				assert.Equal(t, key, groups["last"])
				assert.NotEqual(t, key, groups["before"])
				if offset == 1 {
					assert.Equal(t, "today", groups["next"])
				}
			}
		})
	}
}

func TestBoardQueryTodayDayEdges(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	now := time.Date(2026, 3, 8, 12, 0, 0, 0, loc)
	start, end := todayDayBounds(now)
	require.Equal(t, 23*time.Hour, end.Sub(start))
	filter := boardTodayFilter{day: web.TodayInfo{Start: start, End: end, UpdatedAt: now}}
	for _, tc := range []struct {
		name                        string
		at                          time.Time
		observed, scheduledForToday bool
	}{
		{"prior local day", start.Add(-time.Nanosecond), false, false},
		{"first instant of day", start, true, false},
		{"now", now, true, false},
		{"one tick after now", now.Add(time.Nanosecond), false, true},
		{"last instant of day", end.Add(-time.Nanosecond), false, true},
		{"next local day", end, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Stored timestamps are often in UTC; day's zone is still the daemon's.
			at := tc.at.UTC()
			matches := func(flag string, tk *ticket.Ticket) bool {
				return filter.matches(flag, newBoardEntry(&ticketState{ticket: tk}).record, false, false)
			}
			assert.Equal(t, tc.observed, matches("shipped-today", &ticket.Ticket{
				Status: ticket.StatusDone, CompletedAt: &at,
			}))
			assert.Equal(t, tc.observed, matches("failed-today", &ticket.Ticket{
				Status: ticket.StatusPaused, History: []ticket.HistoryEntry{{CompletedAt: &at, ExitCode: 1}},
			}))
			assert.Equal(t, tc.scheduledForToday, matches("scheduled-today", &ticket.Ticket{
				Status: ticket.StatusOpen, Kontora: true, ScheduledAt: at.Format(time.RFC3339Nano),
			}))
		})
	}
}

func TestBoardQueryActivityFacets(t *testing.T) {
	earlier, edge, later := time.UnixMilli(-1), time.UnixMilli(0), time.UnixMilli(1)
	team := &secondaryCatalog{source: web.TicketSourceInfo{ID: "team", Name: "Team", Available: true}, board: map[string]web.TicketInfo{}}
	d := &Daemon{secondary: map[string]*secondaryCatalog{"team": team}}
	d.cfg.Store(&config.Config{})
	for _, tc := range []struct {
		id   string
		edit func(*web.TicketInfo)
	}{
		{"edge", nil},
		{"later", func(t *web.TicketInfo) { t.FinishedAt = &later }},
		{"earlier", func(t *web.TicketInfo) {
			t.UpdatedAt, t.StartedAt = nil, &earlier
			t.Attempt, t.MergeState = 0, "unmerged"
		}},
		{"undated", func(t *web.TicketInfo) { t.UpdatedAt = nil }},
		{"other-project", func(t *web.TicketInfo) { t.Project = "web" }},
		{"other-column", func(t *web.TicketInfo) { t.Status = "open" }},
		{"other-agent", func(t *web.TicketInfo) { t.Agent = "claude" }},
		{"other-epic", func(t *web.TicketInfo) { t.Parent = &web.TicketRef{ID: "other"} }},
		{"other-title", func(t *web.TicketInfo) { t.Title = "different title" }},
		{"no-flag", func(t *web.TicketInfo) { t.Attempt = 0 }},
	} {
		row := web.TicketInfo{ID: tc.id, Title: "needle", Status: "done", Source: "team", Project: "api", Agent: "pi",
			Parent: &web.TicketRef{ID: "epic"}, Attempt: 1, UpdatedAt: &edge}
		if tc.edit != nil {
			tc.edit(&row)
		}
		team.board[row.ID] = row
	}

	q := web.BoardQueryRequest{View: "desktop", Text: "needle", Source: "team", Column: "done", AgentPick: "pi",
		Project: []web.BoardToken{{Value: "api", Exact: true}}, Epic: []web.BoardToken{{Value: "epic", Exact: true}},
		Flags: []string{"retry", "unmerged"}, Activity: []web.MillisRange{{From: new(int64(0)), To: new(int64(0))}},
		Windows: []web.BoardWindow{}}
	baseline := d.QueryBoard(t.Context(), q)
	assert.Equal(t, 1, baseline.Total)
	assert.NotContains(t, baseline.Facets, "active")
	q.ActivityFacets = map[string]web.MillisRange{
		"1h":          {From: new(int64(1))},
		"today":       {From: new(int64(0)), To: new(int64(1))},
		"yesterday":   {To: new(int64(-1))},
		"now-6h..now": {From: new(int64(0)), To: new(int64(0))},
		"7d":          {From: new(int64(2))},
	}
	want := map[string]int{"1h": 1, "today": 2, "yesterday": 1, "now-6h..now": 1, "7d": 0}
	got := d.QueryBoard(t.Context(), q)
	assert.Equal(t, want, got.Facets["active"])
	delete(got.Facets, "active")
	assert.Equal(t, baseline, got)

	q.Activity = nil
	unrestricted := d.QueryBoard(t.Context(), q)
	assert.Equal(t, 4, unrestricted.Total)
	assert.Equal(t, want, unrestricted.Facets["active"])

	q.Source = "unavailable"
	assert.Equal(t, map[string]int{"1h": 0, "today": 0, "yesterday": 0, "now-6h..now": 0, "7d": 0},
		d.QueryBoard(t.Context(), q).Facets["active"])
}

func TestBoardQueryAcrossSources(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	cfg := h.cfg
	cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir, Name: "Remote machine"}}
	tz, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	start := time.Date(2026, 3, 8, 0, 0, 0, 0, tz)
	end := start.AddDate(0, 0, 1).Add(-time.Millisecond)
	require.Equal(t, 23*time.Hour-time.Millisecond, end.Sub(start))
	for _, tc := range []struct {
		id, title, repo, status string
		created, mtime          time.Time
	}{
		{"match", "The match", "/repo/api", "done", start, end},
		{"other-project", "Another match", "/repo/api-sdk", "done", start, start},
		{"before", "Early match", "/repo/api", "done", start.Add(-time.Millisecond), start.Add(-time.Millisecond)},
		{"after", "Late match", "/repo/api", "done", end.Add(time.Millisecond), end},
		{"irrelevant", "Different title", "/repo/api", "done", end, end},
		{"draft", "Open draft", "/repo/api", "open", end, end},
		{"review", "Review the changes", "/repo/api-sdk", "human_review", end, end},
		{"foreign", "Foreign status", "/repo/api", "outside", end, end},
	} {
		text := fmt.Sprintf("---\nid: %s\nstatus: %s\npath: %s\ncreated: %s\n---\n# %s\n", tc.id, tc.status, tc.repo, tc.created.Format(time.RFC3339Nano), tc.title)
		for _, folder := range []string{h.tasksDir, dir} {
			path := filepath.Join(folder, tc.id+".md")
			require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
			require.NoError(t, os.Chtimes(path, tc.mtime, tc.mtime))
		}
	}
	d := h.newDaemon(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	require.Eventually(t, func() bool {
		sources := d.ListTicketSources()
		return len(sources) == 1 && sources[0].Available && len(d.ListTickets(web.ListTicketsOptions{})) == 7
	}, 5*time.Second, 10*time.Millisecond)
	source := d.ListTicketSources()[0].ID
	q := web.BoardQueryRequest{View: "desktop", Text: "match", Project: []web.BoardToken{{Value: "api", Exact: true}},
		Activity: []web.MillisRange{{From: new(start.UnixMilli()), To: new(end.UnixMilli())}},
		Windows:  []web.BoardWindow{{Column: "done", Limit: 1}}}
	first := d.QueryBoard(ctx, q)
	require.Len(t, first.Windows, 1)
	require.Len(t, first.Windows[0].Tickets, 1)
	assert.Equal(t, 2, first.Windows[0].Total)
	assert.Equal(t, "match", first.Windows[0].Tickets[0].ID)
	assert.Contains(t, first.Statuses, "outside")
	assert.Equal(t, 10, first.Columns["done"].Unfiltered)
	assert.Equal(t, map[string]int{"api": 2, "api-sdk": 2}, first.Facets["project"])
	assert.Empty(t, first.ProjectStatus, "the text filter excludes the draft and the review")
	projectCounts := d.QueryBoard(ctx, web.BoardQueryRequest{View: "desktop", Source: source, Project: q.Project})
	assert.Equal(t, map[string]web.BoardProjectStatus{
		"api": {Open: 1}, "api-sdk": {HumanReview: 1},
	}, projectCounts.ProjectStatus)
	assert.Empty(t, d.QueryBoard(ctx, web.BoardQueryRequest{View: "phone-home"}).ProjectStatus)
	for _, tc := range []struct {
		name, text, machine string
		exact               bool
		open, done          int
	}{
		{name: "exact machine", machine: "remote machine", exact: true, open: 2, done: 5},
		{name: "partial machine", machine: "remote", open: 2, done: 5},
		{name: "unknown machine", machine: "unknown", exact: true, open: 2},
		{name: "text still applies", machine: "remote", text: "match", done: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filtered := d.QueryBoard(ctx, web.BoardQueryRequest{View: "desktop", Text: tc.text,
				Machine: []web.BoardToken{{Value: tc.machine, Exact: tc.exact}}})
			assert.Equal(t, tc.open, filtered.Columns["open"].Total)
			assert.Equal(t, tc.done, filtered.Columns["done"].Total)
			lookup, err := d.LookupTickets(ctx, web.TicketLookupRequest{Mode: "search", Scope: "all", Query: tc.text, Limit: 20,
				Filters: web.TicketLookupFilters{Machine: []web.TicketLookupTerm{{Value: tc.machine, Exact: tc.exact}}}})
			require.NoError(t, err)
			counts := map[string]int{}
			for _, row := range lookup.Tickets {
				counts[row.Status]++
			}
			assert.Equal(t, tc.open, counts[string(ticket.StatusOpen)])
			assert.Equal(t, tc.done, counts[string(ticket.StatusDone)])
		})
	}
	q.Windows[0].Continue = first.Windows[0].Continue
	q.ActivityFacets = map[string]web.MillisRange{"yesterday": {To: new(start.UnixMilli() - 1)}}
	require.NoError(t, q.Validate())
	second := d.QueryBoard(ctx, q)
	assert.Equal(t, map[string]int{"yesterday": 2}, second.Facets["active"])
	q.ActivityFacets = nil
	require.Len(t, second.Windows[0].Tickets, 1)
	assert.Equal(t, "match", second.Windows[0].Tickets[0].ID)
	assert.ElementsMatch(t, []string{"", source}, []string{first.Windows[0].Tickets[0].Source, second.Windows[0].Tickets[0].Source})
	assert.Empty(t, second.Windows[0].Continue)
	q.Text = "changed"
	require.ErrorContains(t, q.Validate(), "continuation")
	q.Text, q.Windows[0].Continue = "match", ""
	q.Activity = append(q.Activity, web.MillisRange{To: new(start.UnixMilli() - 1)})
	repeated := d.QueryBoard(ctx, q)
	assert.Equal(t, 4, repeated.Windows[0].Total)
	assert.False(t, q.MatchesActivity(web.TicketInfo{}))

	d.setSecondaryUnavailable(source, fmt.Errorf("folder unavailable"))
	partial := d.QueryBoard(ctx, q)
	assert.Equal(t, 2, partial.Windows[0].Total)
	require.Len(t, partial.Sources, 2)
	assert.False(t, partial.Sources[1].Available)
	q.Retry = true
	recovered := d.QueryBoard(ctx, q)
	assert.Equal(t, 4, recovered.Windows[0].Total)
	assert.True(t, recovered.Sources[1].Available)

	cancel()
	require.NoError(t, <-errCh)
}
