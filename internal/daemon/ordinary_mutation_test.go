package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestOrdinaryMutationRejectsUnobservedOwnership(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const id = "tst-edit"
	before := h.taskMD(id, "open", "one-stage")
	path := h.writeTicket(id+".md", before)
	d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
	copyPath := h.writeTicket("foreign 2.md", "---\nid: foreign\ncustom1: null\n---\n# Copy\n")
	require.NoError(t, ticket.CheckOrdinaryWrite(h.tasksDir))
	info, err := os.Stat(copyPath)
	require.NoError(t, err)
	h.writeTicket("foreign 2.md", "---\nid: foreign\nmanaged: null\n---\n# Copy\n")
	require.NoError(t, os.Chtimes(copyPath, info.ModTime(), info.ModTime()))
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"note", func() error { return d.AddNote(id, web.AddNoteRequest{Text: "new note"}) }},
		{"edit", func() error { return d.UpdateTicket(id, web.UpdateTicketRequest{Body: new("# Edited")}) }},
		{"run", func() error { return d.RunTicket(id) }},
		{"move to done", func() error { return d.MoveTicket(id, "done") }},
		{"move to todo", func() error { return d.MoveTicket(id, "todo") }},
		{"move to in_progress", func() error { return d.MoveTicket(id, "in_progress") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			require.ErrorIs(t, err, ticket.ErrManaged)
			require.ErrorIs(t, err, web.ErrInvalidState)
			require.ErrorContains(t, err, "foreign")
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, string(got))
			require.False(t, d.queued[id])
		})
	}
	require.NoError(t, os.Remove(copyPath))
	require.NoError(t, d.AddNote(id, web.AddNoteRequest{Text: "allowed"}))
}

func TestOrdinaryMutationRejectsOwnershipOnEitherRead(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const id = "tst-owned"
	plain := h.taskMD(id, "todo", "one-stage")
	managed := strings.Replace(plain, "status:", "managed: null\nstatus:", 1)
	path := h.writeTicket(id+".md", managed)
	d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
	h.writeTicket(id+".md", plain)
	require.ErrorIs(t, d.RunTicket(id), ticket.ErrManaged)
	require.False(t, d.queued[id])

	d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
	err := d.withTicketMutation(func(repo app.MutationRepository) error {
		h.writeTicket(id+".md", managed)
		_, err := repo.Get(id)
		return err
	})
	require.ErrorIs(t, err, ticket.ErrManaged)
}

func TestOrdinaryMutationChecksOwnershipAfterWaiting(t *testing.T) {
	if runtime.GOOS != "linux" {
		if _, err := exec.LookPath("lsof"); err != nil {
			t.Skip("lock descriptor observation requires /proc or lsof")
		}
	}
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const id = "tst-writer"
	path := h.writeTicket(id+".md", h.taskMD(id, "open", "one-stage"))
	d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
	done := make(chan error, 1)
	require.NoError(t, ticket.WithBoardMutation(h.tasksDir, func() error {
		lock, err := filepath.EvalSymlinks(filepath.Join(h.tasksDir, ".kontora", "mutation.lock"))
		require.NoError(t, err)
		go func() { done <- d.AddNote(id, web.AddNoteRequest{Text: "blocked"}) }()
		require.Eventually(t, func() bool {
			opened, err := mutationLockDescriptors(lock)
			return err == nil && opened == 2
		}, 5*time.Second, 10*time.Millisecond)
		h.writeTicket("other.md", "---\nid: other\nmanaged: {}\n---\n# Imported\n")
		return nil
	}))
	select {
	case err := <-done:
		require.ErrorIs(t, err, ticket.ErrManaged)
	case <-time.After(5 * time.Second):
		t.Fatal("note did not return after the board lock was released")
	}
	require.Empty(t, ticket.ParseNotes(h.readTask(id+".md").Body))
}

func TestMoveToTodoChoosesFromDisk(t *testing.T) {
	for _, tc := range []struct {
		cached, disk string
		attempt      int
	}{
		{"open", "done", 0},
		{"done", "open", 3},
		{"done", "todo", 3},
	} {
		t.Run(tc.cached+" to "+tc.disk, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			d := h.newDaemon(h.cfg)
			const id = "tst-move"
			path := h.writeTicket(id+".md", h.taskMD(id, tc.cached, "one-stage"))
			d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
			h.writeTicket(id+".md", strings.Replace(h.taskMD(id, tc.disk, "one-stage"), "status:", "attempt: 3\nstatus:", 1))
			require.NoError(t, d.MoveTicket(id, "todo"))
			saved := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusTodo, saved.Status)
			require.Equal(t, tc.attempt, saved.Attempt)
			require.True(t, d.queued[id])
		})
	}
}
