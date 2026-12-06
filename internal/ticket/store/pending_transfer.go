package store

import (
	"errors"
	"os"
)

// HasPendingTransfer excludes published files until transfer recovery completes.
func HasPendingTransfer(destination, id string) (bool, error) {
	destination, err := transferIdentity(destination)
	if err != nil {
		return false, err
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
