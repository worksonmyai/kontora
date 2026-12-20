package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/stats"
)

// The daemon publishes tapes by rename. The ticket directory changes on a
// replacement, addition or removal. An external edit in place does not change
// the directory, so Stats checks each file again after ten dashboard polls.
const statsSidecarTTL = 5 * time.Minute

type statsSidecar struct {
	file     fileIdentity
	dir      *fileIdentity
	checked  time.Time
	metadata logfmt.TapeMetadata
	missing  bool
	reading  chan struct{}
}

func (c *statsCache) statFile(path string) (os.FileInfo, error) {
	if c.stat != nil {
		return c.stat(path)
	}
	return os.Stat(path)
}

// A nil identity disables reuse across polls. Only a missing directory
// rules out every tape for the ticket.
func (c *statsCache) sidecarDirectory(path string) (*fileIdentity, bool) {
	info, err := c.statFile(filepath.Dir(path))
	if err != nil {
		return nil, errors.Is(err, os.ErrNotExist)
	}
	id, ok := identityOf(info)
	if !ok {
		return nil, false
	}
	return &id, false
}

func (s statsSidecar) current(dir *fileIdentity, now time.Time) bool {
	if dir == nil || s.dir == nil || *dir != *s.dir || now.Sub(s.checked) >= statsSidecarTTL {
		return false
	}
	return dir.settledBefore(s.checked) && (s.missing || s.file.settledBefore(s.checked))
}

// Ticket cost and Today share the parsed metadata, but always check the file
// itself. Neither should wait for Stats to notice an edit in place.
func (c *statsCache) sidecarMetadata(path string, ended bool) (logfmt.TapeMetadata, bool) {
	return c.lookupSidecar(path, ended, nil, time.Now())
}

func (c *statsCache) lookupSidecar(path string, ended bool, dir *fileIdentity, now time.Time) (logfmt.TapeMetadata, bool) {
	if !ended {
		dir = nil
	}
	c.mu.Lock()
	cached := c.sidecars[path]
	for cached.reading != nil {
		c.mu.Unlock()
		<-cached.reading
		c.mu.Lock()
		cached = c.sidecars[path]
	}
	if cached.current(dir, now) {
		c.mu.Unlock()
		return cached.metadata, !cached.missing
	}
	// Filters can overlap. Serialize only the readers of this path, without
	// holding the cache lock across filesystem calls.
	reading := make(chan struct{})
	c.sidecars[path] = statsSidecar{reading: reading}
	c.mu.Unlock()

	entry, keep := c.refreshSidecar(path, cached, dir, now)
	// Cost and Today can keep Stats' directory stamp for an unchanged tape.
	// A live run must still check its final tape when it finishes.
	if ended && dir == nil && entry.file == cached.file {
		entry.dir = cached.dir
	}
	c.mu.Lock()
	if keep {
		c.sidecars[path] = entry
	} else {
		delete(c.sidecars, path)
	}
	close(reading)
	c.mu.Unlock()
	return entry.metadata, !entry.missing
}

func (c *statsCache) refreshSidecar(path string, cached statsSidecar, dir *fileIdentity, now time.Time) (statsSidecar, bool) {
	entry := statsSidecar{dir: dir, checked: now}
	info, err := c.statFile(path)
	if err != nil {
		entry.missing = true
		return entry, dir != nil && errors.Is(err, os.ErrNotExist)
	}
	file, ok := identityOf(info)
	entry.file = file
	if ok && cached.file == file && file.settledBefore(cached.checked) {
		entry.metadata = cached.metadata
		return entry, true
	}
	metadata, err := readTapeMetadata(path)
	if err != nil {
		// Cache malformed metadata against the file identity, but retry I/O errors.
		_, ioError := errors.AsType[*os.PathError](err)
		return entry, ok && !ioError
	}
	entry.metadata = metadata
	return entry, ok
}

func readTapeMetadata(path string) (logfmt.TapeMetadata, error) {
	f, err := os.Open(path)
	if err != nil {
		return logfmt.TapeMetadata{}, err
	}
	defer f.Close()
	return logfmt.ReadTapeMetadata(f)
}

// Pricing needs all four categories. Only Stats folds both cache counts into In.
func statsUsage(metadata logfmt.TapeMetadata) *stats.Usage {
	u := metadata.Usage
	if u == nil {
		return nil
	}
	return &stats.Usage{
		In:          u.Input + u.CacheCreate + u.CacheRead,
		Out:         u.Output,
		CacheCreate: u.CacheCreate,
		CacheRead:   u.CacheRead,
	}
}
