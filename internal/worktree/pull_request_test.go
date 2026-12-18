package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const testPRBranch = "feature/pull-request"

func pullRequestFixture(t *testing.T) (*Manager, CreateOpts, string, string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ALLOW_PROTOCOL", "file:ssh")
	seed := initRepo(t)
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	repo := filepath.Join(root, "checkout")
	mustGit(t, seed, "clone", "--bare", seed, origin)
	mustGit(t, seed, "switch", "-c", testPRBranch)
	mustGit(t, seed, "commit", "--allow-empty", "-m", "saved PR head")
	saved := prFixtureRef(t, seed, "HEAD")
	mustGit(t, seed, "commit", "--allow-empty", "-m", "new PR head")
	tip := prFixtureRef(t, seed, "HEAD")
	mustGit(t, seed, "push", origin, "HEAD:refs/heads/"+testPRBranch)
	mustGit(t, seed, "push", origin, "refs/heads/main:refs/heads/unrelated")
	mustGit(t, root, "clone", "--single-branch", "--no-tags", origin, repo)
	mustGit(t, repo, "config", "user.name", "PR Test")
	mustGit(t, repo, "config", "user.email", "pr@example.invalid")
	mustGit(t, repo, "remote", "set-url", "origin", "git@github.com:example-org/widget.git")
	ssh := filepath.Join(root, "fixture-ssh")
	// Use a local upload-pack for the GitHub-shaped origin. No SSH connection is made.
	require.NoError(t, os.WriteFile(ssh, []byte(`#!/bin/sh
[ "$1" = 'git@github.com' ] && [ "$2" = "git-upload-pack 'example-org/widget.git'" ] || exit 99
exec git upload-pack "$PR_TEST_ORIGIN"
`), 0o700))
	t.Setenv("GIT_SSH_VARIANT", "simple")
	t.Setenv("GIT_SSH_COMMAND", ssh)
	t.Setenv("PR_TEST_ORIGIN", origin)
	return New(filepath.Join(root, "worktrees")), CreateOpts{
		RepoPath: repo, RepoName: "widget", TaskID: "tst-pr", Branch: testPRBranch, Base: "main",
		PullRequest: &PullRequestCheckout{Repository: "example-org/widget", Head: saved},
	}, origin, tip
}

func prFixtureRef(t *testing.T, dir, ref string) string {
	t.Helper()
	oid, err := gitOutput(dir, "rev-parse", "--verify", ref)
	require.NoError(t, err)
	return oid
}

func TestPullRequestCheckoutFetchAndReuse(t *testing.T) {
	m, opts, origin, tip := pullRequestFixture(t)
	repo := opts.RepoPath
	base := prFixtureRef(t, repo, "refs/heads/main")
	tracking := "refs/remotes/origin/" + testPRBranch
	mustGit(t, repo, "update-ref", tracking, base)
	mustGit(t, repo, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/poisoned/*")
	mustGit(t, repo, "config", "fetch.prune", "true")
	mustGit(t, repo, "config", "fetch.pruneTags", "true")
	mustGit(t, repo, "tag", "local-only-tag")

	path, created, err := m.Create(opts)
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, CheckBranch(repo, path, testPRBranch))
	require.Equal(t, tip, prFixtureRef(t, path, "HEAD"))
	require.Equal(t, base, prFixtureRef(t, repo, tracking), "the checkout must not use a stale tracking ref")
	require.Equal(t, base, prFixtureRef(t, repo, "refs/tags/local-only-tag"))
	refs, err := gitOutput(repo, "for-each-ref", "refs/kontora/pr-fetch", "refs/remotes/poisoned")
	require.NoError(t, err)
	require.Empty(t, refs)
	common, err := CommonDir(repo)
	require.NoError(t, err)
	opts.PullRequest.PriorCheckout = &Checkout{Repository: common, Branch: testPRBranch, Path: path}

	mustGit(t, path, "commit", "--allow-empty", "-m", "local ticket work")
	local := prFixtureRef(t, path, "HEAD")
	dirty := filepath.Join(path, "local-notes")
	require.NoError(t, os.WriteFile(dirty, []byte("unfinished\n"), 0o600))
	gotPath, created, err := m.Create(opts)
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, path, gotPath)
	require.Equal(t, local, prFixtureRef(t, gotPath, "HEAD"))
	require.FileExists(t, dirty)

	removed, err := m.TryRemoveCheckout(repo, *opts.PullRequest.PriorCheckout)
	require.ErrorIs(t, err, ErrDirtyWorktree)
	require.False(t, removed)
	require.NoError(t, os.Remove(dirty))
	removed, err = m.TryRemoveCheckout(repo, *opts.PullRequest.PriorCheckout)
	require.NoError(t, err)
	require.True(t, removed)
	require.Equal(t, local, prFixtureRef(t, repo, branchRef(testPRBranch)))
	require.Equal(t, tip, prFixtureRef(t, origin, branchRef(testPRBranch)), "checkout and cleanup must not change origin")

	gotPath, created, err = m.Create(opts)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, local, prFixtureRef(t, gotPath, "HEAD"))

	next, err := gitOutput(origin, "-c", "user.name=PR Test", "-c", "user.email=pr@example.invalid", "commit-tree", tip+"^{tree}", "-p", tip, "-m", "someone updated the PR")
	require.NoError(t, err)
	mustGit(t, origin, "update-ref", branchRef(testPRBranch), next)
	require.NoError(t, os.WriteFile(dirty, []byte("unfinished after origin moved\n"), 0o600))
	_, _, err = m.Create(opts)
	require.ErrorContains(t, err, "behind or diverged")
	require.Equal(t, local, prFixtureRef(t, path, "HEAD"))
	require.FileExists(t, dirty)
}

func TestPullRequestCheckoutRequiresRecordedOwnership(t *testing.T) {
	m, opts, _, tip := pullRequestFixture(t)
	path, _, err := m.Create(opts)
	require.NoError(t, err)
	_, _, err = m.Create(opts)
	require.ErrorContains(t, err, "not recorded for this ticket")
	require.Equal(t, tip, prFixtureRef(t, path, "HEAD"))

	opts.PullRequest.InterruptedAdd = path + "-other"
	_, _, err = m.Create(opts)
	require.ErrorContains(t, err, "inspect interrupted checkout")

	opts.PullRequest.InterruptedAdd = path
	got, created, err := m.Create(opts)
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, path, got)
}

func TestPullRequestCheckoutHandover(t *testing.T) {
	for _, tc := range []struct {
		name string
		// change runs in the other ticket's checkout before the handover.
		change func(t *testing.T, path string)
		// elsewhere names a checkout Git does not register for the branch.
		elsewhere bool
		wantErr   string
	}{
		{name: "ignored files move with the checkout"},
		{name: "untracked file", change: func(t *testing.T, path string) {
			require.NoError(t, os.WriteFile(filepath.Join(path, "notes"), []byte("unfinished\n"), 0o600))
		}, wantErr: "uncommitted changes or untracked files"},
		{name: "locked", change: func(t *testing.T, path string) {
			mustGit(t, path, "worktree", "lock", path)
		}, wantErr: "locked or prunable"},
		{name: "unpushed commit", change: func(t *testing.T, path string) {
			mustGit(t, path, "commit", "--allow-empty", "-m", "work the pull request does not have")
		}, wantErr: "does not have a recorded checkout"},
		{name: "another checkout named", elsewhere: true, wantErr: "outside this ticket's worktree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, opts, origin, tip := pullRequestFixture(t)
			ref := branchRef(opts.Branch)
			mustGit(t, opts.RepoPath, "fetch", origin, ref+":"+ref)
			source := m.Path(opts.RepoName, "tst-source")
			mustGit(t, opts.RepoPath, "worktree", "add", source, opts.Branch)
			source, err := resolvedPath(source)
			require.NoError(t, err)
			common, err := CommonDir(opts.RepoPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(common, "info", "exclude"), []byte("node_modules/\n"), 0o600))
			require.NoError(t, os.MkdirAll(filepath.Join(source, "node_modules"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(source, "node_modules", "pkg"), []byte("installed\n"), 0o600))
			if tc.change != nil {
				tc.change(t, source)
			}
			from := Checkout{Repository: common, Path: source, Branch: opts.Branch}
			if tc.elsewhere {
				from.Path = filepath.Join(t.TempDir(), "other")
			}
			var moved string
			opts.Handover = &Handover{From: from, AfterMove: func(path string) error {
				moved = path
				return nil
			}}

			path, created, err := m.Create(opts)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.False(t, created)
				require.Empty(t, moved)
				require.NoError(t, CheckBranch(opts.RepoPath, source, opts.Branch), "a refused handover keeps the other checkout")
				require.NoDirExists(t, m.Path(opts.RepoName, opts.TaskID))
				return
			}
			require.NoError(t, err)
			require.True(t, created)
			require.Equal(t, path, moved)
			require.NoDirExists(t, source)
			require.NoError(t, CheckBranch(opts.RepoPath, path, opts.Branch))
			require.Equal(t, tip, prFixtureRef(t, path, "HEAD"))
			require.FileExists(t, filepath.Join(path, "node_modules", "pkg"))
		})
	}
}

func TestPullRequestCheckoutRespectsBranchLease(t *testing.T) {
	m, opts, _, _ := pullRequestFixture(t)
	err := ReserveBranch(opts.RepoPath, opts.Branch, BranchOwnership{BoardID: "board", ObjectiveID: "objective", Generation: 1})
	require.NoError(t, err)
	_, _, err = m.Create(opts)
	require.ErrorIs(t, err, ErrOwnedBranch)
	require.NoDirExists(t, m.Path(opts.RepoName, opts.TaskID))
}

func TestPullRequestCheckoutRefusesWrongCode(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		setup        func(*testing.T, *Manager, *CreateOpts, string, string)
	}{
		{"wrong origin", "origin fetch URL does not identify", func(t *testing.T, _ *Manager, opts *CreateOpts, _, _ string) {
			mustGit(t, opts.RepoPath, "remote", "set-url", "origin", "git@github.com:another-org/widget.git")
		}},
		{"separate push origin", "origin push URL does not identify", func(t *testing.T, _ *Manager, opts *CreateOpts, _, _ string) {
			mustGit(t, opts.RepoPath, "remote", "set-url", "--push", "origin", "git@github.com:another-org/widget.git")
		}},
		{"origin rewrite", "origin fetch URL does not identify", func(t *testing.T, _ *Manager, opts *CreateOpts, origin, _ string) {
			mustGit(t, opts.RepoPath, "config", "url."+origin+".insteadOf", "git@github.com:example-org/widget.git")
		}},
		{"subdirectory", "root of a Git checkout", func(t *testing.T, _ *Manager, opts *CreateOpts, _, _ string) {
			opts.RepoPath = filepath.Join(opts.RepoPath, "subdirectory")
			require.NoError(t, os.Mkdir(opts.RepoPath, 0o755))
		}},
		{"unsafe head refspec", "invalid ref", func(_ *testing.T, _ *Manager, opts *CreateOpts, _, _ string) {
			opts.Branch = "feature/x:refs/heads/main"
		}},
		{"head is base", "is the base branch", func(_ *testing.T, _ *Manager, opts *CreateOpts, _, _ string) {
			opts.Base = opts.Branch
		}},
		{"head is remote default", "is the default branch on origin", func(t *testing.T, _ *Manager, opts *CreateOpts, origin, _ string) {
			mustGit(t, origin, "symbolic-ref", "HEAD", branchRef(opts.Branch))
		}},
		{"deleted base", "does not exist on origin", func(_ *testing.T, _ *Manager, opts *CreateOpts, _, _ string) {
			opts.Base = "missing"
		}},
		{"deleted head with stale local and tracking branches", "fetch refs/heads/feature/pull-request", func(t *testing.T, _ *Manager, opts *CreateOpts, origin, _ string) {
			mustGit(t, origin, "update-ref", "-d", branchRef(opts.Branch))
			mustGit(t, origin, "tag", opts.Branch, "HEAD")
			mustGit(t, opts.RepoPath, "branch", opts.Branch, "main")
			mustGit(t, opts.RepoPath, "update-ref", "refs/remotes/origin/"+opts.Branch, "main")
		}},
		{"head no longer contains saved commit", "no longer contains the saved pull request commit", func(t *testing.T, _ *Manager, opts *CreateOpts, origin, _ string) {
			mustGit(t, origin, "update-ref", branchRef(opts.Branch), "refs/heads/main")
		}},
		{"behind local branch", "behind or diverged", func(t *testing.T, _ *Manager, opts *CreateOpts, _, _ string) {
			mustGit(t, opts.RepoPath, "branch", opts.Branch, "main")
		}},
		{"diverged local branch", "behind or diverged", func(t *testing.T, _ *Manager, opts *CreateOpts, _, _ string) {
			mustGit(t, opts.RepoPath, "switch", "-c", opts.Branch)
			mustGit(t, opts.RepoPath, "commit", "--allow-empty", "-m", "unrelated local branch")
			mustGit(t, opts.RepoPath, "switch", "main")
		}},
		{"unowned local branch with unpushed work", "does not have a recorded checkout", func(t *testing.T, _ *Manager, opts *CreateOpts, origin, _ string) {
			ref := branchRef(opts.Branch)
			mustGit(t, opts.RepoPath, "fetch", origin, ref+":"+ref)
			mustGit(t, opts.RepoPath, "switch", opts.Branch)
			mustGit(t, opts.RepoPath, "commit", "--allow-empty", "-m", "someone else's local work")
			mustGit(t, opts.RepoPath, "switch", "main")
		}},
		{"foreign worktree", "outside this ticket's worktree", func(t *testing.T, _ *Manager, opts *CreateOpts, _, _ string) {
			mustGit(t, opts.RepoPath, "worktree", "add", "-b", opts.Branch, filepath.Join(t.TempDir(), "other"), "main")
		}},
		{"prunable worktree", "incomplete or prunable", func(t *testing.T, m *Manager, opts *CreateOpts, _, _ string) {
			path := m.Path(opts.RepoName, opts.TaskID)
			mustGit(t, opts.RepoPath, "worktree", "add", "-b", opts.Branch, path, "main")
			require.NoError(t, os.RemoveAll(path))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, opts, origin, tip := pullRequestFixture(t)
			tc.setup(t, m, &opts, origin, tip)
			readLocal := func() string {
				cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", branchRef(opts.Branch))
				cmd.Dir = opts.RepoPath
				out, _ := cmd.Output()
				return string(out)
			}
			before := readLocal()
			_, created, err := m.Create(opts)
			require.ErrorContains(t, err, tc.reason)
			require.False(t, created)
			require.Equal(t, before, readLocal())
			require.NoDirExists(t, m.Path(opts.RepoName, opts.TaskID))
		})
	}
}
