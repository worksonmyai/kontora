package store

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func pendingPeerTransfer(dir, id string) (bool, error) {
	err := ticket.CheckPeerTransfer(dir, id)
	if errors.Is(err, ticket.ErrPeerTransfer) {
		return true, nil
	}
	return false, err
}

// HasPendingTransferForScan avoids resolving every ancestor of the board twice
// per file when there are no transfers. Never cache absence across reads, and
// let HasPendingTransfer reject unsafe entries, including dangling symlinks.
func HasPendingTransferForScan(destination, id string) (bool, error) {
	if info, err := os.Stat(destination); err == nil && info.IsDir() {
		if _, err := os.Lstat(filepath.Join(destination, transferDirectory)); errors.Is(err, os.ErrNotExist) {
			return pendingPeerTransfer(destination, id)
		}
	}
	return HasPendingTransfer(destination, id)
}

// HasPendingTransfer excludes unfinished folder transfers, staged peer arrivals and departed IDs.
func HasPendingTransfer(destination, id string) (bool, error) {
	destination, err := transferIdentity(destination)
	if err != nil {
		return false, err
	}
	if pending, err := pendingPeerTransfer(destination, id); err != nil || pending {
		return pending, err
	}
	root, err := openTransferRoot(destination)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer root.Close()
	entries, err := root.ReadDir(-1)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if !transferCandidate(entry, id) {
			continue
		}
		r, err := loadTransferRecord(root, entry.Name(), destination)
		if err != nil {
			return false, err
		}
		if r != nil && r.ID == id {
			return true, nil
		}
	}
	return false, nil
}
