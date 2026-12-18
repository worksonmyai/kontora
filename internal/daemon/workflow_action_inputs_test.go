package daemon

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func checkoutAction(bindings ...string) config.WorkflowNode {
	return config.WorkflowNode{ID: "work", Type: "action", Mode: "ci/work", Inputs: bindings, Timeout: config.Duration{Duration: time.Minute}}
}

func TestWorkflowActionOverrideFreezesCheckout(t *testing.T) {
	for _, kind := range []string{"set-stage", "skip"} {
		t.Run(kind, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "build",
				Nodes: []config.WorkflowNode{{ID: "build", Type: "agent", Agent: "agent1", Stage: "step1"}, checkoutAction("commit", "worktree"),
					{ID: "stop", Type: "end", Status: "human_review"}},
				Edges: []config.WorkflowEdge{conditionTestEdge("build", "complete", "work"), conditionTestEdge("work", "ok", "stop")}}}
			var calls []pluginwire.ActionInput
			d := h.newDaemon(h.cfg, WithPluginRegistry(&inputActionPlugin{run: func(input pluginwire.ActionInput) pluginwire.ActionResult {
				calls = append(calls, input)
				return pluginwire.ActionResult{Port: "ok"}
			}}))
			const id = "tst-select-action"
			h.writeTicket(id+".md", h.taskMD(id, "paused", "graph"))
			require.NoError(t, d.initialScan(h.tasksDir))
			selectAction := func() error {
				if kind == "skip" {
					return d.SkipStage(id)
				}
				return d.SetStage(id, "work")
			}
			require.ErrorIs(t, selectAction(), web.ErrInvalidState)
			before := h.readTask(id + ".md")
			require.Nil(t, before.GraphState)
			branch := effectiveClaimBranch(h.cfg, before)
			checkout := filepath.Join(h.wtDir, "selected")
			mustGit(t, h.repoDir, "worktree", "add", "-b", branch, checkout, "HEAD")
			head := eventTestGit(t, checkout, "rev-parse", "HEAD")
			require.NoError(t, selectAction())
			entered := h.readTask(id + ".md")
			require.Equal(t, branch, entered.Branch)
			require.NotNil(t, entered.GraphState.Inputs)
			require.Equal(t, head, entered.GraphState.Inputs.Commit)
			mustGit(t, checkout, "commit", "--allow-empty", "-m", "after selection")
			require.NoError(t, d.SetStage(id, "work"))
			if kind == "set-stage" {
				require.NoError(t, d.RetryTicket(id))
			}
			d.runTicket(t.Context(), id)
			got := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusHumanReview, got.Status, got.LastError)
			require.Len(t, calls, 1)
			require.Equal(t, head, calls[0].Commit)
			require.Equal(t, launchWorktreePath(checkout), calls[0].Worktree)
			require.Equal(t, entered.GraphState.VisitID, calls[0].VisitID)
		})
	}
}

func TestWorkflowActionReleaseFreezesCheckoutBeforeReplay(t *testing.T) {
	for _, kind := range []string{"human", "github/checks", "deployment"} {
		t.Run(kind, func(t *testing.T) {
			f := workflowEventFixture(t, kind, false)
			graph := f.h.cfg.Pipelines[f.tkt.Pipeline].Graph
			graph.Nodes[1] = checkoutAction("commit")
			w := f.tkt.GraphState.Wait
			if w.Worktree == "" {
				w.Worktree = filepath.Join(f.h.wtDir, "gate")
				mustGit(t, f.h.repoDir, "worktree", "add", "-b", w.Branch, w.Worktree, "HEAD")
				var err error
				w.Repository, err = worktree.CommonDir(f.h.repoDir)
				require.NoError(t, err)
			}
			releaseReviewRefreshFingerprint(t, f)
			mustGit(t, w.Worktree, "commit", "--allow-empty", "-m", "before release")
			head := eventTestGit(t, w.Worktree, "rev-parse", "HEAD")
			clock := newWorkflowWaitTestClock()
			clock.now = w.RequestedAt
			f.d.workflowClock = clock
			f.d.deferWorkflowWaitRetry(currentWorkflowWaitKey(f.tkt))
			var path string
			if kind == "deployment" {
				req := web.DeploymentReleaseRequest{Repository: f.h.repoDir, Environment: w.Environment, Commit: w.RequiredCommit, EventID: "deployed"}
				_, err := f.d.DeploymentRelease(req)
				require.NoError(t, err)
				path = f.d.workflowEventPath("deployment", req.EventID)
			} else {
				req := eventHumanRequest(f)
				if kind != "human" {
					req.Port = "pass"
				}
				_, err := f.d.WorkflowRelease(f.tkt.ID, req)
				require.NoError(t, err)
				path, _, err = f.d.readManualRelease(req.RequestID)
				require.NoError(t, err)
			}
			stored, err := readWorkflowEvent(path)
			require.NoError(t, err)
			require.Len(t, stored.Applications, 1)
			application := stored.Applications[0]
			require.False(t, application.Applied)
			inputs := application.After.State.Inputs
			require.NotNil(t, inputs)
			require.Equal(t, head, inputs.Commit)
			require.Equal(t, launchWorktreePath(w.Worktree), inputs.Worktree)
			require.Equal(t, w.Branch, inputs.Branch)
			mustGit(t, w.Worktree, "commit", "--allow-empty", "-m", "after acceptance")
			restarted := f.h.newDaemon(f.h.cfg)
			require.NoError(t, restarted.initialScan(f.h.tasksDir))
			restarted.reconcileWorkflowEvents()
			got := f.h.readTask(f.tkt.ID + ".md")
			require.Equal(t, "work", got.Stage, got.LastError)
			require.Equal(t, ticket.StatusTodo, got.Status, got.LastError)
			require.Equal(t, inputs, got.GraphState.Inputs)
		})
	}
}

func TestWorkflowActionReleaseCannotUseLaterCheckout(t *testing.T) {
	f := workflowEventFixture(t, "human", false)
	f.h.cfg.Pipelines[f.tkt.Pipeline].Graph.Nodes[1] = checkoutAction("commit")
	repo, err := worktree.CommonDir(f.h.repoDir)
	require.NoError(t, err)
	f.tkt.GraphState.Wait.Repository = repo
	releaseReviewRefreshFingerprint(t, f)
	path, event := manualReleaseEvent(t, f.d, f.tkt, f.path, eventHumanRequest(f))
	require.NoError(t, saveWorkflowEvent(path, event))
	mustGit(t, f.h.repoDir, "worktree", "add", "-b", f.tkt.Branch, filepath.Join(f.h.wtDir, "late"), "HEAD")
	f.d.reconcileWorkflowEvents()
	got := f.h.readTask(f.tkt.ID + ".md")
	require.Equal(t, "work", got.Stage)
	require.Equal(t, ticket.StatusPaused, got.Status)
	require.Contains(t, got.LastError, "require a worktree")
	require.Len(t, got.GraphState.WaitHistory, 1)
	require.Equal(t, event.Receipt, got.GraphState.WaitHistory[0].Receipt)
	require.ErrorContains(t, f.d.RetryTicket(got.ID), "workflow-restart")
}

func TestWorkflowActionRetryRequiresOriginalCheckout(t *testing.T) {
	for _, tc := range []struct{ binding, change string }{
		{"worktree", "move"}, {"commit", "move"}, {"commit", "branch"}, {"commit", "missing inputs"}, {"worktree", "move after retry"},
	} {
		t.Run(tc.binding+"/"+tc.change, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "work",
				Nodes: []config.WorkflowNode{checkoutAction(tc.binding), {ID: "stop", Type: "end", Status: "human_review"}},
				Edges: []config.WorkflowEdge{conditionTestEdge("work", "ok", "stop")}}}
			calls := 0
			plugin := &inputActionPlugin{run: func(input pluginwire.ActionInput) pluginwire.ActionResult {
				calls++
				if tc.binding == "commit" {
					require.Empty(t, input.Worktree)
				}
				return pluginwire.ActionResult{Port: "unknown"}
			}}
			const id = "tst-action-retry"
			path := h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
			d := h.newDaemon(h.cfg, WithPluginRegistry(plugin))
			require.NoError(t, d.initialScan(h.tasksDir))
			d.runTicket(t.Context(), id)
			paused := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusPaused, paused.Status)
			require.Equal(t, 1, calls, paused.LastError)
			inputs := paused.GraphState.Inputs
			require.NotNil(t, inputs)
			require.NotEmpty(t, inputs.Worktree)
			require.Equal(t, paused.Branch, inputs.Branch)
			switch tc.change {
			case "move":
				mustGit(t, h.repoDir, "worktree", "move", inputs.Worktree, filepath.Join(h.wtDir, "moved"))
			case "move after retry":
				require.NoError(t, d.RetryTicket(id))
				mustGit(t, h.repoDir, "worktree", "move", inputs.Worktree, filepath.Join(h.wtDir, "moved"))
				d.runTicket(t.Context(), id)
				got := h.readTask(id + ".md")
				require.Equal(t, ticket.StatusPaused, got.Status)
				require.Contains(t, got.LastError, "worktree changed")
				require.Equal(t, inputs, got.GraphState.Inputs)
				require.Equal(t, 1, calls)
				return
			case "branch":
				mustGit(t, inputs.Worktree, "switch", "-c", "other")
				require.NoError(t, paused.SetField("branch", "other"))
			case "missing inputs":
				paused.GraphState.Inputs = nil
				require.NoError(t, paused.SetField("graph_state", paused.GraphState))
			}
			saveWorkflowWaitTestTicket(t, path, paused)
			restarted := h.newDaemon(h.cfg, WithPluginRegistry(plugin))
			require.NoError(t, restarted.initialScan(h.tasksDir))
			require.ErrorContains(t, restarted.RetryTicket(id), "workflow-restart")
			require.Equal(t, paused.GraphState, h.readTask(id+".md").GraphState)
			require.Equal(t, 1, calls)
		})
	}
}
