package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/watcher"
)

const ticketRemovalGrace = 2 * time.Second

type ticketWatchRetry struct {
	missing      *ticketState
	confirmAfter time.Time
}

// A sync client can remove a ticket before it writes the replacement. Repeated
// notifications for the same gap must not extend the deadline indefinitely.
func (d *Daemon) retryWatchedTicket(path string, err error) {
	prior, pending := d.watchRetries[path]
	switch {
	case errors.Is(err, syscall.EDEADLK):
		if !pending || prior.missing != nil {
			d.log.Warn("ticket temporarily unreadable, retrying", "path", path, "err", err)
		}
		d.watchRetries[path] = ticketWatchRetry{}
	case errors.Is(err, os.ErrNotExist):
		id := strings.TrimSuffix(filepath.Base(path), ".md")
		d.mu.Lock()
		ts := d.tickets[id]
		d.mu.Unlock()
		if ts == nil || ts.filePath != path {
			delete(d.watchRetries, path)
			return
		}
		if prior.missing != ts {
			prior = ticketWatchRetry{missing: ts, confirmAfter: time.Now().Add(ticketRemovalGrace)}
			d.ticketLog(id).Info("ticket file missing, waiting for replacement", "path", path, "grace", ticketRemovalGrace)
		}
		d.watchRetries[path] = prior
	default:
		delete(d.watchRetries, path)
		if err != nil {
			d.log.Error("read watched ticket failed", "path", path, "err", err)
		}
	}
}

func (d *Daemon) recheckWatchedTickets(now time.Time) {
	for path, retry := range d.watchRetries {
		if retry.missing != nil && !now.Before(retry.confirmAfter) {
			// An inconclusive check starts a new grace period, even if the
			// next read reports the file missing again.
			delete(d.watchRetries, path)
			if d.confirmTicketRemoval(path, retry.missing) {
				continue
			}
		}
		d.handleEvent(watcher.Event{Path: path, Op: watcher.OpChanged})
	}
}

func (d *Daemon) confirmTicketRemoval(path string, missing *ticketState) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := missing.ticket.ID
	if d.tickets[id] != missing || d.transferBlocked[id] {
		return false
	}
	// Losing access to the board does not mean every ticket was deleted.
	dir := filepath.Dir(path)
	if _, err := os.Stat(dir); err != nil || ticket.CheckBoardControl(dir) != nil {
		return false
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	d.handleFileRemovedLocked(missing)
	return true
}
