package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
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
			st, err := repo.Get(resolved)
			if err != nil {
				return err
			}
			if err := guardTicketLaunch(cfg, st.Ticket, daemonActive, true); err != nil {
				return err
			}
			return deleteTicketFile(dir, resolved)
		})
	})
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
