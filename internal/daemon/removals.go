package daemon

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/watcher"
)

const removalBatchThreshold = 64

// Kqueue can miss a file created and deleted before its directory scan.
func (d *Daemon) reconcileRegisteredRemovals() {
	d.mu.Lock()
	paths := make([]string, 0, len(d.tickets))
	for _, ts := range d.tickets {
		paths = append(paths, ts.filePath)
	}
	d.mu.Unlock()
	if len(paths) < removalBatchThreshold {
		d.statRegisteredPaths(paths)
		return
	}

	groups := make(map[string][]string)
	for _, path := range paths {
		dir, _ := filepath.Split(path)
		groups[dir] = append(groups[dir], path)
	}
	for dir, group := range groups {
		if len(group) >= removalBatchThreshold {
			group = removalCandidates(dir, group)
		}
		d.statRegisteredPaths(group)
	}
}

func (d *Daemon) statRegisteredPaths(paths []string) {
	for _, path := range paths {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			d.handleEvent(watcher.Event{Path: path, Op: watcher.OpRemoved})
		}
	}
}

// Only a regular file can skip Stat. A symlink can outlive its target.
func removalCandidates(dir string, paths []string) []string {
	prefixLen := len(dir)
	if dir == "" {
		dir = "."
	}
	f, err := os.Open(dir)
	if err != nil {
		return paths
	}
	defer f.Close()

	pending := make(map[string]string, len(paths))
	for _, path := range paths {
		pending[path[prefixLen:]] = path
	}
	for len(pending) > 0 {
		entries, err := f.ReadDir(min(len(paths), 256))
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return paths
		}
		before := len(pending)
		for _, entry := range entries {
			if entry.Type().IsRegular() {
				delete(pending, entry.Name())
			}
		}
		// Switch to Stat if fewer than half the entries match registered tickets.
		if 2*(before-len(pending)) < len(entries) {
			break
		}
	}
	candidates := paths[:0]
	for _, path := range pending {
		candidates = append(candidates, path)
	}
	return candidates
}
