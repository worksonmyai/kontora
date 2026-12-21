package packagefs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

type Archive struct {
	Digest    string      `json:"sha256"`
	Size      int64       `json:"bytes"`
	Version   *string     `json:"version"`
	Libraries []string    `json:"libraries"`
	Info      fs.FileInfo `json:"-"`
}

func Libraries(s Snapshot) []string {
	var names []string
	for name := range s.Files {
		if strings.HasPrefix(name, "lib/") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func ArchiveLibraries(path, digest string) ([]string, error) {
	snapshot, err := readArchive(unix.AT_FDCWD, path, digest)
	if err != nil {
		return nil, err
	}
	return Libraries(snapshot), nil
}

func Inventory(root string) ([]Archive, []string, error) {
	dir := filepath.Join(root, "packages")
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() {
		return nil, nil, errors.New("packages must be a directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var archives []Archive
	var damaged []string
	for _, entry := range entries {
		name := entry.Name()
		info, statErr := entry.Info()
		s, err := installed(dir, name)
		if err != nil || statErr != nil || !info.Mode().IsRegular() || strings.ToLower(name) != name {
			damaged = append(damaged, name)
			continue
		}
		archives = append(archives, Archive{Digest: name, Size: info.Size(), Libraries: Libraries(s), Info: info})
	}
	return archives, damaged, nil
}
