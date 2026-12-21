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
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

func workflowWaitActionFixture(t *testing.T) *resultFixture {
	t.Helper()
	f := workflowActionFixture(t)
	require.NoError(t, os.Remove(executionPath(f.h.cfg, f.tkt.ID)))
	require.NoError(t, f.tkt.SetField("invocation_id", ""))
	state := f.tkt.GraphState.Clone()
	state.Version = 2
	state.Wait = &ticket.WorkflowWait{
		ID: "operator-wait", Kind: "timer", Phase: "pending", ExecutionID: state.ExecutionID,
		NodeID: f.tkt.Stage, VisitID: state.VisitID, InvocationID: f.rec.Invocation.ID,
		Until: time.Now().Add(time.Hour).UTC(), Deadline: time.Now().Add(2 * time.Hour).UTC(), Next: "continue",
	}
	require.NoError(t, f.tkt.SetField("graph_state", state))
	f.write(t)
	f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
	return f
}

func TestWorkflowWaitOperatorPauseRetry(t *testing.T) {
	f := workflowWaitActionFixture(t)
	before := f.h.readTask(f.tkt.ID + ".md")
	f.d.workflowWaitWake = make(chan struct{}, 1)
	cancelled := false
	f.d.workflowProbes = map[string]*workflowProbe{f.tkt.ID: {cancel: func() { cancelled = true }}}
	require.NoError(t, f.d.PauseTicket(f.tkt.ID))
	assert.True(t, cancelled)
	paused := f.h.readTask(f.tkt.ID + ".md")
	assert.True(t, paused.GraphState.Wait.Disarmed)
	assert.Equal(t, before.GraphState.Wait.Deadline, paused.GraphState.Wait.Deadline)
	require.ErrorIs(t, f.d.RetryTicket(f.tkt.ID), web.ErrInvalidState, "a stopped ticket can still have a live probe")
	delete(f.d.workflowProbes, f.tkt.ID)
	require.NoError(t, f.d.RetryTicket(f.tkt.ID))
	got := f.h.readTask(f.tkt.ID + ".md")
	assert.Equal(t, before.GraphState.Wait, got.GraphState.Wait)
	assert.Equal(t, ticket.StatusPaused, got.Status)
	assert.False(t, f.d.queued[f.tkt.ID])
	assert.Len(t, f.d.workflowWaitWake, 1)
}

func TestWorkflowWaitOperatorBypassRefused(t *testing.T) {
	for _, action := range []string{"run", "move todo", "move in_progress", "move open", "move done", "schedule", "delete"} {
		t.Run(action, func(t *testing.T) {
			f := workflowWaitActionFixture(t)
			before := f.h.readTask(f.tkt.ID + ".md")
			var err error
			switch action {
			case "run":
				err = f.d.RunTicket(f.tkt.ID)
			case "schedule":
				err = f.d.ScheduleTicket(f.tkt.ID, web.ScheduleTicketRequest{ScheduledAt: ticket.FormatSchedule(time.Now().Add(time.Hour))})
			case "delete":
				err = f.d.DeleteTicket(f.tkt.ID)
			default:
				err = f.d.MoveTicket(f.tkt.ID, action[len("move "):])
			}
			require.ErrorIs(t, err, web.ErrInvalidState)
			assert.Equal(t, before, f.h.readTask(f.tkt.ID+".md"))
			assert.False(t, f.d.queued[f.tkt.ID])
		})
	}
}

func checkDeploymentRetryRefusals(t *testing.T, d *Daemon, path string, parked *ticket.Ticket) {
	t.Helper()
	cfg := d.config()
	offline := app.New(d.config, store.NewDiskRepo(cfg.TicketsDir), app.NoopRuntime{})
	_, err := offline.Retry(parked.ID)
	require.ErrorIs(t, err, app.ErrInvalidState)
	_, err = offline.SetStatus(parked.ID, ticket.StatusOpen)
	require.ErrorIs(t, err, app.ErrInvalidState)
	require.ErrorIs(t, d.MoveTicket(parked.ID, "open"), web.ErrInvalidState)
	require.ErrorIs(t, d.SetStage(parked.ID, "report"), web.ErrInvalidState)
	require.ErrorIs(t, d.PauseTicket(parked.ID), web.ErrInvalidState)
	record := ticketCheckoutPath(cfg, parked.ID)
	require.NoError(t, os.Rename(record, record+".missing"))
	require.ErrorIs(t, d.RetryTicket(parked.ID), web.ErrInvalidState)
	require.NoError(t, os.Rename(record+".missing", record))
	journal := workflowControlPath(cfg, parked.ID)
	require.NoError(t, os.WriteFile(journal, []byte("{}"), 0o600))
	require.ErrorIs(t, d.RetryTicket(parked.ID), web.ErrInvalidState)
	require.NoError(t, os.Remove(journal))
	for _, tc := range []struct {
		name string
		edit func(*ticket.Ticket)
	}{
		{"foreign claim", func(tk *ticket.Ticket) { require.NoError(t, tk.SetField("claimed_by", "other")) }},
		{"definition changed", func(tk *ticket.Ticket) { tk.GraphState.DefinitionFingerprint = "stale" }},
		{"missing registration", func(tk *ticket.Ticket) { tk.GraphState.PendingDeployment = nil }},
		{"missing edge", func(tk *ticket.Ticket) { tk.GraphState.Transitions = nil }},
		{"changed loop count", func(tk *ticket.Ticket) { tk.GraphState.LoopCounts["budget"] = 0 }},
		{"changed checkout", func(tk *ticket.Ticket) { tk.GraphState.PendingDeployment.Worktree = "other" }},
		{"changed branch", func(tk *ticket.Ticket) { tk.GraphState.PendingDeployment.Branch = "other" }},
		{"changed repository", func(tk *ticket.Ticket) { tk.GraphState.PendingDeployment.Repository = "other" }},
		{"failed edge after success", func(tk *ticket.Ticket) { tk.GraphState.Transitions[0].Port = "failed" }},
		{"wrong loop port", func(tk *ticket.Ticket) { tk.GraphState.Transitions[1].Port = "exhausted" }},
		{"different invocation", func(tk *ticket.Ticket) { tk.GraphState.LastResult.InvocationID = "other" }},
		{"different history result", func(tk *ticket.Ticket) {
			tk.History[0].RunOutcome = ticket.RunOutcomeFailed
			require.NoError(t, tk.SetField("history", tk.History))
		}},
	} {
		tk := parked.Clone()
		tc.edit(tk)
		require.NoError(t, tk.SetField("graph_state", tk.GraphState))
		saveWorkflowWaitTestTicket(t, path, tk)
		before, err := os.ReadFile(path)
		require.NoError(t, err)
		require.ErrorIs(t, d.RetryTicket(tk.ID), web.ErrInvalidState, tc.name)
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, before, after, tc.name)
	}
	saveWorkflowWaitTestTicket(t, path, parked)
}

func checkDeploymentReentry(t *testing.T, h *testHarness, cfg *config.Config, path string, parked *ticket.Ticket) {
	t.Helper()
	id := parked.ID
	offline := app.New(app.Static(cfg), store.NewDiskRepo(cfg.TicketsDir), app.NoopRuntime{})
	for _, tc := range []struct {
		name, status, stage string
	}{
		{"paused", "paused", parked.Stage},
		{"moved to open", "open", parked.Stage},
		{"changed cursor", "paused", "report"},
		{"manual todo", "todo", parked.Stage},
		{"manual todo at producer", "todo", "report"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tk := parked.Clone()
			require.NoError(t, tk.SetField("stage", tc.stage))
			require.NoError(t, tk.SetField("status", tc.status))
			require.NoError(t, tk.SetField("last_error", ""))
			saveWorkflowWaitTestTicket(t, path, tk)
			t.Cleanup(func() { saveWorkflowWaitTestTicket(t, path, parked) })
			before := h.readTask(id + ".md")
			d := h.newDaemon(cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
				t.Fatal("pending registration must not launch the producer")
				return process.Result{}, nil
			}))
			require.NoError(t, d.initialScan(h.tasksDir))
			if tk.Status == ticket.StatusTodo {
				d.runTicket(t.Context(), id)
				got := h.readTask(id + ".md")
				require.Equal(t, ticket.StatusPaused, got.Status)
				require.Equal(t, parked.GraphState, got.GraphState)
				require.Equal(t, parked.History, got.History)
				return
			}
			if tc.stage != parked.Stage {
				require.ErrorIs(t, d.RetryTicket(id), web.ErrInvalidState)
				_, err := offline.Retry(id)
				require.ErrorIs(t, err, app.ErrInvalidState)
			}
			require.ErrorIs(t, d.RunTicket(id), web.ErrInvalidState)
			require.ErrorIs(t, d.MoveTicket(id, "todo"), web.ErrInvalidState)
			_, err := offline.SetStatus(id, ticket.StatusTodo)
			require.ErrorIs(t, err, app.ErrInvalidState)
			require.Equal(t, before, h.readTask(id+".md"))
			require.Empty(t, d.queuedIDs())
		})
	}
}

func TestWorkflowWaitMoveDoesNotRetryUnobservedWait(t *testing.T) {
	f := workflowWaitActionFixture(t)
	// The watcher has not yet seen the wait. Move's fallback must not treat
	// a refusal from Run as permission for an implicit wait Retry.
	cached := f.tkt.Clone()
	cached.GraphState.Wait = nil
	f.d.installTicketLocked(f.tkt.ID, newTicketState(cached, f.path))
	before := f.h.readTask(f.tkt.ID + ".md")
	require.ErrorIs(t, f.d.MoveTicket(f.tkt.ID, "todo"), web.ErrInvalidState)
	assert.Equal(t, before, f.h.readTask(f.tkt.ID+".md"))
}

func TestWorkflowWaitDeleteAndClaimUseDurableAuthority(t *testing.T) {
	f := workflowWaitActionFixture(t)
	cached := f.tkt.Clone()
	cached.GraphState.Wait = nil
	f.d.installTicketLocked(f.tkt.ID, newTicketState(cached, f.path))
	require.ErrorIs(t, f.d.DeleteTicket(f.tkt.ID), web.ErrInvalidState)
	require.FileExists(t, f.path)
	for _, disarmed := range []bool{false, true} {
		fresh := f.h.readTask(f.tkt.ID + ".md")
		fresh.GraphState.Wait.Disarmed = disarmed
		require.ErrorContains(t, secondaryClaimRefusal(fresh), "active workflow wait")
	}
}

func TestWorkflowWaitCancelStopsProbeAndRevokesWait(t *testing.T) {
	f := workflowWaitActionFixture(t)
	cancelled := false
	f.d.workflowProbes = map[string]*workflowProbe{f.tkt.ID: {cancel: func() { cancelled = true }}}
	require.NoError(t, f.d.MoveTicket(f.tkt.ID, "cancelled"))
	got := f.h.readTask(f.tkt.ID + ".md")
	assert.True(t, cancelled)
	assert.Nil(t, got.GraphState.Wait)
	assert.False(t, got.GraphState.Continuation)
	require.Len(t, got.GraphState.WaitHistory, 1)
	assert.Equal(t, "operator-wait", got.GraphState.WaitHistory[0].ID)
	require.ErrorIs(t, f.d.RetryTicket(f.tkt.ID), web.ErrInvalidState, "cancel must not allow a new run before probe termination")
	require.ErrorIs(t, f.d.WorkflowRestart(f.tkt.ID), web.ErrInvalidState)
}

func TestWorkflowWaitRestartRetainsInvalidatedEvidence(t *testing.T) {
	f := workflowWaitActionFixture(t)
	before := f.h.readTask(f.tkt.ID + ".md")
	require.NoError(t, f.d.WorkflowRestart(f.tkt.ID))
	got := f.h.readTask(f.tkt.ID + ".md")
	assert.NotEqual(t, before.GraphState.ExecutionID, got.GraphState.ExecutionID)
	assert.Nil(t, got.GraphState.Wait)
	assert.False(t, got.GraphState.Continuation)
	require.Len(t, got.GraphState.PreviousExecutions, 1)
	assert.Equal(t, before.GraphState.Wait, got.GraphState.PreviousExecutions[0].Wait)
}

func TestWorkflowWaitActionsRequireMatchingProbeStopProof(t *testing.T) {
	for _, action := range []struct {
		name string
		run  func(*Daemon, string) error
	}{{"retry", (*Daemon).RetryTicket}, {"restart", (*Daemon).WorkflowRestart}} {
		for _, evidence := range []string{"saved stop", "matching launch", "other poll", "other execution", "other wait", "other ticket", "missing journal"} {
			t.Run(action.name+"/"+evidence, func(t *testing.T) {
				h, d, clock, path := newWorkflowWaitTestFixture(t, "check")
				waiting := h.readTask("tst-wait.md")
				d.runner = func(context.Context, RunnerParams) (process.Result, error) {
					result := workflowWaitTestResult(clock, 1)
					result.Termination = process.TerminationUnknown
					return result, process.ErrTerminationUncertain
				}
				d.sem.used++ // Normally reserved by the dispatcher.
				require.False(t, d.runWorkflowProbe(context.Background(), &workflowProbeJob{snapshot: waiting, path: path}))
				before := h.readTask("tst-wait.md")
				w := before.GraphState.Wait
				require.Equal(t, "recovery_required", w.Phase)
				j := readWorkflowWaitTestProbeJournal(t, h)
				require.NotNil(t, j.Result)
				require.False(t, j.Result.Stopped)
				journalPath := workflowProbePath(h.cfg, before.ID)

				switch evidence {
				case "matching launch", "other poll", "other execution":
					r := launchjournal.Record{TicketID: before.ID, Generation: "probe-gen", Poll: j.PollID,
						Instance: d.instanceName, Repository: w.Repository, Branch: w.Branch, Worktree: w.Worktree}
					if evidence == "other poll" {
						r.Poll = "other-poll"
					}
					if evidence == "other execution" {
						j.ExecutionID = "other-execution"
					}
					saveWorkflowTestStoppedLaunch(t, d, r)
				case "saved stop", "other wait", "other ticket":
					// The stop was saved but no transition from it was committed.
					j.Result.Stopped, j.After = true, nil
					if evidence == "other wait" {
						j.WaitID = "other-wait"
					}
					if evidence == "other ticket" {
						j.TicketID = "other-ticket"
					}
				}
				require.NoError(t, saveWorkflowProbe(h.cfg, j))
				if evidence == "other ticket" {
					require.NoError(t, os.Rename(workflowProbePath(h.cfg, j.TicketID), journalPath))
				}
				if evidence == "missing journal" {
					require.NoError(t, os.Remove(journalPath))
				}
				var saved *workflowProbeJournal
				if evidence != "missing journal" {
					saved = readWorkflowWaitTestProbeJournal(t, h)
				}
				d.runner = func(context.Context, RunnerParams) (process.Result, error) {
					t.Fatal("an action must not launch a runner during reconciliation")
					return process.Result{}, nil
				}

				err := action.run(d, before.ID)
				got := h.readTask("tst-wait.md")
				if evidence != "saved stop" && evidence != "matching launch" {
					require.ErrorIs(t, err, web.ErrInvalidState)
					require.Equal(t, before, got)
					require.Equal(t, 1, d.sem.used)
					if saved != nil {
						require.Equal(t, saved, readWorkflowWaitTestProbeJournal(t, h))
					} else {
						require.NoFileExists(t, journalPath)
					}
					require.Empty(t, d.queuedIDs())
					require.Empty(t, d.workflowProbeJobs)
					return
				}
				require.NoError(t, err)
				require.NoFileExists(t, journalPath)
				require.Zero(t, d.sem.used)
				require.NotContains(t, d.workflowProbes, before.ID)
				require.Equal(t, before.History, got.History)
				if action.name == "retry" {
					require.Equal(t, ticket.StatusPaused, got.Status)
					require.Equal(t, before.GraphState.ExecutionID, got.GraphState.ExecutionID)
					require.NotNil(t, got.GraphState.Wait)
					require.Equal(t, w.ID, got.GraphState.Wait.ID)
					require.Equal(t, w.Deadline, got.GraphState.Wait.Deadline)
					require.Equal(t, "pending", got.GraphState.Wait.Phase)
					require.False(t, got.GraphState.Wait.Disarmed)
					require.Empty(t, got.GraphState.Wait.PollID)
					require.Empty(t, d.queuedIDs())
					clock.Advance(max(0, got.GraphState.Wait.NextPoll.Sub(clock.Now())))
					d.reconcileWorkflowWaits(context.Background())
					require.Len(t, d.workflowProbeJobs, 1)
				} else {
					require.Equal(t, ticket.StatusTodo, got.Status)
					require.NotEqual(t, before.GraphState.ExecutionID, got.GraphState.ExecutionID)
					require.Nil(t, got.GraphState.Wait)
					require.Len(t, got.GraphState.PreviousExecutions, 1)
					prior := got.GraphState.PreviousExecutions[0].Wait
					require.NotNil(t, prior)
					require.Equal(t, w.ID, prior.ID)
					require.Equal(t, w.Deadline, prior.Deadline)
					require.Equal(t, []string{got.ID}, d.queuedIDs())
				}
			})
		}
	}
}

func TestWorkflowWaitScheduleRefusesHandEditedOpenWait(t *testing.T) {
	f := workflowWaitActionFixture(t)
	require.NoError(t, f.tkt.SetField("status", "open"))
	require.NoError(t, f.tkt.SetSchedule(time.Now().Add(-time.Hour)))
	f.write(t)
	f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
	f.d.promoteDueSchedules(time.Now())
	got := f.h.readTask(f.tkt.ID + ".md")
	assert.Equal(t, ticket.StatusOpen, got.Status)
	assert.NotEmpty(t, got.ScheduledAt)
	assert.False(t, f.d.queued[f.tkt.ID])
	require.NoError(t, f.d.ScheduleTicket(f.tkt.ID, web.ScheduleTicketRequest{Clear: true}))
}

func TestWorkflowWaitRestartAtControlWait(t *testing.T) {
	f := workflowWaitActionFixture(t)
	f.h.cfg.Pipelines[f.tkt.Pipeline] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
		Version: 2, Entry: "approval", Nodes: []config.WorkflowNode{
			{ID: "approval", Type: "wait", Mode: "human"}, {ID: "end", Type: "end", Status: "done"},
		}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "approval", Port: "released"}, To: "end"}},
	}}
	require.NoError(t, f.d.WorkflowRestart(f.tkt.ID))
	got := f.h.readTask(f.tkt.ID + ".md")
	assert.Equal(t, 2, got.GraphState.Version)
	assert.Equal(t, ticket.StatusPaused, got.Status)
	require.NotNil(t, got.GraphState.Wait)
	assert.Equal(t, "human", got.GraphState.Wait.Kind)
	assert.NotEqual(t, "operator-wait", got.GraphState.Wait.ID)
}
