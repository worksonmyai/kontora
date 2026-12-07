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
