package daemon

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func (d *Daemon) cleanupWorktree(log *slog.Logger, tk *ticket.Ticket) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cleanupWorktreeLocked(log, tk, "")
}

func createRetentionCheckout(t *testing.T, h *testHarness, d *Daemon, tk *ticket.Ticket) (string, string) {
	t.Helper()
	path, _, err := d.createTicketWorktree(h.cfg, worktree.CreateOpts{
		RepoPath: h.repoDir, RepoName: h.repoName, TaskID: tk.ID, Branch: ticketBranch(h.cfg, tk),
	})
	require.NoError(t, err)
	common, err := worktree.CommonDir(h.repoDir)
	require.NoError(t, err)
	return path, common
}

func TestGraphSkipKeepsWorktreeThroughLaterEdits(t *testing.T) {
	for _, source := range []string{"local note", "synced skip", "synced skip then selection", "first observation", "cancelled run"} {
		t.Run(source, func(t *testing.T) {
			f := workflowEventFixture(t, "human", true)
			id := f.tkt.ID
			state := f.tkt.GraphState.Clone()
			state.Wait, state.Visit, state.VisitID = nil, 1, state.ExecutionID+".1"
			require.NoError(t, f.tkt.SetField("graph_state", state))
			require.NoError(t, f.tkt.SetField("stage", "work"))
			f.write(t)
			f.d.handleFileChanged(f.path)
			wt, common := createRetentionCheckout(t, f.h, f.d, f.tkt)

			observer := f.h.newDaemon(f.h.cfg)
			observer.handleFileChanged(f.path)
			require.NoError(t, f.d.SkipStage(id))
			skipped := f.h.readTask(id + ".md")
			require.Equal(t, ticket.StatusDone, skipped.Status)
			require.DirExists(t, wt)

			switch source {
			case "local note":
				_, err := skipped.AddNote(ticket.AddNoteOptions{Text: "The checkout is ready for inspection."})
				require.NoError(t, err)
				saveWorkflowWaitTestTicket(t, f.path, skipped)
				f.d.handleFileChanged(f.path)
				f.d.background.Wait()
			case "first observation":
				observer.removeTicketLocked(id)
				fallthrough
			case "synced skip", "synced skip then selection":
				if source == "synced skip then selection" {
					require.NoError(t, f.d.SetStage(id, "work"))
				}
				observer.handleFileChanged(f.path)
				observer.background.Wait()
			case "cancelled run":
				// The old run stopped for another reason. Its teardown sees the
				// synced Skip on disk even though the watcher has not read it.
				claim := &executionClaim{snapshot: f.tkt.Clone(), expected: executionOf(f.tkt)}
				ctx, cancel := context.WithCancel(context.WithValue(context.Background(), executionContextKey{}, claim))
				branchKey := common + "\x00" + f.tkt.Branch
				observer.executions[id], observer.running[id], observer.runningBranches[branchKey] = claim, cancel, id
				cancel()
				observer.finishOrdinaryRun(ctx, cancel, id, branchKey, f.path, testLogger(t))
				require.NotContains(t, observer.running, id)
			}
			require.DirExists(t, wt)
		})
	}
}

func TestTerminalTransitionCleansUpAfterRunStops(t *testing.T) {
	for _, source := range []string{"watcher", "explicit move", "archived during teardown"} {
		t.Run(source, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			const id = "tst-terminal"
			path := h.writeTicket(id+".md", h.taskMD(id, "in_progress", "one-stage"))
			running := h.readTask(id + ".md")
			require.NoError(t, running.SetField("invocation_id", "old-run"))
			saveWorkflowWaitTestTicket(t, path, running)
			d.installTicketLocked(id, newTicketState(running, path))
			wt, common := createRetentionCheckout(t, h, d, running)
			claim := &executionClaim{snapshot: running, expected: executionOf(running)}
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), executionContextKey{}, claim))
			defer cancel()
			branchKey := common + "\x00" + ticketBranch(h.cfg, running)
			d.executions[id], d.running[id], d.runningBranches[branchKey] = claim, cancel, id

			if source == "watcher" {
				closed := running.Clone()
				require.NoError(t, closed.SetField("status", "done"))
				saveWorkflowWaitTestTicket(t, path, closed)
				d.handleFileChanged(path)
			} else {
				require.NoError(t, d.MoveTicket(id, "done"))
			}
			if source == "archived during teardown" {
				require.NoError(t, d.ArchiveTicket(id, ""))
			}
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			require.DirExists(t, wt, "cleanup must wait for the run to stop")

			closed := h.readTask(id + ".md")
			require.NoError(t, closed.SetField("invocation_id", ""))
			saveWorkflowWaitTestTicket(t, path, closed)
			d.finishOrdinaryRun(ctx, cancel, id, branchKey, path, testLogger(t))
			d.background.Wait()
			require.NoDirExists(t, wt)
		})
	}
}

func TestWorkflowControlCleanupRechecksSavedCompletion(t *testing.T) {
	for _, change := range []string{"unchanged", "new visit", "different status", "different execution", "different checkout"} {
		t.Run(change, func(t *testing.T) {
			f := workflowEventFixture(t, "human", true)
			id := f.tkt.ID
			wt, common := createRetentionCheckout(t, f.h, f.d, f.tkt)
			state := f.tkt.GraphState.Clone()
			state.Wait.Worktree, state.Wait.Repository = wt, common
			require.NoError(t, f.tkt.SetField("graph_state", state))
			f.write(t)

			_, err := f.d.WorkflowRelease(id, eventHumanRequest(f))
			require.NoError(t, err)
			f.d.reconcileControlTransitions()
			completed := f.d.tickets[id]
			require.Equal(t, ticket.StatusDone, completed.ticket.Status)
			journal := controlCleanupPath(f.h.cfg, id)
			require.FileExists(t, journal)

			switch change {
			case "new visit":
				require.NoError(t, f.d.SetStage(id, "work"))
				updated := f.h.readTask(id + ".md")
				require.Equal(t, ticket.StatusDone, updated.Status)
				require.Equal(t, completed.ticket.GraphState.ExecutionID, updated.GraphState.ExecutionID)
				require.Greater(t, updated.GraphState.Revision, completed.ticket.GraphState.Revision)
			case "different status", "different execution", "different checkout":
				updated := completed.ticket.Clone()
				switch change {
				case "different status":
					require.NoError(t, updated.SetField("status", "open"))
				case "different execution":
					s := updated.GraphState.Clone()
					s.ExecutionID = "other-execution"
					require.NoError(t, updated.SetField("graph_state", s))
				case "different checkout":
					require.NoError(t, updated.SetField("path", filepath.Join(f.h.repoDir, "retargeted")))
				}
				saveWorkflowWaitTestTicket(t, f.path, updated)
			}

			// Reconciliation found the completed ticket before the edit. The
			// removal step must validate the file again under the mutation lock.
			f.d.installTicketLocked(id, completed)
			f.d.reconcileControlCleanup()
			if change == "unchanged" {
				require.NoDirExists(t, wt)
				require.NoFileExists(t, journal)
			} else {
				require.DirExists(t, wt)
				require.FileExists(t, journal)
			}
		})
	}
}
