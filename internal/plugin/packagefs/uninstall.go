package packagefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

// LoadLeased reads an installed archive under a shared lease. The caller must
// release it after the runtime closes. Development sources return a nil release.
func LoadLeased(path string) (Snapshot, func(), error) {
	clean := filepath.Clean(path)
	if !installedPath(clean) {
		s, err := Load(path)
		return s, nil, err
	}
	path = clean
	dir, err := openAt(unix.AT_FDCWD, filepath.Dir(path))
	if err != nil {
		return Snapshot{}, nil, err
	}
	defer dir.Close()
	file, snapshot, err := leaseArchive(dir, filepath.Base(path), unix.LOCK_SH)
	if err != nil {
		return Snapshot{}, nil, fmt.Errorf("load package %q: %w", path, err)
	}
	return snapshot, sync.OnceFunc(func() { _ = file.Close() }), nil
}

func leaseArchive(dir *os.File, name string, mode int) (*os.File, Snapshot, error) {
	if _, err := parseDigest(name); err != nil {
		return nil, Snapshot{}, err
	}
	file, err := openAt(int(dir.Fd()), name)
	if err != nil {
		return nil, Snapshot{}, err
	}
	if err := unix.Flock(int(file.Fd()), mode|unix.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, Snapshot{}, fmt.Errorf("package %s is busy or cannot be leased: %w", name, err)
	}
	// An uninstall may have finished between open and flock. Never load a
	// detached inode even if its bytes are still valid.
	snapshot, err := verifyArchive(file, name)
	if err == nil {
		err = checkEntry(dir, name, file)
	}
	if err != nil {
		_ = file.Close()
		return nil, Snapshot{}, err
	}
	return file, snapshot, nil
}

func checkEntry(dir *os.File, name string, file *os.File) error {
	current, err := openAt(int(dir.Fd()), name)
	if err != nil {
		return err
	}
	defer current.Close()
	want, err := file.Stat()
	if err != nil {
		return err
	}
	return checkIdentity(current, want)
}

func checkIdentity(file *os.File, want fs.FileInfo) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, want) {
		return fmt.Errorf("%q changed during package operation", file.Name())
	}
	return nil
}

// Uninstall previews removal when backup is empty. Otherwise it removes only
// the verified digest after publishing a new durable backup outside pluginsDir.
// The caller is responsible for checking saved references under daemon locks.
func Uninstall(pluginsDir, digest, backup string) error {
	if pluginsDir == "" {
		return errors.New("missing plugin store directory")
	}
	digest, err := parseDigest(digest)
	if err != nil {
		return err
	}
	root, err := openAt(unix.AT_FDCWD, filepath.Clean(pluginsDir))
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := lockStore(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	file, snapshot, err := leaseArchive(dir, digest, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer file.Close()
	if backup == "" {
		return nil
	}
	created, err := backupArchive(root, backup, snapshot)
	if err != nil {
		return fmt.Errorf("back up package to %q: %w", backup, err)
	}
	return removeLeased(dir, file, backup, created)
}

// Recheck both the locked bytes and the directory entry after backup I/O.
func removeLeased(dir, file *os.File, backup string, created fs.FileInfo) error {
	digest := file.Name()
	if _, err := file.Seek(0, 0); err != nil {
		return err
	}
	if _, err := verifyArchive(file, digest); err != nil {
		return err
	}
	// Reopen through the requested path, not just the pinned parent.
	recovery, err := openAt(unix.AT_FDCWD, backup)
	if err != nil {
		return err
	}
	defer recovery.Close()
	if err := checkIdentity(recovery, created); err != nil {
		return err
	}
	if _, err := verifyArchive(recovery, digest); err != nil {
		return fmt.Errorf("verify backup %q: %w", backup, err)
	}
	info, err := os.Lstat(backup)
	if err != nil {
		return err
	}
	if !os.SameFile(info, created) || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("backup %q changed or is not private", backup)
	}
	if err := checkEntry(dir, digest, file); err != nil {
		return err
	}
	if err := unix.Unlinkat(int(dir.Fd()), digest, 0); err != nil {
		return err
	}
	return dir.Sync()
}

func backupArchive(root *os.File, path string, snapshot Snapshot) (fs.FileInfo, error) {
	parent, name := filepath.Split(path)
	if parent == "" {
		parent = "."
	}
	dir, err := os.Open(parent)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := outsideStore(root, dir); err != nil {
		return nil, err
	}
	return publish(dir, name, snapshot.Files)
}

// Walk the opened directory's ancestors so symlinks and case aliases cannot
// disguise a destination inside the store.
func outsideStore(root, dir *os.File) error {
	store, err := root.Stat()
	if err != nil {
		return err
	}
	current, err := dir.Stat()
	if err != nil {
		return err
	}
	ancestor := dir
	defer func() {
		if ancestor != dir {
			_ = ancestor.Close()
		}
	}()
	for {
		if os.SameFile(store, current) {
			return errors.New("backup must be outside the plugin store")
		}
		parent, err := openAt(int(ancestor.Fd()), "..")
		if err != nil {
			return err
		}
		if ancestor != dir {
			_ = ancestor.Close()
		}
		ancestor = parent
		info, err := ancestor.Stat()
		if err != nil {
			return err
		}
		if os.SameFile(info, current) {
			return nil
		}
		current = info
	}
}
