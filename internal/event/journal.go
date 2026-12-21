package event

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxDeliveries     = 4096
	maxUnfinishedRows = 8192
	maxRecordBytes    = 1 << 20
	retainedRecords   = 128
	maxAttempts       = 6
)

var (
	ErrDeliveryCapacity = errors.New("plugin delivery backlog full")
	ErrNotRedeliverable = errors.New("delivery is not an exhausted failure of the current subscription")
	ErrNotResolvable    = errors.New("delivery is not eligible for resolution")
)

type Route struct {
	Subscription string `json:"subscription"`
	Identity     string `json:"identity"`
}

type Delivery struct {
	Route
	Event      Event     `json:"event"`
	State      string    `json:"state"`
	Attempts   int       `json:"attempts"`
	Next       time.Time `json:"next,omitzero"`
	Reason     string    `json:"reason,omitempty"`
	ResolvedAt time.Time `json:"resolved_at,omitzero"`
	Resolution string    `json:"resolution,omitempty"`
	Writer     string    `json:"writer,omitempty"`
	Chain      []string  `json:"chain,omitempty"`
	WakeMode   string    `json:"wake_mode,omitempty"`
	claim      *deliveryClaim
}

type replacement struct {
	File   string `json:"file"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type record struct {
	Sequence   uint64       `json:"sequence"`
	Intent     *replacement `json:"intent,omitempty"`
	Admission  *admission   `json:"admission,omitempty"`
	Deliveries []Delivery   `json:"deliveries"`
}

func (r record) name() string { return fmt.Sprintf("%020d.json", r.Sequence) }

// The daemon lock gives one writer exclusive access to this board's journal.
// A record covers all subscriptions to a single observation or replacement.
type Journal struct {
	mu         sync.Mutex
	dir, board string
	sequence   uint64
	reserved   int // Pending slots needed if a reload rolls back.
	records    []record
	active     map[string]*deliveryClaim
	wake       chan struct{}
	failure    error
	// Checkpoint injects storage failures in recovery tests. Set it before the first write.
	Checkpoint func(string) error
}

func OpenJournal(dir, board string) (*Journal, error) {
	j := &Journal{dir: dir, board: board, active: make(map[string]*deliveryClaim), wake: make(chan struct{}, 1)}
	st, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return j, nil
	}
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("plugin journal must be a private directory: %s", dir)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name(), ".pending-") {
			if err := os.Remove(filepath.Join(dir, f.Name())); err != nil {
				return nil, err
			}
			continue
		}
		r, err := j.read(f, json.Unmarshal)
		if err != nil {
			return nil, err
		}
		if r.Intent != nil {
			if err := j.resolve(&r); err != nil {
				return nil, err
			}
		}
		j.sequence = r.Sequence
		j.records = append(j.records, r)
	}
	return j, j.prune()
}

// PrepareReconcile quarantines work before a reload retires any callbacks.
// Call a non-nil finish once with the reload outcome. Until then, concurrent
// observations and redeliveries cannot use slots that rollback would need.
func (j *Journal) PrepareReconcile(routes map[string]string) (finish func(commit bool) error, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failure != nil {
		return nil, j.failure
	}
	// Reconcile copies a record's deliveries before changing them. Keep the
	// originals until all writes succeed, including writes to the same record.
	next := Journal{dir: j.dir, records: slices.Clone(j.records), active: j.active, Checkpoint: j.Checkpoint}
	if err := next.Reconcile(routes); err != nil {
		j.failure = err
		return nil, err
	}
	type change struct {
		index int
		prior Delivery
	}
	reserved := 0
	changed := make(map[uint64][]change)
	for i, r := range j.records {
		for k, d := range r.Deliveries {
			if d.State != next.records[i].Deliveries[k].State {
				changed[r.Sequence] = append(changed[r.Sequence], change{k, d})
				if d.State == "pending" {
					reserved++
				}
			}
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	j.records = next.records
	j.reserved += reserved
	return func(commit bool) error {
		j.mu.Lock()
		defer j.mu.Unlock()
		j.reserved -= reserved
		if commit {
			return nil
		}
		// Other subscriptions can acknowledge deliveries in the same record during reload.
		for i, r := range j.records {
			for _, c := range changed[r.Sequence] {
				if err := j.update(i, c.index, c.prior, "restore"); err != nil {
					return err
				}
			}
		}
		j.signal()
		return nil
	}, nil
}

func (j *Journal) read(f fs.DirEntry, decode func([]byte, any) error) (record, error) {
	var r record
	info, err := f.Info()
	if err != nil {
		return r, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxRecordBytes {
		return r, fmt.Errorf("unsafe plugin journal entry %s", f.Name())
	}
	data, err := os.ReadFile(filepath.Join(j.dir, f.Name()))
	if err != nil {
		return r, err
	}
	if err := decode(data, &r); err != nil || r.Sequence <= j.sequence || f.Name() != r.name() || !r.validAdmission() {
		return r, fmt.Errorf("invalid plugin journal record %s", f.Name())
	}
	for i := range r.Deliveries {
		d := &r.Deliveries[i]
		if d.Event.ID == "" || d.Identity == "" || d.Subscription == "" || !slices.Contains([]string{"pending", "acked", "failed", "quarantined", "cancelled"}, d.State) {
			return r, fmt.Errorf("invalid plugin delivery in %s", f.Name())
		}
		d.Event.Plugin, d.Event.TriggerChain = d.Writer, d.Chain
	}
	return r, nil
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func (j *Journal) resolve(r *record) error {
	x := r.Intent
	if !filepath.IsLocal(x.File) || filepath.Base(x.File) != x.File || !strings.HasSuffix(x.File, ".md") || x.After == "" {
		return errors.New("invalid plugin journal replacement")
	}
	path := filepath.Join(j.board, x.File)
	actual := ""
	st, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case !st.Mode().IsRegular():
		actual = "unsafe"
	default:
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		actual = digest(data)
	}
	switch actual {
	case x.After:
		if err := syncTicket(path); err != nil {
			return err
		}
	case x.Before:
		for i := range r.Deliveries {
			r.Deliveries[i].State = "cancelled"
		}
	default:
		for i := range r.Deliveries {
			r.Deliveries[i].State, r.Deliveries[i].Reason = "quarantined", "ambiguous ticket replacement"
		}
	}
	r.Intent = nil
	return j.save(*r, "commit")
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func syncTicket(path string) error {
	if err := syncPath(path); err != nil {
		return err
	}
	return syncPath(filepath.Dir(path))
}

func (j *Journal) check(point string) error {
	if j != nil && j.Checkpoint != nil {
		return j.Checkpoint(point)
	}
	return nil
}

func (j *Journal) save(r record, phase string) (err error) {
	// After an uncertain rename or sync, only reopening the journal can tell
	// which version survived. Never overwrite it with an older in-memory copy.
	defer func() {
		if err != nil {
			j.failure = err
		}
	}()
	if j.failure != nil {
		return j.failure
	}
	if err := j.check("before-" + phase); err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if len(data) > maxRecordBytes {
		return errors.New("plugin delivery record too large")
	}
	if err := os.Mkdir(j.dir, 0700); err == nil {
		if err := syncPath(filepath.Dir(j.dir)); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	f, err := os.CreateTemp(j.dir, ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(j.dir, r.name())); err != nil {
		return err
	}
	if err := syncPath(j.dir); err != nil {
		return err
	}
	return j.check("after-" + phase)
}

func (r record) complete() bool {
	for i := range r.Deliveries {
		state := r.Deliveries[i].State
		if state != "acked" && state != "cancelled" {
			return false
		}
	}
	return true
}

// A retry or an active attempt stays pending. The journal must also keep
// every sibling until all deliveries in the record finish.
func (j *Journal) checkCapacity(pending, rows int) error {
	for _, r := range j.records {
		if r.complete() {
			continue
		}
		rows += len(r.Deliveries)
		for i := range r.Deliveries {
			if r.Deliveries[i].State == "pending" {
				pending++
			}
		}
	}
	if pending+j.reserved > maxDeliveries || rows > maxUnfinishedRows {
		return ErrDeliveryCapacity
	}
	return nil
}

func (j *Journal) prune() error {
	now := time.Now()
	done := 0
	removed := false
	for i := len(j.records) - 1; i >= 0; i-- {
		r := j.records[i]
		if len(r.Deliveries) != 0 {
			if !r.complete() {
				continue
			}
			done++
			if done <= retainedRecords {
				continue
			}
		}
		if r.liveAdmission(now) {
			if len(r.Deliveries) != 0 {
				// A crash can leave either version. Both contain the same receipt.
				r.Deliveries = []Delivery{}
				if err := j.save(r, "compact"); err != nil {
					return err
				}
				j.records[i] = r
			}
			continue
		}
		if err := os.Remove(filepath.Join(j.dir, r.name())); err != nil {
			return err
		}
		j.records = slices.Delete(j.records, i, i+1)
		removed = true
	}
	if removed {
		return syncPath(j.dir)
	}
	return nil
}

// Replace syncs the intent before write and the replacement before commit.
// A nil before image means the file must not have existed (creation).
func (j *Journal) Replace(path string, before, after []byte, deliveries []Delivery, write func() error) error {
	if len(deliveries) == 0 {
		if err := write(); err != nil {
			return err
		}
		return j.syncReplacement(path)
	}
	x := &replacement{File: filepath.Base(path), After: digest(after)}
	if before != nil {
		x.Before = digest(before)
	}
	if filepath.Clean(filepath.Dir(path)) != filepath.Clean(j.board) || x.Before == x.After {
		return errors.New("invalid plugin journal replacement")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.appendLocked(record{Deliveries: deliveries, Intent: x}, write)
}

func (j *Journal) syncReplacement(path string) error {
	if err := j.check("after-replace"); err != nil {
		return err
	}
	return syncTicket(path)
}

func (j *Journal) Record(deliveries []Delivery) error {
	if len(deliveries) == 0 {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.appendLocked(record{Deliveries: deliveries}, nil)
}

func (j *Journal) appendLocked(r record, write func() error) error {
	if j.failure != nil {
		return j.failure
	}
	if err := j.checkCapacity(len(r.Deliveries), len(r.Deliveries)); err != nil {
		return err
	}
	if err := j.prune(); err != nil {
		return err
	}
	j.sequence++
	r.Sequence = j.sequence
	r.Deliveries = slices.Clone(r.Deliveries)
	for i := range r.Deliveries {
		d := &r.Deliveries[i]
		d.State, d.Writer, d.Chain = "pending", d.Event.Plugin, slices.Clone(d.Event.TriggerChain)
		d.Event.TriggerChain = d.Chain
		d.Event.Data = slices.Clone(d.Event.Data)
		d.ResolvedAt, d.Resolution, d.claim = time.Time{}, "", nil
	}
	// Leave room for retry timestamps and failure reasons in every delivery.
	// Reject oversized observations without disabling unrelated subscriptions.
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if len(data)+len(r.Deliveries)*192 > maxRecordBytes {
		return errors.New("plugin delivery record too large")
	}
	if x := r.Intent; x != nil {
		if err := j.save(r, "intent"); err != nil {
			return err
		}
		if err := j.check("before-replace"); err != nil {
			j.failure = err
			return err
		}
		if err := write(); err != nil {
			resolveErr := j.resolve(&r)
			if resolveErr != nil {
				j.failure = resolveErr
			} else {
				j.records = append(j.records, r)
				j.signal()
			}
			return errors.Join(err, resolveErr)
		}
		if err := j.syncReplacement(filepath.Join(j.board, x.File)); err != nil {
			j.failure = err
			return err
		}
		r.Intent = nil
	}
	if err := j.save(r, "commit"); err != nil {
		return err
	}
	j.records = append(j.records, r)
	j.signal()
	return nil
}
