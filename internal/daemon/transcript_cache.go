package daemon

import (
	"fmt"
	"hash/maphash"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/web"
)

const (
	transcriptCacheEntries = 32
	transcriptCacheBytes   = 32 << 20
	// Bump when parsing changes could invalidate a prefix held by a client.
	transcriptRevision = 3
)

var transcriptETagSuffix = fmt.Sprintf("-tape-v%d-r%d", logfmt.TapeVersion, transcriptRevision)

// Keep the first snapshot in the validator across appends. A rewrite must
// reset the cursor even if the new file has more events than the old one.
func transcriptSuffix(version string) string {
	_, origin, ok := strings.Cut(version, "/")
	if !ok {
		return transcriptETagSuffix
	}
	return "-pi-" + strings.Trim(web.ContentETag([]byte(origin), ""), `"`) + transcriptETagSuffix
}

// With no validator, retain the legacy cursor behavior.
func transcriptAfter(after int, ifNoneMatch, version string) int {
	if after == 0 || ifNoneMatch == "" {
		return after
	}
	tag, quoted := strings.CutPrefix(ifNoneMatch, `"`)
	hash, current := strings.CutSuffix(tag, transcriptSuffix(version)+`"`)
	if !quoted || !current || strings.ContainsAny(hash, `"-`) {
		return 0
	}
	return after
}

var piHashSeed = maphash.MakeSeed()

type piCheckpoint struct {
	path   string
	file   fileIdentity
	origin string
	sum    uint64
	state  logfmt.PiState
}

func (p *piCheckpoint) version(base string) string {
	if p == nil {
		return base
	}
	return base + "/" + p.origin
}

type cachedTranscript struct {
	tape  logfmt.Tape
	pi    *piCheckpoint
	bytes int
	used  uint64
}
type transcriptFlight struct {
	done    chan struct{}
	tape    logfmt.Tape
	version string
	err     error
}

// transcriptCache accounts retained strings, slices and structs, not process heap.
// Its lock is independent of d.mu and is never held during parsing or waits.
type transcriptCache struct {
	mu      sync.Mutex
	entries map[string]*cachedTranscript
	flights map[string]*transcriptFlight
	bytes   int
	clock   uint64
	parse   func(io.Reader, bool) (logfmt.Tape, error)
}

func parseTranscript(r io.Reader, isPi bool) (logfmt.Tape, error) {
	if isPi {
		return logfmt.EventsPi(r)
	}
	return logfmt.Events(r)
}

func (c *transcriptCache) read(path string, isPi bool) (logfmt.Tape, string, error) {
	return c.readConditional(path, isPi, nil)
}

// unchanged must include all response state. An accepted stable version returns no tape.
func (c *transcriptCache) readConditional(path string, isPi bool, unchanged func(string) bool) (logfmt.Tape, string, error) {
	tape, version, err := c.readShared(path, isPi, unchanged, nil)
	return cloneTape(tape, false), version, err
}

// readShared returns an immutable tape. A summary can match the file key
// before looking up a tape, even if eviction lost the Pi cursor's origin.
func (c *transcriptCache) readShared(path string, isPi bool, unchanged, reuseSource func(string) bool) (logfmt.Tape, string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return logfmt.Tape{}, "", err
	}
	// Open even on a hit: an inaccessible current file must not validate old data.
	f, err := os.Open(path)
	if err != nil {
		return logfmt.Tape{}, "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return logfmt.Tape{}, "", err
	}
	var subagents []string
	var subagentVersion string
	if !isPi {
		subagents, subagentVersion, err = transcriptSubagents(path)
		if err != nil {
			return logfmt.Tape{}, "", err
		}
	}
	stableSnapshot := func() bool {
		if !transcriptStable(path, f, st) {
			return false
		}
		if isPi {
			return true
		}
		_, version, err := transcriptSubagents(path)
		return err == nil && version == subagentVersion
	}
	key := fmt.Sprintf("%s|pi=%t|schema=%d|revision=%d|children=%s", session.FileVersion(path, st), isPi, logfmt.TapeVersion, transcriptRevision, subagentVersion)
	validator := web.ContentETag([]byte(key), "")
	id, ok := identityOf(st)
	if ok {
		key += fmt.Sprintf("|ctime=%d", id.ctime.UnixNano())
	}
	if reuseSource != nil && reuseSource(key) && stableSnapshot() {
		return logfmt.Tape{}, validator, nil
	}
	var pi *piCheckpoint
	var prev *cachedTranscript
	if isPi && c.parse == nil && ok && st.Mode().IsRegular() {
		pi = &piCheckpoint{path: path, file: id, origin: web.ContentETag([]byte(key), "")}
		prev = c.previousPi(path)
	}
	// Without a cached prefix we already know the validator. In particular,
	// an unchanged tape larger than the cache need not be parsed again.
	if prev == nil && unchanged != nil {
		candidate := pi.version(validator)
		if unchanged(candidate) && stableSnapshot() {
			return logfmt.Tape{}, candidate, nil
		}
		unchanged = nil
	}
	return c.readCached(key, validator, unchanged, stableSnapshot, func() (*cachedTranscript, error) {
		entry := &cachedTranscript{pi: pi}
		if pi != nil {
			entry.tape, err = pi.read(f, prev)
		} else {
			entry.tape, err = c.parseFull(f, isPi, subagents)
		}
		return entry, err
	})
}

func (c *transcriptCache) readCached(key, validator string, unchanged func(string) bool, stableSnapshot func() bool, load func() (*cachedTranscript, error)) (logfmt.Tape, string, error) {
	respond := func(tape logfmt.Tape, version string) (logfmt.Tape, string, error) {
		matched := unchanged != nil && version != "" && unchanged(version)
		if !stableSnapshot() {
			version = ""
		} else if matched {
			return logfmt.Tape{}, version, nil
		}
		return tape, version, nil
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]*cachedTranscript)
		c.flights = make(map[string]*transcriptFlight)
	}
	if e := c.entries[key]; e != nil {
		c.clock++
		e.used = c.clock
		c.mu.Unlock()
		return respond(e.tape, e.pi.version(validator))
	}
	if flight := c.flights[key]; flight != nil {
		c.mu.Unlock()
		<-flight.done
		if flight.err != nil {
			return logfmt.Tape{}, "", flight.err
		}
		return respond(flight.tape, flight.version)
	}
	flight := &transcriptFlight{done: make(chan struct{})}
	c.flights[key] = flight
	c.mu.Unlock()

	entry, err := load()
	if err == nil {
		entry.bytes = tapeBytes(entry.tape) + len(key) + int(unsafe.Sizeof(*entry))
		if pi := entry.pi; pi != nil {
			entry.bytes += int(unsafe.Sizeof(*pi)) + len(pi.path) + len(pi.origin) + pi.state.PendingBytes()
			// The next poll cannot recover an inherited origin without a cache entry.
			if entry.bytes > transcriptCacheBytes {
				pi.origin = web.ContentETag([]byte(key), "")
			}
			validator = pi.version(validator)
		}
	}
	// A live writer can append after a successful parse. Return that snapshot,
	// but do not cache it or validate it as the version observed before parsing.
	matched := err == nil && unchanged != nil && unchanged(validator)
	stable := err == nil && stableSnapshot()
	if !stable {
		validator = ""
	}
	c.mu.Lock()
	if stable {
		c.storeLocked(key, entry)
	}
	flight.tape, flight.version, flight.err = entry.tape, validator, err
	delete(c.flights, key)
	close(flight.done)
	c.mu.Unlock()
	if err != nil {
		return logfmt.Tape{}, "", err
	}
	if matched && stable {
		return logfmt.Tape{}, validator, nil
	}
	return entry.tape, validator, nil
}

func (c *transcriptCache) parseFull(f *os.File, isPi bool, subagents []string) (logfmt.Tape, error) {
	var tape logfmt.Tape
	var err error
	switch {
	case len(subagents) != 0:
		tape, err = session.ReadClaudeTape(f, subagents)
	case c.parse != nil:
		tape, err = c.parse(f, isPi)
	default:
		tape, err = parseTranscript(f, isPi)
	}
	if err != nil {
		return logfmt.Tape{}, err
	}
	// PiState detaches clipped strings as it reads them. Other parsers can
	// return substrings that keep entire records in the cache.
	return cloneTape(tape, true), nil
}

func (c *transcriptCache) storeLocked(key string, entry *cachedTranscript) {
	if entry.pi != nil {
		// Only the latest snapshot of a growing session can help the next poll.
		for k, e := range c.entries {
			if e.pi != nil && e.pi.path == entry.pi.path {
				c.bytes -= e.bytes
				delete(c.entries, k)
			}
		}
	}
	if entry.bytes > transcriptCacheBytes {
		return
	}
	for len(c.entries) >= transcriptCacheEntries || c.bytes+entry.bytes > transcriptCacheBytes {
		var oldest string
		age := ^uint64(0)
		for k, e := range c.entries {
			if e.used < age {
				oldest = k
				age = e.used
			}
		}
		c.bytes -= c.entries[oldest].bytes
		delete(c.entries, oldest)
	}
	c.clock++
	entry.used = c.clock
	c.entries[key] = entry
	c.bytes += entry.bytes
}

func (c *transcriptCache) previousPi(path string) *cachedTranscript {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.entries {
		if e.pi != nil && e.pi.path == path {
			return e
		}
	}
	return nil
}

func (p *piCheckpoint) read(f *os.File, prev *cachedTranscript) (logfmt.Tape, error) {
	var tape logfmt.Tape
	var start int64
	var h maphash.Hash
	h.SetSeed(piHashSeed)
	if prev != nil && prev.pi.matches(f, p.file, &h) {
		start = prev.pi.file.size
		p.origin = prev.pi.origin
		p.state = prev.pi.state.Clone()
		tape = cloneTape(prev.tape, false)
	} else {
		h.Reset()
	}
	r := io.NewSectionReader(f, start, p.file.size-start)
	err := p.state.Read(io.TeeReader(r, &h), &tape)
	p.sum = h.Sum64()
	return tape, err
}

// A larger file with the same inode can be a rewrite. Check every byte of
// the old prefix before skipping its JSON. A final line without a newline can
// still change, even if it already decoded as a complete record.
func (p *piCheckpoint) matches(f *os.File, id fileIdentity, h *maphash.Hash) bool {
	size := p.file.size
	if p.file.dev != id.dev || p.file.ino != id.ino || size > id.size {
		return false
	}
	if size > 0 && size < id.size {
		var last [1]byte
		if _, err := f.ReadAt(last[:], size-1); err != nil || last[0] != '\n' {
			return false
		}
	}
	n, err := io.Copy(h, io.NewSectionReader(f, 0, size))
	return err == nil && n == size && h.Sum64() == p.sum
}

func transcriptSubagents(path string) ([]string, string, error) {
	files, err := session.ClaudeSubagentFiles(path)
	if err != nil {
		return nil, "", err
	}
	var version strings.Builder
	for _, child := range files {
		info, err := os.Stat(child)
		if err != nil {
			return nil, "", err
		}
		fmt.Fprintf(&version, "%q", session.FileVersion(child, info))
		if id, ok := identityOf(info); ok {
			fmt.Fprintf(&version, "|ctime=%d", id.ctime.UnixNano())
		}
	}
	return files, version.String(), nil
}

func transcriptStable(path string, f *os.File, before os.FileInfo) bool {
	after, err := f.Stat()
	if err != nil {
		return false
	}
	current, err := os.Stat(path)
	if err != nil {
		return false
	}
	if id, ok := identityOf(before); ok {
		if end, ok := identityOf(after); !ok || end != id {
			return false
		}
		now, ok := identityOf(current)
		return ok && now == id
	}
	return os.SameFile(before, after) && os.SameFile(before, current) && before.Size() == after.Size() && before.Size() == current.Size() && before.ModTime().Equal(after.ModTime()) && before.ModTime().Equal(current.ModTime())
}

// Copy strings on admission because parser substrings can retain larger records.
// Response copies share only immutable strings with the cached tape.
func cloneTape(t logfmt.Tape, copyStrings bool) logfmt.Tape {
	t.Events = slices.Clone(t.Events)
	t.Partial = slices.Clone(t.Partial)
	t.ModelUsage = maps.Clone(t.ModelUsage)
	copyString := func(s string) string {
		if copyStrings {
			return strings.Clone(s)
		}
		return s
	}
	t.Agent = copyString(t.Agent)
	t.Model = copyString(t.Model)
	for i, s := range t.Partial {
		t.Partial[i] = copyString(s)
	}
	for i := range t.Events {
		e := &t.Events[i]
		if e.Time != nil {
			e.Time = new(*e.Time)
		}
		if e.Usage != nil {
			e.Usage = new(*e.Usage)
		}
		e.Kind = copyString(e.Kind)
		e.Model = copyString(e.Model)
		e.Text = copyString(e.Text)
		e.ID = copyString(e.ID)
		e.Tool = copyString(e.Tool)
		e.Arg = copyString(e.Arg)
		e.Summary = copyString(e.Summary)
		e.Input = copyString(e.Input)
		e.Result = copyString(e.Result)
		e.ResultState = copyString(e.ResultState)
	}
	return t
}

func tapeBytes(t logfmt.Tape) int {
	n := int(unsafe.Sizeof(t)) + len(t.Agent) + len(t.Model) + cap(t.Partial)*int(unsafe.Sizeof("")) + cap(t.Events)*int(unsafe.Sizeof(logfmt.Event{}))
	for _, s := range t.Partial {
		n += len(s)
	}
	for model := range t.ModelUsage {
		n += len(model) + int(unsafe.Sizeof(model)) + int(unsafe.Sizeof(logfmt.Usage{}))
	}
	for _, e := range t.Events {
		n += len(e.Kind) + len(e.Model) + len(e.Text) + len(e.ID) + len(e.Tool) + len(e.Arg) + len(e.Summary) + len(e.Input) + len(e.Result) + len(e.ResultState)
		if e.Time != nil {
			n += int(unsafe.Sizeof(*e.Time))
		}
		if e.Usage != nil {
			n += int(unsafe.Sizeof(*e.Usage))
		}
	}
	return n
}
