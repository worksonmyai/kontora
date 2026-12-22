package daemon

import (
	"context"
	"encoding/json"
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

func TestBoardSnapshotConcurrentChanges(t *testing.T) {
	h := newHarness(t)
	h.cfg.Projects = map[string]config.Project{"Old project": {Path: h.repoDir, BranchPrefix: "old"}}
	d := h.newDaemon(h.cfg)
	const moving = "tst-moving"
	seedPluginEventTicket(h, d, moving, h.taskMD(moving, "open", "one-stage"))
	now := time.Now().UTC()
	add := func(t *ticket.Ticket) {
		t.Kontora, t.Path = true, h.repoDir
		d.installTicketLocked(t.ID, &ticketState{ticket: t, modTime: now})
	}
	add(&ticket.Ticket{ID: "question", Status: ticket.StatusInProgress, StartedAt: &now})
	add(&ticket.Ticket{ID: "newer", Status: ticket.StatusInProgress, StartedAt: new(now.Add(time.Second))})
	add(&ticket.Ticket{ID: "release", Status: ticket.StatusDone, Branch: "topic"})
	add(&ticket.Ticket{ID: "completed", Status: ticket.StatusDone, Created: new(now.Add(time.Second))})
	d.waiting["question"] = waitingState{Since: now, Tool: "question", Question: "Proceed?"}
	inputs, ok := d.mergeInputs(d.tickets["release"].ticket)
	require.True(t, ok)
	d.mergeStates["release"] = mergeStateEntry{inputs: inputs, value: mergeStateResult{state: "unmerged", target: "main"}}
	d.secondary = map[string]*secondaryCatalog{"team": {
		source: web.TicketSourceInfo{ID: "team", Name: "Team", Available: true},
		board:  map[string]web.TicketInfo{"old": {ID: "old", Source: "team", Status: "open", Title: "Old secondary"}},
	}}
	q := web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "open", Limit: 10},
		{Column: "in_progress", Limit: 10}, {Column: "done", Limit: 10}}}
	original := d.QueryBoard(t.Context(), q)
	require.Equal(t, 2, original.Columns["open"].Total)
	require.Equal(t, 2, original.Columns["done"].Total)
	require.Equal(t, "question", original.Windows[1].Tickets[0].ID)
	require.Equal(t, "release", original.Windows[2].Tickets[0].ID)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	captured, resume := make(chan struct{}), make(chan struct{})
	response := make(chan web.BoardQueryResponse, 1)
	go func() {
		response <- d.queryBoard(ctx, q, func(time.Time) {
			close(captured)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
	}()
	select {
	case <-captured:
	case <-ctx.Done():
		t.Fatal("board capture did not finish")
	}

	written := make(chan error, 1)
	go func() {
		if err := d.moveTicket(ctx, moving, "done"); err != nil {
			written <- err
			return
		}
		d.mu.Lock()
		delete(d.waiting, "question")
		d.mergeStates["release"] = mergeStateEntry{inputs: inputs, value: mergeStateResult{state: "merged", target: "main"}}
		d.mu.Unlock()
		next := *h.cfg
		next.Projects = map[string]config.Project{"New project": {Path: h.repoDir, BranchPrefix: "new"}}
		if err := d.applyReloadConfig(&next); err != nil {
			written <- err
			return
		}
		d.secondaryMu.Lock()
		d.secondary["team"].board = map[string]web.TicketInfo{"new": {ID: "new", Source: "team", Status: "done", Title: "New secondary"}}
		d.secondaryMu.Unlock()
		written <- nil
	}()
	select {
	case err := <-written:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("writer could not finish while the board query was paused")
	}
	close(resume)
	var capturedResponse web.BoardQueryResponse
	select {
	case capturedResponse = <-response:
	case <-ctx.Done():
		t.Fatal("captured board query did not finish")
	}
	encode := func(res web.BoardQueryResponse) string {
		t.Helper()
		body, err := json.Marshal(res)
		require.NoError(t, err)
		return string(body)
	}
	assert.JSONEq(t, encode(original), encode(capturedResponse))

	next := d.QueryBoard(t.Context(), q)
	require.Equal(t, 0, next.Columns["open"].Total)
	require.Equal(t, 4, next.Columns["done"].Total)
	require.Empty(t, next.Windows[0].Tickets)
	assert.Equal(t, "newer", next.Windows[1].Tickets[0].ID)
	assert.Equal(t, "New project", next.Windows[1].Tickets[0].Project)
	assert.Equal(t, "new/newer", next.Windows[1].Tickets[0].AutoBranch)
	assert.Zero(t, next.Facets["is"]["needs-input"])
	assert.Zero(t, next.Facets["is"]["unmerged"])
	assert.Equal(t, 1, next.Columns["done"].States["merged"])
	assert.Contains(t, encode(next), `"id":"new"`)
	assert.Contains(t, encode(next), `"id":"`+moving+`"`)
}

func TestBoardRecordCardParity(t *testing.T) {
	d := boardQueryFixture(0, 0)
	cfg := &config.Config{DefaultAgent: "simple", ReworkIsBuiltin: true,
		Pipelines: map[string]config.PipelineDefinition{
			"legacy": {Legacy: config.Pipeline{{Stage: "code", Agent: "legacy-agent"}}},
			"graph":  {Graph: &config.WorkflowGraph{Version: 2, Entry: "finish", Nodes: []config.WorkflowNode{{ID: "finish", Type: "end", Status: "paused"}}}},
		}}
	d.cfg.Store(cfg)
	at := time.Unix(12345, 0).UTC()
	d.installTicketLocked("epic", &ticketState{ticket: &ticket.Ticket{ID: "epic", Kind: ticket.KindEpic}})
	for _, tk := range []*ticket.Ticket{
		{ID: "draft", Status: ticket.StatusOpen, Parent: "epic", Deps: []string{"missing", "another"}, Links: []string{"epic"}, Created: &at},
		{ID: "managed", Status: ticket.StatusOpen, Managed: &ticket.ManagedOwnership{}, ScheduledAt: at.Format(time.RFC3339)},
		{ID: "rework", Status: ticket.StatusHumanReview, Pipeline: "legacy", Stage: config.ReworkStageName,
			History: []ticket.HistoryEntry{{Agent: "previous", CompletedAt: &at}}},
		{ID: "graph", Status: ticket.StatusPaused, Pipeline: "graph", Stage: "finish", GraphState: &ticket.GraphState{
			Version: 2, ExecutionID: "run", VisitID: "visit", LastResult: &ticket.GraphResult{NodeID: "code", ExitCode: new(1)},
			Transitions: []ticket.GraphTransition{{From: "code", Port: "complete", To: "finish"}},
		}},
		{ID: "running", Status: ticket.StatusInProgress, StartedAt: &at},
		{ID: "failed", Status: ticket.StatusPaused, LastError: "No worktree."},
		{ID: "supervised", Status: ticket.StatusPaused, Kind: ticket.KindEpic, EpicExecution: ticket.EpicExecutionAgent,
			SupervisorState: &ticket.SupervisorState{Turns: 1, Retries: []string{"child"},
				Wait: &ticket.SupervisorWait{Children: []ticket.SupervisorWatch{{ID: "child"}}},
			}},
	} {
		tk.Kontora = true
		d.installTicketLocked(tk.ID, &ticketState{ticket: tk, modTime: at})
	}
	d.executions = map[string]*executionClaim{"running": {expected: executionOf(d.tickets["running"].ticket),
		cardProgress: web.WorkflowCardProgress{Index: 1, Total: 2, Done: []bool{true, false}}}}
	q := web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: ":results", Limit: 20}}}
	snapshot := d.captureBoard(t.Context(), &q, false)
	require.NotNil(t, snapshot.cards["running"].progress)
	require.Nil(t, d.captureBoard(t.Context(), &web.BoardQueryRequest{}, false).cards)
	require.Nil(t, d.captureBoard(t.Context(), &q, true).cards)
	graph, supervisor := d.tickets["graph"].ticket, d.tickets["supervised"].ticket
	// Compute the old projection before changing the original slices and pointers.
	want := map[string][]byte{}
	for _, ts := range d.tickets {
		if primaryBoardVisible(cfg, ts.ticket) {
			body, err := json.Marshal(d.buildTicketInfo(cfg, ts, false))
			require.NoError(t, err)
			want[ts.ticket.ID] = body
		}
	}
	*graph.GraphState.LastResult.ExitCode = 0
	graph.GraphState.Transitions[0].To = "new"
	supervisor.SupervisorState.Wait.Children[0].ID = "other"
	supervisor.SupervisorState.Retries[0] = "other"
	d.executions["running"].cardProgress.Done[0] = false
	d.tickets["draft"].ticket.Deps[0] = "other"
	at = at.Add(time.Hour)
	for _, entry := range snapshot.primary {
		r := entry.record
		got, err := json.Marshal(snapshot.card(&boardRow{primary: r, updatedAt: entry.modTime()}))
		require.NoError(t, err)
		assert.JSONEq(t, string(want[r.card.ID]), string(got), r.card.ID)
	}
}

func TestBoardSnapshotTodayEvidence(t *testing.T) {
	d := boardQueryFixture(0, 0)
	start, _ := todayDayBounds(time.Now())
	tk := &ticket.Ticket{ID: "failed", Status: ticket.StatusPaused,
		History: []ticket.HistoryEntry{{ExitCode: 1, CompletedAt: &start}}}
	d.installTicketLocked(tk.ID, &ticketState{ticket: tk})
	q := web.BoardQueryRequest{View: "desktop", Flags: []string{"failed-today"},
		Windows: []web.BoardWindow{{Column: ":results", Limit: 1}}}
	captured := d.queryBoard(t.Context(), q, func(time.Time) {
		d.mu.Lock()
		defer d.mu.Unlock()
		start = start.AddDate(0, 0, -1)
		d.installTicketLocked(tk.ID, d.tickets[tk.ID])
	})
	require.Len(t, captured.Windows[0].Tickets, 1)
	assert.Equal(t, tk.ID, captured.Windows[0].Tickets[0].ID)
	assert.Empty(t, d.QueryBoard(t.Context(), q).Windows[0].Tickets)
}

func TestBoardSnapshotPluginRelease(t *testing.T) {
	h := pluginWaitFixture(t, "", "return nil", nil)
	clock := newWorkflowWaitTestClock()
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
	parked := enterPluginWait(t, h, d, false)
	q := web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "in_progress", Limit: 1}}}
	want := &web.PluginReleaseInfo{ConfigRevision: d.GetConfig().Revision, RemainingMS: time.Hour.Milliseconds()}

	captured := d.queryBoard(t.Context(), q, func(time.Time) {
		d.mu.Lock()
		defer d.mu.Unlock()
		clock.Advance(10 * time.Minute)
		ts := d.tickets[parked.ID]
		ts.ticket.GraphState.Wait.Deadline = clock.Now().Add(time.Minute)
		d.installTicketLocked(parked.ID, ts)
	})
	require.Len(t, captured.Windows[0].Tickets, 1)
	assert.Equal(t, want, captured.Windows[0].Tickets[0].PluginRelease)
	next := d.QueryBoard(t.Context(), q)
	require.Len(t, next.Windows[0].Tickets, 1)
	assert.Equal(t, &web.PluginReleaseInfo{ConfigRevision: want.ConfigRevision, RemainingMS: time.Minute.Milliseconds()},
		next.Windows[0].Tickets[0].PluginRelease)

	reloaded := d.queryBoard(t.Context(), q, func(time.Time) {
		cfg := *d.config()
		cfg.Pipelines = nil
		d.cfg.Store(&cfg)
	})
	assert.Equal(t, next.Windows[0].Tickets[0].PluginRelease, reloaded.Windows[0].Tickets[0].PluginRelease)
	assert.Nil(t, d.QueryBoard(t.Context(), q).Windows[0].Tickets[0].PluginRelease)
}

func TestBoardSnapshotModificationTime(t *testing.T) {
	d := boardQueryFixture(0, 0)
	path := filepath.Join(t.TempDir(), "draft.md")
	d.installTicketLocked("draft", &ticketState{filePath: path, ticket: &ticket.Ticket{ID: "draft", Status: ticket.StatusOpen}})
	q := web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "open", Limit: 1}}}
	snapshot := d.captureBoard(t.Context(), &q, false)
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	stat, err := os.Stat(path)
	require.NoError(t, err)
	require.Len(t, snapshot.primary, 1)
	assert.Equal(t, stat.ModTime(), *snapshot.primary[0].modTime(), "the fallback reads the file after capture")

	cached := stat.ModTime().Add(-time.Hour)
	d.refreshTicketModTimeLocked("draft", cached)
	snapshot = d.captureBoard(t.Context(), &q, false)
	d.refreshTicketModTimeLocked("draft", cached.Add(time.Minute))
	assert.Equal(t, cached, *snapshot.primary[0].modTime(), "refreshing a timestamp cannot change a captured record")
	assert.Equal(t, cached.Add(time.Minute), *d.QueryBoard(t.Context(), q).Windows[0].Tickets[0].UpdatedAt)
}

func TestBoardCancellationAfterCapture(t *testing.T) {
	d := boardQueryFixture(12, 0)
	q := web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "open", Limit: 1}}}
	first := d.QueryBoard(t.Context(), q)
	require.NotEmpty(t, first.Windows[0].Continue)
	q.Windows[0].Continue = first.Windows[0].Continue
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	res := d.queryBoard(ctx, q, func(time.Time) { cancel() })
	assert.False(t, res.Stale)
	assert.Empty(t, res.Windows)
}
