package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
)

// Delete removes a ticket markdown file from the tickets directory. It resolves
// the ID (prefix allowed), then guards that the target is a .md file directly
// inside the tickets dir before removing it, mirroring the daemon's delete-path
// guard so a crafted ID can't escape the directory.
func Delete(cfg *config.Config, id string) error {
	dir := config.ExpandTilde(cfg.TicketsDir)
	return withTicketLaunchLock(cfg, func(daemonActive bool) error {
		return ticket.WithBoardMutation(dir, func() error {
			lock := ticket.LockOrdinaryRouting
			if daemonActive {
				// Exclude writes outside the board transaction, including
				// passive epic updates and Plannotator parking.
				lock = ticket.LockTransferSource
			}
			release, err := lock(dir)
			if err != nil {
				return err
			}
			defer release()
			repo := store.NewDiskRepo(dir)
			resolved, err := repo.Resolve(id)
			if err != nil {
				return err
			}
			if err := ticket.CheckPeerTransfer(dir, resolved); err != nil {
				return err
			}
			st, err := repo.Get(resolved)
			if err != nil {
				return err
			}
			if err := guardTicketLaunch(cfg, st.Ticket, daemonActive, true); err != nil {
				return err
			}
			if err := deleteTicketFile(dir, resolved); err != nil {
				return err
			}
			return revokeTicketFiles(cfg, resolved)
		})
	})
}

// RemoveTicketCopies deletes the per-invocation copies of a deleted
// ticket's attached files and the result files captured from its runs.
// Logs and result records stay.
func RemoveTicketCopies(cfg *config.Config, id string) error {
	if cfg.LogsDir == "" || !ticket.IsSafeID(id) {
		return nil
	}
	dir := filepath.Join(config.ExpandTilde(cfg.LogsDir), id)
	return errors.Join(os.RemoveAll(filepath.Join(dir, "files")), session.RemoveCaptures(dir))
}

// revokeTicketFiles removes the ticket's attached files and their copies,
// the same as a deletion through the daemon. The daemon also refuses to
// serve the files of a ticket that no longer exists, so a failure here
// leaves nothing readable.
func revokeTicketFiles(cfg *config.Config, id string) error {
	if err := RemoveTicketCopies(cfg, id); err != nil {
		return fmt.Errorf("ticket deleted, but copies of its files were not removed: %w", err)
	}
	dir := config.ExpandTilde(cfg.AttachmentsDir)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	err := func() error {
		identity, err := config.DirectoryIdentity(cfg.TicketsDir)
		if err != nil {
			return err
		}
		files, err := attachments.Open(dir, identity)
		if err != nil {
			return err
		}
		return files.RemoveTicket(id)
	}()
	if err != nil {
		return fmt.Errorf("ticket deleted, but its attached files were not removed: %w", err)
	}
	return nil
}

func deleteTicketFile(ticketsDir, id string) error {
	path := filepath.Join(ticketsDir, id+".md")

	dirAbs, err := filepath.Abs(ticketsDir)
	if err != nil {
		return fmt.Errorf("resolve tickets dir: %w", err)
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve ticket path: %w", err)
	}
	if filepath.Dir(pathAbs) != dirAbs {
		return fmt.Errorf("refusing to delete file outside tickets dir: %s", pathAbs)
	}
	if !strings.EqualFold(filepath.Ext(pathAbs), ".md") {
		return fmt.Errorf("refusing to delete non-markdown ticket file: %s", pathAbs)
	}

	if err := os.Remove(path); err != nil {
		return fmt.Errorf("removing ticket file: %w", err)
	}
	return nil
}
