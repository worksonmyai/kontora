package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
	"gopkg.in/yaml.v3"
)

const actionRecoveryID = "tst-action-recovery"

func newActionRecoveryDaemon(t *testing.T, body string, timeout time.Duration, journal bool) (*testHarness, *Daemon) {
	t.Helper()
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	h.cfg.TmuxSession = "action-recovery-test"
	h.cfg.PluginsDir = t.TempDir()
	h.cfg.Plugins = map[string]config.Plugin{"ci": {Path: "pr.lua"}}
	script := `local k = require('kontora')
return k.plugin {name = 'pr', actions = {{name = 'open', ports = {'opened'}, run = function(input)
` + body + `
end}}}`
	require.NoError(t, os.WriteFile(filepath.Join(h.cfg.PluginsDir, "pr.lua"), []byte(script), 0o600))
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "open", Nodes: []config.WorkflowNode{
		{ID: "open", Type: "action", Mode: "ci/open", Timeout: config.Duration{Duration: timeout}}, {ID: "done", Type: "end", Status: "human_review"},
	}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "open", Port: "opened"}, To: "done"}}}}
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	data, err := yaml.Marshal(h.cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cfgPath, data, 0o600))
	cfg, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), cfgPath)
	require.NoError(t, err)
	d := h.newDaemon(cfg)
	d.journalRunner = journal
	stop, err := d.startPlugins(t.Context(), cfg, plugins)
	require.NoError(t, err)
	t.Cleanup(stop)
	h.writeTicket(actionRecoveryID+".md", h.taskMD(actionRecoveryID, "todo", "graph"))
	require.NoError(t, d.initialScan(h.tasksDir))
	return h, d
}

func TestWorkflowPluginActionTrace(t *testing.T) {
	const success = `return {port='opened', summary='secret-summary', output='secret-output'}`
	for _, tc := range []struct {
		name, body, port  string
		outcome, decision pluginwire.Reason
	}{
		{"accepted", success, "opened", pluginwire.OK, pluginwire.Accepted},
		{"changed claim", success, "opened", pluginwire.OK, pluginwire.Discarded},
		{"interrupted save", success, "opened", pluginwire.OK, pluginwire.SaveFailed},
		{"invalid port", `return {port='secret-port'}`, "", pluginwire.Error, pluginwire.Failed},
		{"callback error", `error('secret-error')`, "", pluginwire.Error, pluginwire.Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, d := newActionRecoveryDaemon(t, tc.body, 5*time.Second, false)
			dir := t.TempDir()
			ready, release := filepath.Join(dir, "ready"), filepath.Join(dir, "release")
			cfg := *d.config()
			cfg.Hooks = config.Hooks{config.HookStageEnd: {{Run: fmt.Sprintf(`touch %q; while [ ! -e %q ]; do sleep 0.01; done`, ready, release)}}}
			d.cfg.Store(&cfg)
			query := pluginwire.HistoryQuery{Plugin: "ci", TicketID: actionRecoveryID}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); d.runTicket(ctx, actionRecoveryID) }()
			require.Eventually(t, func() bool { _, err := os.Stat(ready); return err == nil }, 5*time.Second, 10*time.Millisecond)
			before, err := d.pluginHistory.History(query)
			require.NoError(t, err)
			require.Empty(t, before.Attempts, "stage_end has not allowed the history write yet")
			path := filepath.Join(h.tasksDir, actionRecoveryID+".md")
			active := h.readTask(actionRecoveryID + ".md")
			if tc.decision == pluginwire.Discarded {
				require.NoError(t, active.SetField("status", "paused"))
				saveWorkflowWaitTestTicket(t, path, active)
			}
			if tc.decision == pluginwire.SaveFailed {
				require.NoError(t, os.Chmod(path, 0o444))
				t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o644)) })
			}
			require.NoError(t, os.WriteFile(release, nil, 0o600))
			awaitActionRun(t, done)

			history, err := d.pluginHistory.History(query)
			require.NoError(t, err)
			require.Len(t, history.Attempts, 1)
			attempt := history.Attempts[0]
			require.Equal(t, pluginwire.Trigger{Plugin: "ci", Kind: "action", Callback: "ci/open", TicketID: active.ID,
				Workflow: "graph", ExecutionID: active.GraphState.ExecutionID, NodeID: "open", InvocationID: active.InvocationID, Attempt: 1}, attempt.Trigger)
			require.Equal(t, tc.outcome, attempt.Outcome)
			require.Equal(t, pluginwire.Resolution{Decision: tc.decision, Port: tc.port}, attempt.Resolution)
			require.Equal(t, tc.decision != pluginwire.Accepted, attempt.Failed)
			trace, err := d.pluginHistory.Trace(attempt.TraceID)
			require.NoError(t, err)
			require.Contains(t, trace.PhasesMS, "execution")
			data, err := json.Marshal(trace)
			require.NoError(t, err)
			require.NotContains(t, string(data), "secret-")

			saved := h.readTask(actionRecoveryID + ".md")
			if tc.decision == pluginwire.Discarded || tc.decision == pluginwire.SaveFailed {
				require.Empty(t, saved.History)
			}
			if tc.decision == pluginwire.SaveFailed {
				require.NoError(t, os.Chmod(path, 0o644))
				d.handleFileChanged(path)
				d.background.Wait()
				saved = h.readTask(actionRecoveryID + ".md")
				replayed, err := d.pluginHistory.History(query)
				require.NoError(t, err)
				require.Equal(t, history, replayed)
			}
			if tc.decision != pluginwire.Discarded {
				require.Len(t, saved.History, 1)
				require.Equal(t, attempt.InvocationID, saved.History[0].InvocationID)
			}
		})
	}
}

func TestWorkflowPluginActionSaveTrace(t *testing.T) {
	for _, tc := range []struct {
		name, point string
		kind        event.Kind
		decision    pluginwire.Reason
	}{
		{"published transition", "after-replace", event.StageCompleted, pluginwire.Uncertain},
		{"published timeout", "after-replace", event.StageFailed, pluginwire.Uncertain},
		{"unsaved timeout", "before-replace", event.StageFailed, pluginwire.SaveFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, timeout := `return {port='opened'}`, 5*time.Second
			if tc.kind == event.StageFailed {
				body, timeout = `while true do end`, 100*time.Millisecond
			}
			h, d := newActionRecoveryDaemon(t, body, timeout, false)
			failTicketJournal(t, d, tc.point, tc.kind)
			d.runTicket(t.Context(), actionRecoveryID)
			history, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: actionRecoveryID})
			require.NoError(t, err)
			require.Len(t, history.Attempts, 1)
			attempt := history.Attempts[0]
			require.Equal(t, tc.decision, attempt.Decision)
			saved := h.readTask(actionRecoveryID + ".md")
			if tc.point == "before-replace" {
				require.Empty(t, saved.History)
			} else {
				require.Len(t, saved.History, 1)
				require.Equal(t, attempt.InvocationID, saved.History[0].InvocationID)
				if tc.kind == event.StageFailed {
					require.Contains(t, saved.LastError, "timed out")
				}
			}
		})
	}
}

func TestWorkflowPluginActionRetryTrace(t *testing.T) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "work",
		Nodes: []config.WorkflowNode{checkoutAction(), {ID: "stop", Type: "end", Status: "human_review"}},
		Edges: []config.WorkflowEdge{conditionTestEdge("work", "ok", "stop")}}}
	port := "secret-undeclared-port"
	d := h.newDaemon(h.cfg, WithPluginRegistry(&inputActionPlugin{run: func(pluginwire.ActionInput) pluginwire.ActionResult {
		return pluginwire.ActionResult{Port: port}
	}}))
	h.writeTicket(actionRecoveryID+".md", h.taskMD(actionRecoveryID, "todo", "graph"))
	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(t.Context(), actionRecoveryID)
	require.NoError(t, d.RetryTicket(actionRecoveryID))
	port = "ok"
	d.runTicket(t.Context(), actionRecoveryID)
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: actionRecoveryID})
	require.NoError(t, err)
	require.Len(t, history.Attempts, 2)
	retry, first := history.Attempts[0], history.Attempts[1]
	require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Rejected}, first.Resolution)
	require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Accepted, Port: "ok"}, retry.Resolution)
	require.Equal(t, 1, first.Attempt)
	require.Equal(t, 2, retry.Attempt)
	require.Equal(t, first.ExecutionID, retry.ExecutionID)
	require.NotEqual(t, first.InvocationID, retry.InvocationID)
	require.NotEqual(t, first.TraceID, retry.TraceID)
}

func TestWorkflowActionRevalidatesAfterRegistryWait(t *testing.T) {
	dir := t.TempDir()
	ready, release, called := filepath.Join(dir, "ready"), filepath.Join(dir, "release"), filepath.Join(dir, "called")
	body := fmt.Sprintf(`if input.ticket_id == 'blocker' then
  k.exec{cmd={'/bin/sh', '-c', ': > "$1"; while [ ! -e "$2" ]; do /bin/sleep 0.01; done', 'sh', %q, %q}}
else
  k.exec{cmd={'/usr/bin/touch', %q}}
end
return {port='opened'}`, ready, release, called)
	h, d := newActionRecoveryDaemon(t, body, 10*time.Second, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	blocker := make(chan error, 1)
	go func() {
		_, err := d.plugins().Action(ctx, "ci/open", pluginwire.ActionInput{TicketID: "blocker"})
		blocker <- err
	}()
	require.Eventually(t, func() bool { _, err := os.Stat(ready); return err == nil }, 5*time.Second, 10*time.Millisecond)
	done := make(chan struct{})
	go func() { defer close(done); d.runTicket(ctx, actionRecoveryID) }()
	require.Eventually(t, func() bool {
		paths, err := filepath.Glob(filepath.Join(h.logsDir, actionRecoveryID, "open.*.log"))
		return err == nil && len(paths) == 1
	}, 5*time.Second, 10*time.Millisecond)
	// Change the persisted claim without canceling the worker or updating daemon state.
	path := filepath.Join(h.tasksDir, actionRecoveryID+".md")
	active, err := ticket.ParseFile(path)
	require.NoError(t, err)
	require.NoError(t, active.SetField("status", "paused"))
	data, err := active.Marshal()
	require.NoError(t, err)
	require.NoError(t, atomicWriteFile(path, data, 0o600))
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	select {
	case err := <-blocker:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("blocking registry call did not return")
	}
	awaitActionRun(t, done)
	require.NoFileExists(t, called)
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: actionRecoveryID})
	require.NoError(t, err)
	require.Len(t, history.Attempts, 1)
	require.Equal(t, pluginwire.Error, history.Attempts[0].Outcome)
	require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Discarded}, history.Attempts[0].Resolution)
	got := h.readTask(actionRecoveryID + ".md")
	require.Equal(t, ticket.StatusPaused, got.Status)
	require.Empty(t, got.GraphState.Transitions)
}

func TestWorkflowActionProcessRecovery(t *testing.T) {
	for _, reason := range []string{"external pause", "timeout", "shutdown"} {
		t.Run(reason, func(t *testing.T) {
			pidPath := filepath.Join(t.TempDir(), "pid")
			body := fmt.Sprintf(`k.exec{cmd={'/bin/sh', '-c', 'echo $$ > "$1"; /bin/sleep 30 & wait', 'sh', %q}}
return {port='opened'}`, pidPath)
			timeout := 10 * time.Second
			if reason == "timeout" {
				timeout = time.Second
			}
			h, d := newActionRecoveryDaemon(t, body, timeout, true)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); d.runTicket(ctx, actionRecoveryID) }()
			var pid int
			require.Eventually(t, func() bool {
				data, err := os.ReadFile(pidPath)
				if err != nil {
					return false
				}
				pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
				return err == nil && pid > 0
			}, 5*time.Second, 10*time.Millisecond)
			j, err := d.ticketLaunchJournal()
			require.NoError(t, err)
			active, err := j.Load(actionRecoveryID)
			require.NoError(t, err)
			require.Equal(t, launchjournal.Intent, active.State)
			require.False(t, active.HasWindow())
			rec, err := loadExecution(d.config(), actionRecoveryID)
			require.NoError(t, err)
			require.Equal(t, process.TerminationUnknown, rec.RunnerTermination)
			require.Equal(t, rec.Invocation.ID, active.Invocation)
			switch reason {
			case "external pause":
				// Simulate recovery reading the disk state left by a hard daemon exit.
				restarted := h.newDaemon(d.config())
				restarted.journalRunner = true
				require.NoError(t, restarted.reconcileTicketLaunches(true))
				require.Equal(t, 1, restarted.sem.used)
				require.ErrorIs(t, restarted.GuardTicketLaunch("", "", "", active.Worktree), launchjournal.ErrReserved)
				require.NoError(t, d.PauseTicket(actionRecoveryID))
			case "shutdown":
				cancel()
			}
			awaitActionRun(t, done)
			history, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: actionRecoveryID})
			require.NoError(t, err)
			require.Len(t, history.Attempts, 1)
			require.Equal(t, rec.Invocation.ID, history.Attempts[0].InvocationID)
			decision := pluginwire.Discarded
			if reason == "timeout" {
				decision = pluginwire.Failed
			}
			require.Equal(t, pluginwire.Resolution{Decision: decision}, history.Attempts[0].Resolution)
			require.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH)
			stopped, err := j.Load(actionRecoveryID)
			require.NoError(t, err)
			require.Equal(t, launchjournal.Stopped, stopped.State)
			require.Equal(t, active.Generation, stopped.Generation)
			interrupted := h.readTask(actionRecoveryID + ".md")
			require.Equal(t, rec.Invocation.ID, interrupted.InvocationID)
			require.Equal(t, interrupted.InvocationID, stopped.Invocation)
			require.Equal(t, executionOf(interrupted).started, stopped.Started)
			if reason == "shutdown" {
				require.True(t, interrupted.IsRunning())
				d = h.newDaemon(d.config())
				d.journalRunner = true
				require.NoError(t, d.initialScan(h.tasksDir))
			} else {
				require.Equal(t, ticket.StatusPaused, interrupted.Status)
				if reason == "external pause" {
					require.Empty(t, interrupted.History, "operator pause wins the execution patch")
				} else {
					require.Len(t, interrupted.History, 1)
					require.Equal(t, ticket.RunOutcomeFailed, interrupted.History[0].RunOutcome)
				}
				require.NoError(t, d.RetryTicket(interrupted.ID))
			}
			got := h.readTask(actionRecoveryID + ".md")
			require.Equal(t, ticket.StatusTodo, got.Status)
			require.Equal(t, interrupted.GraphState.ExecutionID, got.GraphState.ExecutionID)
			require.Equal(t, interrupted.GraphState.VisitID, got.GraphState.VisitID)
			require.Empty(t, got.InvocationID)
			require.NoFileExists(t, executionPath(d.config(), got.ID))
			require.Zero(t, d.sem.used)
			require.Len(t, got.History, 1)
			require.Equal(t, ticket.RunOutcomeFailed, got.History[0].RunOutcome)
			require.Equal(t, rec.Invocation.ID, got.History[0].InvocationID)
			require.Equal(t, rec.Invocation.NodeVisitID, got.History[0].NodeVisitID)
			log, err := d.GetLogs(web.LogQuery{ID: got.ID, Stage: "open", Run: new(0)})
			require.NoError(t, err)
			require.Contains(t, log, "k.exec")
		})
	}
}

func awaitActionRun(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("action did not return")
	}
}

func TestActionPluginSettingsInvalidateParkedWorkflow(t *testing.T) {
	for _, tc := range []struct {
		name, changed  string
		action, paused bool
	}{
		{name: "referenced plugin", changed: "group/ci", action: true, paused: true},
		{name: "unreferenced plugin", changed: "other", action: true},
		{name: "no actions", changed: "group/ci"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Plugins = map[string]config.Plugin{"group/ci": {With: json.RawMessage(`{"account":"first"}`)}}
			graph := &config.WorkflowGraph{Version: 2, Entry: "approval", Nodes: []config.WorkflowNode{{ID: "approval", Type: "wait", Mode: "human"}, {ID: "done", Type: "end", Status: "done"}},
				Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "approval", Port: "released"}, To: "done"}}}
			if tc.action {
				graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "open", Type: "action", Mode: "group/ci/open"})
				graph.Edges[0].To = "open"
				graph.Edges = append(graph.Edges, config.WorkflowEdge{From: config.WorkflowPort{Node: "open", Port: "opened"}, To: "done"})
			}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			d := h.newDaemon(h.cfg)
			h.writeTicket(actionRecoveryID+".md", h.taskMD(actionRecoveryID, "todo", "graph"))
			require.NoError(t, d.initialScan(h.tasksDir))
			d.runTicket(t.Context(), actionRecoveryID)
			parked := h.readTask(actionRecoveryID + ".md")
			require.NotNil(t, parked.GraphState)
			require.NotNil(t, parked.GraphState.Wait)
			require.False(t, parked.GraphState.Wait.Disarmed)
			h.cfg.Plugins[tc.changed] = config.Plugin{With: json.RawMessage(`{"account":"second"}`)}
			d.reconcileWorkflowWaits(t.Context())
			got := h.readTask(actionRecoveryID + ".md")
			require.Equal(t, tc.paused, got.GraphState.Wait.Disarmed)
			if tc.paused {
				require.Contains(t, got.LastError, "workflow definition changed")
				require.Equal(t, ticket.StatusPaused, got.Status)
			} else {
				require.Equal(t, parked.GraphState, got.GraphState)
			}
		})
	}
}
