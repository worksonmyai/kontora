package ticket

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

var ErrManaged = errors.New("managed ticket requires its owning daemon")

func WithBoardMutation(dir string, fn func() error) error {
	return WithBoardMutationContext(context.Background(), dir, fn)
}

// The lock file stays in place so every process locks the same inode.
func WithBoardMutationContext(ctx context.Context, dir string, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, ".kontora"), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".kontora", "mutation.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lockBoardMutation(ctx, int(f.Fd())); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn()
}

func lockBoardMutation(ctx context.Context, fd int) error {
	if ctx.Done() == nil {
		return syscall.Flock(fd, syscall.LOCK_EX)
	}
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func CheckBoardControl(dir string) error {
	entries, err := os.ReadDir(filepath.Join(dir, ".kontora"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != "mutation.lock" && entry.Name() != "board.lock" {
			return fmt.Errorf("%w: board control state exists", ErrManaged)
		}
	}
	return nil
}

func CheckOrdinaryWrite(dir string) error {
	if err := CheckBoardControl(dir); err != nil {
		return err
	}
	paths, err := ListFiles(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, path := range paths {
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			_ = f.Close()
			return fmt.Errorf("unsafe nonregular ticket file %s", path)
		}
		data, err := io.ReadAll(f)
		_ = f.Close()
		if err != nil {
			return err
		}
		t, err := ParseBytes(data)
		if err == nil && t.HasOwnershipMetadata() {
			return fmt.Errorf("%w: %s", ErrManaged, t.ID)
		}
	}
	return nil
}

func WithOfflineWrite(dir string, fn func() error) error {
	return WithOfflineWriteContext(context.Background(), dir, fn)
}

func WithOfflineWriteContext(ctx context.Context, dir string, fn func() error) error {
	return WithBoardMutationContext(ctx, dir, func() error {
		return WithOrdinaryRouting(dir, func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return fn()
		})
	})
}

// WithOrdinaryRouting prevents authority acquisition during a local API mutation.
// The daemon may take the mutation lock while this caller waits for its HTTP response.
func WithOrdinaryRouting(dir string, fn func() error) error {
	release, err := LockOrdinaryRouting(dir)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

// LockOrdinaryRouting excludes authority acquisition through the disk write and cache update.
// It must not wait for authority while a caller holds a daemon admission mutex.
func LockOrdinaryRouting(dir string) (release func(), err error) {
	return lockRouting(dir, syscall.LOCK_SH)
}

// LockTransferSource excludes scheduled writes as well as authority acquisition.
// Callers must acquire both board mutation locks before taking this admission.
func LockTransferSource(dir string) (release func(), err error) {
	return lockRouting(dir, syscall.LOCK_EX)
}

func lockRouting(dir string, mode int) (release func(), err error) {
	if err := os.MkdirAll(filepath.Join(dir, ".kontora"), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".kontora", "board.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: board authority is active", ErrManaged)
		}
		return nil, err
	}
	release = func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	if err := CheckOrdinaryWrite(dir); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// HasOwnershipMetadata also recognizes an empty or null imported marker.
func (t *Ticket) HasOwnershipMetadata() bool {
	if t.Managed != nil {
		return true
	}
	if t.rawNode != nil {
		for i := 0; i+1 < len(t.rawNode.Content); i += 2 {
			if t.rawNode.Content[i].Value == "managed" {
				return true
			}
		}
	}
	return false
}

func RejectImportedOwnership(t *Ticket) error {
	if t.HasOwnershipMetadata() {
		return fmt.Errorf("%w: imported ownership metadata", ErrManaged)
	}
	return nil
}

func CreateOffline(path string, data []byte) error {
	return CreateOfflineContext(context.Background(), path, data)
}

func CreateOfflineContext(ctx context.Context, path string, data []byte) error {
	return writeOffline(ctx, path, data, true)
}

func WriteOffline(path string, data []byte) error {
	return writeOffline(context.Background(), path, data, false)
}

func writeOffline(ctx context.Context, path string, data []byte, create bool) error {
	return WithOfflineWriteContext(ctx, filepath.Dir(path), func() error {
		t, err := ParseBytes(data)
		if err != nil {
			return err
		}
		if err := RejectImportedOwnership(t); err != nil {
			return err
		}
		if !IsSafeID(t.ID) || !IsCanonicalPath(path, t.ID) {
			return fmt.Errorf("ticket id does not match destination")
		}
		if create {
			if _, err := os.Lstat(filepath.Join(filepath.Dir(path), t.ID+".notes.json")); !errors.Is(err, os.ErrNotExist) {
				if err == nil {
					err = os.ErrExist
				}
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return PublishNew(path, data, 0o644)
		}
		return os.WriteFile(path, data, 0o644)
	})
}

// ErrPublished means the file is visible but the caller cannot confirm durability.
var ErrPublished = errors.New("ticket published; inspect it before retrying")

// PublishNew exposes only complete files and never replaces an existing entry.
// The caller holds board routing admission through publication and registration.
func PublishNew(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ticket-create-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Link(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err == nil {
		err = errors.Join(dir.Sync(), dir.Close())
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPublished, err)
	}
	return nil
}
