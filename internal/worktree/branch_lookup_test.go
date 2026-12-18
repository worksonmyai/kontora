package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const testBranch = "feature/merge"

type branchFixture struct {
	seed, origin, repo string
}

// newBranchFixture returns a checkout cloned from a local bare origin, plus a
// seed repository that can push commits the checkout has not fetched.
func newBranchFixture(t *testing.T) branchFixture {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	seed := initRepo(t)
	root := t.TempDir()
	f := branchFixture{seed: seed, origin: filepath.Join(root, "origin.git"), repo: filepath.Join(root, "checkout")}
	mustGit(t, seed, "clone", "--bare", seed, f.origin)
	mustGit(t, seed, "remote", "add", "origin", f.origin)
	mustGit(t, root, "clone", "--no-tags", f.origin, f.repo)
	mustGit(t, f.repo, "config", "user.name", "Branch Test")
	mustGit(t, f.repo, "config", "user.email", "branch@example.invalid")
	return f
}

// commitOn adds an empty commit to ref without checking it out.
func commitOn(t *testing.T, repo, ref, parent, message string) string {
	t.Helper()
	tree, err := gitOutput(repo, "rev-parse", parent+"^{tree}")
	require.NoError(t, err)
	oid, err := gitOutput(repo, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit-tree", tree, "-p", parent, "-m", message)
	require.NoError(t, err)
	mustGit(t, repo, "update-ref", ref, oid)
	return oid
}

func (f branchFixture) pushSeed(t *testing.T, parent, message string) string {
	t.Helper()
	oid := commitOn(t, f.seed, "refs/heads/"+testBranch, parent, message)
	mustGit(t, f.seed, "push", "-f", "origin", oid+":refs/heads/"+testBranch)
	return oid
}

func TestLookupBranch(t *testing.T) {
	type want struct {
		source, status string
		sha, origin    func(f branchFixture) string
	}
	ref := func(dir func(branchFixture) string, r string) func(branchFixture) string {
		return func(f branchFixture) string { return prFixtureRef(t, dir(f), r) }
	}
	repo := func(f branchFixture) string { return f.repo }
	seed := func(f branchFixture) string { return f.seed }
	none := func(branchFixture) string { return "" }
	for _, tc := range []struct {
		name         string
		branch, base string
		setup        func(t *testing.T, f branchFixture)
		want         want
	}{
		{name: "local only keeps unpublished commit", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
		}, want: want{source: "local", sha: ref(repo, "refs/heads/"+testBranch), origin: none}},
		{name: "origin only with stale tracking ref", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			f.pushSeed(t, "main", "remote work")
			mustGit(t, f.repo, "update-ref", "refs/remotes/origin/"+testBranch, "main")
		}, want: want{source: "origin", sha: ref(seed, "refs/heads/"+testBranch), origin: ref(seed, "refs/heads/"+testBranch)}},
		{name: "local ahead of origin", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			pushed := f.pushSeed(t, "main", "remote work")
			mustGit(t, f.repo, "fetch", "origin", testBranch)
			commitOn(t, f.repo, "refs/heads/"+testBranch, pushed, "local work")
		}, want: want{source: "local", sha: ref(repo, "refs/heads/"+testBranch), origin: ref(seed, "refs/heads/"+testBranch)}},
		{name: "same tip", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			f.pushSeed(t, "main", "remote work")
			mustGit(t, f.repo, "fetch", "origin", testBranch+":"+testBranch)
		}, want: want{source: "local", sha: ref(seed, "refs/heads/"+testBranch), origin: ref(seed, "refs/heads/"+testBranch)}},
		{name: "local behind unfetched origin", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			pushed := f.pushSeed(t, "main", "first")
			mustGit(t, f.repo, "fetch", "origin", testBranch+":"+testBranch)
			f.pushSeed(t, pushed, "second")
		}, want: want{status: BranchUnknown}},
		{name: "local behind fetched origin", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			pushed := f.pushSeed(t, "main", "first")
			mustGit(t, f.repo, "fetch", "origin", testBranch+":"+testBranch)
			f.pushSeed(t, pushed, "second")
			mustGit(t, f.repo, "fetch", "origin")
		}, want: want{status: BranchBehind}},
		{name: "diverged from unfetched origin", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			f.pushSeed(t, "main", "remote")
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local")
		}, want: want{status: BranchUnknown}},
		{name: "diverged", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			f.pushSeed(t, "main", "remote")
			mustGit(t, f.repo, "fetch", "origin")
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local")
		}, want: want{status: BranchDiverged}},
		{name: "missing head", branch: testBranch, want: want{status: BranchMissing}},
		{name: "missing base", branch: testBranch, base: "release", setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
			commitOn(t, f.repo, "refs/heads/release", "main", "local base only")
		}, want: want{status: BranchMissing}},
		{name: "main", branch: "main", want: want{status: BranchUnsafe}},
		{name: "head is the base", branch: "release", base: "release", setup: func(t *testing.T, f branchFixture) {
			mustGit(t, f.seed, "push", "origin", "main:refs/heads/release")
		}, want: want{status: BranchUnsafe}},
		{name: "head is origin default", branch: "trunk", setup: func(t *testing.T, f branchFixture) {
			mustGit(t, f.seed, "push", "origin", "main:refs/heads/trunk")
			mustGit(t, f.origin, "symbolic-ref", "HEAD", "refs/heads/trunk")
		}, want: want{status: BranchUnsafe}},
		{name: "symbolic ref", branch: "alias", setup: func(t *testing.T, f branchFixture) {
			mustGit(t, f.repo, "symbolic-ref", "refs/heads/alias", "refs/heads/main")
		}, want: want{status: BranchUnsafe}},
		{name: "symbolic ref on origin", branch: "alias", setup: func(t *testing.T, f branchFixture) {
			mustGit(t, f.origin, "symbolic-ref", "refs/heads/alias", "refs/heads/main")
		}, want: want{status: BranchUnsafe}},
		{name: "symbolic base on origin", branch: testBranch, base: "alias", setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
			mustGit(t, f.origin, "symbolic-ref", "refs/heads/alias", "refs/heads/main")
		}, want: want{status: BranchUnsafe}},
		{name: "differs from a local branch only in case", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+strings.ToUpper(testBranch), "main", "other branch")
		}, want: want{status: BranchUnsafe}},
		{name: "checked out elsewhere", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
			mustGit(t, f.repo, "worktree", "add", filepath.Join(t.TempDir(), "other"), testBranch)
		}, want: want{status: BranchOccupied}},
		{name: "origin unreachable", branch: testBranch, setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
			mustGit(t, f.repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
		}, want: want{status: BranchNetwork}},
		{name: "option-like name", branch: "-x", want: want{status: BranchInvalid}},
		{name: "ref path", branch: "refs/heads/x", want: want{status: BranchInvalid}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBranchFixture(t)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			before, err := gitOutput(f.repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/remotes")
			require.NoError(t, err)
			got, err := LookupBranch(context.Background(), f.repo, tc.branch, tc.base, nil)
			after, refErr := gitOutput(f.repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/remotes", "refs/kontora")
			require.NoError(t, refErr)
			require.Equal(t, before, after, "lookup must not move or create refs")
			if tc.want.status != "" {
				var lookupErr *BranchLookupError
				require.True(t, errors.As(err, &lookupErr), "error %v", err)
				require.Equal(t, tc.want.status, lookupErr.Status, lookupErr.Message)
				if tc.want.status == BranchUnknown {
					require.False(t, hasCommit(context.Background(), f.repo, prFixtureRef(t, f.seed, "refs/heads/"+testBranch)), "lookup must not fetch")
				}
				return
			}
			require.NoError(t, err)
			require.Equal(t, BranchLookup{
				Branch: tc.branch, Source: tc.want.source, SHA: tc.want.sha(f), OriginSHA: tc.want.origin(f),
				Base: "main", BaseSHA: prFixtureRef(t, f.seed, "refs/heads/main"),
			}, got)
		})
	}
}

func branchCheckoutOpts(t *testing.T, f branchFixture, lookup BranchLookup) (*Manager, CreateOpts) {
	t.Helper()
	return New(filepath.Join(filepath.Dir(f.repo), "worktrees")), CreateOpts{
		RepoPath: f.repo, RepoName: "checkout", TaskID: "tst-branch", Branch: lookup.Branch, Base: lookup.Base,
		ExistingBranch: &BranchCheckout{Source: lookup.Source, Head: lookup.SHA, Base: lookup.Base, BaseHead: lookup.BaseSHA},
	}
}

// handoverSource is where another ticket's checkout sits in TestExistingBranchCheckout.
func handoverSource(f branchFixture) string {
	return filepath.Join(filepath.Dir(f.repo), "worktrees", "checkout", "tst-source")
}

func TestExistingBranchCheckout(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// setup prepares refs before lookup; change alters them after the save.
		setup, change func(t *testing.T, f branchFixture)
		// handover offers the checkout at handoverSource.
		handover bool
		wantErr  string
	}{
		{name: "local unpublished commit", setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
		}},
		{name: "origin only", setup: func(t *testing.T, f branchFixture) {
			f.pushSeed(t, "main", "remote work")
		}},
		{name: "local moved after save", setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
		}, change: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "refs/heads/"+testBranch, "later")
		}, wantErr: "moved or was deleted"},
		{name: "local deleted after save", setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
		}, change: func(t *testing.T, f branchFixture) {
			mustGit(t, f.repo, "branch", "-D", testBranch)
		}, wantErr: "moved or was deleted"},
		{name: "origin advanced past local", setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
		}, change: func(t *testing.T, f branchFixture) {
			f.pushSeed(t, "main", "remote")
		}, wantErr: "does not contain"},
		{name: "origin moved after save", setup: func(t *testing.T, f branchFixture) {
			f.pushSeed(t, "main", "remote work")
		}, change: func(t *testing.T, f branchFixture) {
			f.pushSeed(t, "refs/heads/"+testBranch, "more")
		}, wantErr: "moved or was deleted"},
		{name: "local appeared for origin source", setup: func(t *testing.T, f branchFixture) {
			f.pushSeed(t, "main", "remote work")
		}, change: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local")
		}, wantErr: "different commit"},
		{name: "base force-pushed", setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
		}, change: func(t *testing.T, f branchFixture) {
			orphan := mustOutput(t, f.seed, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit-tree", "-m", "orphan", "main^{tree}")
			mustGit(t, f.seed, "push", "-f", "origin", orphan+":refs/heads/main")
		}, wantErr: "saved base commit"},
		{name: "occupied elsewhere", setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
		}, change: func(t *testing.T, f branchFixture) {
			mustGit(t, f.repo, "worktree", "add", filepath.Join(t.TempDir(), "other"), testBranch)
		}, wantErr: "outside this ticket's worktree"},
		{name: "taken over from another ticket", setup: func(t *testing.T, f branchFixture) {
			commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
		}, change: func(t *testing.T, f branchFixture) {
			mustGit(t, f.repo, "worktree", "add", handoverSource(f), testBranch)
		}, handover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBranchFixture(t)
			tc.setup(t, f)
			lookup, err := LookupBranch(ctx, f.repo, testBranch, "", nil)
			require.NoError(t, err)
			if tc.change != nil {
				tc.change(t, f)
			}
			m, opts := branchCheckoutOpts(t, f, lookup)
			if tc.handover {
				common, err := CommonDir(f.repo)
				require.NoError(t, err)
				source, err := resolvedPath(handoverSource(f))
				require.NoError(t, err)
				opts.Handover = &Handover{From: Checkout{Repository: common, Path: source, Branch: testBranch}}
			}
			before, err := gitOutput(f.repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/remotes")
			require.NoError(t, err)
			path, created, err := m.CreateContext(ctx, opts)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.NoDirExists(t, m.Path(opts.RepoName, opts.TaskID))
				after, refErr := gitOutput(f.repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/remotes")
				require.NoError(t, refErr)
				require.Equal(t, before, after, "a refused checkout must not move or create refs")
				return
			}
			require.NoError(t, err)
			require.True(t, created)
			if tc.handover {
				require.NoDirExists(t, handoverSource(f))
			}
			require.NoError(t, CheckBranch(f.repo, path, testBranch))
			require.Equal(t, lookup.SHA, prFixtureRef(t, path, "HEAD"))
			require.True(t, hasCommit(ctx, f.repo, lookup.BaseSHA))
			require.Equal(t, "refs/heads/main", strings.TrimSpace(mustOutput(t, f.repo, "symbolic-ref", "HEAD")), "the main checkout stays on main")
		})
	}
}

func TestExistingBranchCheckoutReuseAndRetry(t *testing.T) {
	ctx := context.Background()
	f := newBranchFixture(t)
	commitOn(t, f.repo, "refs/heads/"+testBranch, "main", "local work")
	lookup, err := LookupBranch(ctx, f.repo, testBranch, "", nil)
	require.NoError(t, err)
	m, opts := branchCheckoutOpts(t, f, lookup)
	path, created, err := m.CreateContext(ctx, opts)
	require.NoError(t, err)
	require.True(t, created)

	_, _, err = m.CreateContext(ctx, opts)
	require.ErrorContains(t, err, "not recorded for this ticket", "an unrecorded checkout is not reused")

	common, err := CommonDir(f.repo)
	require.NoError(t, err)
	own := &Checkout{Repository: common, Path: path, Branch: testBranch}
	opts.ExistingBranch.PriorCheckout = own
	mustGit(t, path, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "--allow-empty", "-m", "ticket work")
	work := prFixtureRef(t, path, "HEAD")
	reused, created, err := m.CreateContext(ctx, opts)
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, path, reused)
	require.Equal(t, work, prFixtureRef(t, path, "HEAD"), "retry keeps the ticket's commit")

	_, err = LookupBranch(ctx, f.repo, testBranch, "", nil)
	var lookupErr *BranchLookupError
	require.ErrorAs(t, err, &lookupErr)
	require.Equal(t, BranchOccupied, lookupErr.Status)
	refreshed, err := LookupBranch(ctx, f.repo, testBranch, "", own)
	require.NoError(t, err, "the ticket's own checkout does not occupy the branch")
	require.Equal(t, work, refreshed.SHA)

	_, _, err = m.CreateContext(ctx, CreateOpts{RepoPath: f.repo, RepoName: "checkout", TaskID: "tst-other", Branch: testBranch})
	require.ErrorContains(t, err, "another ticket's pull request or branch input", "a work branch does not reuse a branch input checkout")

	mustGit(t, path, "reset", "--hard", "main")
	_, _, err = m.CreateContext(ctx, opts)
	require.ErrorIs(t, err, ErrRecoveryRequired)
	require.ErrorContains(t, err, "no longer contains the ticket's starting commit", "a registered checkout reset past the start is refused")
	mustGit(t, path, "reset", "--hard", work)

	keepRef := "refs/kontora/branch-base/" + filepath.Base(path)
	require.Equal(t, lookup.BaseSHA, prFixtureRef(t, f.repo, keepRef), "the base commit stays reachable")
	require.NoError(t, m.RemoveAt(f.repo, path))
	_, err = gitOutput(f.repo, "rev-parse", "--verify", "--quiet", keepRef)
	require.Error(t, err, "removing the checkout drops the base ref")
	restored, created, err := m.CreateContext(ctx, opts)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, path, restored)
	require.Equal(t, work, prFixtureRef(t, path, "HEAD"), "a recorded checkout is restored at the ticket's tip")

	mustGit(t, f.repo, "worktree", "remove", path)
	opts.ExistingBranch.ExistingOnly = true
	_, _, err = m.CreateContext(ctx, opts)
	require.ErrorIs(t, err, ErrRecoveryRequired)

	opts.ExistingBranch.ExistingOnly = false
	mustGit(t, f.repo, "update-ref", "refs/heads/"+testBranch, "main")
	_, _, err = m.CreateContext(ctx, opts)
	require.ErrorContains(t, err, "no longer contains the ticket's starting commit")
	require.NoDirExists(t, path)
}

func mustOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitOutput(dir, args...)
	require.NoError(t, err)
	return out
}
