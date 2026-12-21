package daemon

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
)

func (d *Daemon) initialTransferBlockedLocked(path string) bool {
	id := strings.TrimSuffix(filepath.Base(path), ".md")
	if d.transferBlocked[id] {
		return true
	}
	pending, err := store.HasPendingTransferForScan(expandTilde(d.config().TicketsDir), id)
	if err != nil {
		d.log.Error("checking pending transfer", "ticket", id, "err", err)
		return true
	}
	return pending
}

func (d *Daemon) readInitialTicket(path string) ([]byte, os.FileInfo, error) {
	d.mu.Lock()
	blocked := d.initialTransferBlockedLocked(path)
	d.mu.Unlock()
	if blocked {
		return nil, nil, nil
	}
	// Take the identity from the open file, before reading its bytes. A FIFO
	// replacing the file must not stall the scan or a serial retry.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, info, fmt.Errorf("%s is not a regular file", path)
	}
	data := make([]byte, info.Size())
	_, err = io.ReadFull(f, data)
	return data, info, err
}

func sameInitialFile(before, after os.FileInfo) bool {
	if before == nil || after == nil {
		return false
	}
	if a, ok := identityOf(before); ok {
		b, ok := identityOf(after)
		return ok && a == b
	}
	return sameObservedFile(before, after, nil, nil)
}

func (d *Daemon) registerInitialTicket(cfg *config.Config, f ticket.ParsedFile) *ticket.Ticket {
	t, changed, deadlock := d.tryRegisterInitialTicket(cfg, f, true)
	if changed {
		// Earlier registrations can take longer than decoding this file. Retry
		// the changed path once, outside the lock, and check its identity again.
		data, info, err := d.readInitialTicket(f.Path)
		if info == nil && err == nil {
			return nil
		}
		f.Info, f.Err = info, err
		if err == nil {
			f.Ticket, f.Err = ticket.ParseBytes(data)
		}
		t, _, deadlock = d.tryRegisterInitialTicket(cfg, f, false)
	}
	if deadlock != nil {
		d.retryWatchedTicket(f.Path, deadlock)
	}
	return t
}

// The returned error is an EDEADLK read failure that the watcher should retry.
func (d *Daemon) tryRegisterInitialTicket(cfg *config.Config, f ticket.ParsedFile, canRetry bool) (*ticket.Ticket, bool, error) {
	name := filepath.Base(f.Path)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.initialTransferBlockedLocked(f.Path) {
		return nil, false, nil
	}
	current, err := os.Stat(f.Path)
	if err != nil {
		f.Err = err
	} else if !sameInitialFile(f.Info, current) {
		if canRetry {
			return nil, true, nil
		}
		if f.Err == nil {
			f.Err = fmt.Errorf("%s changed again during the initial scan", f.Path)
		}
	}
	if f.Err != nil {
		d.reserveUnparsedExecutionLocked(f.Path)
		if errors.Is(f.Err, syscall.EDEADLK) {
			return nil, false, f.Err
		}
		d.log.Warn("skipping file", "file", name, "err", f.Err)
		return nil, false, nil
	}
	t := f.Ticket
	if t.ID == "" {
		return nil, false, nil
	}
	if !ticket.IsCanonicalPath(f.Path, t.ID) {
		d.log.Warn("skipping non-canonical ticket file", "file", name, "id", t.ID)
		return nil, false, nil
	}
	t.FilePath = f.Path
	d.installTicketLocked(t.ID, ticketStateFromFile(t, f.Path, current))
	// Seed from the file's current status before crash recovery.
	// Successful recovery writes update the remembered status.
	d.observe(t, notify.OriginObserved)
	d.warnUnmatchedNotifyLocked(cfg, t)
	d.warnObservedWorkflowMismatchLocked(nil, t)
	return t, false, nil
}
