package daemon

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestWorkflowRetryAndRestartRetainedLiveRun(t *testing.T) {
	for _, control := range []struct {
		name string
		run  func(*Daemon, string) error
	}{{"retry", (*Daemon).RetryTicket}, {"restart", (*Daemon).WorkflowRestart}} {
		for _, tc := range []struct {
			mode      string
			canResume bool
		}{
			{mode: "stopped", canResume: true},
			{mode: "not started", canResume: true},
			{mode: "matching stopped launch", canResume: true},
			{mode: "different invocation launch"},
			{mode: "unknown stop"},
			{mode: "unfinished hook"},
			{mode: "active"},
			{mode: "finishing"},
			{mode: "reviewing"},
			{mode: "stale execution"},
			{mode: "stale revision"},
			{mode: "renamed instance with stopped runner", canResume: true},
			{mode: "renamed instance with stopped launch", canResume: true},
			{mode: "renamed instance before acknowledgement save", canResume: true},
			{mode: "renamed instance after acknowledgement save", canResume: true},
			{mode: "renamed instance with wrong launch"},
			{mode: "renamed instance with unfinished hook"},
			{mode: "foreign claim with local journal"},
		} {
			t.Run(control.name+"/"+tc.mode, func(t *testing.T) {
				f := workflowActionFixture(t)
				f.d.reserveRecoveredExecutionLocked(f.tkt)
				f.d.liveRuns[f.tkt.ID] = liveRun{stage: f.tkt.Stage, params: RunnerParams{Env: f.rec.Invocation.Env()}}
				f.rec.RunnerTermination = process.TerminationProcessGroupGone
				switch tc.mode {
				case "not started":
					f.rec.RunnerTermination = process.TerminationNotStarted
				case "matching stopped launch", "different invocation launch":
					f.rec.RunnerTermination = process.TerminationUnknown
					f.d.journalRunner = true
					invocation := f.rec.Invocation.ID
					if tc.mode == "different invocation launch" {
						invocation = "older-invocation"
					}
					launches, err := f.d.ticketLaunchJournal()
					require.NoError(t, err)
					require.NoError(t, launches.Replace(nil, launchjournal.Record{TicketID: f.tkt.ID, Instance: f.d.instanceName,
						Generation: "interrupted-launch", State: launchjournal.Stopped, Invocation: invocation, Started: executionOf(f.tkt).started}))
				case "unknown stop":
					f.rec.RunnerTermination = process.TerminationUnknown
				case "unfinished hook":
					f.rec.HookTermination = "pending"
				case "active":
					delete(f.d.recoveredReservations, f.tkt.ID)
				case "finishing":
					r := f.d.recoveredReservations[f.tkt.ID]
					r.finishing = true
					f.d.recoveredReservations[f.tkt.ID] = r
				case "reviewing":
					f.d.plannotator[f.tkt.ID] = func() {}
				case "stale execution":
					// The ticket still has the same invocation ID, but the journal is for a different workflow execution.
					state := f.tkt.GraphState.Clone()
					state.ExecutionID = "replacement-execution"
					state.VisitID = state.ExecutionID + ".4"
					require.NoError(t, f.tkt.SetField("graph_state", state))
					f.write(t)
				case "stale revision":
					f.rec.GraphBefore.Revision--
				case "foreign claim with local journal":
					require.NoError(t, f.tkt.SetField("claimed_by", "other-machine"))
					f.write(t)
				case "renamed instance with stopped runner", "renamed instance with stopped launch", "renamed instance with wrong launch",
					"renamed instance with unfinished hook", "renamed instance before acknowledgement save", "renamed instance after acknowledgement save":
					f.rec.Instance = "previous-name"
					require.NoError(t, f.tkt.SetField("claimed_by", f.rec.Instance))
					switch tc.mode {
					case "renamed instance with stopped launch", "renamed instance with wrong launch":
						f.rec.RunnerTermination = process.TerminationUnknown
						f.d.journalRunner = true
						launches, err := f.d.ticketLaunchJournal()
						require.NoError(t, err)
						r := launchjournal.Record{TicketID: f.tkt.ID, Instance: f.rec.Instance, Generation: "former-launch",
							State: launchjournal.Stopped, Invocation: f.rec.Invocation.ID, Started: executionOf(f.tkt).started}
						if tc.mode == "renamed instance with wrong launch" {
							r.Invocation = "other-invocation"
						}
						require.NoError(t, launches.Replace(nil, r))
					case "renamed instance with unfinished hook":
						f.rec.HookTermination = "pending"
					case "renamed instance before acknowledgement save", "renamed instance after acknowledgement save":
						f.rec.Phase = "acknowledged"
						f.rec.RecoveryState = f.tkt.GraphState.Clone()
						f.rec.RecoveryState.Revision++
						if tc.mode == "renamed instance after acknowledgement save" {
							require.NoError(t, f.d.installRecoveryAcknowledgement(f.tkt, f.rec))
						}
					}
					f.write(t)
				}
				require.NoError(t, saveExecution(f.h.cfg, f.rec))
				before := f.h.readTask(f.tkt.ID + ".md")
				journalPath := executionPath(f.h.cfg, f.tkt.ID)
				journalBefore, err := os.ReadFile(journalPath)
				require.NoError(t, err)

				err = control.run(f.d, f.tkt.ID)
				got := f.h.readTask(f.tkt.ID + ".md")
				if !tc.canResume {
					require.ErrorIs(t, err, web.ErrInvalidState)
					assert.Equal(t, before, got)
					assert.Contains(t, f.d.liveRuns, f.tkt.ID)
					assert.Equal(t, 1, f.d.sem.used)
					assert.Empty(t, f.d.queuedIDs())
					journalAfter, err := os.ReadFile(journalPath)
					require.NoError(t, err)
					assert.Equal(t, journalBefore, journalAfter)
					return
				}
				require.NoError(t, err)
				assert.Equal(t, ticket.StatusTodo, got.Status)
				assert.Empty(t, got.InvocationID)
				if f.rec.Instance != f.d.instanceName {
					assert.Empty(t, got.ClaimedBy)
				}
				if control.name == "retry" {
					assert.Equal(t, before.GraphState.ExecutionID, got.GraphState.ExecutionID)
					assert.Equal(t, before.GraphState.VisitID, got.GraphState.VisitID)
					assert.Equal(t, before.GraphState.LoopCounts, got.GraphState.LoopCounts)
				} else {
					assert.NotEqual(t, before.GraphState.ExecutionID, got.GraphState.ExecutionID)
				}
				assert.Empty(t, f.d.liveRuns)
				assert.Empty(t, f.d.running)
				assert.Empty(t, f.d.runningBranches)
				assert.Empty(t, f.d.recoveredReservations)
				assert.Zero(t, f.d.sem.used)
				assert.Equal(t, []string{got.ID}, f.d.queuedIDs())
				require.NoFileExists(t, journalPath)
			})
		}
	}
}

func TestWorkflowUncertainAgentBlocksRetryAndRestart(t *testing.T) {
	h := newHarness(t)
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
		Version: 2, Entry: "work", Nodes: []config.WorkflowNode{
			{ID: "work", Type: "agent", Stage: "step1", Agent: "agent1"},
			{ID: "accept", Type: "end", Status: "human_review"},
			{ID: "stop", Type: "end", Status: "paused"},
		}, Edges: []config.WorkflowEdge{
			{From: config.WorkflowPort{Node: "work", Port: "complete"}, To: "accept"},
			{From: config.WorkflowPort{Node: "work", Port: "failed"}, To: "stop"},
			{From: config.WorkflowPort{Node: "work", Port: "blocked"}, To: "accept"},
		},
	}}
	calls := 0
	d := h.newDaemon(h.cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		calls++
		_, err := session.PublishResult(p.Env[session.ResultFileEnvVar], session.Result{Outcome: "blocked", Summary: "need evidence", NextStep: "inspect the run"}, session.GraphResultVersion)
		require.NoError(t, err)
		now := time.Now()
		return process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationUnknown}, process.ErrTerminationUncertain
	}))
	path := h.writeTicket("tst-uncertain.md", h.taskMD("tst-uncertain", "todo", "graph"))
	d.installTicketLocked("tst-uncertain", newTicketState(h.readTask("tst-uncertain.md"), path))
	d.runTicket(context.Background(), "tst-uncertain")
	before := h.readTask("tst-uncertain.md")
	require.Equal(t, ticket.StatusPaused, before.Status)
	require.Equal(t, "work", before.Stage)
	require.Empty(t, before.GraphState.Transitions)
	require.Contains(t, d.liveRuns, before.ID)
	require.Contains(t, d.recoveredReservations, before.ID)
	require.Equal(t, 1, d.sem.used)
	require.ErrorIs(t, d.RetryTicket(before.ID), web.ErrInvalidState)
	require.ErrorIs(t, d.WorkflowRestart(before.ID), web.ErrInvalidState)
	assert.Equal(t, before, h.readTask("tst-uncertain.md"))
	assert.Contains(t, d.liveRuns, before.ID)
	assert.Contains(t, d.recoveredReservations, before.ID)
	assert.Equal(t, 1, d.sem.used)
	assert.Empty(t, d.queuedIDs())
	assert.Equal(t, 1, calls)
	rec, err := loadExecution(h.cfg, before.ID)
	require.NoError(t, err)
	assert.Equal(t, before.InvocationID, rec.Invocation.ID)
	assert.Equal(t, process.TerminationUnknown, rec.RunnerTermination)
	assert.Equal(t, "recovery_required", rec.Phase)
}

func workflowPendingRecoveryFixture(t *testing.T, hookTermination string) *resultFixture {
	t.Helper()
	f := workflowActionFixture(t)
	started := time.Date(2026, time.January, 1, 1, 0, 0, 0, time.UTC)
	run := agentRun{Execution: f.rec, Outcome: "complete", Model: "test-model", Effort: "high",
		FinalMessage: "node completed", SessionKind: "pi", SessionRef: "sessions/node.jsonl",
		Result: process.Result{StartedAt: started, ExitedAt: started.Add(time.Minute), Termination: process.TerminationProcessGroupGone}}
	require.NoError(t, f.d.beginFinalization(f.h.cfg, f.rec, run))
	f.rec.HookTermination = hookTermination
	require.NoError(t, saveExecution(f.h.cfg, f.rec))
	return f
}

func assertWorkflowRecoveryHistory(t *testing.T, f *resultFixture, got *ticket.Ticket) {
	t.Helper()
	require.Len(t, got.History, 1)
	want := *f.rec.PendingHistory
	want.RunOutcome = ticket.RunOutcomeFailed
	want.OutcomeReason = got.History[0].OutcomeReason
	assert.NotEmpty(t, want.OutcomeReason)
	assert.Equal(t, want, got.History[0])
	assert.Equal(t, f.rec.GraphBefore.ExecutionID, got.History[0].WorkflowExecutionID)
	assert.Equal(t, f.rec.GraphBefore.VisitID, got.History[0].NodeVisitID)
	assert.Greater(t, stageRunIndex(got, got.History[0].Stage), got.History[0].Run)
	assert.Empty(t, got.GraphState.Transitions)
}

func TestWorkflowRetryPreservesPendingHistory(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending only", true: "already recorded"}[existing], func(t *testing.T) {
			f := workflowPendingRecoveryFixture(t, "confirmed")
			if existing {
				h := *f.rec.PendingHistory
				h.RunOutcome, h.OutcomeReason = ticket.RunOutcomeFailed, "interrupted during stage_end"
				require.NoError(t, f.tkt.SetField("history", []ticket.HistoryEntry{h}))
				f.write(t)
			}
			before := f.reconcile(t)
			require.Equal(t, ticket.StatusPaused, before.Status)
			require.NoError(t, f.d.RetryTicket(before.ID))
			got := f.h.readTask(before.ID + ".md")
			assert.Equal(t, ticket.StatusTodo, got.Status)
			assert.Empty(t, got.InvocationID)
			assertWorkflowRecoveryHistory(t, f, got)
			if existing {
				assert.Equal(t, before.History, got.History)
			}
			assert.Zero(t, f.d.sem.used)
			require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
		})
	}
}

func TestWorkflowAcknowledgementReplayPreservesPendingHistory(t *testing.T) {
	for _, point := range []string{"before ticket save", "after ticket save", "saved without history", "operator move without history"} {
		t.Run(point, func(t *testing.T) {
			// Old daemons could save an acknowledgement without hook stop proof.
			f := workflowPendingRecoveryFixture(t, "pending")
			f.rec.Phase = "acknowledged"
			f.rec.RecoveryState = f.tkt.GraphState.Clone()
			f.rec.RecoveryState.Revision++
			if point != "before ticket save" {
				require.NoError(t, f.d.installRecoveryAcknowledgement(f.tkt, f.rec))
				require.NoError(t, f.tkt.SetField("last_error", "workflow recovery acknowledged; retry the node or restart the workflow explicitly"))
				if point != "after ticket save" {
					require.NoError(t, f.tkt.SetField("history", []ticket.HistoryEntry{}))
				}
				if point == "operator move without history" {
					require.NoError(t, f.tkt.SetField("status", "open"))
				}
				f.write(t)
			}
			require.NoError(t, saveExecution(f.h.cfg, f.rec))
			f.d.reserveRecoveredExecutionLocked(f.tkt)
			if point != "after ticket save" {
				before := f.h.readTask(f.tkt.ID + ".md")
				require.NoError(t, os.Chmod(f.path, 0o444))
				assert.Equal(t, before, f.reconcile(t))
				assert.Equal(t, executionOf(before), executionOf(f.tkt))
				assert.Equal(t, before.GraphState, f.tkt.GraphState)
				assert.Equal(t, before.History, f.tkt.History)
				assert.Equal(t, 1, f.d.sem.used)
				require.FileExists(t, executionPath(f.h.cfg, f.tkt.ID))
				require.NoError(t, os.Chmod(f.path, 0o644))
			}
			got := f.reconcile(t)
			assertWorkflowRecoveryHistory(t, f, got)
			assert.Equal(t, f.rec.RecoveryState, got.GraphState)
			if point == "operator move without history" {
				assert.Equal(t, ticket.StatusOpen, got.Status)
			}
			assert.Empty(t, got.InvocationID)
			assert.Zero(t, f.d.sem.used)
			require.NoFileExists(t, executionPath(f.h.cfg, got.ID))

			// A crash after the ticket write can leave the acknowledgement journal behind.
			require.NoError(t, saveExecution(f.h.cfg, f.rec))
			f.d.reserveRecoveredExecutionLocked(got)
			again := f.reconcile(t)
			assert.Equal(t, got, again)
			require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
		})
	}
}
