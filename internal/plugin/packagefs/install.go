package packagefs

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Install stores the verified archive without extracting it. Activation needs
// an explicit package path in the operator's config.
func Install(archive, expected, pluginsDir string) (string, error) {
	digest, err := parseDigest(expected)
	if err != nil {
		return "", err
	}
	snapshot, err := readArchive(unix.AT_FDCWD, archive, digest)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(pluginsDir, 0o700); err != nil {
		return "", err
	}
	root, err := openAt(unix.AT_FDCWD, filepath.Clean(pluginsDir))
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := unix.Mkdirat(int(root.Fd()), "packages", 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	dir, err := openAt(int(root.Fd()), "packages")
	if err != nil {
		return "", err
	}
	defer dir.Close()
	err = publish(dir, digest, func(w io.Writer) error { return writeArchive(w, snapshot.Files) })
	if errors.Is(err, fs.ErrExist) {
		// Another installer may have published the same version. Never replace
		// an existing archive, even when its contents are wrong.
		_, err = readArchive(int(dir.Fd()), digest, digest)
	}
	if err != nil {
		return "", fmt.Errorf("install package %s: %w", digest, err)
	}
	return filepath.Join("packages", digest), nil
}

// Rollback verifies the requested version and returns the package setting to
// restore. Changing a shared pointer would also roll back unrelated plugins.
func Rollback(pluginsDir, digest string) (string, error) {
	digest, err := parseDigest(digest)
	if err != nil {
		return "", err
	}
	if _, err := installed(filepath.Join(pluginsDir, "packages"), digest); err != nil {
		return "", err
	}
	return filepath.Join("packages", digest), nil
}

func installed(path, digest string) (Snapshot, error) {
	if _, err := parseDigest(digest); err != nil {
		return Snapshot{}, err
	}
	dir, err := openAt(unix.AT_FDCWD, path)
	if err != nil {
		return Snapshot{}, err
	}
	defer dir.Close()
	return readArchive(int(dir.Fd()), digest, digest)
}

// Linkat publishes the complete file without replacing a concurrent writer's
// result. The temporary file and destination share an open directory.
func publish(dir *os.File, name string, write func(io.Writer) error) error {
	parent := int(dir.Fd())
	tmp := ".pack-" + rand.Text()
	fd, err := unix.Openat(parent, tmp, unix.O_EXCL|unix.O_CREAT|unix.O_WRONLY|unix.O_CLOEXEC, 0o400)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Unlinkat(parent, tmp, 0) }()
	f := os.NewFile(uintptr(fd), tmp)
	if err := write(f); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := unix.Linkat(parent, tmp, parent, name, 0); err != nil {
		return err
	}
	return dir.Sync()
}
