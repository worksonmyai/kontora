package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/hook"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func newWorkflowRecoveryFixture(t *testing.T) *resultFixture {
	t.Helper()
	f := newResultFixture(t)
	f.h.cfg.Pipelines[f.tkt.Pipeline] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
		Version: 1, Entry: "step2", Nodes: []config.WorkflowNode{
			{ID: "step2", Type: "agent", Stage: "step1", Agent: "agent1", Verdicts: []string{"approve", "revise"}},
		},
	}}
	require.NoError(t, f.tkt.DeleteField("parent"))
	require.NoError(t, f.tkt.SetField("graph_state", &ticket.GraphState{
		Version: 1, ExecutionID: "workflow-result", Revision: 7, DefinitionFingerprint: "fingerprint-result",
		VisitID: "visit-4", Visit: 4, LoopCounts: map[string]int{"review-loop": 2},
	}))
	f.rec.EpicID = ""
	f.rec.GraphBefore = f.tkt.GraphState.Clone()
	f.rec.NodeKind, f.rec.Template = "agent", "step1"
	f.rec.Invocation.Version = session.GraphResultVersion
	f.rec.Invocation.Verdicts = []string{"approve", "revise"}
	f.rec.Invocation.WorkflowExecutionID = f.tkt.GraphState.ExecutionID
	f.rec.Invocation.NodeVisitID = f.tkt.GraphState.VisitID
	f.rec.Invocation.DefinitionFingerprint = f.tkt.GraphState.DefinitionFingerprint
	common, err := worktree.CommonDir(f.h.repoDir)
	require.NoError(t, err)
	f.rec.RepoCommonDir = common
	f.write(t)
	require.NoError(t, saveExecution(f.h.cfg, f.rec))
	f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
	return f
}

func TestWorkflowOrdinaryInvocationJournal(t *testing.T) {
	for _, kind := range []string{"agent", "check", "action"} {
		t.Run(kind, func(t *testing.T) {
			f := newWorkflowRecoveryFixture(t)
			f.h.cfg.Pipelines[f.tkt.Pipeline].Graph.Nodes[0].Type = kind
			params := RunnerParams{}
			p := spawnAgentParams{cfg: f.h.cfg, ticketID: f.tkt.ID, filePath: f.path,
				stageName: f.tkt.Stage, agentName: "agent1", graphState: f.tkt.GraphState.Clone()}
			if kind != "agent" {
				p.agentCfg = config.Agent{Binary: "pi", Args: []string{"--print"}}
			}
			rec, err := f.d.bindExecution(f.tkt, p, &params, "")
			require.NoError(t, err)
			require.NotNil(t, rec)
			assert.Empty(t, rec.EpicID, "journaling must not create supervision authority")
			scope, err := f.d.supervision(f.tkt, false)
			require.NoError(t, err)
			assert.Empty(t, scope)
			assert.Equal(t, "bound", rec.Phase)
			assert.Empty(t, rec.Worktree, "binding precedes worktree preparation")
			assert.Equal(t, kind, rec.NodeKind)
			assert.True(t, params.RequireTermination)
			assert.Equal(t, kind == "agent", params.TerminalReported != nil)
			assert.Equal(t, f.tkt.InvocationID, rec.Invocation.ID)
			assert.Equal(t, f.tkt.GraphState, rec.GraphBefore)
			inv, err := session.InvocationFromEnv(func(key string) string { return params.Env[key] })
			require.NoError(t, err)
			assert.Equal(t, session.GraphResultVersion, inv.Version)
			assert.Equal(t, rec.Invocation, inv)
			assert.Equal(t, kind == "agent", inv.AllowStageFailure)
			loaded, err := loadExecution(f.h.cfg, f.tkt.ID)
			require.NoError(t, err)
			assert.Equal(t, rec, loaded)
			p.graphState.LoopCounts["review-loop"] = 99
			assert.Equal(t, 2, rec.GraphBefore.LoopCounts["review-loop"])
		})
	}
}

func TestWorkflowAgentValidationAndEnvironmentClearing(t *testing.T) {
	f := newWorkflowRecoveryFixture(t)
	require.NoError(t, saveExecution(f.h.cfg, f.rec))
	old, err := loadExecution(f.h.cfg, f.tkt.ID)
	require.NoError(t, err)
	assert.False(t, old.Invocation.AllowStageFailure)
	params := RunnerParams{Env: f.rec.Invocation.Env()}
	params.Env[session.AllowStageFailureEnvVar] = "1"
	p := spawnAgentParams{cfg: f.h.cfg, ticketID: f.tkt.ID, filePath: f.path, stageName: f.tkt.Stage,
		agentCfg: config.Agent{Binary: "pi", Args: []string{"--print"}}}
	_, err = f.d.bindExecution(f.tkt, p, &params, "")
	require.ErrorContains(t, err, "requires TUI mode")

	// Graph state alone does not turn a legacy definition into a graph run.
	f.h.cfg.Pipelines[f.tkt.Pipeline] = config.PipelineDefinition{Legacy: config.Pipeline{{Stage: "step2", Agent: "agent1"}}}
	rec, err := f.d.bindExecution(f.tkt, p, &params, "")
	require.NoError(t, err)
	assert.Nil(t, rec)
	for key := range f.rec.Invocation.Env() {
		assert.Empty(t, params.Env[key], key)
	}
}

func TestWorkflowExitCodeBindingReadsFreshEpicScope(t *testing.T) {
	f := newWorkflowRecoveryFixture(t)
	node := &f.h.cfg.Pipelines[f.tkt.Pipeline].Graph.Nodes[0]
	node.Completion = config.WorkflowCompletionExitCode
	node.Verdicts = nil
	require.NoError(t, f.tkt.SetField("parent", "epc-result"))
	parent := f.h.readTask("epc-result.md")
	require.NoError(t, parent.DeleteField("epic_execution"))
	writeParent := func() {
		data, err := parent.Marshal()
		require.NoError(t, err)
		f.h.writeTicket("epc-result.md", string(data))
	}
	writeParent()
	f.write(t)
	scope, err := f.d.supervision(f.tkt, false)
	require.NoError(t, err)
	require.Empty(t, scope)
	require.NoError(t, parent.SetField("epic_execution", "agent"))
	writeParent()

	p := spawnAgentParams{cfg: f.h.cfg, ticketID: f.tkt.ID, filePath: f.path, stageName: f.tkt.Stage}
	_, err = f.d.bindExecution(f.tkt, p, &RunnerParams{}, scope)
	require.ErrorIs(t, err, errEpicExitCodeCompletion)
	require.Equal(t, f.rec.Invocation.ID, f.h.readTask(f.tkt.ID+".md").InvocationID)
	loaded, err := loadExecution(f.h.cfg, f.tkt.ID)
	require.NoError(t, err)
	require.Equal(t, f.rec.Invocation, loaded.Invocation)
}

func TestWorkflowResultClassification(t *testing.T) {
	for _, tc := range []struct {
		name, payload, failure, outcome, verdict string
		exit                                     int
	}{
		{name: "declared verdict", payload: `{"outcome":"complete","summary":"reviewed","verdict":"revise"}`, outcome: "complete", verdict: "revise"},
		{name: "missing verdict", payload: `{"outcome":"complete","summary":"reviewed"}`, outcome: "protocol_error"},
		{name: "undeclared verdict beats failure", payload: `{"outcome":"complete","summary":"reviewed","verdict":"other"}`, exit: 7, failure: "runner failed", outcome: "protocol_error"},
		{name: "blocked beats failure", payload: `{"outcome":"blocked","summary":"need credentials","next_step":"ask operator"}`, exit: 7, failure: "runner failed", outcome: "blocked"},
		{name: "blocked cannot smuggle verdict", payload: `{"outcome":"blocked","summary":"need credentials","next_step":"ask operator","verdict":"other"}`, outcome: "protocol_error"},
		{name: "complete cannot hide nonzero", payload: `{"outcome":"complete","summary":"reviewed","verdict":"approve"}`, exit: 7, outcome: "failed"},
		{name: "older invocation rejects direct failure", payload: failedReport, outcome: "protocol_error"},
		{name: "missing report", outcome: "protocol_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "result.json")
			if tc.payload != "" {
				require.NoError(t, os.WriteFile(path, []byte(tc.payload), 0o600))
			}
			rec := &executionRecord{NodeKind: "agent", Invocation: session.Invocation{
				Version: session.GraphResultVersion, ResultPath: path, Verdicts: []string{"approve", "revise"},
			}}
			run := agentRun{Result: process.Result{ExitCode: tc.exit, Termination: process.TerminationWindowGone}}
			classifyExecution(rec, &run, tc.failure)
			assert.Equal(t, tc.outcome, run.Outcome)
			assert.Equal(t, tc.verdict, run.Verdict)
			assert.Equal(t, tc.payload != "", run.Reported)
			assert.Equal(t, process.TerminationWindowGone, rec.RunnerTermination)
		})
	}
	t.Run("check has no report protocol", func(t *testing.T) {
		rec := &executionRecord{NodeKind: "check", Invocation: session.Invocation{Version: session.GraphResultVersion, ResultPath: t.TempDir()}}
		run := agentRun{Outcome: "complete", Result: process.Result{Termination: process.TerminationProcessGroupGone}}
		classifyExecution(rec, &run, "")
		assert.Same(t, rec, run.Execution)
		assert.Equal(t, "complete", run.Outcome)
		assert.False(t, run.Reported)
	})
}

func TestWorkflowRestartRecoveryDisposition(t *testing.T) {
	for _, tc := range []struct {
		name, kind, phase, report, replay    string
		changed, stopJournal, prior, preBind bool
		exitCode                             bool
		want                                 ticket.Status
		held                                 bool
	}{
		{name: "bound", kind: "agent", phase: "bound", want: ticket.StatusTodo},
		{name: "running", kind: "agent", phase: "running", want: ticket.StatusTodo},
		{name: "running exit-code node with no report", kind: "agent", phase: "running", exitCode: true, want: ticket.StatusTodo},
		{name: "blocked exit-code node", kind: "agent", phase: "running", exitCode: true, report: "blocked", want: ticket.StatusPaused},
		{name: "reported failure without finalization", kind: "agent", phase: "running", report: "failed", want: ticket.StatusTodo},
		{name: "reported complete without finalization", kind: "agent", phase: "running", report: "complete", want: ticket.StatusTodo},
		{name: "blocked", kind: "agent", phase: "running", report: "blocked", want: ticket.StatusPaused},
		{name: "malformed report", kind: "agent", phase: "running", report: "malformed", want: ticket.StatusPaused},
		{name: "finalizing", kind: "agent", phase: "finalizing", want: ticket.StatusPaused, held: true},
		{name: "already interrupted", kind: "agent", phase: "recovery_required", want: ticket.StatusPaused, held: true},
		{name: "definition changed", kind: "agent", phase: "running", changed: true, want: ticket.StatusPaused, held: true},
		{name: "stopped check", kind: "check", phase: "running", stopJournal: true, want: ticket.StatusTodo},
		{name: "stopped action", kind: "action", phase: "running", stopJournal: true, want: ticket.StatusTodo},
		{name: "replacement already bound", kind: "agent", phase: "running", stopJournal: true, prior: true, want: ticket.StatusTodo},
		{name: "replacement not yet bound", kind: "agent", phase: "bound", stopJournal: true, prior: true, preBind: true, want: ticket.StatusTodo},
		{name: "replay before replacement binding", kind: "agent", phase: "bound", stopJournal: true, prior: true, preBind: true, replay: "frozen", want: ticket.StatusTodo},
		{name: "committed requeue with stop journal", kind: "check", phase: "running", stopJournal: true, replay: "committed", want: ticket.StatusTodo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkflowRecoveryFixture(t)
			graph := f.h.cfg.Pipelines[f.tkt.Pipeline].Graph
			graph.Nodes[0].Type = tc.kind
			f.rec.NodeKind, f.rec.Phase = tc.kind, tc.phase
			if tc.exitCode {
				graph.Nodes[0].Completion = config.WorkflowCompletionExitCode
				graph.Nodes[0].Verdicts = nil
				f.rec.Invocation.ExitCodeCompletion = true
				f.rec.Invocation.Verdicts = nil
			}
			fingerprint, err := workflowFingerprint(f.h.cfg, f.tkt, graph)
			require.NoError(t, err)
			f.tkt.GraphState.DefinitionFingerprint = fingerprint
			f.rec.GraphBefore = f.tkt.GraphState.Clone()
			f.rec.Invocation.DefinitionFingerprint = fingerprint
			require.NoError(t, f.tkt.SetField("graph_state", f.tkt.GraphState))
			stoppedInvocation := f.rec.Invocation.ID
			if tc.prior {
				stoppedInvocation = "previous-invocation"
				f.rec.PreviousInvocationID = new(stoppedInvocation)
				if tc.preBind {
					require.NoError(t, f.tkt.SetField("invocation_id", stoppedInvocation))
				}
			}
			f.write(t)
			if tc.changed {
				f.h.cfg.ResumePrompt = "changed after the interruption"
			}
			if tc.stopJournal {
				f.d.journalRunner = true
				j, err := f.d.ticketLaunchJournal()
				require.NoError(t, err)
				require.NoError(t, j.Replace(nil, launchjournal.Record{TicketID: f.tkt.ID, Generation: "stopped-node", State: launchjournal.Stopped,
					Instance: f.d.instanceName, Invocation: stoppedInvocation, Started: executionOf(f.tkt).started}))
			}
			f.rec.Invocation.AllowStageFailure = tc.kind == "agent"
			require.NoError(t, saveExecution(f.h.cfg, f.rec))
			switch tc.report {
			case "failed":
				_, err := f.rec.Invocation.PublishResult(session.Result{Outcome: "failed", Summary: "Migration failed"})
				require.NoError(t, err)
			case "complete", "blocked":
				result := session.Result{Outcome: tc.report, Summary: "reported before restart"}
				if tc.report == "complete" {
					result.Verdict = "approve"
				} else {
					result.NextStep = "ask the operator"
				}
				_, err := session.PublishResult(f.rec.Invocation.ResultPath, result, session.GraphResultVersion)
				require.NoError(t, err)
			case "malformed":
				require.NoError(t, os.MkdirAll(filepath.Dir(f.rec.Invocation.ResultPath), 0o700))
				require.NoError(t, os.WriteFile(f.rec.Invocation.ResultPath, []byte("{"), 0o600))
			}
			if tc.replay != "" {
				require.NoError(t, freezeWorkflowRestartRecovery(f.h.cfg, f.tkt, f.rec))
			}
			if tc.replay == "committed" {
				require.True(t, f.d.applyRecoveredExecutionLocked(f.tkt, f.rec))
				require.NoError(t, f.tkt.SetField("invocation_id", ""))
				f.write(t)
			}
			got := f.reconcile(t)
			assert.Equal(t, tc.want, got.Status)
			assert.Equal(t, f.rec.GraphBefore, got.GraphState, "recovery must not take a graph edge")
			if tc.held {
				assert.Equal(t, f.rec.Invocation.ID, got.InvocationID)
				assert.Contains(t, got.LastError, "inspect before Retry")
				rec, err := loadExecution(f.h.cfg, got.ID)
				require.NoError(t, err)
				assert.Equal(t, "recovery_required", rec.Phase)
				return
			}
			assert.Empty(t, got.InvocationID)
			require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
			require.Len(t, got.History, 1)
			switch tc.report {
			case "failed":
				assert.Equal(t, workflowRestartReason, got.History[0].OutcomeReason)
				assert.Equal(t, -1, got.History[0].ExitCode)
			case "blocked":
				assert.Equal(t, ticket.RunOutcomeBlocked, got.History[0].RunOutcome)
				assert.Contains(t, got.LastError, "ask the operator")
			case "malformed":
				assert.Equal(t, ticket.RunOutcomeProtocolError, got.History[0].RunOutcome)
			default:
				assert.Equal(t, ticket.RunOutcomeFailed, got.History[0].RunOutcome)
			}
			if tc.stopJournal {
				restarted := f.h.newDaemon(f.h.cfg)
				restarted.journalRunner = true
				require.NoError(t, restarted.initialScan(f.h.tasksDir))
				assert.Zero(t, restarted.sem.used)
				assert.Equal(t, []string{got.ID}, restarted.queuedIDs())
				assert.Equal(t, got.History, f.h.readTask(got.ID+".md").History)
			}
		})
	}
}

func TestWorkflowActionClaimTombstoneDoesNotProveStop(t *testing.T) {
	for _, evidence := range []process.TerminationEvidence{process.TerminationNotStarted, process.TerminationUnknown} {
		t.Run(fmt.Sprintf("evidence=%q", evidence), func(t *testing.T) {
			f := newWorkflowRecoveryFixture(t)
			f.d.journalRunner = true
			require.NoError(t, f.d.recordUnlaunchedClaimLocked(f.tkt))
			f.rec.NodeKind, f.rec.Template, f.rec.Phase = "action", "", "running"
			f.rec.RunnerTermination = evidence
			require.NoError(t, saveExecution(f.h.cfg, f.rec))
			for range 2 {
				got := f.reconcile(t)
				require.Equal(t, ticket.StatusPaused, got.Status)
				require.Contains(t, got.LastError, "termination is unconfirmed")
				require.Equal(t, 1, f.d.sem.used)
				require.False(t, f.d.ticketLaunchStopped(got))
			}
		})
	}
}

func TestWorkflowRecoveryInterruptedBinding(t *testing.T) {
	f := newWorkflowRecoveryFixture(t)
	previous := f.tkt.InvocationID
	f.rec.PreviousInvocationID = &previous
	f.rec.Invocation.ID = "interrupted-binding"
	f.rec.Invocation.ResultPath = filepath.Join(f.h.logsDir, f.tkt.ID, "results", f.rec.Invocation.ID+".json")
	f.rec.Phase = "bound"
	require.NoError(t, saveExecution(f.h.cfg, f.rec))
	got := f.reconcile(t)
	assert.Equal(t, ticket.StatusPaused, got.Status)
	assert.Equal(t, f.rec.Invocation.ID, got.InvocationID)
	assert.Equal(t, f.rec.GraphBefore, got.GraphState)
	assert.Empty(t, got.History)
	rec, err := loadExecution(f.h.cfg, got.ID)
	require.NoError(t, err)
	assert.Equal(t, "recovery_required", rec.Phase)
	assert.Equal(t, got.InvocationID, rec.Invocation.ID)
}

func TestWorkflowHookRecoveryRetainsResourcesWithoutTmux(t *testing.T) {
	for _, phase := range []string{"bound", "running", "finalizing", "transition", "recovery_required"} {
		t.Run(phase, func(t *testing.T) {
			f := newWorkflowRecoveryFixture(t)
			f.rec.Phase, f.rec.HookTermination = phase, "pending"
			require.NoError(t, saveExecution(f.h.cfg, f.rec))
			f.d.windows.list = func(string) ([]string, error) {
				t.Fatal("absence of a tmux runner cannot prove hook termination")
				return nil, nil
			}
			for range 2 {
				got := f.reconcile(t)
				assert.Equal(t, ticket.StatusPaused, got.Status)
				assert.Equal(t, f.rec.Invocation.ID, got.InvocationID)
				assert.Contains(t, got.LastError, "hook termination is unconfirmed")
				assert.Equal(t, 1, f.d.sem.used)
				assert.Contains(t, f.d.recoveredReservations, got.ID)
				assert.Equal(t, got.ID, f.d.runningBranches[f.rec.RepoCommonDir+"\x00"+f.rec.Branch])
				rec, err := loadExecution(f.h.cfg, got.ID)
				require.NoError(t, err)
				assert.Equal(t, "pending", rec.HookTermination)
				assert.Equal(t, "recovery_required", rec.Phase)
			}
		})
	}
}

func TestWorkflowRecoveryPreservesOperatorState(t *testing.T) {
	for _, pendingHook := range []bool{false, true} {
		for _, change := range []string{"cancel", "open", "new revision", "new invocation", "foreign claim", "imported ownership"} {
			t.Run(fmt.Sprintf("%s/pending-hook-%t", change, pendingHook), func(t *testing.T) {
				f := newWorkflowRecoveryFixture(t)
				if pendingHook {
					f.rec.HookTermination = "pending"
					if change == "open" {
						f.rec.RunnerTermination = process.TerminationProcessGroupGone
					}
				}
				require.NoError(t, saveExecution(f.h.cfg, f.rec))
				switch change {
				case "cancel":
					require.NoError(t, f.tkt.SetField("status", "cancelled"))
				case "open":
					require.NoError(t, f.tkt.SetField("status", "open"))
				case "new revision":
					state := f.tkt.GraphState.Clone()
					state.Revision++
					require.NoError(t, f.tkt.SetField("graph_state", state))
				case "new invocation":
					require.NoError(t, f.tkt.SetField("invocation_id", "new-invocation"))
					f.d.windows.list = func(string) ([]string, error) {
						t.Fatal("stale graph journal must not inspect a replacement invocation's window")
						return []string{f.tkt.ID}, nil
					}
				case "foreign claim":
					require.NoError(t, f.tkt.SetField("claimed_by", "other-instance"))
				case "imported ownership":
					require.NoError(t, f.tkt.SetField("managed", &ticket.ManagedOwnership{}))
				}
				f.write(t)
				before := f.tkt.Clone()
				var got *ticket.Ticket
				if change == "foreign claim" || change == "imported ownership" {
					require.NoError(t, os.Remove(filepath.Join(f.h.tasksDir, "epc-result.md")))
					f.d.windows.list = func(string) ([]string, error) {
						t.Fatal("foreign ownership does not authorize runner recovery")
						return nil, nil
					}
					ticketBefore, err := os.ReadFile(f.path)
					require.NoError(t, err)
					journalBefore, err := os.ReadFile(executionPath(f.h.cfg, f.tkt.ID))
					require.NoError(t, err)
					for range 2 {
						require.NoError(t, f.d.initialScan(f.h.tasksDir))
						assert.Equal(t, pendingHook, f.d.sem.used > 0)
						if pendingHook {
							assert.Equal(t, 1, f.d.sem.used)
							assert.Contains(t, f.d.recoveredReservations, f.tkt.ID)
							assert.Equal(t, f.tkt.ID, f.d.runningBranches[f.rec.RepoCommonDir+"\x00"+f.rec.Branch])
						} else {
							assert.NotContains(t, f.d.recoveredReservations, f.tkt.ID)
							assert.NotContains(t, f.d.runningBranches, f.rec.RepoCommonDir+"\x00"+f.rec.Branch)
						}
					}
					ticketAfter, err := os.ReadFile(f.path)
					require.NoError(t, err)
					assert.Equal(t, ticketBefore, ticketAfter)
					journalAfter, err := os.ReadFile(executionPath(f.h.cfg, f.tkt.ID))
					require.NoError(t, err)
					assert.Equal(t, journalBefore, journalAfter)
					got = f.h.readTask(resultTicketID + ".md")
				} else {
					got = f.reconcile(t)
				}
				assert.Equal(t, before.Status, got.Status)
				assert.Equal(t, before.InvocationID, got.InvocationID)
				assert.Equal(t, before.GraphState, got.GraphState)
				assert.Empty(t, got.History)
				if change == "open" {
					assert.Empty(t, got.LastError)
					rec, err := loadExecution(f.h.cfg, got.ID)
					require.NoError(t, err)
					assert.Equal(t, f.rec, rec, "unconfirmed termination must not become recoverable")
				}
				assert.Equal(t, pendingHook || change == "new invocation", f.d.sem.used > 0)
				if change == "new invocation" {
					assert.Contains(t, f.d.recoveredReservations, got.ID)
					assert.Equal(t, got.ID, f.d.runningBranches[f.rec.RepoCommonDir+"\x00"+f.rec.Branch])
					rec, err := loadExecution(f.h.cfg, got.ID)
					require.NoError(t, err)
					assert.Equal(t, f.rec, rec)
					assert.Equal(t, got.InvocationID, f.reconcile(t).InvocationID)
				}
			})
		}
	}
}

func TestWorkflowMissingJournalPauses(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprint(bound), func(t *testing.T) {
			f := newWorkflowRecoveryFixture(t)
			require.NoError(t, os.Remove(executionPath(f.h.cfg, f.tkt.ID)))
			if !bound {
				require.NoError(t, f.tkt.SetField("invocation_id", ""))
				f.write(t)
			}
			got := f.reconcile(t)
			assert.Equal(t, ticket.StatusPaused, got.Status)
			assert.NotEmpty(t, got.InvocationID)
			assert.Contains(t, got.LastError, "missing journal")
			rec, err := loadExecution(f.h.cfg, got.ID)
			require.NoError(t, err)
			assert.Equal(t, "recovery_required", rec.Phase)
			assert.Equal(t, got.InvocationID, rec.Invocation.ID)
		})
	}
}

func TestWorkflowTransitionReplayUsesFrozenState(t *testing.T) {
	for _, alreadyCommitted := range []bool{false, true} {
		t.Run(fmt.Sprint(alreadyCommitted), func(t *testing.T) {
			f := newWorkflowRecoveryFixture(t)
			after := f.tkt.Clone()
			state := after.GraphState.Clone()
			state.Revision, state.Visit, state.VisitID = 10, 5, "visit-5"
			state.LoopCounts["review-loop"] = 3
			exit := 0
			state.LastResult = &ticket.GraphResult{NodeID: "step2", VisitID: f.rec.Invocation.NodeVisitID,
				InvocationID: f.rec.Invocation.ID, Outcome: "complete", Verdict: "revise", ExitCode: &exit}
			state.Transitions = append(state.Transitions, ticket.GraphTransition{
				From: "review-loop", Port: "again", To: "step2", LoopCount: 3, Revision: 10,
			})
			require.NoError(t, after.SetField("graph_state", state))
			require.NoError(t, after.SetField("status", "todo"))
			now := time.Date(2026, 1, 1, 1, 0, 1, 0, time.UTC)
			run := agentRun{Execution: f.rec, Outcome: "complete", Verdict: "revise",
				Result: process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationWindowGone}}
			appendRunHistory(after, run, "agent1", "step2", 1)
			require.NoError(t, persistTransition(f.h.cfg, f.rec, after))
			frozen := f.rec.Transition.GraphState.Clone()
			after.GraphState.LoopCounts["review-loop"] = 99
			assert.Equal(t, 3, f.rec.Transition.GraphState.LoopCounts["review-loop"], "the journal owns a deep clone")
			require.NoError(t, after.SetField("graph_state", frozen.Clone()))
			require.NoError(t, after.SetField("invocation_id", ""))
			if alreadyCommitted {
				f.tkt = after
				f.write(t)
				assert.True(t, committedExecutionMatches(after, f.rec))
				changed := after.Clone()
				changed.GraphState.LoopCounts["review-loop"]++
				assert.False(t, committedExecutionMatches(changed, f.rec), "all graph state, not just identity, must match")
			} else {
				require.NoError(t, os.Chmod(f.path, 0o444))
				assert.Equal(t, ticket.StatusInProgress, f.reconcile(t).Status)
				assert.Equal(t, 1, f.d.sem.used, "failed replay retains its reservation and journal")
				assert.FileExists(t, executionPath(f.h.cfg, f.tkt.ID))
				require.NoError(t, os.Chmod(f.path, 0o644))
			}
			got := f.reconcile(t)
			assert.Equal(t, ticket.StatusTodo, got.Status)
			assert.Equal(t, frozen, got.GraphState)
			assert.Empty(t, got.InvocationID)
			require.Len(t, got.History, 1)
			assert.Equal(t, f.rec.Invocation.WorkflowExecutionID, got.History[0].WorkflowExecutionID)
			assert.Equal(t, f.rec.Invocation.NodeVisitID, got.History[0].NodeVisitID)
			assert.Equal(t, f.rec.Invocation.DefinitionFingerprint, got.History[0].DefinitionFingerprint)
			assert.Equal(t, "step1", got.History[0].Template)
			assert.NoFileExists(t, executionPath(f.h.cfg, got.ID))
			assert.Zero(t, f.d.sem.used)
			before, err := os.ReadFile(f.path)
			require.NoError(t, err)
			f.reconcile(t)
			data, err := os.ReadFile(f.path)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(data), "reconciliation must not evaluate the loop again")
		})
	}
}

func TestWorkflowHandoffJournalReplay(t *testing.T) {
	for _, mode := range []string{"deleted", "replaced", "only visit log", "stale invocation", "failed stage_end"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkflowRecoveryFixture(t)
			graph := &config.WorkflowGraph{Version: 2, Entry: f.tkt.Stage, Nodes: []config.WorkflowNode{
				{ID: f.tkt.Stage, Type: "check"},
				{ID: "repair", Type: "agent", Agent: "agent1", Stage: "step1", Handoff: config.WorkflowHandoffPrevious},
				{ID: "stop", Type: "end", Status: "paused"},
			}, Edges: []config.WorkflowEdge{
				{From: config.WorkflowPort{Node: f.tkt.Stage, Port: "fail"}, To: "repair"},
				{From: config.WorkflowPort{Node: "repair", Port: "complete"}, To: "stop"},
			}}
			f.h.cfg.Agents["agent1"] = config.Agent{Binary: "claude"}
			f.h.cfg.Pipelines[f.tkt.Pipeline] = config.PipelineDefinition{Graph: graph}
			if mode == "failed stage_end" {
				f.h.cfg.Hooks = config.Hooks{config.HookStageEnd: {{Name: "fail finalization", Run: "exit 7", OnFailure: "pause"}}}
			}
			fingerprint, err := workflowFingerprint(f.h.cfg, f.tkt, graph)
			require.NoError(t, err)
			state := f.tkt.GraphState.Clone()
			state.DefinitionFingerprint = fingerprint
			state.VisitID = fmt.Sprintf("%s.%d", state.ExecutionID, state.Visit)
			state.LoopCounts = nil
			require.NoError(t, f.tkt.SetField("graph_state", state))
			f.rec.GraphBefore = state.Clone()
			f.rec.NodeKind, f.rec.Template = "check", ""
			f.rec.Invocation.NodeVisitID = state.VisitID
			f.rec.Invocation.DefinitionFingerprint = fingerprint
			f.rec.Invocation.Verdicts = nil
			f.write(t)
			f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
			path := graphLogPath(f.h.cfg, f.tkt)
			if mode != "only visit log" {
				require.NoError(t, os.WriteFile(path, []byte("original check diagnostic"), 0o600))
			}
			fallback := session.GraphLogPath(f.h.logsDir, f.tkt.ID, f.tkt.Stage, state.VisitID)
			require.NoError(t, os.WriteFile(fallback, []byte("output of another attempt"), 0o600))
			snapshot := f.tkt.Clone()
			switch mode {
			case "stale invocation":
				require.NoError(t, f.tkt.SetField("invocation_id", "replacement-invocation"))
				f.write(t)
			case "failed stage_end":
			default:
				// Let finalization persist the transition, but block its ticket save.
				require.NoError(t, os.Chmod(f.path, 0o444))
				t.Cleanup(func() { require.NoError(t, os.Chmod(f.path, 0o644)) })
			}
			ctx := context.WithValue(context.Background(), workflowExecutionKey{}, f.rec)
			p := spawnAgentParams{cfg: f.h.cfg, stageName: snapshot.Stage, ticketID: snapshot.ID, filePath: f.path, log: f.d.log, wtPath: f.h.repoDir}
			now := time.Now()
			run := agentRun{Execution: f.rec, Outcome: "failed", Result: process.Result{ExitCode: 1, StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}}
			f.d.finishGraphTicket(ctx, ctx, f.h.cfg, f.d.log, snapshot, f.path, p, graph.Nodes[0], run, mode == "failed stage_end")
			before := f.h.readTask(resultTicketID + ".md")
			require.Nil(t, before.GraphState.Handoff)
			if mode == "stale invocation" {
				require.Equal(t, "replacement-invocation", before.InvocationID)
				require.Nil(t, f.rec.Transition, "the stale claim cannot journal evidence")
				return
			}
			if mode == "failed stage_end" {
				require.Equal(t, snapshot.Stage, before.Stage)
				require.Equal(t, ticket.StatusPaused, before.Status)
				require.Contains(t, before.LastError, "exited with code 7")
				return
			}
			require.Equal(t, ticket.StatusInProgress, before.Status)
			journal, err := loadExecution(f.h.cfg, f.tkt.ID)
			require.NoError(t, err)
			require.NotNil(t, journal.Transition)
			frozen := journal.Transition.GraphState.Handoff
			require.NotNil(t, frozen)
			require.Equal(t, path, frozen.Check.LogPath)
			require.Equal(t, 1, frozen.Check.ExitCode)
			require.Equal(t, snapshot.InvocationID, frozen.InvocationID)
			require.Equal(t, state.VisitID, frozen.VisitID)
			if mode == "only visit log" {
				require.False(t, frozen.Check.OutputAvailable)
				require.Empty(t, frozen.Check.Output)
			} else {
				require.True(t, frozen.Check.OutputAvailable)
				require.Equal(t, "original check diagnostic", frozen.Check.Output)
			}
			if mode == "deleted" {
				require.NoError(t, os.Remove(path))
			} else {
				require.NoError(t, os.WriteFile(path, []byte("late changed output"), 0o600))
			}
			require.NoError(t, os.Chmod(f.path, 0o644))
			// The fresh daemon must use the journal without rereading the changed or deleted capture.
			d := f.h.newDaemon(f.h.cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				require.Equal(t, frozen.DestinationVisitID, p.Env[session.NodeVisitIDEnvVar])
				args := strings.Join(p.Args, "\n")
				if mode == "only visit log" {
					require.Contains(t, args, "Output unavailable.")
				} else {
					require.Contains(t, args, `Output excerpt: "original check diagnostic"`)
				}
				require.NotContains(t, args, "late changed output")
				require.NotContains(t, args, "output of another attempt")
				result := run.Result
				result.ExitCode = 0
				return result, publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "repair complete"})
			}))
			require.NoError(t, d.initialScan(f.h.tasksDir))
			got := f.h.readTask(resultTicketID + ".md")
			require.Equal(t, ticket.StatusTodo, got.Status)
			require.Equal(t, "repair", got.Stage)
			require.Equal(t, got.GraphState.VisitID, frozen.DestinationVisitID)
			require.Equal(t, frozen, got.GraphState.Handoff)
			d.runTicket(context.Background(), got.ID)
			finished := f.h.readTask(resultTicketID + ".md")
			require.Equal(t, "stop", finished.Stage)
			require.Nil(t, finished.GraphState.Handoff)
		})
	}
}

func TestWorkflowExecutionIdentity(t *testing.T) {
	f := newWorkflowRecoveryFixture(t)
	assert.True(t, executionMatches(f.tkt, f.rec))
	for _, change := range []func(*ticket.GraphState){
		func(s *ticket.GraphState) { s.ExecutionID = "other-execution" },
		func(s *ticket.GraphState) { s.VisitID = "other-visit" },
		func(s *ticket.GraphState) { s.DefinitionFingerprint = "other-definition" },
		func(s *ticket.GraphState) { s.Revision++ },
	} {
		changed := f.tkt.Clone()
		change(changed.GraphState)
		assert.False(t, executionMatches(changed, f.rec))
		assert.False(t, executionLifecycleMatches(changed, f.rec))
	}
}

func TestWorkflowHookJournalAndWorktreeFailure(t *testing.T) {
	f := newWorkflowRecoveryFixture(t)
	f.rec.Phase = "bound"
	require.NoError(t, saveExecution(f.h.cfg, f.rec))
	f.h.cfg.Hooks = config.Hooks{config.HookWorktreeCreated: {{Name: "prepare", Run: fmt.Sprintf(
		`grep -q '"hook_termination":"pending"' %q && exit 7`, executionPath(f.h.cfg, f.tkt.ID)), OnFailure: "pause"}}}
	require.NoError(t, os.MkdirAll(f.h.wtDir, 0o755))
	marker := filepath.Join(f.h.wtDir, "keep-worktree")
	require.NoError(t, os.WriteFile(marker, []byte("do not remove"), 0o600))
	ctx := context.WithValue(context.Background(), ordinaryReservationKey{}, &atomic.Bool{})
	ctx = context.WithValue(ctx, workflowExecutionKey{}, f.rec)
	ok := f.d.runWorktreeCreatedHooks(ctx, f.h.cfg, f.d.log, f.tkt, f.path, hook.Context{
		TicketID: f.tkt.ID, TicketFile: f.path, RepoPath: f.h.repoDir, Worktree: f.h.wtDir,
	}, true)
	assert.False(t, ok)
	assert.FileExists(t, marker, "graph hook failure must not remove or recreate its worktree")
	assert.True(t, worktreeUnprepared(f.h.cfg, f.tkt.ID, f.h.wtDir))
	got := f.h.readTask(resultTicketID + ".md")
	assert.Equal(t, ticket.StatusPaused, got.Status)
	assert.Contains(t, got.LastError, "exited with code 7", "the hook must observe its pending journal before running")
	rec, err := loadExecution(f.h.cfg, f.tkt.ID)
	require.NoError(t, err)
	assert.Equal(t, "confirmed", rec.HookTermination, "a nonzero exit still confirms hook shutdown")
	assert.False(t, ordinaryReservationRetained(ctx))
}
