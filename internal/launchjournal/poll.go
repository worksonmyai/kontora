package launchjournal

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type stoppedCache struct {
	mu    sync.Mutex
	files map[string]fileStamp
}

type fileStamp struct {
	dir       string
	dev, size int64
	ino, mode uint64
	mtime     unix.Timespec
	ctime     time.Time
}

func stampOf(dir string, st *unix.Stat_t) fileStamp {
	return fileStamp{
		dir: dir, dev: int64(st.Dev), ino: st.Ino, mode: uint64(st.Mode), size: st.Size,
		mtime: st.Mtim, ctime: time.Unix(st.Ctim.Unix()),
	}
}

type poll struct {
	held           map[string]bool
	previous, next map[string]fileStamp
	cutoff         time.Time
}

// ListForReconciliation omits stopped launches unless the daemon still holds
// a reservation for them. Startup, admission and cleanup must use List or Load.
func (j *Journal) ListForReconciliation(held map[string]bool) ([]Record, error) {
	return j.listForReconciliation(held, time.Now())
}

func (j *Journal) listForReconciliation(held map[string]bool, start time.Time) ([]Record, error) {
	j.stopped.mu.Lock()
	defer j.stopped.mu.Unlock()
	// Two writes can share a change time on filesystems with coarse timestamps.
	// Only remember files that had already settled when the scan started.
	p := &poll{
		held:     held,
		previous: j.stopped.files,
		next:     make(map[string]fileStamp, len(j.stopped.files)),
		cutoff:   start.Add(-2 * time.Second),
	}
	records, err := j.list(p)
	if err == nil {
		j.stopped.files = p.next
	}
	return records, err
}

func (j *Journal) scanEntry(scan *journalScan, dir, id string, mode os.FileMode) (e entry, omitted bool, err error) {
	if scan == nil || scan.poll == nil || scan.poll.held[id] || !mode.IsRegular() {
		e, err = readEntry(dir, id, mode)
		return e, false, err
	}
	p := scan.poll
	if p.unchanged(dir, id) {
		return entry{}, true, nil
	}
	e, stamp, err := readForPoll(dir, id)
	if err != nil || e.State != Stopped || !j.matches(e.Scope) {
		return e, false, err
	}
	if stamp.ctime.Before(p.cutoff) {
		p.next[id] = stamp
	}
	return entry{}, true, nil
}

func (p *poll) unchanged(dir, id string) bool {
	before, ok := p.previous[id]
	if !ok || before.dir != dir {
		return false
	}
	var st unix.Stat_t
	if unix.Lstat(filepath.Join(dir, id+".json"), &st) != nil || stampOf(dir, &st) != before {
		return false
	}
	p.next[id] = before
	return true
}

func readForPoll(dir, id string) (entry, fileStamp, error) {
	path := filepath.Join(dir, id+".json")
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return entry{}, fileStamp{}, fmt.Errorf("read ticket launch %s: %v", path, err)
	}
	defer f.Close()
	// Use the open file before reading it. A concurrent rename must not pair
	// the old stopped record with the replacement's identity.
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return entry{}, fileStamp{}, fmt.Errorf("stat ticket launch %s: %v", path, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return entry{}, fileStamp{}, fmt.Errorf("invalid nonregular ticket launch %s", path)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return entry{}, fileStamp{}, fmt.Errorf("read ticket launch %s: %v", path, err)
	}
	e, err := decodeEntry(dir, id, path, data)
	return e, stampOf(dir, &st), err
}
