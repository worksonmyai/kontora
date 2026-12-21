package automation

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	legacySnapshotVersion = 2
	snapshotVersion       = 3
)

type storedDefinition struct {
	Spec      Spec      `json:"spec"`
	ID        string    `json:"id"`
	Key       string    `json:"key"`
	Revision  uint64    `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
	Next      time.Time `json:"next"`
	Deleted   bool      `json:"deleted"`
}

type receipt struct {
	AutomationID string    `json:"automation_id"`
	N            uint64    `json:"n"`
	Trigger      string    `json:"trigger"`
	ScheduledFor time.Time `json:"scheduled_for"`
}

type snapshotData[R any] struct {
	Version     int                         `json:"version"`
	Scope       string                      `json:"scope"`
	Definitions map[string]storedDefinition `json:"definitions"`
	Runs        map[string]R                `json:"runs"`
	Counters    map[string]uint64           `json:"counters"`
	Receipts    map[string]receipt          `json:"receipts"`
	Pending     []pendingCompletion         `json:"pending_completions,omitempty"`
}

type snapshot = snapshotData[Run]

// The private snapshot includes bot context and trigger ancestry in addition
// to the public run fields.
type snapshotEncoding = snapshotData[storedRun]

func mapSnapshotRuns[R, S any](st snapshotData[R], convert func(R) S) snapshotData[S] {
	mapped := snapshotData[S]{Version: st.Version, Scope: st.Scope, Definitions: st.Definitions,
		Runs: make(map[string]S, len(st.Runs)), Counters: st.Counters, Receipts: st.Receipts, Pending: st.Pending}
	for key, run := range st.Runs {
		mapped.Runs[key] = convert(run)
	}
	return mapped
}

type storedRun struct {
	Run
	Bot                *BotContext `json:"bot,omitempty"`
	TriggerChain       []string    `json:"trigger_chain,omitempty"`
	DefinitionRevision uint64      `json:"definition_revision,omitempty"`
}

type Store struct {
	mu         sync.Mutex
	dir        string
	lock       *os.File
	blocked    error
	state      snapshot
	data       []byte
	history    encodedHistory
	stamp      os.FileInfo
	unfinished map[string][]Run
	fault      func(string) error
}

func canonical(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		parent := filepath.Dir(path)
		if parent == path {
			return "", err
		}
		resolved, err = canonical(parent)
		if err == nil {
			resolved = filepath.Join(resolved, filepath.Base(path))
		}
	}
	return resolved, err
}

func snapshotDirectory(root, scope string) (string, error) {
	if scope == "" || !textValid(scope, 4096, false) {
		return "", validation("scope is required")
	}
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		root = filepath.Join(home, ".kontora", "automations")
	}
	root, err := canonical(root)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	hash := sha256.Sum256([]byte(scope))
	return filepath.Join(root, hex.EncodeToString(hash[:])), nil
}

func Open(root, scope string) (*Store, error) {
	dir, err := snapshotDirectory(root, scope)
	if err != nil {
		return nil, err
	}
	root = filepath.Dir(dir)
	if err := privateDirectory(root); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return nil, fmt.Errorf("%w: scope is not a directory", ErrUnavailable)
	}
	if err := privateDirectory(dir); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "store.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("%w: store locked: %v", ErrUnavailable, err)
	}
	s := &Store{dir: dir, lock: lock}
	fail := func(err error) (*Store, error) { _ = s.Close(); return nil, fmt.Errorf("%w: %v", ErrUnavailable, err) }
	if info, err := lock.Stat(); err != nil || !info.Mode().IsRegular() {
		return fail(errors.New("lock is not a regular file"))
	}
	if err := lock.Chmod(0600); err != nil {
		return fail(err)
	}
	data, _, err := readSnapshot(filepath.Join(dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		s.state = snapshot{Version: legacySnapshotVersion, Scope: scope, Definitions: map[string]storedDefinition{}, Runs: map[string]Run{}, Counters: map[string]uint64{}, Receipts: map[string]receipt{}}
		if err := s.save(s.state); err != nil {
			return fail(err)
		}
	} else {
		if err != nil {
			return fail(err)
		}
		if err := decodeSnapshot(data, &s.state); err != nil {
			return fail(err)
		}
		if s.state.Scope != scope {
			return fail(errors.New("snapshot scope mismatch"))
		}
		if err := os.Chmod(filepath.Join(dir, "state.json"), 0600); err != nil {
			return fail(err)
		}
		s.data = data
		s.indexUnfinished()
	}
	return s, nil
}

func makeDirectory(path string) error {
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return errors.New("not a directory")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	if err := makeDirectory(parent); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncDirectory(parent)
}
func privateDirectory(path string) error {
	if err := makeDirectory(path); err != nil {
		return err
	}
	return os.Chmod(path, 0700)
}

func openSnapshot(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("snapshot is not a regular file")
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func readSnapshot(path string) ([]byte, os.FileInfo, error) {
	f, info, err := openSnapshot(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(f)
	return data, info, err
}

// Compare through EOF without allocating another copy of the snapshot.
func matchesSnapshot(f *os.File, expected []byte) (bool, error) {
	var buf [64 * 1024]byte
	for {
		n, err := f.Read(buf[:])
		if n > len(expected) || !bytes.Equal(buf[:n], expected[:n]) {
			return false, nil
		}
		expected = expected[n:]
		if err == io.EOF {
			return len(expected) == 0, nil
		}
		if err != nil {
			return false, err
		}
	}
}

func decodeSnapshot(data []byte, state *snapshot) error {
	if !utf8.Valid(data) {
		return errors.New("invalid snapshot UTF-8")
	}
	var encoded snapshotEncoding
	if err := json.Unmarshal(data, &encoded); err != nil {
		return err
	}
	if err := strictShape(data, reflect.TypeFor[snapshotEncoding]()); err != nil {
		return err
	}
	decoded := mapSnapshotRuns(encoded, func(stored storedRun) Run {
		run := stored.Run
		run.Bot = stored.Bot
		run.TriggerChain = stored.TriggerChain
		run.DefinitionRevision = stored.DefinitionRevision
		if len(run.Input) != 0 {
			run.Input = restoreSnapshotInput(run.Input)
		}
		return run
	})
	if err := validateSnapshot(decoded); err != nil {
		return err
	}
	*state = decoded
	return nil
}

func snapshotObject(data []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("expected snapshot object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, ok := key.(string)
		if !ok || fields[name] != nil {
			return nil, errors.New("duplicate JSON key")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		fields[name] = value
	}
	_, err = dec.Token()
	return fields, err
}

func strictShape(data []byte, typ reflect.Type) error {
	if typ == reflect.TypeFor[json.RawMessage]() {
		return nil
	}
	isNull := bytes.Equal(bytes.TrimSpace(data), []byte("null"))
	if typ.Kind() == reflect.Pointer {
		if isNull {
			return nil
		}
		return strictShape(data, typ.Elem())
	}
	if isNull {
		return errors.New("null snapshot field")
	}
	if typ == reflect.TypeFor[time.Time]() {
		return nil
	}
	if typ.Kind() == reflect.Struct {
		fields, err := snapshotObject(data)
		if err != nil {
			return err
		}
		for _, field := range reflect.VisibleFields(typ) {
			name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.Anonymous || name == "-" {
				continue
			}
			value, ok := fields[name]
			if !ok {
				if options == "omitempty" {
					continue
				}
				return fmt.Errorf("missing snapshot field %q", name)
			}
			delete(fields, name)
			if err := strictShape(value, field.Type); err != nil {
				return err
			}
		}
		if len(fields) != 0 {
			return errors.New("unknown snapshot field")
		}
		return nil
	}
	if typ.Kind() == reflect.Map {
		values, err := snapshotObject(data)
		if err != nil {
			return err
		}
		for _, value := range values {
			if err := strictShape(value, typ.Elem()); err != nil {
				return err
			}
		}
		return nil
	}
	if typ.Kind() == reflect.Slice {
		var values []json.RawMessage
		if err := json.Unmarshal(data, &values); err != nil {
			return err
		}
		for _, value := range values {
			if err := strictShape(value, typ.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}

func runKey(id string, n uint64) string { return id + "/" + strconv.FormatUint(n, 10) }
func validateRun(r Run) error {
	if !validID(r.AutomationID) || ValidateKey(r.Key) != nil || r.N == 0 || r.Revision == 0 || r.InvocationID == "" || !validInstant(r.AcceptedAt) || r.Spec.Validate() != nil {
		return validation("invalid run identity or frozen spec")
	}
	if r.Bot != nil && (r.Spec.BotID == "" || r.Bot.ID != r.Spec.BotID) {
		return validation("bot context does not match frozen spec")
	}
	if r.Bot == nil && r.Spec.BotID != "" && (r.Phase != "terminal" || !r.StartedAt.IsZero() || r.Outcome == "complete") {
		return validation("attached run is missing its frozen bot context")
	}
	if !validRunTrigger(r.Trigger) {
		return validation("invalid run trigger")
	}
	if r.Trigger == "schedule" && (r.Spec.Schedule == "" || !validInstant(r.ScheduledFor)) {
		return validation("scheduled run needs a schedule and scheduled_for")
	}
	if err := ValidateInput(r.Input); err != nil {
		return err
	}
	seen := make(map[string]bool, len(r.TriggerChain))
	for _, id := range r.TriggerChain {
		if !validTriggerActor(id) || id == r.AutomationID || seen[id] {
			return validation("invalid automation trigger chain")
		}
		seen[id] = true
	}
	if err := validateRunLifecycle(r); err != nil {
		return err
	}
	if r.Cost != nil {
		if _, ok := parseCost(*r.Cost); !ok {
			return validation("cost must be a nonnegative decimal")
		}
	}
	return nil
}

func validTriggerActor(id string) bool {
	key, plugin := strings.CutPrefix(id, "plugin:")
	if !plugin {
		return validID(id)
	}
	return key != "" && key != "." && key != ".." && strings.TrimSpace(key) == key && !strings.ContainsAny(key, "/\\\x00")
}

func validateRunLifecycle(r Run) error {
	switch r.Phase {
	case "queued", "preparing", "running", "stopping", "recovery_required":
		if r.Outcome != "" || !r.CompletedAt.IsZero() {
			return validation("nonterminal run has a terminal result")
		}
	case "terminal":
		if r.Outcome != "complete" && r.Outcome != "failed" && r.Outcome != "skipped" {
			return validation("invalid run outcome")
		}
		if !validInstant(r.CompletedAt) {
			return validation("terminal run needs completed_at")
		}
	default:
		return validation("invalid run phase")
	}
	if !r.StartedAt.IsZero() && (!validInstant(r.StartedAt) || r.StartedAt.Before(r.AcceptedAt)) {
		return validation("invalid started_at")
	}
	if !r.CompletedAt.IsZero() && (r.CompletedAt.Before(r.AcceptedAt) || (!r.StartedAt.IsZero() && r.CompletedAt.Before(r.StartedAt))) {
		return validation("invalid completed_at")
	}
	return nil
}

func validRunTrigger(trigger string) bool {
	return trigger == "manual" || trigger == "schedule" || trigger == "event" || trigger == "plugin"
}

func validStoredDefinition(d storedDefinition) bool {
	validNext := d.Next.IsZero()
	if d.Spec.Schedule != "" {
		validNext = validInstant(d.Next)
	}
	return validID(d.ID) && ValidateKey(d.Key) == nil && d.Revision > 0 && validInstant(d.CreatedAt) &&
		d.Spec.Validate() == nil && d.Spec.Equal(d.Spec.Normalize()) && validNext
}

func validateSnapshot(st snapshot) error {
	return validateUpdate(st, st.Runs)
}

// A committed run cannot change in place. Validate the contents of every new
// or replaced run, and check references across the entire snapshot each time.
func validateUpdate(st snapshot, changed map[string]Run) error {
	if (st.Version != legacySnapshotVersion && st.Version != snapshotVersion) || st.Scope == "" || st.Definitions == nil || st.Runs == nil || st.Counters == nil || st.Receipts == nil {
		return errors.New("invalid snapshot header")
	}
	active := map[string]bool{}
	for id, d := range st.Definitions {
		if id != d.ID || !validStoredDefinition(d) {
			return errors.New("invalid definition")
		}
		if !d.Deleted {
			if active[d.Key] {
				return errors.New("duplicate active key")
			}
			active[d.Key] = true
		}
		if _, ok := st.Counters[d.Key]; !ok {
			return errors.New("missing key counter")
		}
	}
	for _, r := range changed {
		if validateRun(r) != nil {
			return errors.New("invalid run")
		}
	}
	type runNumber struct {
		key string
		n   uint64
	}
	numbers := make(map[runNumber]bool, len(st.Runs))
	for key, r := range st.Runs {
		d, ok := st.Definitions[r.AutomationID]
		number := runNumber{r.Key, r.N}
		if !ok || key != runKey(r.AutomationID, r.N) || r.Key != d.Key || r.N > st.Counters[r.Key] || numbers[number] {
			return errors.New("invalid run")
		}
		numbers[number] = true
	}
	for key := range st.Counters {
		if ValidateKey(key) != nil {
			return errors.New("invalid key counter")
		}
	}
	if err := validateCompletions(st); err != nil {
		return err
	}
	return validateReceipts(st)
}

func validateReceipts(st snapshot) error {
	seen := make(map[string]bool, len(st.Runs))
	for key, receipt := range st.Receipts {
		runID := runKey(receipt.AutomationID, receipt.N)
		r, ok := st.Runs[runID]
		if !ok || r.Trigger != receipt.Trigger || !r.ScheduledFor.Equal(receipt.ScheduledFor) || seen[runID] {
			return errors.New("invalid allocation receipt")
		}
		canonical, ok := canonicalReceiptKey(st.Version, key, receipt)
		if !ok {
			return errors.New("invalid receipt key")
		}
		if _, duplicate := st.Receipts[canonical]; canonical != key && duplicate {
			return errors.New("duplicate legacy and namespaced receipts")
		}
		seen[runID] = true
	}
	if len(seen) != len(st.Runs) {
		return errors.New("missing allocation receipt")
	}
	return nil
}

func requestReceiptPrefix(id, trigger string) string {
	switch trigger {
	case "schedule":
		return id + "/schedule-request/"
	case "event":
		return id + "/event/"
	default:
		return id + "/caller/"
	}
}

func pluginReceiptPrefix(id, plugin string) string {
	hash := sha256.Sum256([]byte(plugin))
	return id + "/plugin/" + hex.EncodeToString(hash[:]) + "/"
}

func validReceiptRequestID(id string) bool { return id != "" && textValid(id, 200, false) }

func scheduledReceiptKey(id string, at time.Time) string {
	return id + "/schedule/" + at.UTC().Format(time.RFC3339Nano)
}

func canonicalReceiptKey(version int, key string, r receipt) (string, bool) {
	if r.Trigger == "schedule" && key == scheduledReceiptKey(r.AutomationID, r.ScheduledFor) {
		return key, true
	}
	if version == snapshotVersion && r.Trigger == "plugin" {
		if requestID, ok := strings.CutPrefix(key, r.AutomationID+"/legacy-plugin/"); ok {
			return key, validReceiptRequestID(requestID)
		}
		scoped, ok := strings.CutPrefix(key, r.AutomationID+"/plugin/")
		if !ok {
			return "", false
		}
		hash, requestID, ok := strings.Cut(scoped, "/")
		digest, err := hex.DecodeString(hash)
		return key, ok && err == nil && len(digest) == sha256.Size && hash == strings.ToLower(hash) && validReceiptRequestID(requestID)
	}
	prefix := requestReceiptPrefix(r.AutomationID, r.Trigger)
	if requestID, ok := strings.CutPrefix(key, prefix); ok {
		return key, validReceiptRequestID(requestID)
	}
	// Early v2 snapshots used a shared request namespace for all triggers.
	requestID, ok := strings.CutPrefix(key, r.AutomationID+"/request/")
	return prefix + requestID, ok && validReceiptRequestID(requestID)
}

// Keep v2 writable until we need scoped receipts or a manual request would
// collide with an old plugin receipt. Do not assign an owner to legacy runs.
func upgradePluginReceipts(st *snapshot) {
	for key, r := range st.Receipts {
		if r.Trigger != "plugin" {
			continue
		}
		requestID, ok := strings.CutPrefix(key, r.AutomationID+"/caller/")
		if !ok {
			requestID, ok = strings.CutPrefix(key, r.AutomationID+"/request/")
			if !ok {
				continue // Already moved during this iteration.
			}
		}
		st.Receipts[r.AutomationID+"/legacy-plugin/"+requestID] = r
		delete(st.Receipts, key)
	}
	st.Version = snapshotVersion
}

func (s *Store) available() error {
	return s.checkSnapshot(false)
}

func (s *Store) checkSnapshot(forWrite bool) error {
	if s.lock == nil {
		return fmt.Errorf("%w: store closed", ErrUnavailable)
	}
	if s.blocked != nil {
		return s.blocked
	}
	path := filepath.Join(s.dir, "state.json")
	// Keep byte verification before replacing the snapshot, even on filesystems
	// with coarse timestamps. Read-only polling can use the metadata fast path.
	if !forWrite && s.stamp != nil {
		info, err := os.Lstat(path)
		if err == nil && sameSnapshotStamp(s.stamp, info) {
			return nil
		}
	}
	f, stamp, err := openSnapshot(path)
	var same bool
	if err == nil {
		same, err = matchesSnapshot(f, s.data)
		_ = f.Close()
	}
	if err != nil {
		s.blocked = fmt.Errorf("%w: reading snapshot: %w", ErrUnavailable, err)
	} else if !same {
		s.blocked = fmt.Errorf("%w: snapshot changed", ErrUnavailable)
	} else {
		s.stamp = stamp
	}
	return s.blocked
}

func sameSnapshotStamp(a, b os.FileInfo) bool {
	if a == nil || !os.SameFile(a, b) || a.Size() != b.Size() || a.Mode() != b.Mode() || !a.ModTime().Equal(b.ModTime()) {
		return false
	}
	// A writer can restore mtime, but not the change time maintained by the filesystem.
	before, ok := snapshotChangeTime(a)
	after, valid := snapshotChangeTime(b)
	return ok && valid && before.Equal(after)
}
func (s *Store) copyState() snapshot {
	st := s.state
	st.Definitions = maps.Clone(s.state.Definitions)
	st.Runs = maps.Clone(s.state.Runs)
	st.Counters = maps.Clone(s.state.Counters)
	st.Receipts = maps.Clone(s.state.Receipts)
	st.Pending = slices.Clone(s.state.Pending)
	return st
}

// All run changes go through storeRun so validation and encoding see the
// same replacements, including runs superseded during admission.
type snapshotUpdate struct {
	snapshot
	base       encodedHistory
	changed    map[string]Run
	receiptKey string
}

// Clone each map or slice before modifying it. The store still owns the
// previous snapshot until the replacement and directory sync both succeed.
func (s *Store) beginUpdate() snapshotUpdate {
	return snapshotUpdate{snapshot: s.state, base: s.history}
}

func (s *Store) Reconcile(specs map[string]Spec, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkSnapshot(true); err != nil {
		return err
	}
	if !validInstant(now) {
		return validation("now is out of range")
	}
	normalized := make(map[string]Spec, len(specs))
	for key, spec := range specs {
		if err := ValidateKey(key); err != nil {
			return err
		}
		spec = spec.Normalize()
		if err := spec.Validate(); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		normalized[key] = spec.clone()
	}
	st := s.beginUpdate()
	st.Definitions = maps.Clone(st.Definitions)
	st.Counters = maps.Clone(st.Counters)
	live := map[string]string{}
	changed := false
	for id, d := range st.Definitions {
		if d.Deleted {
			continue
		}
		live[d.Key] = id
		if _, ok := normalized[d.Key]; !ok {
			if d.Revision == math.MaxUint64 {
				return ErrConflict
			}
			d.Deleted = true
			d.Revision++
			st.Definitions[id] = d
			changed = true
		}
	}
	keys := make([]string, 0, len(normalized))
	for key := range normalized {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		spec := normalized[key]
		id, exists := live[key]
		if !exists {
			id = "aut-" + newID()
			schedule, _ := Compile(spec.Schedule, spec.Timezone)
			st.Definitions[id] = storedDefinition{Spec: spec, ID: id, Key: key, Revision: 1, CreatedAt: now.UTC(), Next: schedule.Next(now).UTC()}
			if _, ok := st.Counters[key]; !ok {
				st.Counters[key] = 0
			}
			changed = true
			continue
		}
		d := st.Definitions[id]
		if d.Spec.BotID != "" && d.Spec.BotID != spec.BotID && spec.Unattended {
			return validation("%s: clear unattended when changing bot_id; grant writes in a separate update", key)
		}
		if d.Spec.Equal(spec) {
			continue
		}
		if d.Revision == math.MaxUint64 {
			return ErrConflict
		}
		if d.Spec.Schedule != spec.Schedule || d.Spec.Timezone != spec.Timezone || (!d.Spec.Enabled && spec.Enabled) {
			schedule, _ := Compile(spec.Schedule, spec.Timezone)
			d.Next = schedule.Next(now).UTC()
		}
		d.Spec = spec
		d.Revision++
		st.Definitions[id] = d
		changed = true
	}
	if !changed {
		return nil
	}
	return s.commit(st)
}

func (s *Store) List() ([]Definition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(); err != nil {
		return nil, err
	}
	out := make([]Definition, 0, len(s.state.Definitions))
	now := time.Now()
	for _, d := range s.state.Definitions {
		if !d.Deleted {
			out = append(out, s.definition(d, now))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// SchedulingRows projects just the schedule and dispatch state, not run history.
func (s *Store) SchedulingRows() ([]SchedulingRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(); err != nil {
		return nil, err
	}
	var rows []SchedulingRow
	for _, d := range s.state.Definitions {
		if !d.Deleted {
			rows = append(rows, SchedulingRow{ID: d.ID, Key: d.Key, Schedule: d.Spec.Schedule, Timezone: d.Spec.Timezone, Enabled: d.Spec.Enabled, Next: d.Next, Ready: s.readyRun(d.ID)})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Key < rows[j].Key })
	return rows, nil
}

func (s *Store) ReadyRun(id string) (Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(); err != nil {
		return Run{}, err
	}
	return s.readyRun(id), nil
}

func (s *Store) readyRun(id string) Run {
	var oldest Run
	for _, r := range s.unfinished[id] {
		if r.Phase != "queued" {
			return Run{}
		}
		if oldest.N == 0 || r.N < oldest.N {
			oldest = r
		}
	}
	return cloneRun(oldest)
}

func (s *Store) Get(id string) (Definition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(); err != nil {
		return Definition{}, err
	}
	d, ok := s.state.Definitions[id]
	if !ok || d.Deleted {
		return Definition{}, ErrNotFound
	}
	return s.definition(d, time.Now()), nil
}
func (s *Store) IDForKey(key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(); err != nil {
		return "", err
	}
	for _, d := range s.state.Definitions {
		if !d.Deleted && d.Key == key {
			return d.ID, nil
		}
	}
	return "", ErrNotFound
}

func (s *Store) EventDefinitions() ([]EventDefinition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(); err != nil {
		return nil, err
	}
	var rows []EventDefinition
	for _, d := range s.state.Definitions {
		if !d.Deleted && d.Spec.Enabled && len(d.Spec.On) > 0 {
			rows = append(rows, EventDefinition{ID: d.ID, Key: d.Key, Revision: d.Revision, On: d.Spec.clone().On})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Key < rows[j].Key })
	return rows, nil
}

func (s *Store) runs(id string) []Run {
	out := []Run{}
	for _, r := range s.state.Runs {
		if r.AutomationID == id {
			out = append(out, cloneRun(r))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].N > out[j].N })
	return out
}
func (s *Store) Runs(id string) ([]Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(); err != nil {
		return nil, err
	}
	if _, ok := s.state.Definitions[id]; !ok {
		return nil, ErrNotFound
	}
	return s.runs(id), nil
}

// BotRuns finds runs by their frozen attachment, including runs from deleted
// definitions and runs that did not start or could not freeze bot context.
func (s *Store) BotRuns(id string) ([]Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(); err != nil {
		return nil, err
	}
	out := []Run{}
	for _, run := range s.state.Runs {
		if id != "" && run.Spec.BotID == id {
			out = append(out, cloneRun(run))
		}
	}
	sortRunsNewest(out)
	return out, nil
}

// UnfinishedRuns includes tombstoned automations so deletion cannot hide a process that still needs recovery.
func (s *Store) UnfinishedRuns() ([]Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(); err != nil {
		return nil, err
	}
	out := []Run{}
	for _, runs := range s.unfinished {
		for _, run := range runs {
			out = append(out, cloneRun(run))
		}
	}
	sortRunsNewest(out)
	return out, nil
}

func sortRunsNewest(out []Run) {
	sort.Slice(out, func(i, j int) bool {
		if !out[i].AcceptedAt.Equal(out[j].AcceptedAt) {
			return out[i].AcceptedAt.After(out[j].AcceptedAt)
		}
		if out[i].AutomationID != out[j].AutomationID {
			return out[i].AutomationID < out[j].AutomationID
		}
		return out[i].N > out[j].N
	})
}

func (s *Store) GetRun(id string, n uint64) (Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(); err != nil {
		return Run{}, err
	}
	r, ok := s.state.Runs[runKey(id, n)]
	if !ok {
		return Run{}, ErrNotFound
	}
	return cloneRun(r), nil
}

func (s *Store) Allocate(id, trigger, requestID string, scheduledFor, next, now time.Time, admissions ...Admission) (Run, bool, error) {
	if len(admissions) > 1 {
		return Run{}, false, validation("at most one admission is allowed")
	}
	decision := Admission{}
	if len(admissions) == 1 {
		decision = admissions[0]
	}
	return s.allocate(id, trigger, requestID, scheduledFor, next, now, decision, AllocationOptions{})
}

// AllocateDeciding computes overlap changes inside the allocation transaction.
// decide receives unfinished runs newest first and must not call the store.
func (s *Store) AllocateDeciding(id, trigger, requestID string, scheduledFor, next, now time.Time, input json.RawMessage, decide func(string, []Run) Admission) (Run, bool, error) {
	return s.AllocateWithOptions(id, trigger, requestID, scheduledFor, next, now, AllocationOptions{Input: input, Decide: decide})
}

func (s *Store) AllocateWithOptions(id, trigger, requestID string, scheduledFor, next, now time.Time, opts AllocationOptions) (Run, bool, error) {
	return s.allocate(id, trigger, requestID, scheduledFor, next, now, Admission{Input: opts.Input}, opts)
}

func (s *Store) allocate(id, trigger, requestID string, scheduledFor, next, now time.Time, decision Admission, opts AllocationOptions) (Run, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkSnapshot(true); err != nil {
		return Run{}, false, err
	}
	if err := validateAllocationRequest(trigger, requestID, opts.Plugin, scheduledFor); err != nil {
		return Run{}, false, err
	}
	if err := ValidateInput(decision.Input); err != nil {
		return Run{}, false, err
	}
	input := compactInput(decision.Input)
	receiptKey, prior, found := lookupAllocationReceipt(s.state.Receipts, id, trigger, requestID, opts.Plugin, scheduledFor)
	d, ok := s.state.Definitions[id]
	if found {
		run := s.state.Runs[runKey(id, prior.N)]
		if prior.Trigger != trigger || !prior.ScheduledFor.Equal(scheduledFor) || !equalInput(run.Input, input) {
			return Run{}, false, ErrConflict
		}
		if trigger == "schedule" && ok && d.replayedDueSlot(scheduledFor, next, now) {
			if err := s.setNextLocked(d, next); err != nil {
				return Run{}, false, err
			}
		}
		return cloneRun(run), true, nil
	}
	if !ok || d.Deleted {
		return Run{}, false, ErrNotFound
	}
	if err := validateAllocationTiming(d, trigger, next, now); err != nil {
		return Run{}, false, err
	}
	last := s.state.Counters[d.Key]
	if opts.NumberFloor != nil {
		last = max(last, opts.NumberFloor(d.Key, d.Spec.clone()))
	}
	if last == math.MaxUint64 {
		return Run{}, false, ErrConflict
	}
	if opts.Decide != nil {
		decision = opts.Decide(d.Spec.Overlap, s.unfinishedRunsLocked(id))
	}
	r := Run{AutomationID: id, Key: d.Key, N: last + 1, Revision: 1, InvocationID: "inv-" + newID(), Phase: "queued", Trigger: trigger, ScheduledFor: scheduledFor.UTC(), AcceptedAt: now.UTC(), Spec: d.Spec, Input: input}
	r.TriggerChain = slices.Clone(opts.TriggerChain)
	if r.Spec.BotID != "" {
		r.DefinitionRevision = d.Revision
	}
	if decision.SkipReason != "" {
		r.Phase, r.Outcome, r.Result, r.CompletedAt = "terminal", "skipped", decision.SkipReason, now.UTC()
	} else if err := prepareAllocatedRun(&r, opts.Prepare); err != nil {
		r.Phase, r.Outcome, r.Result, r.CompletedAt = "terminal", "failed", err.Error(), now.UTC()
		// A failed replacement must not affect earlier runs.
		decision = Admission{}
	}
	st := snapshotUpdate{snapshot: s.copyState(), base: s.history, receiptKey: receiptKey}
	if err := applyAdmission(&st, id, decision, now, opts.Completion); err != nil {
		return Run{}, false, err
	}
	if st.Version == legacySnapshotVersion {
		manualCollision := trigger == "manual" && (st.Receipts[receiptKey].Trigger == "plugin" ||
			st.Receipts[id+"/request/"+requestID].Trigger == "plugin")
		if trigger == "plugin" || manualCollision {
			upgradePluginReceipts(&st.snapshot)
		}
	}
	st.Counters[d.Key] = r.N
	storeRun(&st, r, opts.Completion)
	st.Receipts[receiptKey] = receipt{AutomationID: id, N: r.N, Trigger: trigger, ScheduledFor: r.ScheduledFor}
	if !next.IsZero() {
		d.Next = next.UTC()
		st.Definitions[id] = d
	}
	if err := s.commit(st); err != nil {
		return Run{}, false, err
	}
	return cloneRun(r), false, nil
}

func validateAllocationRequest(trigger, requestID, plugin string, scheduledFor time.Time) error {
	if !validRunTrigger(trigger) || (plugin != "" && trigger != "plugin") {
		return validation("invalid trigger")
	}
	if trigger == "plugin" && strings.TrimSpace(plugin) == "" {
		return validation("plugin caller is required")
	}
	if !textValid(requestID, 200, false) || (trigger != "schedule" && requestID == "") {
		return validation("request ID is required (max 200 bytes)")
	}
	if trigger == "schedule" && !validInstant(scheduledFor) {
		return validation("scheduled_for is required")
	}
	return nil
}

func validateAllocationTiming(d storedDefinition, trigger string, next, now time.Time) error {
	if !validInstant(now) {
		return validation("now is out of range")
	}
	if trigger == "schedule" && d.Spec.Schedule == "" {
		return validation("automation has no schedule")
	}
	if !next.IsZero() && (!validInstant(next) || next.Before(d.Next) || trigger != "schedule") {
		return validation("invalid next cursor")
	}
	return nil
}

func prepareAllocatedRun(r *Run, prepare func(Run) (PreparedRun, error)) error {
	var prepared PreparedRun
	var err error
	if prepare != nil {
		prepared, err = prepare(cloneRun(*r))
	}
	if prepared.Bot != nil {
		if r.Spec.BotID == "" || prepared.Bot.ID != r.Spec.BotID {
			return validation("bot context does not match frozen spec")
		}
		r.Bot = new(*prepared.Bot)
	}
	if err != nil {
		return err
	}
	if r.Spec.BotID != "" && prepared.Bot == nil {
		return validation("attached run is missing its frozen bot context")
	}
	r.LogPath, r.ResultPath = prepared.LogPath, prepared.ResultPath
	return nil
}

func (s *Store) indexUnfinished() {
	s.unfinished = make(map[string][]Run)
	for _, run := range s.state.Runs {
		if run.Phase != "terminal" {
			s.unfinished[run.AutomationID] = append(s.unfinished[run.AutomationID], run)
		}
	}
}

func (s *Store) unfinishedRunsLocked(id string) []Run {
	runs := s.unfinished[id]
	if len(runs) == 0 {
		return nil
	}
	unfinished := make([]Run, len(runs))
	for i, run := range runs {
		unfinished[i] = cloneRun(run)
	}
	sort.Slice(unfinished, func(i, j int) bool { return unfinished[i].N > unfinished[j].N })
	return unfinished
}

func lookupAllocationReceipt(receipts map[string]receipt, id, trigger, requestID, plugin string, scheduledFor time.Time) (string, receipt, bool) {
	if requestID == "" {
		key := scheduledReceiptKey(id, scheduledFor)
		prior, found := receipts[key]
		return key, prior, found
	}
	if trigger == "plugin" {
		// Legacy plugin receipts have no caller to authenticate a scoped retry against.
		key := pluginReceiptPrefix(id, plugin) + requestID
		prior, found := receipts[key]
		return key, prior, found
	}
	key := requestReceiptPrefix(id, trigger) + requestID
	if prior, found := receipts[key]; found && prior.Trigger == trigger {
		return key, prior, true
	}
	prior, found := receipts[id+"/request/"+requestID]
	return key, prior, found && prior.Trigger == trigger
}

func applyAdmission(st *snapshotUpdate, id string, decision Admission, now time.Time, completion CompletionFunc) error {
	for _, number := range decision.Supersede {
		key := runKey(id, number)
		previous, exists := st.Runs[key]
		if !exists || previous.Phase != "queued" || previous.Revision == math.MaxUint64 {
			return ErrConflict
		}
		previous.Phase, previous.Outcome, previous.Result, previous.CompletedAt = "terminal", "skipped", "superseded by a replacement", now.UTC()
		previous.Revision++
		storeRun(st, previous, completion)
	}
	for _, number := range decision.StopQueued {
		key := runKey(id, number)
		previous, exists := st.Runs[key]
		if !exists || previous.Phase != "queued" || previous.Revision == math.MaxUint64 {
			return ErrConflict
		}
		previous.Phase, previous.StopReason = "stopping", "replaced by a newer run"
		previous.Revision++
		storeRun(st, previous, completion)
	}
	return nil
}

func (s *Store) UpdateRun(id string, n uint64, fn func(*Run) error) (Run, error) {
	return s.UpdateRunWithCompletion(id, n, fn, nil)
}

func (s *Store) UpdateRunWithCompletion(id string, n uint64, fn func(*Run) error, completion CompletionFunc) (Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkSnapshot(true); err != nil {
		return Run{}, err
	}
	old, ok := s.state.Runs[runKey(id, n)]
	if !ok {
		return Run{}, ErrNotFound
	}
	if fn == nil {
		return Run{}, validation("run callback is required")
	}
	if old.Revision == math.MaxUint64 {
		return Run{}, ErrConflict
	}
	r := cloneRun(old)
	if err := fn(&r); err != nil {
		return Run{}, err
	}
	if r.AutomationID != old.AutomationID || r.Key != old.Key || r.N != old.N || r.Revision != old.Revision || r.InvocationID != old.InvocationID || !r.Spec.Equal(old.Spec) || !equalBotContext(r.Bot, old.Bot) || !bytes.Equal(r.Input, old.Input) || r.Trigger != old.Trigger || !r.AcceptedAt.Equal(old.AcceptedAt) || !r.ScheduledFor.Equal(old.ScheduledFor) {
		return Run{}, ErrConflict
	}
	if r.DefinitionRevision != old.DefinitionRevision || !slices.Equal(r.TriggerChain, old.TriggerChain) {
		return Run{}, ErrConflict
	}
	if old.Phase == "terminal" && (r.Phase != "terminal" || r.Outcome != old.Outcome) {
		return Run{}, ErrConflict
	}
	r.Revision++
	if err := validateRun(r); err != nil {
		return Run{}, err
	}
	st := s.beginUpdate()
	st.Runs = maps.Clone(st.Runs)
	st.Pending = slices.Clone(st.Pending)
	// The callback can retain its argument, so persisted pointers must not share that argument.
	storeRun(&st, cloneRun(r), completion)
	if err := s.commit(st); err != nil {
		return Run{}, err
	}
	return cloneRun(r), nil
}

func equalBotContext(a, b *BotContext) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (s *Store) SetNext(id string, next time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkSnapshot(true); err != nil {
		return err
	}
	d, ok := s.state.Definitions[id]
	if !ok || d.Deleted {
		return ErrNotFound
	}
	return s.setNextLocked(d, next)
}

// After a clock rollback, re-enabling a schedule can select a slot we already accepted.
func (d storedDefinition) replayedDueSlot(slot, next, now time.Time) bool {
	return !d.Deleted && d.Spec.Enabled && d.Next.Equal(slot) && !slot.After(now) && next.After(now)
}

func (s *Store) setNextLocked(d storedDefinition, next time.Time) error {
	if d.Spec.Schedule == "" || !validInstant(next) {
		return validation("invalid next cursor")
	}
	if next.Before(d.Next) {
		return ErrConflict
	}
	if next.Equal(d.Next) {
		return nil
	}
	d.Next = next.UTC()
	st := s.beginUpdate()
	st.Definitions = maps.Clone(st.Definitions)
	st.Definitions[d.ID] = d
	return s.commit(st)
}

func parseCost(value string) (*big.Rat, bool) {
	if value == "" || strings.ContainsAny(value, "/eE+- ") {
		return nil, false
	}
	dots := 0
	for _, r := range value {
		if r == '.' {
			dots++
		} else if r < '0' || r > '9' {
			return nil, false
		}
	}
	if dots > 1 {
		return nil, false
	}
	n, ok := new(big.Rat).SetString(value)
	return n, ok && n.Sign() >= 0
}
func (s *Store) definition(stored storedDefinition, now time.Time) Definition {
	d := Definition{Spec: stored.Spec.clone(), ID: stored.ID, Key: stored.Key, Revision: stored.Revision, CreatedAt: stored.CreatedAt, Next: stored.Next, NextRuns: []time.Time{}, ScheduleHuman: Human(stored.Spec.Schedule)}
	if schedule, err := Compile(d.Schedule, d.Timezone); err == nil && schedule != nil {
		next := d.Next
		if !d.Enabled && next.Before(now) {
			next = schedule.Next(now)
		}
		for range 4 {
			if !validInstant(next) {
				break
			}
			d.NextRuns = append(d.NextRuns, next)
			next = schedule.Next(next)
		}
	}
	runs := s.runs(d.ID)
	d.RunsTotal = len(runs)
	complete, finished, walls := 0, 0, 0
	wall := 0.0
	spend := new(big.Rat)
	for _, r := range runs {
		if d.LastRun == nil && r.Phase == "terminal" {
			last := cloneRun(r)
			d.LastRun = &last
		}
		if r.Phase != "terminal" && (d.CurrentRun == nil || (d.CurrentRun.Phase == "queued" && r.Phase != "queued")) {
			current := cloneRun(r)
			d.CurrentRun = &current
			d.Running = r.Phase == "running" || (r.Phase == "stopping" && r.WindowID != "")
		}
		if r.Phase != "terminal" || r.Outcome == "skipped" {
			continue
		}
		finished++
		if r.Outcome == "complete" {
			complete++
		}
		if !r.StartedAt.IsZero() {
			wall += r.CompletedAt.Sub(r.StartedAt).Seconds()
			walls++
		}
		if !r.StartedAt.IsZero() && !r.StartedAt.Before(now.Add(-30*24*time.Hour)) && !r.StartedAt.After(now) {
			d.TrackedRuns++
			if r.Cost != nil {
				if cost, ok := parseCost(*r.Cost); ok {
					spend.Add(spend, cost)
					d.PricedRuns++
				}
			}
		}
	}
	if finished > 0 {
		d.SuccessRate = new(float64(complete) * 100 / float64(finished))
	}
	if walls > 0 {
		d.AvgWall = new(wall / float64(walls))
	}
	if d.PricedRuns > 0 {
		d.Spend30d = new(spend.FloatString(6))
	}
	return d
}

func (s *Store) fail(stage string) error {
	if s.fault != nil {
		return s.fault(stage)
	}
	return nil
}

func (s *Store) save(st snapshot) error {
	return s.commit(snapshotUpdate{snapshot: st, changed: st.Runs})
}

func (s *Store) commit(st snapshotUpdate) error {
	if err := validateUpdate(st.snapshot, st.changed); err != nil {
		return fmt.Errorf("%w: %v", ErrValidation, err)
	}
	data, history, err := st.encode(len(s.data))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrValidation, err)
	}
	if err := s.replace(data); err != nil {
		s.blocked = fmt.Errorf("%w: save snapshot: %w", ErrUnavailable, err)
		return s.blocked
	}
	s.state = st.snapshot
	s.data = data
	s.history = history
	s.stamp = nil
	s.indexUnfinished()
	return nil
}

func (s *Store) replace(data []byte) error {
	if err := s.fail("create"); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, ".state-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err = f.Chmod(0600); err == nil {
		err = s.fail("write")
	}
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = s.fail("sync")
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, s.fail("close"), f.Close())
	if err != nil {
		return err
	}
	if err := s.fail("rename"); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(s.dir, "state.json")); err != nil {
		return err
	}
	if err := s.fail("sync_dir"); err != nil {
		return err
	}
	return syncDirectory(s.dir)
}
func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil
	}
	err := syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
	err = errors.Join(err, s.lock.Close())
	s.lock = nil
	return err
}
