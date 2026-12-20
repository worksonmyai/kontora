package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/tmux"
)

func TestTicketLaunchLostIdentityRetainsReservation(t *testing.T) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	path := h.writeTicket("tst-lost.md", h.taskMD("tst-lost", "todo", "one-stage"))
	d := h.newDaemon(h.cfg)
	d.journalRunner = true
	j, err := d.ticketLaunchJournal()
	require.NoError(t, err)
	var intent launchjournal.Record
	d.runner = func(_ context.Context, p RunnerParams) (process.Result, error) {
		require.True(t, p.StableWindowIdentity)
		require.NotNil(t, p.OnWindowCreated)
		var err error
		intent, err = j.Load(p.TicketID)
		require.NoError(t, err)
		require.Equal(t, launchjournal.Intent, intent.State)
		return process.Result{ExitCode: -1}, process.ErrTerminationUncertain
	}
	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(context.Background(), "tst-lost")
	require.NotEmpty(t, intent.Generation)
	got, err := j.Load(intent.TicketID)
	require.NoError(t, err)
	require.Equal(t, intent, got)
	require.NoFileExists(t, executionPath(h.cfg, intent.TicketID), "ordinary launches use a separate journal")
	require.Equal(t, 1, d.sem.used)
	require.ErrorIs(t, d.GuardTicketLaunch("unrelated", intent.Repository, intent.Branch, ""), launchjournal.ErrReserved)

	require.NoError(t, os.Remove(path))
	restarted := h.newDaemon(h.cfg)
	restarted.journalRunner = true
	restarted.windows.inspectIdentity = func(tmux.WindowIdentity) (bool, error) {
		t.Fatal("an intent does not name a window")
		return false, nil
	}
	restarted.windows.killIdentity = func(tmux.WindowIdentity) error { t.Fatal("an intent does not authorize a kill"); return nil }
	require.NoError(t, restarted.reconcileTicketLaunches(true))
	require.NoError(t, restarted.initialScan(h.tasksDir))
	require.Equal(t, 1, restarted.sem.used, "deleted ticket's unresolved intent owns capacity")
	require.ErrorIs(t, restarted.GuardTicketLaunch("", "", "", intent.Worktree), launchjournal.ErrReserved)
	require.True(t, restarted.launchBlocksRecovery(intent.TicketID))
}

func TestTicketLaunchRejectionReleasesReservation(t *testing.T) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	const id = "tst-rejected"
	h.writeTicket(id+".md", h.taskMD(id, "todo", "one-stage"))
	d := h.newDaemon(h.cfg, WithRunner(tmuxRunner))
	d.journalRunner = true
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tmux"), []byte(`#!/bin/sh
case "$2" in
new-window) echo 'no current target' >&2 ;;
new-session) echo 'no server running on /tmp/jobs' >&2 ;;
*) exit 99 ;;
esac
exit 1
`), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(context.Background(), id)

	j, err := d.ticketLaunchJournal()
	require.NoError(t, err)
	r, err := j.Load(id)
	require.NoError(t, err)
	require.Equal(t, launchjournal.Stopped, r.State)
	require.False(t, r.HasWindow())
	require.Zero(t, d.sem.used)
	require.NoError(t, d.GuardTicketLaunch(id, r.Repository, r.Branch, r.Worktree))
}

func TestTicketLaunchCallbackFailureStopsExactWindowBeforePayload(t *testing.T) {
	for _, failIdentity := range []bool{false, true} {
		name := "existing callback"
		if failIdentity {
			name = "identity write"
		}
		t.Run(name, func(t *testing.T) {
			setupExecutionTmux(t)
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			path := h.writeTicket("tst-callback.md", h.taskMD("tst-callback", "todo", "one-stage"))
			d := h.newDaemon(h.cfg, WithRunner(tmuxRunner))
			require.NoError(t, d.initialScan(h.tasksDir))
			ctx, cancel, current, _, _, err := d.claimExecution(context.Background(), h.cfg, "tst-callback", testLogger(t))
			require.NoError(t, err)
			defer cancel()
			j, err := d.ticketLaunchJournal()
			require.NoError(t, err)
			var created tmux.WindowIdentity
			laterCallback := errors.New("existing callback failed")
			d.runner = func(ctx context.Context, p RunnerParams) (process.Result, error) {
				capture := p.OnWindowCreated
				p.OnWindowCreated = func(id tmux.WindowIdentity) error {
					created = id
					if !failIdentity {
						return capture(id)
					}
					paths, err := filepath.Glob(filepath.Join(h.logsDir, "ticket-launches-v1", "*", current.ID+".json"))
					require.NoError(t, err)
					require.Len(t, paths, 1)
					backup := paths[0] + ".test-backup"
					require.NoError(t, os.Rename(paths[0], backup))
					err = capture(id)
					require.NoError(t, os.Rename(backup, paths[0]))
					return err
				}
				return tmuxRunner(ctx, p)
			}
			marker := filepath.Join(t.TempDir(), "payload-ran")
			result, err := d.runTicketLaunch(ctx, current, path, RunnerParams{Binary: "/usr/bin/touch", Args: []string{marker},
				Dir: h.repoDir, TicketID: current.ID, SessionName: h.tmuxSession,
				OnWindowCreated: func(id tmux.WindowIdentity) error {
					require.False(t, failIdentity, "do not run the old callback after identity persistence fails")
					r, err := j.Load(current.ID)
					require.NoError(t, err)
					require.Equal(t, launchjournal.Created, r.State)
					require.Equal(t, id, r.Window)
					return laterCallback
				}}, ticketLaunchBinding{})
			if failIdentity {
				require.ErrorIs(t, err, launchjournal.ErrChanged)
			} else {
				require.ErrorIs(t, err, laterCallback)
			}
			require.Equal(t, process.TerminationWindowGone, result.Termination)
			require.NoFileExists(t, marker)
			present, err := tmux.InspectWindowIdentity(created)
			require.NoError(t, err)
			require.False(t, present)
			r, err := j.Load(current.ID)
			require.NoError(t, err)
			require.Equal(t, launchjournal.Stopped, r.State)
			require.Equal(t, created, r.Window)
		})
	}
}

func TestTicketClaimBeforeLaunchRecoversWithoutHoldingSlot(t *testing.T) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	const id = "tst-unlaunched"
	h.writeTicket(id+".md", h.taskMD(id, "todo", "one-stage"))
	d := h.newDaemon(h.cfg)
	d.journalRunner = true
	require.NoError(t, d.initialScan(h.tasksDir))
	_, cancel, claimed, path, _, err := d.claimExecution(context.Background(), h.cfg, id, testLogger(t))
	require.NoError(t, err)
	t.Cleanup(cancel)
	require.FileExists(t, path)
	require.True(t, claimed.IsRunning())
	require.True(t, d.ticketLaunchStopped(claimed))

	restarted := h.newDaemon(h.cfg)
	restarted.journalRunner = true
	require.NoError(t, restarted.reconcileTicketLaunches(true))
	require.NoError(t, restarted.initialScan(h.tasksDir))
	require.Equal(t, ticket.StatusTodo, h.readTask(id+".md").Status)
	require.Zero(t, restarted.sem.used)
	require.NotContains(t, restarted.running, id)
}

func TestTicketLaunchRechecksClaimBeforeRelease(t *testing.T) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	const id = "tst-release"
	path := h.writeTicket(id+".md", h.taskMD(id, "todo", "one-stage"))
	d := h.newDaemon(h.cfg)
	d.journalRunner = true
	require.NoError(t, d.initialScan(h.tasksDir))
	ctx, cancel, current, _, _, err := d.claimExecution(context.Background(), h.cfg, id, testLogger(t))
	require.NoError(t, err)
	t.Cleanup(cancel)
	identity := tmux.WindowIdentity{SocketPath: "/tmp/socket", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
	d.runner = func(_ context.Context, p RunnerParams) (process.Result, error) {
		require.NoError(t, p.OnWindowCreated(identity))
		changed := h.readTask(id + ".md")
		require.NoError(t, changed.SetField("status", string(ticket.StatusPaused)))
		data, err := changed.Marshal()
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, data, 0600))
		err = p.BeforeRelease()
		return process.Result{ExitCode: -1, Termination: process.TerminationWindowGone}, err
	}
	result, err := d.runTicketLaunch(ctx, current, path, RunnerParams{Dir: h.repoDir}, ticketLaunchBinding{})
	require.ErrorIs(t, err, errExecutionChanged)
	require.Equal(t, process.TerminationWindowGone, result.Termination)
}

func TestAnnotationLaunchDoesNotReserveSharedDirectory(t *testing.T) {
	for _, hasRepo := range []bool{false, true} {
		name := "board"
		if hasRepo {
			name = "repository"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			dir := h.tasksDir
			if hasRepo {
				dir = h.repoDir
			}
			d := h.newDaemon(h.cfg)
			d.journalRunner = true
			for _, id := range []string{"tst-notea", "tst-noteb"} {
				path := h.writeTicket(id+".md", h.taskMD(id, "todo", "one-stage"))
				current := h.readTask(id + ".md")
				if !hasRepo {
					require.NoError(t, current.SetField("path", ""))
				}
				require.NoError(t, current.SetField("annotation_return_status", string(ticket.StatusPaused)))
				data, err := current.Marshal()
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, data, 0600))
			}
			require.NoError(t, d.initialScan(h.tasksDir))
			for _, id := range []string{"tst-notea", "tst-noteb"} {
				ctx, cancel, current, path, _, err := d.claimExecution(context.Background(), h.cfg, id, testLogger(t))
				require.NoError(t, err)
				t.Cleanup(cancel)
				d.runner = func(_ context.Context, p RunnerParams) (process.Result, error) {
					identity := tmux.WindowIdentity{SocketPath: "/tmp/socket", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
					require.NoError(t, p.OnWindowCreated(identity))
					require.NoError(t, p.BeforeRelease())
					return process.Result{ExitCode: 1}, nil
				}
				_, err = d.runTicketLaunch(ctx, current, path, RunnerParams{Dir: dir}, ticketLaunchBinding{annotation: true})
				require.NoError(t, err)
				j, err := d.ticketLaunchJournal()
				require.NoError(t, err)
				r, err := j.Load(id)
				require.NoError(t, err)
				require.Equal(t, launchjournal.DebugShell, r.State)
				require.Empty(t, r.Worktree)
				require.Empty(t, r.Repository)
			}
		})
	}
}

func TestTicketLaunchReconcilesViewerOnlyWindowForDeletedTicket(t *testing.T) {
	setupExecutionTmux(t)
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	d.skipOrphanCleanup = false
	j, err := d.ticketLaunchJournal()
	require.NoError(t, err)
	const id = "tst-deleted"
	runTmux := func(args ...string) {
		t.Helper()
		out, err := exec.Command("tmux", args...).CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	runTmux("new-window", "-d", "-t", "unrelated:", "-n", id, "sleep 60")
	identity, err := tmux.ResolveExactWindowIdentity(context.Background(), "unrelated", id)
	require.NoError(t, err)
	runTmux("new-session", "-d", "-s", "viewer", "sleep 60")
	runTmux("link-window", "-d", "-s", identity.WindowID, "-t", "viewer:")
	runTmux("unlink-window", "-t", "unrelated:"+id)
	runTmux("new-window", "-d", "-t", "unrelated:", "-n", id, "sleep 60")
	replacement, err := tmux.ResolveExactWindowIdentity(context.Background(), "unrelated", id)
	require.NoError(t, err)
	require.NotEqual(t, identity, replacement)
	require.NoError(t, j.Replace(nil, launchjournal.Record{TicketID: id, Generation: "deleted-gen", State: launchjournal.Ready, Window: identity}))
	require.NoError(t, d.reconcileTicketLaunches(true))
	present, err := tmux.InspectWindowIdentity(identity)
	require.NoError(t, err)
	require.False(t, present)
	present, err = tmux.InspectWindowIdentity(replacement)
	require.NoError(t, err)
	require.True(t, present)
	r, err := j.Load(id)
	require.NoError(t, err)
	require.Equal(t, launchjournal.Stopped, r.State)
	require.Zero(t, d.sem.used)
}

func TestTicketLaunchReconciliationReleasesStoppedLiveReservation(t *testing.T) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	const id = "tst-stopped"
	h.writeTicket(id+".md", h.taskMD(id, "todo", "one-stage"))
	d := h.newDaemon(h.cfg)
	d.journalRunner = true
	require.NoError(t, d.initialScan(h.tasksDir))
	ctx, cancel, current, _, _, err := d.claimExecution(context.Background(), h.cfg, id, testLogger(t))
	require.NoError(t, err)
	t.Cleanup(cancel)
	j, err := d.ticketLaunchJournal()
	require.NoError(t, err)
	d.launches.Store(j)
	// The claim marker is already stopped when the runner retains capacity.
	require.NoError(t, d.reconcileTicketLaunches(false))
	require.Equal(t, ticket.StatusInProgress, h.readTask(id+".md").Status)
	d.retainFinalizationReservation(ctx, current)
	require.Equal(t, 1, d.sem.used)
	require.NoError(t, d.reconcileTicketLaunches(false))
	require.Equal(t, ticket.StatusTodo, h.readTask(id+".md").Status)
	require.Zero(t, d.sem.used)
}

func TestTicketLaunchReconciliationCancelsBlockedInspection(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	j, err := d.ticketLaunchJournal()
	require.NoError(t, err)
	bin := t.TempDir()
	marker := filepath.Join(bin, "inspecting")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\n: > \"${0%/*}/inspecting\"\nexec /bin/sleep 60\n"), 0700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, id := range []string{"tst-shella", "tst-shellb"} {
		identity := tmux.WindowIdentity{SocketPath: "/tmp/socket", ServerPID: os.Getpid(), ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
		require.NoError(t, j.Replace(nil, launchjournal.Record{TicketID: id, Generation: id, State: launchjournal.DebugShell, Window: identity}))
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.reconcileTicketLaunchLoop(ctx)
	}()
	require.Eventually(t, func() bool { _, err := os.Stat(marker); return err == nil }, 5*time.Second, 20*time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("launch reconciliation waited for a blocked tmux command")
	}
}

func TestTicketLaunchRecoveryRechecksGenerationAndAuthority(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "changed authority"
		if replace {
			name = "changed generation"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			path := h.writeTicket("tst-stale.md", h.taskMD("tst-stale", "paused", "one-stage"))
			d := h.newDaemon(h.cfg)
			d.skipOrphanCleanup = false
			j, err := d.ticketLaunchJournal()
			require.NoError(t, err)
			r := launchjournal.Record{TicketID: "tst-stale", Generation: "old", State: launchjournal.Ready,
				Window: tmux.WindowIdentity{SocketPath: "/tmp/socket", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}}
			require.NoError(t, j.Replace(nil, r))
			d.windows.inspectIdentity = func(id tmux.WindowIdentity) (bool, error) {
				require.Equal(t, r.Window, id)
				if replace {
					next := r
					next.Generation = "replacement"
					require.NoError(t, j.Replace(&r, next))
				} else {
					current := h.readTask("tst-stale.md")
					require.NoError(t, current.SetField("claimed_by", "other-machine"))
					data, err := current.Marshal()
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(path, data, 0600))
				}
				return true, nil
			}
			d.windows.killIdentity = func(tmux.WindowIdentity) error { t.Fatal("stale recovery must not kill"); return nil }
			require.NoError(t, d.reconcileTicketLaunches(true))
			current, err := j.Load(r.TicketID)
			require.NoError(t, err)
			require.Equal(t, launchjournal.Ready, current.State)
			require.Equal(t, 1, d.sem.used)
		})
	}
}
