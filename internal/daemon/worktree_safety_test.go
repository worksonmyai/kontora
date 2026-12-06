package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/testutil"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func TestBugHuntObservedCleanupDoesNotRemoveAnotherCheckout(t *testing.T) {
	for _, remembered := range []bool{false, true} {
		t.Run(fmt.Sprintf("recorded=%v", remembered), func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			const id, branch = "tst-retarget", "same-branch"
			opts := worktree.CreateOpts{RepoPath: h.repoDir, RepoName: h.repoName, TaskID: id, Branch: branch}
			original := d.worktrees.Path(h.repoName, id)
			if remembered {
				path, _, err := d.createTicketWorktree(h.cfg, opts)
				require.NoError(t, err)
				original = path
			} else {
				mustGit(t, h.repoDir, "worktree", "add", "-b", branch, original)
			}
			repoB := testutil.InitRepo(t)
			unrelated := filepath.Join(t.TempDir(), "other-checkout")
			if remembered {
				unrelated = d.worktrees.Path(filepath.Base(repoB), id)
			}
			mustGit(t, repoB, "worktree", "add", "-b", branch, unrelated)

			closed := &ticket.Ticket{ID: id, Status: ticket.StatusDone, Path: repoB, Branch: branch}
			d.cleanupWorktree(testLogger(t), closed)
			require.DirExists(t, unrelated)
			require.DirExists(t, original)

			closed.Path = h.repoDir
			d.cleanupWorktree(testLogger(t), closed)
			require.NoDirExists(t, original)
			require.DirExists(t, unrelated)
		})
	}
}

func TestTicketCheckoutCleanupRetainsSamePathOnEditedBranch(t *testing.T) {
	for _, source := range []string{"normal exit", "watcher", "cancelled run"} {
		t.Run(source, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			const id, original, other = "tst-retarget-branch", "original", "other"
			wt, _, err := d.createTicketWorktree(h.cfg, worktree.CreateOpts{
				RepoPath: h.repoDir, RepoName: h.repoName, TaskID: id, Branch: original,
			})
			require.NoError(t, err)
			identity, err := readTicketCheckout(h.cfg, id)
			require.NoError(t, err)
			require.Equal(t, original, identity.Branch)
			mustGit(t, wt, "switch", "-c", other)
			path := h.writeTicket(id+".md", strings.Replace(h.taskMD(id, "cancelled", "one-stage"),
				"status: cancelled\n", "status: cancelled\nbranch: "+other+"\n", 1))
			current := h.readTask(id + ".md")
			log := testLogger(t)
			switch source {
			case "normal exit":
				d.removeWorktreeAt(log, current, h.repoDir, wt)
			case "watcher":
				// No previous watcher state is available to catch this edit.
				d.handleFileChanged(path)
				d.background.Wait()
				require.Contains(t, d.tickets, id)
			case "cancelled run":
				snapshot := current.Clone()
				require.NoError(t, snapshot.SetField("branch", original))
				claim := &executionClaim{snapshot: snapshot}
				ctx, cancel := context.WithCancel(context.WithValue(context.Background(), executionContextKey{}, claim))
				d.executions[id] = claim
				key := identity.Repository + "\x00" + original
				d.running[id], d.runningBranches[key] = cancel, id
				cancel()
				d.finishOrdinaryRun(ctx, cancel, id, key, path, log)
				require.NotContains(t, d.running, id)
				require.NotContains(t, d.runningBranches, key)
			}
			require.DirExists(t, wt)
			got, err := readTicketCheckout(h.cfg, id)
			require.NoError(t, err)
			require.Equal(t, identity, got, "refused cleanup must keep its original identity")

			mustGit(t, wt, "switch", original)
			require.NoError(t, current.SetField("branch", original))
			d.cleanupWorktree(log, current)
			require.NoDirExists(t, wt)
		})
	}
}

func TestWorktreeCheckpointHandoffFailureRetainsAddMarker(t *testing.T) {
	h := newHarness(t)
	const id = "tst-marker-handoff"
	h.cfg.Hooks = config.Hooks{config.HookWorktreeCreated: {{Name: "prepare", Run: "true"}}}
	d := h.newDaemon(h.cfg)
	opts := worktree.CreateOpts{RepoPath: h.repoDir, RepoName: h.repoName, TaskID: id, Branch: "checkpoint"}
	creating := filepath.Join(h.cfg.LogsDir, id, "worktree.creating")
	unprepared := unpreparedMarkerPath(h.cfg, id)

	require.NoError(t, os.MkdirAll(creating, 0o755))
	_, _, err := d.createTicketWorktree(h.cfg, opts)
	require.ErrorContains(t, err, "installing worktree marker")
	registered, err := worktree.FindWorktreeForBranch(h.repoDir, opts.Branch)
	require.NoError(t, err)
	require.Empty(t, registered, "Git must not add before the creation marker is written")
	require.NoError(t, os.Remove(creating))

	require.NoError(t, os.Mkdir(unprepared, 0o755))
	_, _, err = d.createTicketWorktree(h.cfg, opts)
	require.ErrorContains(t, err, "installing worktree marker")
	require.FileExists(t, creating, "failed handoff must retain the add checkpoint")
	require.NoError(t, os.Remove(unprepared))

	wt, created, err := d.createTicketWorktree(h.cfg, opts)
	require.NoError(t, err)
	require.False(t, created)
	require.NoFileExists(t, creating)
	require.True(t, worktreeUnprepared(h.cfg, id, wt))
	// After handoff, even deliberate changes from an interrupted hook are
	// retried as preparation, not rejected as a partial Git checkout.
	require.NoError(t, os.WriteFile(filepath.Join(wt, "hook-output"), []byte("unfinished\n"), 0o644))
	_, created, err = d.createTicketWorktree(h.cfg, opts)
	require.NoError(t, err)
	require.False(t, created)
	require.True(t, worktreeUnprepared(h.cfg, id, wt))
}

func TestBugHuntCheckoutCreationCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name    string
		partial bool
	}{
		{"finished checkout runs its pending hooks", false},
		{"partial checkout is preserved without launching", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			const id = "tst-create-checkpoint"
			require.NoError(t, os.WriteFile(filepath.Join(h.repoDir, "expected.txt"), []byte("checked-out\n"), 0o644))
			mustGit(t, h.repoDir, "add", "expected.txt")
			mustGit(t, h.repoDir, "commit", "-m", "test checkout content")
			hookRan := filepath.Join(t.TempDir(), "hook-ran")
			h.cfg.Hooks = config.Hooks{config.HookWorktreeCreated: {{Name: "prepare", Run: fmt.Sprintf("touch %q", hookRan)}}}
			agentRan := filepath.Join(t.TempDir(), "agent-ran")
			h.cfg.Agents["agent1"] = config.Agent{Binary: writeScript(t, fmt.Sprintf("test -f %q && touch %q\n", hookRan, agentRan))}
			d := h.newDaemon(h.cfg)
			path := d.worktrees.Path(h.repoName, id)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			parent, err := filepath.EvalSymlinks(filepath.Dir(path))
			require.NoError(t, err)
			path = filepath.Join(parent, filepath.Base(path))
			creating := filepath.Join(h.cfg.LogsDir, id, "worktree.creating")
			require.NoError(t, writeWorktreeMarker(creating, path))
			md := h.taskMD(id, "todo", "one-stage")
			tk, err := ticket.Parse(strings.NewReader(md))
			require.NoError(t, err)
			args := []string{"worktree", "add", "-b", effectiveClaimBranch(h.cfg, tk)}
			if tc.partial {
				args = append(args, "--no-checkout")
			}
			mustGit(t, h.repoDir, append(args, path)...)

			stop := startDaemon(t, d)
			defer stop()
			h.writeTicket(id+".md", md)
			if tc.partial {
				got := h.waitForStatus(id+".md", ticket.StatusPaused, 10*time.Second)
				require.Contains(t, got.LastError, "inspect interrupted checkout")
				require.DirExists(t, path)
				require.FileExists(t, creating)
				require.NoFileExists(t, hookRan)
				require.NoFileExists(t, agentRan)
				return
			}
			h.waitForStatus(id+".md", ticket.StatusDone, 10*time.Second)
			require.FileExists(t, hookRan)
			require.FileExists(t, agentRan)
			require.NoFileExists(t, creating)
			require.NoFileExists(t, unpreparedMarkerPath(h.cfg, id))
		})
	}
}
