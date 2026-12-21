package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/watcher"
)

func TestRegisteredRemovals(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	write := func(id string) string {
		return h.writeTicket(id+".md", h.taskMD(id, "open", "one-stage"))
	}
	gone := write("tst-gone")
	replaced := write("tst-replaced")
	link := write("tst-link")
	loop := write("tst-loop")
	for i := range 300 {
		write(fmt.Sprintf("tst-%04d", i))
	}
	require.NoError(t, d.initialScan(h.tasksDir))
	for _, path := range []string{gone, replaced, link, loop} {
		require.NoError(t, os.Remove(path))
	}
	require.NoError(t, os.Symlink(gone, link))
	require.NoError(t, os.Symlink(loop, loop))

	d.reconcileRegisteredRemovals()
	require.Len(t, d.watchRetries, 3)
	for _, path := range []string{gone, replaced, link} {
		require.Contains(t, d.watchRetries, path)
	}
	deadline := d.watchRetries[gone].confirmAfter
	require.False(t, deadline.IsZero())
	d.reconcileRegisteredRemovals()
	require.Equal(t, deadline, d.watchRetries[gone].confirmAfter)
	require.Contains(t, d.tickets, "tst-gone")
	write("tst-replaced")
	d.recheckWatchedTickets(time.Now().Add(ticketRemovalGrace))
	require.NotContains(t, d.tickets, "tst-gone")
	for _, id := range []string{"tst-replaced", "tst-link", "tst-loop"} {
		require.Contains(t, d.tickets, id)
	}
}

func TestRegisteredRemovalsMixedDirectories(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	for _, tc := range []struct {
		name                  string
		registered, unrelated int
	}{
		{"small", 1, 0},
		{"dense", 100, 0},
		{"sparse", 100, 500},
	} {
		dir := t.TempDir()
		for i := range tc.registered + tc.unrelated {
			id := fmt.Sprintf("%s-%03d", tc.name, i)
			path := filepath.Join(dir, id+".md")
			if i < tc.registered {
				d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id}, filePath: path})
			}
			if i != 0 {
				require.NoError(t, os.WriteFile(path, nil, 0o600))
			}
		}
	}
	d.reconcileRegisteredRemovals()
	require.Len(t, d.watchRetries, 3)
	for _, id := range []string{"small-000", "dense-000", "sparse-000"} {
		require.Contains(t, d.watchRetries, d.tickets[id].filePath)
	}
}

func TestRemovalCandidatesSkipOnlyRegularFiles(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "regular.md")
	link := filepath.Join(dir, "link.md")
	subdir := filepath.Join(dir, "subdir.md")
	missing := filepath.Join(dir, "missing.md")
	require.NoError(t, os.WriteFile(regular, nil, 0o600))
	require.NoError(t, os.Symlink(regular, link))
	require.NoError(t, os.Mkdir(subdir, 0o700))
	prefix, _ := filepath.Split(regular)
	got := removalCandidates(prefix, []string{regular, link, subdir, missing})
	require.ElementsMatch(t, []string{link, subdir, missing}, got)
}

func TestRemovalCandidatesDirectoryErrors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	for _, path := range []string{file, filepath.Join(dir, "missing")} {
		paths := []string{filepath.Join(path, "ticket.md")}
		require.Equal(t, paths, removalCandidates(path, paths))
	}
}

func BenchmarkRegisteredRemovals(b *testing.B) {
	for _, n := range []int{100, 2332, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			dir := b.TempDir()
			d := &Daemon{tickets: make(map[string]*ticketState, n)}
			for i := range n {
				id := fmt.Sprintf("tst-%05d", i)
				path := filepath.Join(dir, id+".md")
				require.NoError(b, os.WriteFile(path, nil, 0o600))
				d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id}, filePath: path})
			}
			b.Run("stat", func(b *testing.B) {
				for b.Loop() {
					d.mu.Lock()
					paths := make([]string, 0, len(d.tickets))
					for _, ts := range d.tickets {
						paths = append(paths, ts.filePath)
					}
					d.mu.Unlock()
					for _, path := range paths {
						if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
							d.handleEvent(watcher.Event{Path: path, Op: watcher.OpRemoved})
						}
					}
				}
			})
			b.Run("reconcile", func(b *testing.B) {
				for b.Loop() {
					d.reconcileRegisteredRemovals()
				}
			})
		})
	}
}
