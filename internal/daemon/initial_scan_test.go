package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type initialScanNotifier struct {
	notifyRecorder
	onFirst func()
}

func (n *initialScanNotifier) Observe(obs notify.Observation) {
	n.notifyRecorder.Observe(obs)
	if obs.ID == "a-first" {
		n.onFirst()
	}
}

func TestInitialScanRechecksFilesBeforeRegistration(t *testing.T) {
	h := newHarness(t)
	n := &initialScanNotifier{}
	d := h.newDaemon(h.cfg, WithNotifier(n))
	h.writeTicket("a-first.md", strings.Replace(h.taskMD("a-first", "todo", "one-stage"), "status:", "deps: [z-last]\nstatus:", 1))
	path := h.writeTicket("b-replaced.md", h.taskMD("b-replaced", "todo", "one-stage"))
	before, err := os.Stat(path)
	require.NoError(t, err)
	deleted := h.writeTicket("c-deleted.md", h.taskMD("c-deleted", "in_progress", "one-stage"))
	h.writeTicket("d-blocked.md", h.taskMD("d-blocked", "todo", "one-stage"))
	h.writeTicket("e-transfer.md", h.taskMD("e-transfer", "todo", "one-stage"))
	h.writeTicket("f-repaired.md", "malformed")
	h.writeTicket("g-conflict.md", h.taskMD("a-first", "done", "one-stage"))
	h.writeTicket("h-invalid.md", "not a ticket")
	want := []string{"a-first", "b-replaced", "f-repaired"}
	for i := range 32 {
		id := fmt.Sprintf("task-%02d", i)
		h.writeTicket(id+".md", h.taskMD(id, "open", "one-stage"))
		want = append(want, id)
	}
	h.writeTicket("z-last.md", h.taskMD("z-last", "done", "one-stage"))
	want = append(want, "z-last")

	// The notifier runs during registration, after the scan has read ahead.
	// Change the next files without relying on goroutine timing or sleeps.
	n.onFirst = func() {
		tmp := h.writeTicket("replacement.tmp", h.taskMD("b-replaced", "open", "one-stage"))
		require.NoError(t, os.Chtimes(tmp, before.ModTime(), before.ModTime()))
		require.NoError(t, os.Rename(tmp, path))
		require.NoError(t, os.Remove(deleted))
		d.transferBlocked = map[string]bool{"d-blocked": true}
		txn := filepath.Join(h.tasksDir, ".kontora-transfers", fmt.Sprintf("transfer-%x-test", "e-transfer"))
		require.NoError(t, os.MkdirAll(txn, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(txn, "record.json"), []byte("corrupt"), 0o600))
		h.writeTicket("f-repaired.md", h.taskMD("f-repaired", "open", "one-stage"))
	}
	require.NoError(t, d.initialScan(h.tasksDir))
	var observed []string
	for _, obs := range n.all() {
		observed = append(observed, obs.ID)
	}
	require.Equal(t, want, observed)
	require.Len(t, d.tickets, len(want))
	require.Equal(t, ticket.StatusOpen, d.tickets["b-replaced"].ticket.Status)
	require.Equal(t, path, d.tickets["b-replaced"].ticket.FilePath)
	require.NoFileExists(t, deleted, "recovery must not recreate a deleted running ticket")
	require.Equal(t, map[string]bool{"a-first": true}, d.queued)
}

func TestInitialScanReservesDeletedExecution(t *testing.T) {
	f := newResultFixture(t)
	n := &initialScanNotifier{onFirst: func() { require.NoError(t, os.Remove(f.path)) }}
	f.h.writeTicket("a-first.md", f.h.taskMD("a-first", "open", "one-stage"))
	for i := range 20 {
		id := fmt.Sprintf("z-%02d", i)
		f.h.writeTicket(id+".md", f.h.taskMD(id, "open", "one-stage"))
	}
	d := f.h.newDaemon(f.h.cfg, WithNotifier(n))
	require.NoError(t, d.initialScan(f.h.tasksDir))
	require.NotContains(t, d.tickets, f.tkt.ID)
	require.Contains(t, d.recoveredReservations, f.tkt.ID)
	require.NoFileExists(t, f.path)
}
