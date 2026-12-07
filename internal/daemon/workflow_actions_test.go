package daemon

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func workflowActionFixture(t *testing.T) *resultFixture {
	t.Helper()
	f := newWorkflowRecoveryFixture(t)
	graph := &config.WorkflowGraph{Version: 2, Entry: "step2", Nodes: []config.WorkflowNode{
		{ID: "step2", Type: "agent", Stage: "step1", Agent: "agent1"},
		{ID: "review-loop", Type: "loop", Max: 3},
		{ID: "stop", Type: "end", Status: "paused"},
	}, Edges: []config.WorkflowEdge{
		{From: config.WorkflowPort{Node: "step2", Port: "complete"}, To: "review-loop"},
		{From: config.WorkflowPort{Node: "step2", Port: "failed"}, To: "stop"},
		{From: config.WorkflowPort{Node: "review-loop", Port: "repeat"}, To: "step2"},
		{From: config.WorkflowPort{Node: "review-loop", Port: "exhausted"}, To: "stop"},
	}}
	f.h.cfg.Pipelines[f.tkt.Pipeline] = config.PipelineDefinition{Graph: graph}
	fingerprint, err := workflowFingerprint(f.h.cfg, f.tkt, graph)
	require.NoError(t, err)
	state := f.tkt.GraphState.Clone()
	state.DefinitionFingerprint = fingerprint
	state.VisitID = state.ExecutionID + ".4"
	require.NoError(t, f.tkt.SetField("graph_state", state))
	require.NoError(t, f.tkt.SetField("status", "paused"))
	f.rec.GraphBefore = state.Clone()
	f.rec.Invocation.DefinitionFingerprint = fingerprint
	f.rec.Invocation.NodeVisitID = state.VisitID
	f.rec.Phase = "recovery_required"
	f.write(t)
	require.NoError(t, saveExecution(f.h.cfg, f.rec))
	f.d.tickets[f.tkt.ID] = newTicketState(f.tkt, f.path)
	return f
}

func TestWorkflowRetryInterruptedInvocation(t *testing.T) {
	for _, change := range []string{"stopped invocation", "unconfirmed stop", "stale execution", "stale revision", "replacement invocation", "live invocation"} {
		t.Run(change, func(t *testing.T) {
			f := workflowActionFixture(t)
			f.d.reserveRecoveredExecutionLocked(f.tkt)
			f.rec.RunnerTermination = process.TerminationProcessGroupGone
			state := f.tkt.GraphState.Clone()
			switch change {
			case "unconfirmed stop":
				f.rec.RunnerTermination = process.TerminationUnknown
			case "stale execution":
				state.ExecutionID = "replacement-execution"
			case "stale revision":
				state.Revision++
			case "replacement invocation":
				require.NoError(t, f.tkt.SetField("invocation_id", "replacement"))
			case "live invocation":
				delete(f.d.recoveredReservations, f.tkt.ID)
			}
			require.NoError(t, f.tkt.SetField("graph_state", state))
			f.write(t)
			require.NoError(t, saveExecution(f.h.cfg, f.rec))
			before := f.h.readTask(f.tkt.ID + ".md")
			err := f.d.RetryTicket(f.tkt.ID)
			got := f.h.readTask(f.tkt.ID + ".md")
			if change != "stopped invocation" {
				require.ErrorIs(t, err, web.ErrInvalidState)
				assert.Equal(t, before, got)
				assert.Equal(t, 1, f.d.sem.used)
				require.FileExists(t, executionPath(f.h.cfg, got.ID))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, before.GraphState.ExecutionID, got.GraphState.ExecutionID)
			assert.Equal(t, before.GraphState.VisitID, got.GraphState.VisitID)
			assert.Equal(t, before.GraphState.LoopCounts, got.GraphState.LoopCounts)
			assert.Equal(t, ticket.StatusTodo, got.Status)
			assert.Empty(t, got.InvocationID)
			assert.Empty(t, f.d.runningBranches)
			assert.Empty(t, f.d.recoveredReservations)
			assert.Zero(t, f.d.sem.used)
			assert.True(t, f.d.queued[got.ID])
			require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
		})
	}
}

func TestWorkflowRecoveryAcknowledgementReplay(t *testing.T) {
	for _, point := range []string{"before ticket save", "after ticket save", "operator move after save"} {
		t.Run(point, func(t *testing.T) {
			f := workflowActionFixture(t)
			f.rec.Phase = "acknowledged"
			f.rec.HookTermination = "pending"
			f.rec.RecoveryState = f.tkt.GraphState.Clone()
			f.rec.RecoveryState.Revision++
			if point != "before ticket save" {
				require.NoError(t, f.d.installRecoveryAcknowledgement(f.tkt, f.rec))
				if point == "operator move after save" {
					require.NoError(t, f.tkt.SetField("status", "open"))
				}
				f.write(t)
			}
			require.NoError(t, saveExecution(f.h.cfg, f.rec))
			f.d.reserveRecoveredExecutionLocked(f.tkt)
			got := f.reconcile(t)
			assert.Equal(t, f.rec.RecoveryState, got.GraphState)
			if point == "operator move after save" {
				assert.Equal(t, ticket.StatusOpen, got.Status)
			}
			assert.Empty(t, got.InvocationID)
			assert.Empty(t, f.d.runningBranches)
			assert.Zero(t, f.d.sem.used)
			require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
		})
	}
}

func TestWorkflowRestartAction(t *testing.T) {
	for _, tc := range []struct {
		name        string
		interrupted bool
		launch      launchjournal.State
		pendingHook bool
		wantRefusal bool
	}{
		{name: "stopped workflow"},
		{name: "stopped interruption", interrupted: true, launch: launchjournal.Stopped},
		{name: "changed definition after interruption", interrupted: true, launch: launchjournal.Stopped},
		{name: "saved acknowledgement after definition change", interrupted: true, launch: launchjournal.Stopped},
		{name: "unconfirmed interruption", interrupted: true, wantRefusal: true},
		{name: "worktree still reserved", interrupted: true, launch: launchjournal.Intent, wantRefusal: true},
		{name: "hook may still be running", interrupted: true, launch: launchjournal.Stopped, pendingHook: true, wantRefusal: true},
		{name: "terminal entry"},
		{name: "legacy stage without graph state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := workflowActionFixture(t)
			mode := tc.name
			legacy := mode == "legacy stage without graph state"
			if mode == "changed definition after interruption" || mode == "saved acknowledgement after definition change" {
				f.h.cfg.SystemPrompt += " changed"
			}
			if tc.interrupted {
				f.d.journalRunner = true
				f.d.reserveRecoveredExecutionLocked(f.tkt)
				f.rec.RunnerTermination = process.TerminationWindowGone
				f.rec.PendingHistory = new(ticket.HistoryEntry{
					Stage: f.tkt.Stage, InvocationID: f.rec.Invocation.ID, ExitCode: -1,
				})
				setGraphHistoryProvenance(f.rec.PendingHistory, f.rec)
				if tc.pendingHook {
					f.rec.HookTermination = "pending"
				}
				if mode == "saved acknowledgement after definition change" {
					f.rec.Phase = "acknowledged"
					f.rec.RecoveryState = f.tkt.GraphState.Clone()
					f.rec.RecoveryState.Revision++
				}
				require.NoError(t, saveExecution(f.h.cfg, f.rec))
				if tc.launch != "" {
					j, err := f.d.ticketLaunchJournal()
					require.NoError(t, err)
					require.NoError(t, j.Replace(nil, launchjournal.Record{
						TicketID: f.tkt.ID, Instance: f.d.instanceName, Generation: "test-launch", State: tc.launch,
						Invocation: f.rec.Invocation.ID, Started: executionOf(f.tkt).started,
					}))
				}
			}
			if mode == "terminal entry" {
				f.h.cfg.Pipelines[f.tkt.Pipeline] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "done", Nodes: []config.WorkflowNode{{ID: "done", Type: "end", Status: "done"}}}}
			}
			if !tc.interrupted {
				require.NoError(t, os.Remove(executionPath(f.h.cfg, f.tkt.ID)))
				require.NoError(t, f.tkt.SetField("invocation_id", ""))
				require.NoError(t, f.tkt.SetField("stage", "stop"))
				state := f.tkt.GraphState.Clone()
				state.Transitions = []ticket.GraphTransition{{From: "review-loop", Port: "exhausted", To: "stop", LoopCount: 3, Revision: 7}}
				require.NoError(t, f.tkt.SetField("graph_state", state))
				if legacy {
					require.NoError(t, f.tkt.SetField("stage", "step1"))
					require.NoError(t, f.tkt.DeleteField("graph_state"))
				}
				f.write(t)
			}
			before := f.h.readTask(f.tkt.ID + ".md")
			err := f.d.WorkflowRestart(f.tkt.ID)
			got := f.h.readTask(f.tkt.ID + ".md")
			if tc.wantRefusal {
				require.ErrorIs(t, err, web.ErrInvalidState)
				assert.Equal(t, before, got)
				require.FileExists(t, executionPath(f.h.cfg, got.ID))
				assert.Equal(t, 1, f.d.sem.used)
				assert.Empty(t, f.d.queued)
				return
			}
			require.NoError(t, err)
			if legacy {
				assert.Equal(t, "step2", got.Stage)
				assert.Equal(t, ticket.StatusTodo, got.Status)
				assert.Empty(t, got.GraphState.PreviousExecutions)
				return
			}
			assert.NotEqual(t, before.GraphState.ExecutionID, got.GraphState.ExecutionID)
			assert.Empty(t, got.GraphState.LoopCounts)
			if mode == "terminal entry" {
				assert.Equal(t, "done", got.Stage)
				assert.Equal(t, ticket.StatusDone, got.Status)
				assert.NotNil(t, got.CompletedAt)
				assert.Empty(t, f.d.queued)
			} else {
				assert.Equal(t, "step2", got.Stage)
				assert.Equal(t, ticket.StatusTodo, got.Status)
				assert.Equal(t, map[string]string{"step2": "step1"}, got.GraphState.NodeTemplates)
				assert.Equal(t, map[string]int{"review-loop": 3}, got.GraphState.LoopLimits)
			}
			if tc.interrupted {
				assertWorkflowRecoveryHistory(t, f, got)
				assert.Empty(t, got.InvocationID)
				assert.Empty(t, got.LastError)
				assert.Zero(t, f.d.sem.used)
				assert.True(t, f.d.queued[got.ID])
				require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
			} else {
				assert.Equal(t, before.History, got.History)
			}
			assert.Equal(t, before.Branch, got.Branch)
			require.Len(t, got.GraphState.PreviousExecutions, 1)
			assert.Equal(t, before.GraphState.Transitions, got.GraphState.PreviousExecutions[0].Transitions)
			assert.NotEqual(t, graphLogPath(f.h.cfg, before), graphLogPath(f.h.cfg, got))
		})
	}
}

func TestWorkflowUnsupportedAutomation(t *testing.T) {
	for _, action := range []string{"annotate", "claim annotate", "park annotate", "rework"} {
		t.Run(action, func(t *testing.T) {
			f := workflowActionFixture(t)
			status := "open"
			if action == "rework" {
				status = "human_review"
			}
			require.NoError(t, f.tkt.SetField("status", status))
			f.write(t)
			f.d.tickets[f.tkt.ID] = newTicketState(f.tkt, f.path)
			before := f.h.readTask(f.tkt.ID + ".md")
			var err error
			switch action {
			case "annotate":
				err = f.d.StartPlannotatorAnnotate(f.tkt.ID)
			case "claim annotate":
				_, err = f.d.claimAnnotateSession(f.tkt.ID, func() {})
			case "park annotate":
				err = f.d.parkForAnnotation(f.tkt.ID)
			case "rework":
				err = f.d.transitionToRework(context.Background(), f.tkt.ID, t.TempDir(), "review feedback")
			}
			require.ErrorIs(t, err, web.ErrInvalidState)
			assert.Equal(t, before, f.h.readTask(f.tkt.ID+".md"))
		})
	}
}
