package ticket

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"golang.org/x/sys/unix"
)

// Files in .kontora would put the entire board under managed control.
const peerMarkerDir = ".kontora-peer-admission"

var ErrPeerTransfer = errors.New("ticket is moving or has moved to a peer")
var peerOperation = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func openPeerMarkers(dir, id string) (*os.File, error) {
	if !IsSafeID(id) {
		return nil, fmt.Errorf("unsafe ticket id %q", id)
	}
	return os.OpenFile(filepath.Join(dir, peerMarkerDir), os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
}

// CheckPeerTransfer excludes both staged arrivals and departed IDs. Even an
// unreadable marker must prevent admission until the owner clears it.
func CheckPeerTransfer(dir, id string) error {
	root, err := openPeerMarkers(dir, id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	operation, err := readPeerMarker(root, id)
	if err != nil || operation == "" {
		return err
	}
	return fmt.Errorf("%s: %w", id, ErrPeerTransfer)
}

// SetPeerTransfer replaces the departure marker on a verified return. The
// caller holds the board mutation lock and checks provenance before replacement.
func SetPeerTransfer(dir, id, operation string) error {
	if !IsSafeID(id) || !peerOperation.MatchString(operation) {
		return fmt.Errorf("invalid ticket id or peer transfer operation")
	}
	if err := os.Mkdir(filepath.Join(dir, peerMarkerDir), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	board, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := errors.Join(board.Sync(), board.Close()); err != nil {
		return err
	}
	root, err := openPeerMarkers(dir, id)
	if err != nil {
		return err
	}
	defer root.Close()
	fd := int(root.Fd())
	if _, err := readPeerMarker(root, id); err != nil {
		return err
	}
	tmp := ".tmp-" + rand.Text()
	n, err := unix.Openat(fd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(n), tmp)
	_, err = f.WriteString(operation)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = unix.Renameat(fd, tmp, fd, id)
	}
	if err != nil {
		_ = unix.Unlinkat(fd, tmp, 0)
		return err
	}
	return root.Sync()
}

// ClearPeerTransfer runs under the board mutation lock. A stale completion
// must not clear a later transfer of the same ticket.
func ClearPeerTransfer(dir, id, operation string) error {
	if !peerOperation.MatchString(operation) {
		return fmt.Errorf("invalid peer transfer operation")
	}
	root, err := openPeerMarkers(dir, id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	current, err := readPeerMarker(root, id)
	if err != nil {
		return err
	}
	if current == "" {
		return root.Sync()
	}
	if current != operation {
		return fmt.Errorf("peer transfer operation mismatch for %s", id)
	}
	if err := unix.Unlinkat(int(root.Fd()), id, 0); err != nil {
		return err
	}
	return root.Sync()
}

func readPeerMarker(root *os.File, id string) (string, error) {
	n, err := unix.Openat(int(root.Fd()), id, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(n), id)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() != 36 {
		return "", fmt.Errorf("invalid peer transfer marker for %s", id)
	}
	data, err := io.ReadAll(io.LimitReader(f, 37))
	if err != nil {
		return "", err
	}
	if !peerOperation.Match(data) {
		return "", fmt.Errorf("invalid peer transfer operation for %s", id)
	}
	return string(data), nil
}
