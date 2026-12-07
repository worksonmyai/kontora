package daemon

import (
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/watcher"
	"github.com/worksonmyai/kontora/internal/web"
)

const archiveEventID = "arc-events"

func archiveEventTicketMD(status string) string {
	return fmt.Sprintf("---\nid: %s\nstatus: %s\n---\n# Archive events\n", archiveEventID, status)
}

func TestDaemonArchiveEventsAPIRestore(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	h.writeTicket(archiveEventID+".md", archiveEventTicketMD("archived"))
	require.NoError(t, d.initialScan(h.tasksDir))
	require.Len(t, d.ListArchivedTickets(), 1, "unstamped archived tickets are still in Archive")
	ch, unsubscribe := d.Subscribe()
	defer unsubscribe()

	require.NoError(t, d.RestoreTicket(archiveEventID))

	require.Empty(t, d.ListArchivedTickets())
	require.Len(t, ch, 2)
	require.Equal(t, web.TicketEvent{Type: "ticket_restored", Ticket: web.TicketInfo{ID: archiveEventID}}, <-ch)
	update := <-ch
	require.Equal(t, "ticket_updated", update.Type)
	require.Equal(t, archiveEventID, update.Ticket.ID)
	require.Equal(t, "done", update.Ticket.Status)
}

func TestDaemonArchiveEventsObservedReplacement(t *testing.T) {
	for _, tc := range []struct {
		before   string
		after    string
		restored bool
	}{
		{before: "archived", after: "done", restored: true},
		{before: "archived", after: "closed", restored: true},
		{before: "archived", after: "archived", restored: false},
		{before: "closed", after: "done", restored: false},
		{before: "open", after: "done", restored: false},
	} {
		t.Run(tc.before+" to "+tc.after, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			path := h.writeTicket(archiveEventID+".md", archiveEventTicketMD(tc.before))
			require.NoError(t, d.initialScan(h.tasksDir))
			require.Equal(t, tc.before == "archived", len(d.ListArchivedTickets()) == 1)
			ch, unsubscribe := d.Subscribe()
			defer unsubscribe()

			require.NoError(t, atomicWriteFile(path, []byte(archiveEventTicketMD(tc.after)), 0o644))
			// The watcher can report an atomic replacement as a removal.
			d.handleEvent(watcher.Event{Path: path, Op: watcher.OpRemoved})

			require.Equal(t, tc.after == "archived", len(d.ListArchivedTickets()) == 1)
			if tc.restored {
				require.Len(t, ch, 2)
				require.Equal(t, web.TicketEvent{Type: "ticket_restored", Ticket: web.TicketInfo{ID: archiveEventID}}, <-ch)
			}
			require.Len(t, ch, 1)
			update := <-ch
			require.Equal(t, "ticket_updated", update.Type)
			require.Equal(t, archiveEventID, update.Ticket.ID)
			require.Equal(t, tc.after, update.Ticket.Status)
		})
	}
}

func TestDaemonArchiveEventsDeletionStatus(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cached   string
		onDisk   string
		observed bool
		want     string
	}{
		{name: "API archived", cached: "archived", want: "archived"},
		{name: "API ordinary", cached: "open", want: "open"},
		{name: "API legacy closed", cached: "closed", want: "closed"},
		{name: "API after unobserved archive", cached: "closed", onDisk: "archived", want: "archived"},
		{name: "API after unobserved archive exit", cached: "archived", onDisk: "done", want: "archived"},
		{name: "observed archived", cached: "archived", observed: true, want: "archived"},
		{name: "observed legacy closed", cached: "closed", observed: true, want: "closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			path := h.writeTicket(archiveEventID+".md", archiveEventTicketMD(tc.cached))
			require.NoError(t, d.initialScan(h.tasksDir))
			ch, unsubscribe := d.Subscribe()
			defer unsubscribe()

			if tc.onDisk != "" {
				h.writeTicket(archiveEventID+".md", archiveEventTicketMD(tc.onDisk))
			}
			if tc.observed {
				require.NoError(t, os.Remove(path))
				d.handleEvent(watcher.Event{Path: path, Op: watcher.OpRemoved})
			} else {
				require.NoError(t, d.DeleteTicket(archiveEventID))
			}

			require.Empty(t, d.ListArchivedTickets())
			require.Len(t, ch, 1)
			deleted := <-ch
			require.Equal(t, "ticket_deleted", deleted.Type)
			require.Equal(t, archiveEventID, deleted.Ticket.ID)
			require.Equal(t, tc.want, deleted.Ticket.Status)
		})
	}
}
