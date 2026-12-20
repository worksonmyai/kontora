package worktree

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBranchMergeState(t *testing.T) {
	editedSquash := func(subject string) func(*testing.T, string, string, string) {
		return func(t *testing.T, repo, _, _ string) {
			mustGit(t, repo, "merge", "--squash", "work")
			require.NoError(t, os.WriteFile(filepath.Join(repo, "first"), []byte("edited\n"), 0o600))
			mustGit(t, repo, "add", "first")
			mustGit(t, repo, "commit", "-m", subject)
		}
	}
	for _, tc := range []struct {
		name, want    string
		setup         func(t *testing.T, repo, first, second string)
		commonSubject string
		noCommits     bool
		base          string
		alsoOrigin    bool
	}{
		{name: "fast-forward", want: "merged", setup: func(t *testing.T, repo, _, _ string) {
			mustGit(t, repo, "merge", "--ff-only", "work")
		}},
		{name: "merge commit", want: "merged", setup: func(t *testing.T, repo, _, _ string) {
			mustGit(t, repo, "merge", "--no-ff", "--no-edit", "work")
		}},
		{name: "cherry-picked commits", want: "merged", setup: cherryPickMergeFixture},
		{name: "cherry-picked commits with an empty commit", want: "merged", setup: func(t *testing.T, repo, first, second string) {
			mustGit(t, repo, "switch", "work")
			mustGit(t, repo, "commit", "--allow-empty", "-m", "empty")
			mustGit(t, repo, "switch", "main")
			cherryPickMergeFixture(t, repo, first, second)
		}},
		{name: "squash", want: "merged", setup: func(t *testing.T, repo, _, _ string) {
			mustGit(t, repo, "merge", "--squash", "work")
			mustGit(t, repo, "commit", "-m", "squash")
		}},
		{name: "squash after base change", want: "merged", setup: func(t *testing.T, repo, _, _ string) {
			exactCommitFile(t, repo, "base", "base\n")
			mustGit(t, repo, "merge", "--squash", "work")
			mustGit(t, repo, "commit", "-m", "squash")
		}},
		{name: "squash with edit", want: "unmerged", setup: editedSquash("squash")},
		{name: "edited squash with matching title", want: "merged", setup: editedSquash("fixture second")},
		{name: "edited squash with PR suffix", want: "merged", setup: editedSquash("fixture second (#847)")},
		{name: "title only in message body", want: "unmerged", setup: editedSquash("squash\n\nfixture second (#847)")},
		{name: "title before divergence", want: "unmerged", commonSubject: "fixture second"},
		{name: "merge with edited resolution", want: "unmerged", setup: func(t *testing.T, repo, first, second string) {
			mustGit(t, repo, "switch", "-c", "side", "main")
			side := exactCommitFile(t, repo, "side", "side\n")
			mustGit(t, repo, "switch", "work")
			mustGit(t, repo, "merge", "--no-ff", "--no-commit", "side")
			exactCommitFile(t, repo, "resolution", "merge-only line\n")
			mustGit(t, repo, "switch", "main")
			exactCommitFile(t, repo, "base", "base\n")
			mustGit(t, repo, "cherry-pick", first, second, side)
		}},
		{name: "no commits ahead", want: "merged", noCommits: true},
		{name: "unrelated history", base: "refs/heads/unrelated", setup: func(t *testing.T, repo, _, _ string) {
			mustGit(t, repo, "switch", "--orphan", "unrelated")
			exactCommitFile(t, repo, "unrelated", "unrelated\n")
		}},
		{name: "origin only", want: "merged", alsoOrigin: true, setup: func(t *testing.T, repo, _, second string) {
			mustGit(t, repo, "update-ref", "refs/remotes/origin/main", second)
		}},
		{name: "commits ahead", want: "unmerged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := initRepoWithBranch(t, "main")
			if tc.commonSubject != "" {
				mustGit(t, repo, "commit", "--allow-empty", "-m", tc.commonSubject)
			}
			mustGit(t, repo, "switch", "-c", "work")
			var first, second string
			if !tc.noCommits {
				first = exactCommitFile(t, repo, "first", "first\n")
				second = exactCommitFile(t, repo, "second", "second\n")
			}
			mustGit(t, repo, "switch", "main")
			if tc.setup != nil {
				tc.setup(t, repo, first, second)
			}
			bases := []string{"refs/heads/main"}
			if tc.base != "" {
				bases[0] = tc.base
			}
			if tc.alsoOrigin {
				bases = append(bases, "refs/remotes/origin/main")
			}
			before, err := mergeGit(t.Context(), repo, "count-objects", "-v")
			require.NoError(t, err)
			state, err := BranchMergeState(t.Context(), repo, "refs/heads/work", bases)
			require.NoError(t, err)
			require.Equal(t, tc.want, state)
			after, err := mergeGit(t.Context(), repo, "count-objects", "-v")
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

func cherryPickMergeFixture(t *testing.T, repo, first, second string) {
	t.Helper()
	exactCommitFile(t, repo, "base", "base\n")
	mustGit(t, repo, "cherry-pick", first, second)
}

func TestBranchMergeStateFromSubdirectory(t *testing.T) {
	repo := initRepoWithBranch(t, "main")
	mustGit(t, repo, "config", "diff.relative", "true")
	subdir := filepath.Join(repo, "sub")
	require.NoError(t, os.Mkdir(subdir, 0o700))
	mustGit(t, repo, "switch", "-c", "work")
	exactCommitFile(t, repo, "sub/first", "first\n")
	exactCommitFile(t, repo, "sub/second", "second\n")
	exactCommitFile(t, repo, "outside", "not merged\n")
	mustGit(t, repo, "switch", "main")
	mustGit(t, repo, "checkout", "work", "--", "sub/")
	mustGit(t, repo, "commit", "-m", "squash subdirectory only")
	state, err := BranchMergeState(t.Context(), subdir, "refs/heads/work", []string{"refs/heads/main"})
	require.NoError(t, err)
	require.Equal(t, "unmerged", state)
	mustGit(t, repo, "switch", "-c", "full", "main^")
	mustGit(t, repo, "merge", "--squash", "work")
	mustGit(t, repo, "commit", "-m", "squash entire branch")
	state, err = BranchMergeState(t.Context(), subdir, "refs/heads/work", []string{"refs/heads/full"})
	require.NoError(t, err)
	require.Equal(t, "merged", state)
}

func TestBranchMergeStateWithMissingLocalBlob(t *testing.T) {
	repo := initRepoWithBranch(t, "main")
	mustGit(t, repo, "switch", "-c", "work")
	work := exactCommitFile(t, repo, "work", "work\n")
	mustGit(t, repo, "switch", "main")
	exactCommitFile(t, repo, "base", "base\n")
	blob := revParse(t, repo, "HEAD:base")
	require.NoError(t, os.Remove(filepath.Join(repo, ".git", "objects", blob[:2], blob[2:])))
	const local = "refs/heads/main"
	_, err := BranchMergeState(t.Context(), repo, work, []string{local})
	require.Error(t, err)
	mustGit(t, repo, "switch", "-c", "tracking", "main^")
	exactCommitFile(t, repo, "other", "other base\n")
	mustGit(t, repo, "cherry-pick", work)
	bases := []string{local, "refs/remotes/origin/main"}
	for _, tc := range []struct{ name, ref string }{
		{"ancestry", work},
		{"patch", "tracking"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mustGit(t, repo, "update-ref", "refs/remotes/origin/main", tc.ref)
			state, err := BranchMergeState(t.Context(), repo, work, bases)
			require.NoError(t, err)
			require.Equal(t, "merged", state)
		})
	}
}

func TestReadRefs(t *testing.T) {
	repo := initRepoWithBranch(t, "main")
	oid := revParse(t, repo, "HEAD")
	mustGit(t, repo, "branch", "develop")
	const unicodeBranch = "main\u00a0backup"
	mustGit(t, repo, "switch", "-c", unicodeBranch)
	unicodeOID := exactCommitFile(t, repo, "backup", "backup\n")
	mustGit(t, repo, "switch", "main")
	mustGit(t, repo, "update-ref", "refs/remotes/origin/main", oid)
	mustGit(t, repo, "update-ref", "refs/remotes/origin/develop", oid)
	mustGit(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/develop")
	refs, err := ReadRefs(t.Context(), repo)
	require.NoError(t, err)
	require.Equal(t, oid, refs.OIDs["refs/heads/main"])
	require.Equal(t, unicodeOID, refs.OIDs["refs/heads/"+unicodeBranch])
	for _, tc := range []struct {
		base, target string
		refs         []string
	}{
		{"", "develop", []string{"refs/heads/develop", "refs/remotes/origin/develop"}},
		{" main ", "main", []string{"refs/heads/main", "refs/remotes/origin/main"}},
		{"origin/develop", "origin/develop", []string{"refs/remotes/origin/develop"}},
		{unicodeBranch, unicodeBranch, []string{"refs/heads/" + unicodeBranch}},
		{"missing", "", nil},
	} {
		t.Run(tc.base, func(t *testing.T) {
			target, bases := refs.MergeBases(tc.base, "main")
			require.Equal(t, tc.target, target)
			require.Equal(t, tc.refs, bases)
		})
	}
	mustGit(t, repo, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
	refs, err = ReadRefs(t.Context(), repo)
	require.NoError(t, err)
	target, _ := refs.MergeBases("", "develop")
	require.Equal(t, "main", target)
	target, bases := refs.MergeBases("", "main")
	require.Empty(t, target)
	require.Empty(t, bases)
	target, bases = refs.MergeBases("main", "main")
	require.Equal(t, "main", target)
	require.Equal(t, []string{"refs/heads/main", "refs/remotes/origin/main"}, bases)
}

func TestReadRefsGitCalls(t *testing.T) {
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	for _, tc := range []struct {
		name, target string
		setup        func(*testing.T, string)
		fallback     bool
	}{
		{name: "attached", target: "main"},
		{name: "origin HEAD wins", target: "develop", setup: func(t *testing.T, repo string) {
			mustGit(t, repo, "update-ref", "refs/remotes/origin/develop", "HEAD")
			mustGit(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/develop")
		}},
		{name: "unborn with tracking ref", target: "next", fallback: true, setup: func(t *testing.T, repo string) {
			mustGit(t, repo, "update-ref", "refs/remotes/origin/next", "HEAD")
			mustGit(t, repo, "switch", "--orphan", "next")
		}},
		{name: "HEAD outside local branches", fallback: true, setup: func(t *testing.T, repo string) {
			mustGit(t, repo, "update-ref", "refs/remotes/origin/other", "HEAD")
			mustGit(t, repo, "symbolic-ref", "HEAD", "refs/remotes/origin/other")
		}},
		{name: "detached", fallback: true, setup: func(t *testing.T, repo string) {
			mustGit(t, repo, "switch", "--detach")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := initRepoWithBranch(t, "main")
			if tc.setup != nil {
				tc.setup(t, repo)
			}
			bin := t.TempDir()
			calls := filepath.Join(bin, "calls")
			script := fmt.Sprintf(`#!/bin/sh
for arg do
  case "$arg" in rev-parse|for-each-ref|symbolic-ref) break ;; esac
done
echo "$arg" >> %q
exec %q "$@"
`, calls, realGit)
			require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700))
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			refs, err := ReadRefs(t.Context(), repo)
			require.NoError(t, err)
			target, _ := refs.MergeBases("", "work")
			require.Equal(t, tc.target, target)
			got, err := os.ReadFile(calls)
			require.NoError(t, err)
			want := "rev-parse\nfor-each-ref\n"
			if tc.fallback {
				want += "symbolic-ref\n"
			}
			require.Equal(t, want, string(got))
		})
	}
}

func TestMergeStateRestrictedGit(t *testing.T) {
	repo := initRepoWithBranch(t, "main")
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	bin := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
[ "$1" = '--no-lazy-fetch' ] && [ "$2" = '--no-replace-objects' ] || exit 90
[ "$GIT_CONFIG_NOSYSTEM$GIT_OPTIONAL_LOCKS$GIT_TERMINAL_PROMPT" = '100' ] || exit 91
[ "$GIT_CONFIG_GLOBAL$GIT_GRAFT_FILE" = '/dev/null/dev/null' ] || exit 92
[ -z "$GIT_DIR$GIT_WORK_TREE$GIT_OBJECT_DIRECTORY$GIT_CONFIG_PARAMETERS$GIT_SHALLOW_FILE" ] || exit 93
exec %q "$@"
`, realGit)
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_OBJECT_DIRECTORY", "GIT_CONFIG_PARAMETERS", "GIT_SHALLOW_FILE"} {
		t.Setenv(name, "invalid inherited override")
	}
	refs, err := ReadRefs(t.Context(), repo)
	require.NoError(t, err)
	state, err := BranchMergeState(t.Context(), repo, refs.OIDs["refs/heads/main"], []string{"refs/heads/main"})
	require.NoError(t, err)
	require.Equal(t, "merged", state)
}
