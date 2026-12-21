package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestStageActionsHTTPPauseFirst(t *testing.T) {
	for _, operation := range []string{"skip", "set-stage"} {
		for _, tc := range []struct {
			name, status          string
			running, live, review bool
		}{
			{name: "running status", status: "in_progress"},
			{name: "starting", status: "todo", running: true},
			{name: "stopping", status: "paused", running: true, live: true},
			{name: "uncertain termination", status: "human_review", running: true, live: true},
			{name: "live invocation", status: "paused", live: true},
			{name: "plannotator", status: "human_review", review: true},
		} {
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				h := newHarness(t)
				d := h.newDaemon(h.cfg)
				path := h.writeTicket("tst-stage.md", strings.Replace(h.taskMD("tst-stage", tc.status, "two-stage"), "pipeline:", "stage: step1\npipeline:", 1))
				cached := h.readTask("tst-stage.md")
				require.NoError(t, cached.SetField("status", "paused"))
				d.installTicketLocked("tst-stage", newTicketState(cached, path))
				cancelled := false
				if tc.running {
					d.running["tst-stage"] = func() { cancelled = true }
				}
				if tc.live {
					d.liveRuns["tst-stage"] = liveRun{stage: "step1"}
				}
				if tc.review {
					d.plannotator["tst-stage"] = func() { cancelled = true }
				}
				before, err := os.ReadFile(path)
				require.NoError(t, err)
				srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, d.tmuxSession, testLogger(t))
				require.NoError(t, err)
				require.NoError(t, srv.Start())
				defer func() { require.NoError(t, srv.Shutdown(context.Background())) }()

				resp, err := http.Post("http://"+srv.Addr()+"/api/tickets/tst-stage/"+operation, "application/json", strings.NewReader(`{"stage":"step2"}`))
				require.NoError(t, err)
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, resp.Body.Close())
				require.NoError(t, err)
				assert.Equal(t, http.StatusConflict, resp.StatusCode, string(body))
				assert.Contains(t, string(body), "pause first")
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				assert.Equal(t, "step1", d.tickets["tst-stage"].ticket.Stage)
				assert.Equal(t, ticket.StatusPaused, d.tickets["tst-stage"].ticket.Status)
				assert.Empty(t, d.queued)
				assert.False(t, cancelled)
			})
		}
	}
}

func TestImportedDraftStageSelectionHTTP(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	imported, err := d.UploadTicket([]byte("---\nid: imported\nstatus: open\n---\n# Imported draft\n"))
	require.NoError(t, err)
	pipeline := "two-stage"
	require.NoError(t, d.UpdateTicket(imported.ID, web.UpdateTicketRequest{Pipeline: &pipeline}))
	before, err := d.GetTicket(imported.ID)
	require.NoError(t, err)
	require.False(t, before.Kontora)
	require.Empty(t, before.Stage)
	require.Equal(t, []string{"step1", "step2"}, before.Stages)
	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, d.tmuxSession, testLogger(t))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	defer func() { require.NoError(t, srv.Shutdown(context.Background())) }()

	resp, err := http.Post("http://"+srv.Addr()+"/api/tickets/"+imported.ID+"/set-stage", "application/json", strings.NewReader(`{"stage":"step2"}`))
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	var result web.TicketInfo
	require.NoError(t, json.Unmarshal(body, &result))
	assert.Equal(t, "step2", result.Stage)
	assert.Equal(t, "open", result.Status)
	assert.False(t, result.Kontora)
	stored := h.readTask(imported.ID + ".md")
	assert.Equal(t, "step2", stored.Stage)
	assert.Equal(t, ticket.StatusOpen, stored.Status)
	assert.False(t, stored.Kontora)
	assert.Empty(t, d.queued)
	assert.Empty(t, d.running)
}

func TestWorkflowGraphStageHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, source, op, target          string
		wantStage, wantStatus             string
		depDisk, depCache, depAfterSkip   string
		wantError                         string
		queued, noState, noOp, staleCache bool
	}{
		{name: "first node selection", op: "set-stage", target: "review", wantStage: "review", wantStatus: "paused"},
		{name: "selection from legacy cursor", source: "review", noState: true, op: "set-stage", target: "review", wantStage: "review", wantStatus: "paused"},
		{name: "reselect uncached visit", source: "review", op: "set-stage", target: "review", wantStage: "review", wantStatus: "paused", noOp: true},
		{name: "reselect with stale cache", source: "review", op: "set-stage", target: "review", wantStage: "review", wantStatus: "paused", noOp: true, staleCache: true},
		{name: "selection from end", source: "stop", op: "set-stage", target: "review", wantStage: "review", wantStatus: "paused"},
		{name: "skip explicitly queues", source: "implement", op: "skip", wantStage: "review", wantStatus: "todo", queued: true},
		{name: "skip from empty stage", op: "skip", wantStage: "review", wantStatus: "todo", queued: true},
		{name: "skip from graph entry without state", source: "implement", noState: true, op: "skip", wantStage: "review", wantStatus: "todo", queued: true},
		{name: "skip from legacy cursor refused", source: "review", noState: true, op: "skip", wantError: "use set-stage to select a node or workflow-restart"},
		{name: "skip sees closure before watcher", source: "implement", op: "skip", wantStage: "review", wantStatus: "todo", depDisk: "done", depCache: "open", queued: true},
		{name: "skip sees reopening before watcher", source: "implement", op: "skip", wantStage: "review", wantStatus: "todo", depDisk: "open", depCache: "done"},
		{name: "skip claim rechecks prerequisite", source: "implement", op: "skip", wantStage: "review", wantStatus: "todo", depDisk: "done", depCache: "done", depAfterSkip: "open", queued: true},
		{name: "skip remains blocked", source: "implement", op: "skip", wantStage: "review", wantStatus: "todo", depDisk: "open", depCache: "open"},
		{name: "skip to end", source: "review", op: "skip", wantStage: "accept", wantStatus: "done"},
		{name: "skip cannot evaluate condition", source: "approved", op: "skip", wantError: "use set-stage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := h.cfg
			cfg.AutoPickUp = new(false)
			graph := workflowTestGraph()
			graph.Nodes[4].Status = "done"
			graph.Edges[2].To = "accept"
			cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			d := h.newDaemon(cfg)
			const id = "tst-stage"
			path := h.writeTicket(id+".md", h.taskMD(id, "paused", "graph"))
			tkt := h.readTask(id + ".md")
			require.NoError(t, tkt.SetField("attempt", 3))
			require.NoError(t, tkt.SetField("last_error", "old error"))
			require.NoError(t, tkt.SetField("scheduled_at", "2026-03-16T12:00:00Z"))
			branch := "override-worktree"
			worktree := h.wtDir + "/override"
			eventTestGit(t, h.repoDir, "worktree", "add", "-b", branch, worktree, "HEAD")
			require.NoError(t, tkt.SetField("branch", branch))
			if tc.depDisk != "" {
				depPath := h.writeTicket("tst-blocker.md", h.taskMD("tst-blocker", tc.depDisk, "one-stage"))
				cachedDep := h.readTask("tst-blocker.md")
				require.NoError(t, cachedDep.SetField("status", tc.depCache))
				d.installTicketLocked("tst-blocker", newTicketState(cachedDep, depPath))
				require.NoError(t, tkt.SetField("deps", []string{"tst-blocker"}))
			}
			if tc.source != "" {
				require.NoError(t, tkt.SetField("stage", tc.source))
			}
			if tc.source != "" && !tc.noState {
				fingerprint, err := workflowFingerprint(cfg, tkt, graph)
				require.NoError(t, err)
				require.NoError(t, tkt.SetField("graph_state", &ticket.GraphState{Version: 1, ExecutionID: "execution", DefinitionFingerprint: fingerprint, Revision: 5, Visit: 3, VisitID: "execution.3", LoopCounts: map[string]int{"revise": 1}}))
			}
			saveWorkflowWaitTestTicket(t, path, tkt)
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			cachedBefore := d.tickets[id]
			if tc.staleCache || !tc.noOp && tc.name != "first node selection" {
				// The cached ticket can still refer to the prior pipeline.
				cached := tkt.Clone()
				require.NoError(t, cached.SetField("graph_state", nil))
				require.NoError(t, cached.SetField("pipeline", "two-stage"))
				cachedBefore = newTicketState(cached, path)
				d.installTicketLocked(id, cachedBefore)
			}
			srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, d.tmuxSession, testLogger(t))
			require.NoError(t, err)
			require.NoError(t, srv.Start())
			defer func() { require.NoError(t, srv.Shutdown(context.Background())) }()
			payload := ""
			if tc.op == "set-stage" {
				payload = fmt.Sprintf(`{"stage":%q}`, tc.target)
			}
			resp, err := http.Post("http://"+srv.Addr()+"/api/tickets/"+id+"/"+tc.op, "application/json", strings.NewReader(payload))
			require.NoError(t, err)
			defer resp.Body.Close()
			stored := h.readTask(id + ".md")
			if tc.wantError != "" {
				require.Equal(t, http.StatusConflict, resp.StatusCode)
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Contains(t, string(body), tc.wantError)
				assert.Equal(t, tkt.GraphState, stored.GraphState)
				assert.Equal(t, tkt.Stage, stored.Stage)
				assert.Empty(t, d.queued)
				return
			}
			var result web.TicketInfo
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.NotNil(t, result.GraphExecution)
			assert.Equal(t, tc.wantStage, result.GraphExecution.CurrentNode)
			assert.Equal(t, tc.wantStatus, result.Status)
			assert.Equal(t, tc.wantStage, stored.Stage)
			assert.Equal(t, ticket.Status(tc.wantStatus), stored.Status)
			assert.Equal(t, branch, stored.Branch)
			assert.DirExists(t, worktree)
			assert.Empty(t, stored.History)
			assert.Empty(t, stored.GraphState.Transitions)
			assert.Empty(t, result.GraphExecution.SelectedEdges)
			if tc.noOp {
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				assert.Empty(t, result.GraphExecution.Overrides)
				if cachedBefore == nil {
					assert.NotContains(t, d.tickets, id)
				} else {
					assert.Same(t, cachedBefore, d.tickets[id])
				}
				assert.Empty(t, d.queued)
				return
			}
			select {
			case <-d.scheduleWake:
			default:
				t.Error("saved override did not wake the schedule loop")
			}
			from := tc.source
			if tc.op == "skip" && from == "" {
				from = graph.Entry
			}
			assert.Equal(t, []ticket.GraphOverride{{Kind: tc.op, From: from, To: tc.wantStage, Revision: stored.GraphState.Revision}}, result.GraphExecution.Overrides)
			assert.Equal(t, tc.queued, d.queued[id])
			if tc.queued {
				d.mu.Lock()
				d.reconcileDependenciesLocked(id)
				ready := d.readyOrdinaryJobLocked()
				d.mu.Unlock()
				assert.NotEqual(t, -1, ready)
			}
			if tc.depAfterSkip != "" {
				h.writeTicket("tst-blocker.md", h.taskMD("tst-blocker", tc.depAfterSkip, "one-stage"))
				_, cancel, _, _, _, err := d.claimExecution(context.Background(), cfg, id, testLogger(t))
				if cancel != nil {
					cancel()
				}
				require.ErrorIs(t, err, errExecutionChanged)
				assert.Equal(t, ticket.StatusTodo, h.readTask(id+".md").Status)
			}
			if tkt.GraphState != nil {
				assert.Equal(t, tkt.GraphState.ExecutionID, stored.GraphState.ExecutionID)
				assert.Equal(t, tkt.GraphState.LoopCounts, stored.GraphState.LoopCounts)
			}
			if tc.op == "set-stage" {
				assert.Equal(t, tkt.Attempt, stored.Attempt)
				assert.Equal(t, tkt.ScheduledAt, stored.ScheduledAt)
				assert.Equal(t, tkt.LastError, stored.LastError)
			} else {
				assert.Empty(t, stored.ScheduledAt)
				assert.Empty(t, stored.LastError)
				if tc.wantStatus == "todo" {
					assert.Zero(t, stored.Attempt)
				} else {
					assert.NotNil(t, stored.CompletedAt)
				}
			}
		})
	}
}

func TestWorkflowGraphStageRetry(t *testing.T) {
	h := newHarness(t)
	graph := workflowTestGraph()
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
	h.cfg.AutoPickUp = new(false)
	const id = "tst-stage"
	path := h.writeTicket(id+".md", h.taskMD(id, "paused", "graph"))
	tkt := h.readTask(id + ".md")
	fingerprint, err := workflowFingerprint(h.cfg, tkt, graph)
	require.NoError(t, err)
	require.NoError(t, tkt.SetField("stage", "stop"))
	require.NoError(t, tkt.SetField("graph_state", &ticket.GraphState{Version: 1, ExecutionID: "execution", DefinitionFingerprint: fingerprint, Revision: 5, Visit: 3, VisitID: "execution.3", LoopCounts: map[string]int{"revise": 1}}))
	require.NoError(t, tkt.SetField("history", []ticket.HistoryEntry{{Stage: "review", InvocationID: "old", WorkflowExecutionID: "execution", NodeVisitID: "execution.3"}}))
	saveWorkflowWaitTestTicket(t, path, tkt)
	launched := make(chan RunnerParams, 1)
	finish := make(chan struct{})
	d := h.newDaemon(h.cfg, WithRunner(func(ctx context.Context, p RunnerParams) (process.Result, error) {
		launched <- p
		select {
		case <-finish:
		case <-ctx.Done():
		}
		return process.Result{Termination: process.TerminationProcessGroupGone}, nil
	}))
	d.installTicketLocked(id, newTicketState(tkt, path))
	require.NoError(t, d.SetStage(id, "review"))
	selected := h.readTask(id + ".md")
	require.Equal(t, "execution.4", selected.GraphState.VisitID)
	require.Equal(t, tkt.History, selected.History)
	require.NoError(t, d.RetryTicket(id))
	done := make(chan struct{})
	go func() { defer close(done); d.runTicket(context.Background(), id) }()
	defer func() { close(finish); <-done }()
	select {
	case call := <-launched:
		inv, err := session.InvocationFromEnv(func(key string) string { return call.Env[key] })
		require.NoError(t, err)
		assert.Equal(t, "review", inv.Stage)
		assert.NotEqual(t, "old", inv.ID)
		running := h.readTask(id + ".md")
		assert.Equal(t, inv.ID, running.InvocationID)
		assert.Equal(t, selected.GraphState.VisitID, running.GraphState.VisitID)
		assert.Equal(t, tkt.GraphState.LoopCounts, running.GraphState.LoopCounts)
		require.ErrorIs(t, d.SetStage(id, "implement"), web.ErrInvalidState)
		assert.Equal(t, running.GraphState, h.readTask(id+".md").GraphState)
	case <-time.After(5 * time.Second):
		t.Fatal("retry did not launch the selected visit")
	}
}

func TestTicketCancellationKeepsOriginalHandles(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const id = "tst-pause"
	oldRun, cancelOldRun := context.WithCancel(context.Background())
	t.Cleanup(cancelOldRun)
	oldProbe, cancelOldProbe := context.WithCancel(context.Background())
	t.Cleanup(cancelOldProbe)
	oldPoll, cancelOldPoll := context.WithCancel(context.Background())
	t.Cleanup(cancelOldPoll)
	successor, cancelSuccessor := context.WithCancel(context.Background())
	t.Cleanup(cancelSuccessor)

	d.mu.Lock()
	d.running[id] = cancelOldRun
	d.workflowProbes[id] = &workflowProbe{cancel: cancelOldProbe}
	d.workflowPluginPolls[id] = &pluginWaitPoll{cancel: cancelOldPoll}
	cancel := d.ticketCancellationLocked(id)
	d.running[id] = cancelSuccessor
	d.workflowProbes[id] = &workflowProbe{cancel: cancelSuccessor}
	d.workflowPluginPolls[id] = &pluginWaitPoll{cancel: cancelSuccessor}
	d.mu.Unlock()

	cancel()
	assert.ErrorIs(t, oldRun.Err(), context.Canceled)
	assert.ErrorIs(t, oldProbe.Err(), context.Canceled)
	assert.ErrorIs(t, oldPoll.Err(), context.Canceled)
	assert.NoError(t, successor.Err())
}

func TestStoppedStageActionsHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, operation, stage, wantStage, wantStatus string
		expectedKind                                  string
		queued                                        bool
	}{
		{name: "intermediate skip queues", operation: "skip", stage: "step1", wantStage: "step2", wantStatus: "todo", queued: true},
		{name: "final skip completes without a run", operation: "skip", stage: "step2", wantStage: "step2", wantStatus: "done"},
		{name: "set-stage does not retry", operation: "set-stage", stage: "step1", wantStage: "step2", wantStatus: "paused"},
		{name: "delegated graph skip never uses legacy semantics", operation: "skip", stage: "step1", expectedKind: web.StagePipelineGraph},
		{name: "delegated graph selection never uses legacy semantics", operation: "set-stage", stage: "step1", expectedKind: web.StagePipelineGraph},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := h.defaultConfig("true", "true")
			cfg.AutoPickUp = new(false)
			d := h.newDaemon(cfg)
			path := h.writeTicket("tst-stage.md", fmt.Sprintf("---\nid: tst-stage\nkontora: true\nstatus: paused\npipeline: two-stage\nstage: %s\nattempt: 3\nlast_error: old error\npath: %s\n---\n# Stage test\n", tc.stage, h.repoDir))
			d.installTicketLocked("tst-stage", newTicketState(h.readTask("tst-stage.md"), path))
			srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, d.tmuxSession, testLogger(t))
			require.NoError(t, err)
			require.NoError(t, srv.Start())
			defer func() { require.NoError(t, srv.Shutdown(context.Background())) }()
			payload := ""
			if tc.operation == "set-stage" {
				payload = `{"stage":"step2"}`
			}
			url := "http://" + srv.Addr() + "/api/tickets/tst-stage/" + tc.operation
			if tc.expectedKind != "" {
				url += "?" + web.ExpectedStagePipelineKind + "=" + tc.expectedKind
			}
			resp, err := http.Post(url, "application/json", strings.NewReader(payload))
			require.NoError(t, err)
			defer resp.Body.Close()
			if tc.expectedKind == web.StagePipelineGraph {
				require.Equal(t, http.StatusConflict, resp.StatusCode)
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Contains(t, string(body), "the daemon has a legacy pipeline")
				stored := h.readTask("tst-stage.md")
				assert.Equal(t, tc.stage, stored.Stage)
				assert.Equal(t, ticket.StatusPaused, stored.Status)
				assert.Empty(t, d.queued)
				return
			}
			var result web.TicketInfo
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
			require.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, tc.wantStage, result.Stage)
			assert.Equal(t, tc.wantStatus, result.Status)
			stored := h.readTask("tst-stage.md")
			assert.Equal(t, tc.wantStage, stored.Stage)
			assert.Equal(t, ticket.Status(tc.wantStatus), stored.Status)
			assert.Empty(t, stored.History)
			assert.Equal(t, tc.queued, d.queued["tst-stage"])
			assert.Empty(t, d.running)
			if tc.operation == "set-stage" {
				assert.Equal(t, 3, stored.Attempt)
				assert.Equal(t, "old error", stored.LastError)
			} else {
				assert.Empty(t, stored.LastError)
			}
			if tc.wantStatus == "done" {
				assert.NotNil(t, stored.CompletedAt)
			}
		})
	}
}
