package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
	"gopkg.in/yaml.v3"
)

func TestRunningWorkflowActionHasActivityWithoutTerminal(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg, WithRunner(tmuxRunner))
	const id, stage = "tst-live-action", "publish"
	state := &ticket.GraphState{Version: 2, ExecutionID: "workflow", VisitID: "workflow.1", Visit: 1}
	tk := parseRunPreviewTicket(t, h, id, "graph", map[string]any{
		"status": "in_progress", "stage": stage, "graph_state": state, "invocation_id": "active",
	}, h.repoDir)
	path := storeRunPreviewTicket(t, h, d, tk)
	require.NoError(t, d.recordUnlaunchedClaimLocked(tk))
	rec := &executionRecord{Invocation: session.Invocation{TicketID: id, ID: tk.InvocationID}}
	node := config.WorkflowNode{ID: stage, Type: "action", Mode: "release/publish", Timeout: config.Duration{Duration: time.Second}}
	query := web.ActivityQuery{ID: id, Stage: stage}

	run := d.runActionNode(t.Context(), h.cfg, tk, node, rec, path, h.repoDir, h.repoDir, func(ctx context.Context, _ pluginwire.ActionInput, before func(context.Context) error) (pluginwire.ActionResult, error) {
		require.NoError(t, before(ctx))
		_, err := d.ResolveTicketTerminal(id)
		require.ErrorIs(t, err, launchjournal.ErrNoTerminal)
		activity, err := d.GetActivity(query)
		require.NoError(t, err)
		require.True(t, activity.Live)
		require.Empty(t, activity.Content)
		return pluginwire.ActionResult{Port: "published", Output: "action output"}, nil
	})
	require.Equal(t, "complete", run.Outcome)
	activity, err := d.GetActivity(query)
	require.NoError(t, err)
	require.True(t, activity.Live, "the result has reached the log but ticket history has not committed")
	require.Equal(t, "log", activity.Source)
	require.Contains(t, activity.Content, "action output")
	_, err = d.ResolveTicketTerminal(id)
	require.ErrorIs(t, err, launchjournal.ErrNoTerminal)
}

func TestWorkflowPluginAction(t *testing.T) {
	for _, tc := range []struct {
		name, body, failure    string
		interrupted, hookFails bool
	}{
		{name: "port and handoff", body: `return {port = "opened", summary = "PR 12", output = "action output"}`},
		{name: "callback error", body: `error("boom")`, failure: "boom"},
		{name: "both fail", body: `error("boom")`, failure: "boom", hookFails: true},
		{name: "deadline", body: `while true do end`, failure: "timed out", interrupted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			const id = "tst-action"
			h.cfg.Web.Enabled = new(false)
			h.cfg.PluginsDir = t.TempDir()
			h.cfg.Plugins = map[string]config.Plugin{"ci": {Path: "pr.lua"}}
			script := fmt.Sprintf(`return require('kontora').plugin {name = 'pr', actions = {{
 name = 'open', ports = {'opened'}, run = function(input)
   assert(input.mode == 'ci/open' and input.ticket_id == 'tst-action' and input.node_id == 'open')
   assert(input.execution_id and input.visit_id and input.invocation_id and input.worktree)
   %s
 end,
}}}`, tc.body)
			require.NoError(t, os.WriteFile(filepath.Join(h.cfg.PluginsDir, "pr.lua"), []byte(script), 0o600))
			timeout := time.Second
			if tc.interrupted {
				timeout = 50 * time.Millisecond
			}
			h.cfg.Hooks = config.Hooks{
				config.HookStageStart: {{Run: `echo "start $KONTORA_STAGE"`}},
				config.HookStageEnd:   {{Run: `echo "end $KONTORA_STAGE $KONTORA_RUN_OUTCOME"`}},
			}
			if tc.hookFails {
				h.cfg.Hooks[config.HookStageEnd] = append(h.cfg.Hooks[config.HookStageEnd], config.Hook{Run: "exit 7", OnFailure: "pause"})
			}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "open", Nodes: []config.WorkflowNode{
				{ID: "open", Type: "action", Mode: "ci/open", Timeout: config.Duration{Duration: timeout}},
				{ID: "inspect", Type: "agent", Agent: "agent1", Stage: "step1", Handoff: config.WorkflowHandoffPrevious},
				{ID: "done", Type: "end", Status: "human_review"},
			}, Edges: []config.WorkflowEdge{
				{From: config.WorkflowPort{Node: "open", Port: "opened"}, To: "inspect"},
				{From: config.WorkflowPort{Node: "inspect", Port: "complete"}, To: "done"},
				{From: config.WorkflowPort{Node: "inspect", Port: "failed"}, To: "done"},
			}}}
			path := filepath.Join(t.TempDir(), "config.yaml")
			configYAML, err := yaml.Marshal(h.cfg)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, configYAML, 0o600))
			cfg, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), path)
			require.NoError(t, err)
			launches := make(chan RunnerParams, 1)
			d := h.newDaemon(cfg, WithLoadedPlugins(plugins), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				launches <- p
				inv, err := session.InvocationFromEnv(func(key string) string { return p.Env[key] })
				if err == nil {
					_, err = session.PublishResult(inv.ResultPath, session.Result{Outcome: "complete", Summary: "inspected"}, session.GraphResultVersion)
				}
				now := time.Now()
				return process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}, err
			}))
			name := id + ".md"
			h.writeTicket(name, h.taskMD(id, "todo", "graph"))
			ctx, cancel := context.WithCancel(t.Context())
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			t.Cleanup(func() { cancel(); require.NoError(t, <-errCh) })

			status := ticket.StatusHumanReview
			if tc.failure != "" {
				status = ticket.StatusPaused
			}
			got := h.waitForStatus(name, status, 10*time.Second)
			require.NotEmpty(t, got.History)
			history := got.History[0]
			require.Equal(t, "open", history.Stage)
			logPath := session.GraphLogPath(h.logsDir, id, "open", history.NodeVisitID, history.InvocationID)
			output, err := os.ReadFile(logPath)
			require.NoError(t, err)
			hooks, err := os.ReadFile(filepath.Join(h.logsDir, id, "hooks", "hooks.log"))
			require.NoError(t, err)
			require.Contains(t, string(hooks), "start open")
			if tc.failure != "" {
				require.Equal(t, ticket.RunOutcomeFailed, history.RunOutcome)
				require.Contains(t, got.LastError, tc.failure)
				require.Empty(t, got.GraphState.Transitions)
				require.Empty(t, launches)
				if tc.interrupted {
					rec, err := loadExecution(cfg, id)
					require.NoError(t, err)
					require.Equal(t, "recovery_required", rec.Phase)
				} else {
					require.Contains(t, history.OutcomeReason, "boom")
					require.Contains(t, string(output), "boom")
					require.Contains(t, string(hooks), "end open failed")
					if tc.hookFails {
						require.NotContains(t, got.LastError, "exited with code 7")
						require.NotContains(t, history.OutcomeReason, "exited with code 7")
					}
				}
				return
			}
			require.Equal(t, ticket.RunOutcomeComplete, history.RunOutcome)
			require.Equal(t, "opened", got.GraphState.Transitions[0].Port)
			require.Contains(t, string(hooks), "end open complete")
			require.Contains(t, string(output), "PR 12\naction output")
			require.Len(t, launches, 1)
			require.Contains(t, strings.Join((<-launches).Args, "\n"), "PR 12")
		})
	}
}
