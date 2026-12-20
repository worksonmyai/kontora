package ticket

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
)

// A sync tool can replace a ticket without changing its size or timestamp.
// Read every file on each check. Only reuse a successful parse of the same bytes.
var ordinaryDigests = struct {
	sync.RWMutex
	seen map[[sha256.Size]byte]struct{}
}{seen: make(map[[sha256.Size]byte]struct{})}

func checkOrdinaryFiles(paths []string) error {
	workers := min(8, runtime.GOMAXPROCS(0))
	if len(paths) < 16 || workers == 1 {
		var buf bytes.Buffer
		for _, path := range paths {
			if err := checkOrdinaryFile(path, &buf); err != nil {
				return err
			}
		}
		return nil
	}

	// Stop assigning files on error, but let earlier reads finish so callers
	// get the first error in directory order.
	var next atomic.Int64
	var wg sync.WaitGroup
	errs := make([]error, len(paths))
	for range workers {
		wg.Go(func() {
			var buf bytes.Buffer
			for {
				i := int(next.Add(1) - 1)
				if i >= len(paths) {
					return
				}
				if err := checkOrdinaryFile(paths[i], &buf); err != nil {
					errs[i] = err
					next.Store(int64(len(paths)))
					return
				}
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func checkOrdinaryFile(path string, buf *bytes.Buffer) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("unsafe nonregular ticket file %s", path)
	}
	buf.Reset()
	if _, err := buf.ReadFrom(f); err != nil {
		return err
	}
	sum := sha256.Sum256(buf.Bytes())
	ordinaryDigests.RLock()
	_, known := ordinaryDigests.seen[sum]
	ordinaryDigests.RUnlock()
	if known {
		return nil
	}
	t, err := ParseBytes(buf.Bytes())
	if err != nil {
		return nil //nolint:nilerr // A board can also contain Markdown files that are not tickets.
	}
	if t.HasOwnershipMetadata() {
		return fmt.Errorf("%w: %s", ErrManaged, t.ID)
	}
	ordinaryDigests.Lock()
	if len(ordinaryDigests.seen) >= 16*1024 {
		clear(ordinaryDigests.seen)
	}
	ordinaryDigests.seen[sum] = struct{}{}
	ordinaryDigests.Unlock()
	return nil
}
