package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func startArchiveServer(t *testing.T, d *Daemon) string {
	t.Helper()
	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, "", testLogger(t))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.Background())) })
	return srv.Addr()
}

func TestBulkArchiveAPI(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
		archived   bool
	}{
		{name: "closed tickets", body: `{"tickets":[{"id":"arc-b"},{"id":"arc-a"}]}`, status: http.StatusOK, want: `{"archived":["arc-b","arc-a"]}`, archived: true},
		{name: "one open ticket", body: `{"tickets":[{"id":"arc-a"},{"id":"arc-open"}]}`, status: http.StatusConflict, want: "cannot archive ticket arc-open in status open"},
		{name: "one missing ticket", body: `{"tickets":[{"id":"arc-a"},{"id":"arc-gone"}]}`, status: http.StatusNotFound, want: "arc-gone"},
		{name: "stale revision", body: `{"tickets":[{"id":"arc-a"},{"id":"arc-b","revision":"old"}]}`, status: http.StatusConflict, want: "archive preview changed for arc-b"},
		{name: "duplicate ID", body: `{"tickets":[{"id":"arc-a"},{"id":"arc-a"}]}`, status: http.StatusBadRequest, want: "duplicate ticket ID"},
		{name: "unsafe ID", body: `{"tickets":[{"id":"../arc-a"}]}`, status: http.StatusBadRequest, want: "invalid ticket ID"},
		{name: "no tickets", body: `{"tickets":[]}`, status: http.StatusBadRequest, want: "tickets is required"},
		{name: "unknown field", body: `{"tickets":[{"id":"arc-a"}],"days":3}`, status: http.StatusBadRequest, want: "invalid JSON body"},
		{name: "oversized", body: `{"tickets":[{"id":"` + strings.Repeat("a", 1<<20) + `"}]}`, status: http.StatusRequestEntityTooLarge, want: "request exceeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			before := map[string]string{
				"arc-a.md":    h.taskMD("arc-a", "done", "one-stage"),
				"arc-b.md":    h.taskMD("arc-b", "cancelled", "one-stage"),
				"arc-open.md": h.taskMD("arc-open", "open", "one-stage"),
			}
			for name, content := range before {
				h.writeTicket(name, content)
			}
			require.NoError(t, d.initialScan(h.tasksDir))
			worktree, _ := createRetentionCheckout(t, h, d, h.readTask("arc-a.md"))
			events, unsubscribe := d.Subscribe()
			defer unsubscribe()

			res, err := http.Post("http://"+startArchiveServer(t, d)+"/api/tickets/archive", "application/json", strings.NewReader(tc.body))
			require.NoError(t, err)
			defer res.Body.Close()
			var body bytes.Buffer
			_, err = body.ReadFrom(res.Body)
			require.NoError(t, err)
			require.Equal(t, tc.status, res.StatusCode, body.String())
			require.Contains(t, body.String(), tc.want)
			d.background.Wait()

			if !tc.archived {
				for name, content := range before {
					data, err := os.ReadFile(filepath.Join(h.tasksDir, name))
					require.NoError(t, err)
					require.Equal(t, content, string(data))
				}
				require.Empty(t, events)
				require.DirExists(t, worktree)
				return
			}
			for id, from := range map[string]ticket.Status{"arc-a": ticket.StatusDone, "arc-b": ticket.StatusCancelled} {
				got := h.readTask(id + ".md")
				require.Equal(t, ticket.StatusArchived, got.Status)
				require.Equal(t, from, got.ArchivedFrom)
				require.Equal(t, "sweep", got.ArchivedBy)
				require.NotNil(t, got.ArchivedAt)
			}
			require.Len(t, d.ListArchivedTickets(), 2)
			require.NoDirExists(t, worktree, "a bulk archive removes worktrees as a single archive does")
			for _, id := range []string{"arc-b", "arc-a"} {
				event := <-events
				require.Equal(t, "ticket_updated", event.Type)
				require.Equal(t, id, event.Ticket.ID)
				require.Equal(t, "archived", event.Ticket.Status)
			}
		})
	}
}

func TestBulkArchiveEpicWithChildren(t *testing.T) {
	for _, tc := range []struct {
		name string
		ids  []string
	}{
		{name: "children listed first", ids: []string{"arc-a", "arc-b", "arc-epic"}},
		{name: "epic listed first", ids: []string{"arc-epic", "arc-a", "arc-b"}},
		{name: "one child left out", ids: []string{"arc-a", "arc-epic"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			h.writeTicket("arc-epic.md", "---\nid: arc-epic\nkontora: true\nkind: epic\nstatus: done\n---\n# Epic\n")
			// Without its only done child, the epic would derive to cancelled.
			for id, status := range map[string]string{"arc-a": "done", "arc-b": "cancelled"} {
				h.writeTicket(id+".md", fmt.Sprintf("---\nid: %s\nkontora: true\nstatus: %s\nparent: arc-epic\n---\n# Child\n", id, status))
			}
			require.NoError(t, d.initialScan(h.tasksDir))
			refs := make([]web.ArchiveTicketRef, len(tc.ids))
			for i, id := range tc.ids {
				refs[i].ID = id
			}

			resp, err := d.ArchiveTickets(t.Context(), web.ArchiveTicketsRequest{Tickets: refs})
			require.NoError(t, err)
			d.background.Wait()
			require.ElementsMatch(t, tc.ids, resp.Archived)
			for _, id := range tc.ids {
				require.Equal(t, ticket.StatusArchived, h.readTask(id+".md").Status, id)
			}
			require.Equal(t, ticket.StatusDone, h.readTask("arc-epic.md").ArchivedFrom)
		})
	}
}

type archiveAnswer func()

func (a archiveAnswer) Read(p []byte) (int, error) {
	a()
	return copy(p, "y\n"), nil
}

func TestArchiveCommandUsesRunningDaemon(t *testing.T) {
	for _, tc := range []struct {
		name    string
		edit    string
		wantErr string
	}{
		{name: "reviewed tickets"},
		{name: "ticket edited during the prompt", edit: "arc-001", wantErr: "archive preview changed for arc-001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const count = 200
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			old := time.Now().AddDate(0, 0, -10)
			for i := range count {
				id := fmt.Sprintf("arc-%03d", i)
				path := h.writeTicket(id+".md", fmt.Sprintf("---\nid: %s\nkontora: true\nstatus: done\n---\n# Old\n", id))
				require.NoError(t, os.Chtimes(path, old, old))
			}
			h.writeTicket("arc-recent.md", h.taskMD("arc-recent", "done", "one-stage"))
			require.NoError(t, d.initialScan(h.tasksDir))
			_, portText, err := net.SplitHostPort(startArchiveServer(t, d))
			require.NoError(t, err)
			port, err := strconv.Atoi(portText)
			require.NoError(t, err)

			cfgPath := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(cfgPath, fmt.Appendf(nil, "tickets_dir: %q\nlogs_dir: %q\nweb:\n  host: 127.0.0.1\n  port: %d\nagents:\n  claude:\n    binary: claude\n", h.tasksDir, h.logsDir, port), 0o600))
			cfg, err := config.Load(cfgPath)
			require.NoError(t, err)
			lock, err := os.OpenFile(cfg.DaemonLockPath(), os.O_CREATE|os.O_RDWR, 0o600)
			require.NoError(t, err)
			defer lock.Close()
			require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))

			var out bytes.Buffer
			start := time.Now()
			err = cli.Archive(cfg, &out, cli.ArchiveOpts{Days: 3, In: archiveAnswer(func() {
				if tc.edit != "" {
					h.writeTicket(tc.edit+".md", fmt.Sprintf("---\nid: %s\nkontora: true\nstatus: done\n---\n# Edited\n", tc.edit))
				}
			})})
			t.Logf("archive took %s", time.Since(start))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Empty(t, d.ListArchivedTickets())
				return
			}
			require.NoError(t, err)
			require.Contains(t, out.String(), "Archived 200 tickets.")
			require.Len(t, d.ListArchivedTickets(), count)
			require.Equal(t, ticket.StatusDone, h.readTask("arc-recent.md").Status)
		})
	}
}
