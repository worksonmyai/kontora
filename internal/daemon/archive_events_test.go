package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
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

func TestDaemonArchiveEventsSkipSupersededRestore(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	h.writeTicket(archiveEventID+".md", archiveEventTicketMD("archived"))
	require.NoError(t, d.initialScan(h.tasksDir))
	ch, unsubscribe := d.Subscribe()
	defer unsubscribe()

	ctx := context.WithValue(t.Context(), archiveTransitionKey{}, archiveEventID)
	require.NoError(t, d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		st, err := repo.Get(archiveEventID)
		require.NoError(t, err)
		require.NoError(t, st.Ticket.SetField("status", string(ticket.StatusDone)))
		require.NoError(t, repo.Save(st))
		require.Empty(t, ch, "the restore event is still pending")
		// Save the re-archive before the pending restore event can be sent.
		require.NoError(t, st.Ticket.SetField("status", string(ticket.StatusArchived)))
		return repo.Save(st)
	}))

	require.Len(t, d.ListArchivedTickets(), 1)
	require.Empty(t, ch, "a restore event would remove the re-archived row")
}

func TestDaemonArchiveLifecycleScopedReadRefusesSpecialFiles(t *testing.T) {
	for _, status := range []ticket.Status{ticket.StatusDone, ticket.StatusArchived} {
		for _, kind := range []string{"FIFO", "symlink"} {
			t.Run(string(status)+"/"+kind, func(t *testing.T) {
				h := newHarness(t)
				d := h.newDaemon(h.cfg)
				md := archiveEventTicketMD(string(status))
				path := h.writeTicket(archiveEventID+".md", md)
				require.NoError(t, d.initialScan(h.tasksDir))
				ch, unsubscribe := d.Subscribe()
				defer unsubscribe()

				replacement := filepath.Join(h.tasksDir, "replacement")
				if kind == "FIFO" {
					require.NoError(t, syscall.Mkfifo(replacement, 0o600))
				} else {
					target := filepath.Join(t.TempDir(), "outside.md")
					require.NoError(t, os.WriteFile(target, []byte(md), 0o600))
					require.NoError(t, os.Symlink(target, replacement))
				}
				ctx := context.WithValue(t.Context(), archiveTransitionKey{}, archiveEventID)
				repo := store.NewDaemonRepo(store.DaemonRepoCallbacks{
					WithMutation: func(fn func(app.MutationRepository) error) error {
						return d.withTicketMutationContext(ctx, func(scoped app.MutationRepository) error {
							// Replace the file after the board routing check, before the scoped read.
							if err := os.Rename(replacement, path); err != nil {
								return err
							}
							return fn(scoped)
						})
					},
				})
				svc := app.New(d.config, repo, &daemonRuntime{d: d})
				result := make(chan error, 1)
				go func() {
					if status == ticket.StatusArchived {
						_, err := svc.RestoreTicket(archiveEventID)
						result <- err
					} else {
						_, err := svc.ArchiveTicket(archiveEventID, "", app.ArchivedByWeb)
						result <- err
					}
				}()
				select {
				case err := <-result:
					require.ErrorContains(t, err, path+" is not a regular file")
				case <-time.After(5 * time.Second):
					if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
						require.NoError(t, f.Close())
					}
					t.Fatal("archive or restore blocked reading the ticket file")
				}

				d.mu.Lock()
				got := d.tickets[archiveEventID].ticket.Status
				d.mu.Unlock()
				require.Equal(t, status, got)
				require.Empty(t, ch)
			})
		}
	}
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
				require.Empty(t, ch)
				d.recheckWatchedTickets(time.Now().Add(ticketRemovalGrace))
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
