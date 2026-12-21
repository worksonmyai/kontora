package daemon

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestChangesCacheConcurrentMiss(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cacheable bool
		err       error
		wantCalls int
	}{
		{name: "cached", cacheable: true, wantCalls: 1},
		{name: "not retained", wantCalls: 2},
		{name: "failed", err: errors.New("git diff failed"), wantCalls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var cache changesCache
				key := changesKey{"repo", "dir", "base", "tip"}
				release := make(chan struct{})
				var calls atomic.Int32
				compare := func() (*cachedChanges, error) {
					calls.Add(1)
					<-release
					if tc.err != nil {
						return nil, tc.err
					}
					return &cachedChanges{key: key, cacheable: tc.cacheable}, nil
				}
				for range 8 {
					go func() {
						got, err := cache.get(key, compare)
						assert.ErrorIs(t, err, tc.err)
						if tc.err == nil && assert.NotNil(t, got) {
							assert.Equal(t, key, got.key)
						}
					}()
				}
				synctest.Wait()
				for _, other := range []changesKey{
					{"other", "dir", "base", "tip"},
					{"repo", "dir", "other", "tip"},
					{"repo", "dir", "base", "other"},
				} {
					got, err := cache.get(other, func() (*cachedChanges, error) {
						return &cachedChanges{key: other}, nil
					})
					assert.NoError(t, err)
					assert.Equal(t, other, got.key)
				}
				close(release)
				synctest.Wait()
				assert.EqualValues(t, 1, calls.Load())
				_, err := cache.get(key, compare)
				assert.ErrorIs(t, err, tc.err)
				assert.EqualValues(t, tc.wantCalls, calls.Load())
			})
		})
	}
}

func TestDaemon_GetOpeningChanges(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	mustGit(t, h.repoDir, "branch", "feature")
	writeFileOnBranch(t, h.repoDir, "feature", "a.txt", "one\n")
	for _, tc := range []struct {
		name   string
		base   string
		status ticket.Status
	}{
		{name: "default base", status: ticket.StatusHumanReview},
		{name: "explicit base", base: "main", status: ticket.StatusDone},
		{name: "archive redirect", status: ticket.StatusArchived},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tk := &ticket.Ticket{ID: "tst-chg", Path: h.repoDir, Status: tc.status, Branch: "feature", BaseBranch: tc.base}
			d.installTicketLocked(tk.ID, &ticketState{ticket: tk})
			ordinary, err := d.GetChanges(tk.ID)
			require.NoError(t, err)
			require.Len(t, ordinary.Files, 1)
			trace := filepath.Join(t.TempDir(), "git.trace")
			t.Setenv("GIT_TRACE", trace)
			got, err := d.GetOpeningChanges(tk.ID)
			require.NoError(t, err)
			if tc.status == ticket.StatusArchived {
				assert.Empty(t, got)
				assert.NoFileExists(t, trace)
				return
			}
			assert.Equal(t, web.OpeningChanges{ID: tk.ID, Path: tk.Path, BaseBranch: tc.base, ChangesInfo: ordinary}, got)
			assert.Equal(t, "main", got.Base)
		})
	}
}

func TestDaemon_GetChangesConcurrent(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	repo := h.repoDir
	mustGit(t, repo, "branch", "feature")
	writeFileOnBranch(t, repo, "feature", "a.txt", "one\n")
	mustGit(t, repo, "branch", "release", "main")
	mustGit(t, repo, "branch", "alias", "feature")
	tickets := []*ticket.Ticket{
		{ID: "tst-one", Path: repo, BaseBranch: "main", Branch: "feature"},
		{ID: "tst-two", Path: repo, BaseBranch: "release", Branch: "alias"},
	}
	for _, tk := range tickets {
		d.installTicketLocked(tk.ID, &ticketState{ticket: tk})
	}

	trace := filepath.Join(t.TempDir(), "git.trace")
	t.Setenv("GIT_TRACE", trace)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			tk := tickets[i%len(tickets)]
			got, err := d.GetChanges(tk.ID)
			if !assert.NoError(t, err) {
				return
			}
			assert.Equal(t, tk.Branch, got.Branch)
			assert.Equal(t, tk.BaseBranch, got.Base)
			if assert.Len(t, got.Files, 1) {
				assert.Equal(t, "a.txt", got.Files[0].Path)
				got.Files[0].Path = "mutated"
			}
		})
	}
	wg.Wait()
	commands, err := os.ReadFile(trace)
	require.NoError(t, err)
	assert.Equal(t, 8, strings.Count(string(commands), "git config --get remote.origin.url"))
	assert.Equal(t, 8, strings.Count(string(commands), "--is-shallow-repository"))
	assert.Equal(t, 1, strings.Count(string(commands), "git log "))
	assert.Equal(t, 1, strings.Count(string(commands), "git diff "))
}

func TestDaemon_GetChangesGitOverlays(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	repo := h.repoDir
	tk := &ticket.Ticket{ID: "tst-chg", Path: repo, BaseBranch: "main", Branch: "feature"}
	d.installTicketLocked(tk.ID, &ticketState{ticket: tk})
	mustGit(t, repo, "branch", "feature")
	mustGit(t, repo, "branch", "alternate")
	writeFileOnBranch(t, repo, "feature", "a.txt", "one\n")
	writeFileOnBranch(t, repo, "feature", "b.txt", "two\n")
	writeFileOnBranch(t, repo, "alternate", "other.txt", "three\n")
	get := func() web.ChangesInfo {
		t.Helper()
		changes, err := d.GetChanges(tk.ID)
		require.NoError(t, err)
		return changes
	}
	var original web.ChangesInfo
	t.Run("replacement after tip resolution", func(t *testing.T) {
		realGit, err := exec.LookPath("git")
		require.NoError(t, err)
		bin := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(`#!/bin/sh
set -e
if [ "$1" = log ]; then
    "$REAL_GIT" replace feature alternate
fi
exec "$REAL_GIT" "$@"
`), 0o700))
		t.Setenv("REAL_GIT", realGit)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		original, err = d.GetChanges(tk.ID)
		require.NoError(t, err)
	})
	require.Len(t, original.Commits, 2)
	require.Len(t, original.Files, 2)

	mustGit(t, repo, "pack-refs", "--all")
	replaced := get()
	require.Len(t, replaced.Commits, 1)
	assert.Equal(t, "add other.txt", replaced.Commits[0].Subject)
	assert.Equal(t, []web.FileChangeInfo{{Path: "other.txt", Added: 1}}, replaced.Files)
	mustGit(t, repo, "replace", "-f", "feature", "feature~1")
	assert.Equal(t, []web.FileChangeInfo{{Path: "a.txt", Added: 1}}, get().Files)
	mustGit(t, repo, "replace", "-d", "feature")
	assert.Equal(t, original, get())

	revisions, err := runGit(repo, "rev-parse", "feature", "main")
	require.NoError(t, err)
	tips := strings.Fields(revisions)
	shallow := filepath.Join(repo, ".git", "shallow")
	require.NoError(t, os.WriteFile(shallow, []byte(tips[0]+"\n"), 0o600))
	_, err = d.GetChanges(tk.ID)
	require.Error(t, err, "the shallow branch has no merge base")
	require.NoError(t, os.Remove(shallow))
	assert.Equal(t, original, get())

	grafts := filepath.Join(repo, ".git", "info", "grafts")
	require.NoError(t, os.WriteFile(grafts, []byte(strings.Join(tips, " ")+"\n"), 0o600))
	assert.Len(t, get().Commits, 1)
	require.NoError(t, os.Remove(grafts))
	assert.Equal(t, original, get())

	attributes := filepath.Join(repo, ".git", "info", "attributes")
	require.NoError(t, os.WriteFile(attributes, []byte("*.txt binary\n"), 0o600))
	assert.Zero(t, get().Files[0].Added)
	require.NoError(t, os.Remove(attributes))
	assert.Equal(t, original, get())
}
