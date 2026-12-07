package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/tmux"
	"github.com/worksonmyai/kontora/internal/web"
)

func saveWorkflowTestStoppedLaunch(t *testing.T, d *Daemon, r launchjournal.Record) {
	t.Helper()
	launches, err := d.ticketLaunchJournal()
	require.NoError(t, err)
	r.State = launchjournal.Stopped
	require.NoError(t, launches.Replace(nil, r))
	d.launches.Store(launches)
}

func TestWorkflowWaitLaunchRecoveryHandoff(t *testing.T) {
	for _, tc := range []struct {
		name          string
		stoppedResult bool
		liveRetention bool
	}{
		{name: "startup with no result"},
		{name: "startup with replayable result", stoppedResult: true},
		{name: "periodic with retained probe", stoppedResult: true, liveRetention: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, clock, path := newWorkflowWaitTestFixture(t, "check")
			before := h.readTask("tst-wait.md")
			state := before.GraphState.Clone()
			state.Revision++
			w := state.Wait
			w.Phase, w.PollID = "probing", "interrupted-poll"
			require.NoError(t, before.SetField("graph_state", state))
			saveWorkflowWaitTestTicket(t, path, before)
			probe := &workflowProbeJournal{TicketID: before.ID, ExecutionID: state.ExecutionID, WaitID: w.ID, PollID: w.PollID,
				Revision: state.Revision, Path: path, Repository: w.Repository, Branch: w.Branch, RepoPath: before.Path,
				Fingerprint: state.DefinitionFingerprint, Phase: "launched", Active: state.Clone()}
			if tc.stoppedResult {
				probe.Phase = "stopped"
				probe.Result = &workflowProbeResult{ExitCode: 1, Stopped: true, CompletedAt: clock.Now(), Output: "durable probe output"}
			}
			require.NoError(t, saveWorkflowProbe(h.cfg, probe))

			d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
			launches, err := d.ticketLaunchJournal()
			require.NoError(t, err)
			d.launches.Store(launches)
			r := launchjournal.Record{TicketID: before.ID, Generation: "probe-gen", Poll: w.PollID, State: launchjournal.Ready,
				Repository: w.Repository, Branch: w.Branch, Worktree: w.Worktree,
				Window: tmux.WindowIdentity{SocketPath: "/tmp/socket", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}}
			require.NoError(t, launches.Replace(nil, r))
			verifiedGone := false
			d.windows.inspectIdentity = func(id tmux.WindowIdentity) (bool, error) {
				require.Equal(t, r.Window, id)
				if !verifiedGone {
					return false, errors.New("tmux socket unavailable")
				}
				return false, nil
			}
			d.windows.killIdentity = func(tmux.WindowIdentity) error {
				t.Fatal("an unverifiable window must not be killed")
				return nil
			}
			if !tc.liveRetention {
				require.NoError(t, d.reconcileTicketLaunches(true))
			}
			require.NoError(t, d.initialScan(h.tasksDir))
			if tc.liveRetention {
				d.mu.Lock()
				d.retainRecoveredProbeLocked(before.ID, w, w.PollID)
				d.mu.Unlock()
			} else {
				d.recoverWorkflowProbes()
			}
			clock.Advance(w.Deadline.Sub(clock.Now()))
			ctx := context.Background()
			reconcileLaunches := func() {
				t.Helper()
				require.NoError(t, d.reconcileTicketLaunchesWithInspection(ctx, false, d.windows.inspectIdentity))
			}
			assertParked := func() {
				t.Helper()
				d.reconcileWorkflowWaits(ctx)
				got := h.readTask("tst-wait.md")
				require.Equal(t, state, got.GraphState, "deadline must not advance before the probe handoff")
				require.Equal(t, 1, d.sem.used, "the probe must reserve exactly one slot")
				require.Empty(t, d.workflowProbeJobs)
				require.Empty(t, d.queuedIDs())
				require.Equal(t, time.Minute, d.nextWorkflowWait(clock.Now()), "the expired deadline must not spin the timer")
			}
			reconcileLaunches()
			assertParked()
			require.ErrorIs(t, d.RetryTicket(before.ID), web.ErrInvalidState, "Retry cannot bypass an unverifiable launch")
			require.ErrorIs(t, d.WorkflowRestart(before.ID), web.ErrInvalidState, "Restart cannot bypass an unverifiable launch")
			assertParked()

			verifiedGone = true
			if tc.stoppedResult {
				// Run the wait scan in the gap between persisting exact stop
				// evidence and handing the launch reservation to the probe.
				require.NoError(t, d.stopRecordedWindow(launches, r.TicketID, r.Generation, r.Window, false))
				assertParked()
			}
			for range 2 {
				reconcileLaunches()
			}
			got := h.readTask("tst-wait.md")
			if !tc.stoppedResult {
				require.Equal(t, "recovery_required", got.GraphState.Wait.Phase)
				require.True(t, got.GraphState.Wait.Disarmed)
				require.Equal(t, 1, d.sem.used, "an interrupted poll retains one slot for workflow recovery")
				d.reconcileWorkflowWaits(ctx)
				require.Equal(t, got.GraphState, h.readTask("tst-wait.md").GraphState)
				stopped, err := launches.Load(got.ID)
				require.NoError(t, err)
				require.Equal(t, launchjournal.Stopped, stopped.State)
				require.Equal(t, w.PollID, stopped.Poll)
				require.NoError(t, d.RetryTicket(got.ID))
				retried := h.readTask("tst-wait.md")
				require.Equal(t, w.ID, retried.GraphState.Wait.ID)
				require.Equal(t, w.Deadline, retried.GraphState.Wait.Deadline)
				require.False(t, retried.GraphState.Wait.Disarmed)
			} else {
				require.Equal(t, "pending", got.GraphState.Wait.Phase)
				require.Equal(t, 1, got.GraphState.Wait.PollCount)
				require.Equal(t, probe.Result.Output, got.GraphState.Wait.Output)
			}
			require.Zero(t, d.sem.used)
			require.NoFileExists(t, workflowProbePath(h.cfg, got.ID))
			d.reconcileWorkflowWaits(ctx)
			got = h.readTask("tst-wait.md")
			require.Equal(t, w.Deadline, got.GraphState.Wait.Deadline)
			require.NotNil(t, got.GraphState.Wake)
			require.Equal(t, "deadline", got.GraphState.Wake.Reason)
			require.Empty(t, d.workflowProbeJobs)
		})
	}
}
