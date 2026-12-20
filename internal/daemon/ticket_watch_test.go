package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/watcher"
)

func TestWatchedTicketDisappearance(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		deleted, cancel, deadlock bool
	}{
		{name: "replacement without another event"},
		{name: "confirmed deletion", deleted: true},
		{name: "cancel during grace", cancel: true},
		{name: "deadlock breaks evidence of deletion", deadlock: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			const id = "tst-gap"
			path := h.writeTicket(id+".md", h.taskMD(id, "todo", "one-stage"))
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			d := h.newDaemon(h.cfg, WithLogger(log))
			require.NoError(t, d.initialScan(h.tasksDir))
			ctx, cancel, claimed, _, branch, err := d.claimExecution(t.Context(), h.cfg, id, log)
			require.NoError(t, err)
			defer d.finishOrdinaryRun(ctx, cancel, id, branch, path, log)
			require.NoError(t, os.Remove(path))
			d.handleEvent(watcher.Event{Path: path, Op: watcher.OpRemoved})
			deadline := d.watchRetries[path].confirmAfter
			require.False(t, deadline.IsZero())
			d.reconcileRegisteredRemovals()
			d.recheckWatchedTickets(deadline.Add(-time.Millisecond))
			require.NoError(t, ctx.Err())
			require.Contains(t, d.tickets, id)

			if tc.deadlock {
				d.retryWatchedTicket(path, &os.PathError{Op: "stat", Path: path, Err: syscall.EDEADLK})
				d.recheckWatchedTickets(deadline)
				require.NoError(t, ctx.Err())
				deadline = d.watchRetries[path].confirmAfter
			}
			if !tc.deleted {
				replacement := claimed.Clone()
				require.NoError(t, replacement.SetField("summary", "replacement"))
				if tc.cancel {
					require.NoError(t, replacement.SetField("status", string(ticket.StatusCancelled)))
				}
				data, err := replacement.Marshal()
				require.NoError(t, err)
				require.NoError(t, atomicWriteFile(path, data, 0o644))
				if tc.cancel {
					d.handleEvent(watcher.Event{Path: path, Op: watcher.OpChanged})
					require.ErrorIs(t, ctx.Err(), context.Canceled)
				}
			}
			d.recheckWatchedTickets(deadline)
			require.Empty(t, d.watchRetries)
			interrupted := d.runInterrupted(t.Context(), ctx, exitGuardParams{ticketID: id, log: log})
			require.Equal(t, tc.deleted || tc.cancel, interrupted)
			if tc.deleted {
				require.NotContains(t, d.tickets, id)
				require.Contains(t, logs.String(), "interrupted by ticket removal")
				return
			}
			require.Equal(t, "replacement", d.tickets[id].ticket.Summary)
			if tc.cancel {
				require.Contains(t, logs.String(), "interrupted by ticket cancellation")
			}
		})
	}
}

func TestWatchedTicketReadDeadlock(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	path := h.writeTicket("tst-read.md", h.taskMD("tst-read", "open", "one-stage"))
	d.retryWatchedTicket(path, &os.PathError{Op: "read", Path: path, Err: syscall.EDEADLK})
	d.recheckWatchedTickets(time.Now())
	require.Contains(t, d.tickets, "tst-read")
	require.Empty(t, d.watchRetries)
}
