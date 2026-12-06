package worktree

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBugHuntTicketCleanupPreservesLocalGitState(t *testing.T) {
	const branch = "ticket/cleanup"
	for _, tc := range []struct {
		name    string
		want    error
		arrange func(t *testing.T, repo, path string) func()
	}{
		{"detached commit", ErrRecoveryRequired, func(t *testing.T, _, path string) func() {
			mustGit(t, path, "switch", "--detach")
			mustGit(t, path, "commit", "--allow-empty", "-m", "detached work")
			oid := revParse(t, path, "HEAD")
			return func() { require.Equal(t, oid, revParse(t, path, "HEAD")) }
		}},
		{"pending merge with no tree changes", ErrRecoveryRequired, func(t *testing.T, repo, path string) func() {
			mustGit(t, repo, "commit", "--allow-empty", "-m", "incoming")
			mustGit(t, path, "merge", "--no-ff", "--no-commit", "main")
			oid := revParse(t, path, "MERGE_HEAD")
			return func() { require.Equal(t, oid, revParse(t, path, "MERGE_HEAD")) }
		}},
		{"stopped rebase", ErrRecoveryRequired, func(t *testing.T, _, path string) func() {
			mustGit(t, path, "commit", "--allow-empty", "-m", "to be edited")
			editor := filepath.Join(t.TempDir(), "mark-edit")
			require.NoError(t, os.WriteFile(editor, []byte(`#!/bin/sh
awk '{sub(/^pick /, "edit "); print}' "$1" > "$1.new" && mv "$1.new" "$1"
`), 0o755))
			t.Setenv("GIT_SEQUENCE_EDITOR", editor)
			mustGit(t, path, "rebase", "-i", "HEAD~1")
			mustGit(t, path, "commit", "--amend", "--allow-empty", "-m", "amended in rebase")
			oid := revParse(t, path, "HEAD")
			return func() {
				require.Equal(t, oid, revParse(t, path, "HEAD"))
				mustGit(t, path, "rebase", "--continue")
				require.Equal(t, oid, revParse(t, path, branch))
			}
		}},
		{"skip-worktree edit", ErrRecoveryRequired, func(t *testing.T, _, path string) func() {
			mustGit(t, path, "update-index", "--skip-worktree", "tracked.txt")
			return bugHuntPreservedFile(t, filepath.Join(path, "tracked.txt"))
		}},
		{"assume-unchanged edit", ErrRecoveryRequired, func(t *testing.T, _, path string) func() {
			mustGit(t, path, "update-index", "--assume-unchanged", "tracked.txt")
			return bugHuntPreservedFile(t, filepath.Join(path, "tracked.txt"))
		}},
		{"ignored file", ErrDirtyWorktree, func(t *testing.T, _, path string) func() {
			return bugHuntPreservedFile(t, filepath.Join(path, ".local-env"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := initRepo(t)
			require.NoError(t, os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("base\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".local-env\n"), 0o644))
			mustGit(t, repo, "add", "tracked.txt", ".gitignore")
			mustGit(t, repo, "commit", "-m", "add fixture files")
			m := New(t.TempDir())
			path, _, err := m.Create(CreateOpts{RepoPath: repo, RepoName: "repo", TaskID: "cleanup", Branch: branch})
			require.NoError(t, err)
			check := tc.arrange(t, repo, path)
			removed, err := m.RemoveAtResult(repo, path)
			require.ErrorIs(t, err, tc.want)
			require.False(t, removed)
			require.DirExists(t, path)
			check()
		})
	}
}

func TestTicketCheckoutRemovalRequiresExpectedBranchAtSamePath(t *testing.T) {
	repo := initRepo(t)
	m := New(t.TempDir())
	opts := CreateOpts{RepoPath: repo, RepoName: "repo", TaskID: "cleanup", Branch: "ticket/original"}
	path, _, err := m.Create(opts)
	require.NoError(t, err)
	common, err := CommonDir(repo)
	require.NoError(t, err)
	expected := Checkout{Repository: common, Path: path, Branch: opts.Branch}

	// A branch switch leaves the same directory and Git registration in place.
	mustGit(t, path, "switch", "-c", "ticket/other")
	removed, err := m.TryRemoveCheckout(repo, expected)
	require.ErrorIs(t, err, ErrRecoveryRequired)
	require.False(t, removed)
	require.DirExists(t, path)

	mustGit(t, path, "switch", opts.Branch)
	// Use the very same lock as worktree add, without needing a hook process.
	done := make(chan error, 1)
	var finished, removedWhileLocked bool
	require.NoError(t, withBranchOwnership(repo, func(_ string, _ map[string]BranchOwnership) error {
		go func() {
			var err error
			removedWhileLocked, err = m.TryRemoveCheckout(repo, expected)
			done <- err
		}()
		select {
		case err := <-done:
			finished = true
			require.ErrorIs(t, err, ErrOwnershipBusy)
			require.False(t, removedWhileLocked)
		case <-time.After(5 * time.Second):
		}
		return nil
	}))
	if !finished {
		err := <-done
		t.Fatalf("cleanup waited on the Git ownership lock, then returned %v", err)
	}
	require.DirExists(t, path)
	removed, err = m.TryRemoveCheckout(repo, expected)
	require.NoError(t, err)
	require.True(t, removed)
	require.NoDirExists(t, path)
}

func bugHuntPreservedFile(t *testing.T, path string) func() {
	t.Helper()
	const contents = "local work\n"
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o644))
	return func() {
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, contents, string(got))
	}
}

func TestBugHuntTicketCheckoutMissingRegistrationIsNotReused(t *testing.T) {
	repo := initRepo(t)
	m := New(t.TempDir())
	opts := CreateOpts{RepoPath: repo, RepoName: "repo", TaskID: "missing", Branch: "ticket/missing"}
	path, created, err := m.Create(opts)
	require.NoError(t, err)
	require.True(t, created)
	mustGit(t, path, "commit", "--allow-empty", "-m", "ticket work")
	oid := revParse(t, path, "HEAD")
	require.NoError(t, os.RemoveAll(path))

	got, created, err := m.Create(opts)
	require.ErrorIs(t, err, ErrRecoveryRequired)
	require.Empty(t, got)
	require.False(t, created)
	registered, err := FindWorktreeForBranch(repo, opts.Branch)
	require.NoError(t, err)
	require.Equal(t, path, registered, "a failed pickup must preserve Git's recovery metadata")

	mustGit(t, repo, "worktree", "remove", "--", path)
	got, created, err = m.Create(opts)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, path, got)
	require.Equal(t, oid, revParse(t, got, "HEAD"))
}
