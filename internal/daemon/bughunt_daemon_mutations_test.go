package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBugHuntDaemonRunningEpicMembership(t *testing.T) {
	for _, agentEpic := range []bool{false, true} {
		t.Run(fmt.Sprintf("agent=%v", agentEpic), func(t *testing.T) {
			h := newEpicAgentHarness(t)
			const child, sibling, epic, other = "child-z", "child-a", "epic-a", "epic-b"
			var d *Daemon
			d = h.newDaemon(h.cfg, WithRunner(func(ctx context.Context, p RunnerParams) (process.Result, error) {
				require.ErrorIs(t, d.SetParent(child, other), web.ErrInvalidState)
				require.ErrorIs(t, d.ClearParent(child), web.ErrInvalidState)
				require.ErrorIs(t, d.DeleteTicket(epic), web.ErrInvalidState)
				require.Equal(t, epic, h.readTask(sibling+".md").Parent, "deletion must preflight all children")
				require.Equal(t, epic, h.readTask(child+".md").Parent)
				require.NoError(t, d.AddNote(child, web.AddNoteRequest{Text: "keep working"}))
				require.NoError(t, d.SetChildOrder(epic, []string{child, sibling}))
				require.NoError(t, ctx.Err())
				if agentEpic {
					completeEpicInvocation(t, p)
				}
				now := time.Now()
				return process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}, nil
			}))
			md := h.epicMD(epic, "open")
			if agentEpic {
				md = h.agentEpicMD(epic, "open")
			}
			for id, md := range map[string]string{
				epic:    md,
				other:   h.epicMD(other, "open"),
				child:   h.epicChildMD(child, "todo", epic, "2026-01-02T00:00:00Z"),
				sibling: h.epicChildMD(sibling, "open", epic, "2026-01-02T00:00:00Z"),
			} {
				path := h.writeTicket(id+".md", md)
				d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
			}
			d.runTicket(context.Background(), child)
			got := h.readTask(child + ".md")
			require.Equal(t, epic, got.Parent)
			require.Equal(t, ticket.StatusDone, got.Status)
			require.Len(t, got.History, 1)
			require.Contains(t, got.Body, "keep working")
			require.NoError(t, d.DeleteTicket(epic))
			require.Empty(t, h.readTask(child+".md").Parent)
			require.Empty(t, h.readTask(sibling+".md").Parent)
		})
	}
}

func TestBugHuntDaemonParentChangeWaitsForTeardown(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	epicPath := h.writeTicket("epic-a.md", h.epicMD("epic-a", "open"))
	childPath := h.writeTicket("child-a.md", h.epicChildMD("child-a", "todo", "epic-a", "2026-01-02T00:00:00Z"))
	d.installTicketLocked("epic-a", newTicketState(h.readTask("epic-a.md"), epicPath))
	d.installTicketLocked("child-a", newTicketState(h.readTask("child-a.md"), childPath))
	log := testLogger(t)
	ctx, cancel, _, path, branch, err := d.claimExecution(context.Background(), h.cfg, "child-a", log)
	require.NoError(t, err)
	t.Cleanup(cancel)
	require.NoError(t, d.PauseTicket("child-a"))
	require.Equal(t, ticket.StatusPaused, h.readTask("child-a.md").Status)
	require.ErrorIs(t, d.ClearParent("child-a"), web.ErrInvalidState)
	require.ErrorIs(t, d.DeleteTicket("epic-a"), web.ErrInvalidState)
	d.finishOrdinaryRun(ctx, cancel, "child-a", branch, path, log)
	require.NoError(t, d.ClearParent("child-a"))
}

func TestBugHuntDaemonExternalIdentityEditParksStoppedRun(t *testing.T) {
	for _, pipeline := range []string{"one-stage", "graph"} {
		for _, field := range []string{"branch", "parent"} {
			t.Run(pipeline+"/"+field, func(t *testing.T) {
				h := newHarness(t)
				if pipeline == "graph" {
					h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: workflowAdmissionGraph()}
				}
				const id = "identity-edit"
				path := h.writeTicket(id+".md", h.taskMD(id, "todo", pipeline))
				var d *Daemon
				var invocation string
				d = h.newDaemon(h.cfg, WithRunner(func(ctx context.Context, _ RunnerParams) (process.Result, error) {
					current := h.readTask(id + ".md")
					require.True(t, current.IsRunning())
					invocation = current.InvocationID
					require.NoError(t, current.SetField(field, "edited-value"))
					data, err := current.Marshal()
					require.NoError(t, err)
					require.NoError(t, ticket.WriteOffline(path, data))
					d.handleFileChanged(path)
					require.ErrorIs(t, ctx.Err(), context.Canceled)
					now := time.Now()
					return process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}, nil
				}))
				d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
				d.runTicket(context.Background(), id)
				got := h.readTask(id + ".md")
				require.Equal(t, ticket.StatusPaused, got.Status)
				if pipeline == "graph" {
					require.Contains(t, got.LastError, field+` changed while node "work" ran`)
					require.NotEmpty(t, invocation)
					require.Equal(t, invocation, got.InvocationID)
					rec, err := loadExecution(h.cfg, id)
					require.NoError(t, err)
					require.Equal(t, "recovery_required", rec.Phase)
					require.Equal(t, invocation, rec.Invocation.ID)
					restarted := h.newDaemon(h.cfg)
					require.NoError(t, restarted.initialScan(h.tasksDir))
					afterRestart := h.readTask(id + ".md")
					require.Equal(t, got.LastError, afterRestart.LastError)
					require.Equal(t, got.InvocationID, afterRestart.InvocationID)
					require.Equal(t, got.Status, afterRestart.Status)
				} else {
					require.Contains(t, got.LastError, "execution changed")
				}
				require.Empty(t, got.History, "do not apply an obsolete exit to edited execution inputs")
				require.NotContains(t, d.running, id)
				require.NotContains(t, d.queued, id)
				if field == "branch" {
					require.Equal(t, "edited-value", got.Branch)
				} else {
					require.Equal(t, "edited-value", got.Parent)
				}
			})
		}
	}
}

func TestBugHuntDaemonWatcherQueuesEditedSupervisorAfterChild(t *testing.T) {
	h := newEpicAgentHarness(t)
	d := h.newDaemon(h.cfg)
	epicPath := h.writeTicket("epic-a.md", h.agentEpicMD("epic-a", "in_progress"))
	childPath := h.writeTicket("child-a.md", h.epicChildMD("child-a", "open", "epic-a", "2026-01-02T00:00:00Z"))
	epic := h.readTask("epic-a.md")
	d.installTicketLocked(epic.ID, newTicketState(epic, epicPath))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.running[epic.ID] = cancel
	d.executions[epic.ID] = &executionClaim{expected: executionOf(epic)}
	// Force the debounce ordering without depending on fsnotify ordering.
	h.writeTicket("epic-a.md", h.agentEpicMD("epic-a", "todo"))
	d.handleFileChanged(childPath)
	d.handleFileChanged(epicPath)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.True(t, d.queued[epic.ID])
	require.Equal(t, ticket.StatusTodo, h.readTask("epic-a.md").Status)
}

func TestBugHuntDaemonReadyWaitRetriesAfterFailedPickup(t *testing.T) {
	h, d, clock, _ := newWorkflowWaitTestFixture(t, "timer")
	clock.Advance(time.Hour)
	d.reconcileWorkflowWaits(context.Background())
	ready := h.readTask("tst-wait.md")
	require.Equal(t, ticket.StatusTodo, ready.Status)
	require.Equal(t, "ready", ready.GraphState.Wait.Phase)
	original := d.config()
	changed := *original
	changed.SystemPrompt += "new definition"
	d.cfg.Store(&changed)
	d.runTicket(context.Background(), ready.ID)
	paused := h.readTask("tst-wait.md")
	require.Equal(t, ticket.StatusPaused, paused.Status)
	require.Contains(t, paused.LastError, "definition changed")
	require.True(t, paused.GraphState.Wait.Disarmed, "the UI offers Retry for disarmed waits")
	d.cfg.Store(original)
	require.NoError(t, d.RetryTicket(ready.ID))
	got := h.readTask("tst-wait.md")
	require.Equal(t, ticket.StatusTodo, got.Status)
	require.True(t, d.queued[got.ID])
	require.Equal(t, ready.GraphState.ExecutionID, got.GraphState.ExecutionID)
	require.Equal(t, ready.GraphState.VisitID, got.GraphState.VisitID)
	require.Equal(t, ready.GraphState.Wait, got.GraphState.Wait)
	require.Equal(t, ready.GraphState.Wake, got.GraphState.Wake)
}

func TestBugHuntDaemonRetargetRestoresChildrenOnSaveFailure(t *testing.T) {
	for _, failed := range []string{"child-b", "epic-a"} {
		t.Run(failed, func(t *testing.T) {
			h := newEpicAgentHarness(t)
			d := h.newDaemon(h.cfg)
			paths := make(map[string]string)
			originals := make(map[string][]byte)
			for id, md := range map[string]string{
				"epic-a":  h.agentEpicMD("epic-a", "open"),
				"child-a": h.taskMD("child-a", "open", "two-stage"),
				"child-b": h.taskMD("child-b", "open", "two-stage"),
			} {
				path := h.writeTicket(id+".md", md)
				tk := h.readTask(id + ".md")
				if id != "epic-a" {
					require.NoError(t, tk.SetField("parent", "epic-a"))
				}
				data, err := tk.Marshal()
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, data, 0644))
				paths[id], originals[id] = path, data
				d.installTicketLocked(id, newTicketState(tk, path))
			}
			require.NoError(t, os.Chmod(paths[failed], 0444))
			if f, err := os.OpenFile(paths[failed], os.O_WRONLY, 0); err == nil {
				_ = f.Close()
				t.Skip("current user can write read-only files")
			}
			require.Error(t, d.RunTicket("epic-a"))
			for id, path := range paths {
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, originals[id], data, id)
				cached, err := d.tickets[id].ticket.Marshal()
				require.NoError(t, err)
				require.Equal(t, originals[id], cached, id)
			}
			require.NotContains(t, d.queued, "epic-a")
			require.NoError(t, os.Chmod(paths[failed], 0644))
			require.NoError(t, d.RunTicket("epic-a"))
			require.True(t, d.queued["epic-a"])
			for _, id := range []string{"child-a", "child-b"} {
				got := h.readTask(id + ".md")
				require.Equal(t, "one-stage", got.Pipeline)
				require.Len(t, ticket.ParseNotes(got.Body), 1)
			}
		})
	}
}

func TestBugHuntDaemonStoppedAndAnnotationWritersUseBoardLock(t *testing.T) {
	if runtime.GOOS != "linux" {
		if _, err := exec.LookPath("lsof"); err != nil {
			t.Skip("lock descriptor observation requires /proc or lsof")
		}
	}
	for _, annotation := range []bool{false, true} {
		t.Run(fmt.Sprintf("annotation=%v", annotation), func(t *testing.T) {
			f := newResultFixture(t)
			id := f.tkt.ID
			status := ticket.StatusPaused
			if annotation {
				status = annotateStatus
			}
			require.NoError(t, f.tkt.SetField("status", string(status)))
			f.write(t)
			done := make(chan error, 1)
			dir, err := filepath.EvalSymlinks(f.h.tasksDir)
			require.NoError(t, err)
			require.NoError(t, ticket.WithBoardMutation(dir, func() error {
				go func() {
					if annotation {
						done <- f.d.parkForAnnotation(id)
						return
					}
					ctx, cancel := context.WithCancel(context.Background())
					cancel()
					f.d.recordStoppedInvocation(context.Background(), ctx, f.path, "agent1", f.tkt.Stage, 0, agentRun{Execution: f.rec})
					done <- nil
				}()
				require.Eventually(t, func() bool {
					count, _ := mutationLockDescriptors(filepath.Join(dir, ".kontora", "mutation.lock"))
					return count == 2
				}, 5*time.Second, 10*time.Millisecond)
				current := f.h.readTask(id + ".md")
				_, err := current.AddNote(ticket.AddNoteOptions{Text: "committed offline first"})
				require.NoError(t, err)
				data, err := current.Marshal()
				require.NoError(t, err)
				return os.WriteFile(f.path, data, 0644)
			}))
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("writer did not finish after offline mutation")
			}
			got := f.h.readTask(id + ".md")
			require.Contains(t, got.Body, "committed offline first")
			if annotation {
				require.Equal(t, ticket.StatusTodo, got.Status)
				require.Equal(t, status, got.AnnotationReturnStatus)
				require.True(t, f.d.queued[id])
			} else {
				require.Equal(t, status, got.Status)
				require.Empty(t, got.InvocationID)
				require.Len(t, got.History, 1)
			}
		})
	}
}
