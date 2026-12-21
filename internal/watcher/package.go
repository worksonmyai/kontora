package watcher

import (
	"io/fs"
	"os"
	"path/filepath"
)

// PackageDirs includes directories in rejected drafts so edits can fix a failed reload.
func PackageDirs(root string, info os.FileInfo) map[string]os.FileInfo {
	dirs := map[string]os.FileInfo{root: info}
	// Match the directory limit in packagefs even when the package is invalid.
	remaining := 256
	for _, subtree := range []string{"lib", "tests", "deps"} {
		_ = filepath.WalkDir(filepath.Join(root, subtree), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return fs.SkipDir
			}
			if !entry.IsDir() {
				return nil
			}
			if remaining == 0 {
				return fs.SkipAll
			}
			remaining--
			if info, err := entry.Info(); err == nil {
				dirs[path] = info
			}
			return nil
		})
	}
	return dirs
}
