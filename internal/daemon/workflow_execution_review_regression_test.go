package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestWorkflowContinuationRecoveryRetry(t *testing.T) {
	for _, kind := range []string{"timer", "check"} {
		for _, pause := range []bool{false, true} {
			for _, reboot := range []string{"none", "before retry", "after retry", "shutdown"} {
				if pause && reboot == "shutdown" {
					continue
				}
				t.Run(fmt.Sprintf("%s/pause-%t/reboot-%s", kind, pause, reboot), func(t *testing.T) {
					h, d, clock, path := newWorkflowWaitTestFixture(t, kind)
					summary := func(context.Context, FinalSummaryParams) (string, error) { return "recovered workflow", nil }
					d.finalSummarySpawner = summary
					parked := h.readTask("tst-wait.md")
					if kind == "timer" {
						clock.Advance(time.Hour)
						d.reconcileWorkflowWaits(context.Background())
					} else {
						d.runner = func(context.Context, RunnerParams) (process.Result, error) {
							return workflowWaitTestResult(clock, 0), nil
						}
						require.True(t, d.runWorkflowProbe(context.Background(), &workflowProbeJob{snapshot: parked, path: path}))
					}
					ready := h.readTask("tst-wait.md")
					require.Equal(t, ticket.StatusTodo, ready.Status)
					require.True(t, ready.GraphState.Continuation)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					d.runner = func(context.Context, RunnerParams) (process.Result, error) {
						bound, err := loadExecution(h.cfg, ready.ID)
						require.NoError(t, err)
						require.True(t, bound.Continuation, "an intentional wake is not a failure retry")
						active := h.readTask("tst-wait.md")
						require.False(t, active.GraphState.Continuation, "binding consumes pending admission intent")
						require.False(t, bound.GraphBefore.Continuation)
						require.Zero(t, app.BuildView(h.cfg, active, true).GraphExecution.Attempt)
						if pause {
							require.NoError(t, d.PauseTicket(ready.ID))
						}
						if reboot == "shutdown" {
							cancel()
						}
						result := workflowWaitTestResult(clock, 0)
						result.Interruption = context.Canceled
						return result, nil
					}
					d.runTicket(ctx, ready.ID)
					interrupted := h.readTask("tst-wait.md")
					if reboot == "shutdown" {
						require.True(t, interrupted.IsRunning())
					} else {
						require.Equal(t, ticket.StatusPaused, interrupted.Status)
					}
					require.NotEmpty(t, interrupted.InvocationID)
					rec, err := loadExecution(h.cfg, ready.ID)
					require.NoError(t, err)
					require.Equal(t, process.TerminationProcessGroupGone, rec.RunnerTermination)
					if pause {
						require.Equal(t, rec.GraphBefore.Revision, interrupted.GraphState.Revision, "Pause must preserve the bound invocation's revision")
						require.NoError(t, d.PauseTicket(ready.ID), "repeated Pause must not invalidate a stopped invocation either")
						require.Equal(t, interrupted.GraphState.Revision, h.readTask("tst-wait.md").GraphState.Revision)
					}
					if reboot == "before retry" || reboot == "shutdown" {
						d = h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithFinalSummarySpawner(summary))
						require.NoError(t, d.initialScan(h.tasksDir))
					}
					if reboot != "shutdown" {
						require.Equal(t, rec.Invocation.ID, h.readTask("tst-wait.md").InvocationID)
						require.NoError(t, d.RetryTicket(ready.ID))
					}
					retried := h.readTask("tst-wait.md")
					require.Equal(t, ticket.StatusTodo, retried.Status, "Retry must resume the ready continuation, not park it forever")
					require.Empty(t, retried.InvocationID)
					require.NoFileExists(t, executionPath(h.cfg, ready.ID))
					require.True(t, retried.GraphState.Continuation, "Retry restores ready-wait admission, not invocation provenance")
					require.False(t, retried.GraphState.Wait.Disarmed)
					require.Equal(t, ready.GraphState.Wait.ID, retried.GraphState.Wait.ID)
					require.Equal(t, ready.GraphState.Wait.Deadline, retried.GraphState.Wait.Deadline)
					require.Equal(t, ready.GraphState.Wait.Until, retried.GraphState.Wait.Until)
					require.Equal(t, ready.GraphState.Wake, retried.GraphState.Wake)
					require.Len(t, retried.History, len(ready.History)+1)
					require.Equal(t, ready.History, retried.History[:len(ready.History)])
					previous := retried.History[len(retried.History)-1]
					require.Equal(t, rec.Invocation.ID, previous.InvocationID)
					require.True(t, previous.Continuation, "the interrupted invocation was still an intentional wake")
					require.Equal(t, ticket.RunOutcomeFailed, previous.RunOutcome)
					if pause {
						require.Nil(t, rec.PendingHistory, "operator cancellation exercises recovery without pending result evidence")
						require.Equal(t, -1, previous.ExitCode, "recovery must not invent a successful exit")
					}
					if reboot == "after retry" {
						d = h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithFinalSummarySpawner(summary))
						require.NoError(t, d.initialScan(h.tasksDir))
						require.Equal(t, retried, h.readTask("tst-wait.md"))
					}
					require.Zero(t, d.sem.used)
					for _, detail := range []bool{false, true} {
						queued := app.BuildView(h.cfg, retried, detail)
						assert.False(t, queued.GraphExecution.Continuation)
						assert.Equal(t, 1, queued.GraphExecution.Attempt, "the queued retry must display attempt 2")
					}
					d.runner = func(_ context.Context, p RunnerParams) (process.Result, error) {
						bound, err := loadExecution(h.cfg, ready.ID)
						require.NoError(t, err)
						assert.False(t, bound.Continuation, "Retry is a failure retry, not another intentional wake")
						current := h.readTask("tst-wait.md")
						require.False(t, current.GraphState.Continuation)
						for _, detail := range []bool{false, true} {
							active := app.BuildView(h.cfg, current, detail)
							assert.False(t, active.GraphExecution.Continuation)
							assert.Equal(t, 1, active.GraphExecution.Attempt, "the running retry must display attempt 2 (projection is zero-based)")
						}
						return workflowWaitTestResult(clock, 0), publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "resumed after recovery"})
					}
					d.runTicket(context.Background(), ready.ID)
					got := h.readTask("tst-wait.md")
					require.Equal(t, ticket.StatusHumanReview, got.Status)
					require.Equal(t, ready.GraphState.ExecutionID, got.GraphState.ExecutionID)
					require.Len(t, got.History, len(retried.History)+1)
					require.Equal(t, retried.History, got.History[:len(retried.History)])
					last := got.History[len(got.History)-1]
					require.NotEqual(t, rec.Invocation.ID, last.InvocationID)
					require.Equal(t, ready.GraphState.VisitID, last.NodeVisitID)
					require.Equal(t, ready.GraphState.Wake, last.Wake)
					assert.False(t, last.Continuation, "the retry history must consume a new attempt")
					view := app.BuildView(h.cfg, got, true)
					assert.Equal(t, 2, view.History[len(view.History)-1].VisitAttempt)
					assert.Equal(t, 1, view.History[len(view.History)-2].VisitAttempt, "the interrupted wake must not itself consume a retry")
					require.NoFileExists(t, executionPath(h.cfg, ready.ID))
				})
			}
		}
	}
}

func TestWorkflowContinuationPauseInterruptedBinding(t *testing.T) {
	for _, kind := range []string{"timer", "check"} {
		t.Run(kind, func(t *testing.T) {
			h, d, clock, path := newWorkflowWaitTestFixture(t, kind)
			parked := h.readTask("tst-wait.md")
			ready, err := d.patchWorkflowWait(parked, path, func(current *ticket.Ticket) error {
				return wakeWorkflowAgent(current, "ready")
			})
			require.NoError(t, err)
			require.NoError(t, d.initializeWorkflow(h.cfg, ready, h.cfg.Pipelines[ready.Pipeline].Graph))
			require.NoError(t, ready.SetField("status", string(ticket.StatusInProgress)))
			saveWorkflowWaitTestTicket(t, path, ready)
			d.installTicketLocked(ready.ID, newTicketState(ready.Clone(), path))
			beforeBinding := ready.Clone()
			params := RunnerParams{}
			rec, err := d.bindExecution(ready, spawnAgentParams{cfg: h.cfg, ticketID: ready.ID, filePath: path,
				stageName: ready.Stage, agentName: "agent1", graphState: ready.GraphState.Clone()}, &params, "")
			require.NoError(t, err)
			// Only binding ran; no runner was dispatched. Persist that proof and simulate
			// a crash with the bound journal on disk but no ticket invocation binding.
			require.Equal(t, "bound", rec.Phase)
			rec.RunnerTermination = process.TerminationNotStarted
			require.NoError(t, saveExecution(h.cfg, rec))
			saveWorkflowWaitTestTicket(t, path, beforeBinding)
			d.installTicketLocked(ready.ID, newTicketState(beforeBinding.Clone(), path))
			require.NoError(t, d.PauseTicket(ready.ID))
			paused := h.readTask("tst-wait.md")
			require.Empty(t, paused.InvocationID)
			require.Equal(t, rec.GraphBefore.Revision, paused.GraphState.Revision, "Pause must not invalidate an interrupted binding's journal")
			d = h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
			require.NoError(t, d.initialScan(h.tasksDir))
			current := h.readTask("tst-wait.md")
			require.Equal(t, rec.Invocation.ID, current.InvocationID)
			require.NoError(t, d.RetryTicket(current.ID))
			got := h.readTask("tst-wait.md")
			require.Equal(t, ticket.StatusTodo, got.Status)
			require.Empty(t, got.InvocationID)
			require.Equal(t, beforeBinding.GraphState.Wait, got.GraphState.Wait)
			require.Equal(t, beforeBinding.GraphState.Wake, got.GraphState.Wake)
			require.NoFileExists(t, executionPath(h.cfg, got.ID))
		})
	}
}

func TestWorkflowParkedPauseWithRetiringInvocationJournal(t *testing.T) {
	h := newHarness(t)
	cfg := workflowWaitTestConfig(t, h)
	clock := newWorkflowWaitTestClock()
	var rec *executionRecord
	d := h.newDaemon(cfg, WithWorkflowWaitClock(clock), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		var err error
		rec, err = loadExecution(cfg, p.TicketID)
		require.NoError(t, err)
		return workflowWaitTestResult(clock, 0), publishWorkflowWaitTestResult(p, session.Result{Outcome: "waiting", Summary: "parked", NextStep: "continue", Wait: &session.WaitRequest{Kind: "timer", Until: clock.Now().Add(time.Hour)}})
	}))
	path := h.writeTicket("tst-wait.md", h.taskMD("tst-wait", "todo", "wait-graph"))
	d.installTicketLocked("tst-wait", newTicketState(h.readTask("tst-wait.md"), path))
	d.runTicket(context.Background(), "tst-wait")
	parked := h.readTask("tst-wait.md")
	require.Empty(t, parked.InvocationID)
	require.NotNil(t, parked.GraphState.Wait)
	rec.Phase = "transition"
	rec.Transition = &executionTransition{Status: parked.Status, Stage: parked.Stage, Attempt: parked.Attempt,
		GraphState: parked.GraphState.Clone(), History: parked.History[len(parked.History)-1]}
	// A committed suspension can still have its predecessor's journal awaiting retirement.
	require.NoError(t, saveExecution(cfg, rec))
	require.NoError(t, d.PauseTicket(parked.ID))
	got := h.readTask("tst-wait.md")
	require.True(t, got.GraphState.Wait.Disarmed, "a predecessor journal must not suppress disarming the new wait")
	require.Equal(t, parked.GraphState.Revision+1, got.GraphState.Revision)
	require.Equal(t, parked.GraphState.Wait.Until, got.GraphState.Wait.Until)
}

func TestWorkflowProbePauseAfterFinalRead(t *testing.T) {
	for _, tc := range []struct {
		name      string
		exit      int
		uncertain bool
		cancel    bool
	}{
		{name: "ready"},
		{name: "not ready", exit: 1},
		{name: "uncertain", uncertain: true},
		{name: "cancelled", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, d, clock, path := newWorkflowWaitTestFixture(t, "check")
			before := h.readTask("tst-wait.md")
			active, journal := saveLaunchedWorkflowProbeFixture(t, d, before, path)
			journal.Result = &workflowProbeResult{ExitCode: tc.exit, Stopped: !tc.uncertain, CompletedAt: clock.Now(), Output: "saved probe evidence"}
			journal.Phase = "stopped"
			require.NoError(t, saveWorkflowProbe(h.cfg, journal))
			snapshot := freshWorkflowProbeTicket(active, path)
			if tc.cancel {
				require.NoError(t, d.MoveTicket(before.ID, "cancelled"))
			} else {
				require.NoError(t, d.PauseTicket(before.ID))
			}
			paused := h.readTask("tst-wait.md")
			err := d.commitWorkflowProbeResult(snapshot, path, journal)
			if tc.cancel {
				require.ErrorIs(t, err, errExecutionChanged)
				require.Equal(t, paused.GraphState, h.readTask("tst-wait.md").GraphState, "a stale probe must not restore a cancelled wait")
				return
			}
			require.NoError(t, err, "Pause between the final read and patch must not strand a stopped probe")
			got := h.readTask("tst-wait.md")
			require.Equal(t, ticket.StatusPaused, got.Status)
			require.True(t, got.GraphState.Wait.Disarmed)
			require.Equal(t, "saved probe evidence", got.GraphState.Wait.Output)
			require.Equal(t, 1, got.GraphState.Wait.PollCount)
			require.Nil(t, got.GraphState.Wake)
			require.False(t, got.GraphState.Continuation)
			require.Equal(t, before.History, got.History)
			if tc.uncertain {
				require.Equal(t, "recovery_required", got.GraphState.Wait.Phase)
				d.recoverWorkflowProbes()
				require.ErrorIs(t, d.RetryTicket(got.ID), web.ErrInvalidState)
				require.ErrorIs(t, d.WorkflowRestart(got.ID), web.ErrInvalidState)
				require.Equal(t, got, h.readTask("tst-wait.md"))
				require.Equal(t, 1, d.sem.used)
				require.FileExists(t, workflowProbePath(h.cfg, got.ID))
				return
			}
			require.Equal(t, "pending", got.GraphState.Wait.Phase)
			require.Equal(t, clock.Now().Add(before.GraphState.Wait.Poll), got.GraphState.Wait.NextPoll)
			require.NoError(t, d.RetryTicket(got.ID))
			clock.Advance(5 * time.Minute)
			d.reconcileWorkflowWaits(context.Background())
			require.Len(t, d.workflowProbeJobs, 1, "the same daemon must be able to re-arm the wait")
		})
	}
}

func TestWorkflowUncertainProbeBlocksRetryAndRestart(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		for _, reboot := range []bool{false, true} {
			t.Run(fmt.Sprintf("cancelled-%t/reboot-%t", cancelled, reboot), func(t *testing.T) {
				h, d, clock, path := newWorkflowWaitTestFixture(t, "check")
				before := h.readTask("tst-wait.md")
				d.runner = func(context.Context, RunnerParams) (process.Result, error) {
					if cancelled {
						require.NoError(t, d.MoveTicket(before.ID, "cancelled"))
					}
					result := workflowWaitTestResult(clock, 0)
					result.Termination = process.TerminationUnknown
					return result, process.ErrTerminationUncertain
				}
				d.sem.used++
				require.False(t, d.runWorkflowProbe(context.Background(), &workflowProbeJob{snapshot: before, path: path}))
				if reboot {
					d = h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
					require.NoError(t, d.initialScan(h.tasksDir))
					d.recoverWorkflowProbes()
				}
				current := h.readTask("tst-wait.md")
				require.ErrorIs(t, d.RetryTicket(current.ID), web.ErrInvalidState)
				require.ErrorIs(t, d.WorkflowRestart(current.ID), web.ErrInvalidState)
				if cancelled {
					require.Equal(t, ticket.StatusCancelled, current.Status)
					require.Nil(t, current.GraphState.Wait)
				} else {
					require.Equal(t, ticket.StatusPaused, current.Status)
					require.Equal(t, "recovery_required", current.GraphState.Wait.Phase)
					require.True(t, current.GraphState.Wait.Disarmed)
					require.Equal(t, before.GraphState.Wait.ID, current.GraphState.Wait.ID)
					require.Equal(t, before.GraphState.Wait.Deadline, current.GraphState.Wait.Deadline)
				}
				require.Equal(t, current, h.readTask("tst-wait.md"))
				require.Equal(t, 1, d.sem.used)
				require.FileExists(t, workflowProbePath(h.cfg, current.ID))
				require.Empty(t, d.queuedIDs())
				require.Empty(t, d.workflowProbeJobs)
			})
		}
	}
}

func saveLaunchedWorkflowProbeFixture(t *testing.T, d *Daemon, before *ticket.Ticket, path string) (*ticket.Ticket, *workflowProbeJournal) {
	t.Helper()
	journal := &workflowProbeJournal{TicketID: before.ID, ExecutionID: before.GraphState.ExecutionID, WaitID: before.GraphState.Wait.ID,
		PollID: "interrupted-poll", Path: path, Repository: before.GraphState.Wait.Repository, Branch: before.Branch,
		RepoPath: before.Path, Fingerprint: before.GraphState.DefinitionFingerprint, Phase: "launched"}
	active, err := d.patchWorkflowWait(before, path, func(current *ticket.Ticket) error {
		current.GraphState.Wait.Phase, current.GraphState.Wait.PollID = "probing", journal.PollID
		journal.Active, journal.Revision = current.GraphState.Clone(), current.GraphState.Revision
		return saveWorkflowProbe(d.config(), journal)
	})
	require.NoError(t, err)
	return active, journal
}

func TestWorkflowProbeRetryAfterCrashChecksStopProof(t *testing.T) {
	for _, tc := range []struct {
		name          string
		stoppedResult bool
		startupReplay bool
		wrongPoll     bool
	}{
		{name: "stopped result", stoppedResult: true},
		{name: "startup replays stopped result", stoppedResult: true, startupReplay: true},
		{name: "matching stopped launch"},
		{name: "different poll", wrongPoll: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, d, clock, path := newWorkflowWaitTestFixture(t, "check")
			before := h.readTask("tst-wait.md")
			_, journal := saveLaunchedWorkflowProbeFixture(t, d, before, path)
			require.NoError(t, d.PauseTicket(before.ID))
			// Crash before applying the probe outcome. Only the probe result or
			// a tombstone for this poll can prove that starting another poll is safe.
			if tc.stoppedResult {
				journal.Result = &workflowProbeResult{ExitCode: 1, Stopped: true, CompletedAt: clock.Now(), Output: "durable probe evidence"}
				journal.Phase = "stopped"
				require.NoError(t, saveWorkflowProbe(h.cfg, journal))
			} else {
				launches, err := d.ticketLaunchJournal()
				require.NoError(t, err)
				pollID := journal.PollID
				if tc.wrongPoll {
					pollID = "older-poll"
				}
				require.NoError(t, launches.Replace(nil, launchjournal.Record{TicketID: before.ID, Instance: d.instanceName,
					Generation: "probe-launch", State: launchjournal.Stopped, Poll: pollID}))
			}
			d = h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
			require.NoError(t, d.initialScan(h.tasksDir))
			// Exercise startup replay separately from Retry using the saved result
			// as stop proof before a probe scan has run.
			if tc.startupReplay || !tc.stoppedResult {
				d.recoverWorkflowProbes()
			}
			current := h.readTask("tst-wait.md")
			if tc.startupReplay {
				w := current.GraphState.Wait
				require.Equal(t, "pending", w.Phase)
				require.True(t, w.Disarmed)
				require.Equal(t, journal.Result.Output, w.Output)
				require.Equal(t, before.GraphState.Wait.PollCount+1, w.PollCount)
				require.NoFileExists(t, workflowProbePath(h.cfg, current.ID))
			} else {
				require.FileExists(t, workflowProbePath(h.cfg, current.ID))
			}
			if tc.wrongPoll {
				require.ErrorIs(t, d.RetryTicket(current.ID), web.ErrInvalidState)
				require.ErrorIs(t, d.WorkflowRestart(current.ID), web.ErrInvalidState)
				require.Equal(t, current, h.readTask("tst-wait.md"))
				require.Equal(t, 1, d.sem.used)
				require.FileExists(t, workflowProbePath(h.cfg, current.ID))
				require.Empty(t, d.workflowProbeJobs)
				return
			}

			require.NoError(t, d.RetryTicket(current.ID))
			got := h.readTask("tst-wait.md")
			require.Equal(t, ticket.StatusPaused, got.Status, "only the scheduler can wake a re-armed wait")
			require.Equal(t, before.History, got.History)
			require.Equal(t, before.GraphState.ExecutionID, got.GraphState.ExecutionID)
			w := got.GraphState.Wait
			require.Equal(t, before.GraphState.Wait.ID, w.ID)
			require.Equal(t, before.GraphState.Wait.Deadline, w.Deadline)
			require.Equal(t, "pending", w.Phase)
			require.Empty(t, w.PollID)
			require.False(t, w.Disarmed)
			if tc.startupReplay {
				require.Equal(t, journal.Result.Output, w.Output)
				require.Equal(t, before.GraphState.Wait.PollCount+1, w.PollCount, "Retry must not apply the replayed poll twice")
			} else if !tc.stoppedResult {
				require.Equal(t, before.GraphState.Wait.PollCount, w.PollCount, "a tombstone is not a probe outcome")
			}
			require.Zero(t, d.sem.used)
			require.NoFileExists(t, workflowProbePath(h.cfg, got.ID))
			require.Empty(t, d.queuedIDs())
			clock.Advance(5 * time.Minute)
			d.reconcileWorkflowWaits(context.Background())
			require.Len(t, d.workflowProbeJobs, 1)
		})
	}
}
