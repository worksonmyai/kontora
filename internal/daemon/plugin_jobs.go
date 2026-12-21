package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/jobs"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

const (
	pluginJobSlots      = 4
	pluginJobQueueLimit = 64
	pluginJobHistory    = 64
	pluginJobLifetime   = 24 * time.Hour
	pluginJobAttempts   = 1024
	pluginJobRetries    = 3
)

// mu serializes private snapshots, receipt publication, runtime replacement and
// cancellation. Never take d.mu or invoke a plugin while holding it. A cancelled
// worker still occupies its slot until it has actually returned.
type pluginJobQueue struct {
	mu      sync.Mutex
	store   jobs.Store
	rows    map[string]jobs.Record
	active  map[string]pluginJobClaim // instance -> claim
	wake    chan struct{}
	failure error
}

type pluginJobClaim struct {
	id      string
	attempt int
	cancel  context.CancelFunc
}

func (q *pluginJobQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// A rename can succeed even when sync fails. Never speculate about the durable
// state or overwrite a possibly committed cancellation. Reopen on restart.
func (q *pluginJobQueue) stop(err error) {
	q.failure = err
	for _, c := range q.active {
		c.cancel()
	}
	q.signal()
}

func (q *pluginJobQueue) save(r jobs.Record) error {
	if err := q.store.Save(r); err != nil {
		q.stop(err)
		return err
	}
	q.rows[r.ID] = r
	return nil
}

func (q *pluginJobQueue) remove(id string) {
	if err := q.store.Remove(id); err != nil {
		q.stop(err)
		return
	}
	delete(q.rows, id)
}

func (q *pluginJobQueue) full() bool {
	n := 0
	for _, r := range q.rows {
		if !r.Terminal() {
			n++
		}
	}
	return n >= pluginJobQueueLimit
}

func (q *pluginJobQueue) prune() {
	if len(q.rows) <= pluginJobHistory {
		return
	}
	var finished []jobs.Record
	for _, r := range q.rows {
		if r.Terminal() {
			finished = append(finished, r)
		}
	}
	if len(finished) <= pluginJobHistory {
		return
	}
	slices.SortFunc(finished, func(a, b jobs.Record) int { return b.Updated.Compare(a.Updated) })
	for _, r := range finished[pluginJobHistory:] {
		q.remove(r.ID)
		if q.failure != nil {
			return
		}
	}
}

// Only open under the daemon's lifetime lock, after the ticket directory has
// been resolved and the startup registry published. API calls never open it.
func (d *Daemon) openPluginJobs() error {
	q := &d.pluginJobs
	q.mu.Lock()
	defer q.mu.Unlock()
	lock := expandTilde(d.lockPath)
	dir, err := config.DirectoryIdentity(filepath.Dir(lock))
	if err != nil {
		return err
	}
	q.store = jobs.Store{LockPath: filepath.Join(dir, filepath.Base(lock)), Board: d.pluginBoard()}
	rows, err := q.store.List()
	if err != nil {
		return err
	}
	q.failure = nil
	q.rows = make(map[string]jobs.Record, len(rows))
	q.active = make(map[string]pluginJobClaim)
	q.wake = make(chan struct{}, 1)
	now := time.Now().UTC()
	plugins := d.jobPlugins()
	for _, r := range rows {
		q.rows[r.ID] = r
		if r.Terminal() {
			continue
		}
		matched, err := d.jobAdmitted(r)
		if r.Status == "prepared" && !matched && err == nil {
			// Crash before publication or after losing a shared-board race.
			// An unreadable receipt is not evidence that publication failed.
			q.remove(r.ID)
			if q.failure != nil {
				return q.failure
			}
			continue
		}
		previous := r.Status
		if previous == "running" {
			retryJob(&r, now)
		}
		if !r.Terminal() {
			reconcileJob(&r, plugins[r.Plugin], matched, now)
		}
		if r.Status != previous {
			r.Updated = now
			if err := q.save(r); err != nil {
				return err
			}
		}
	}
	q.prune()
	return q.failure
}

func (d *Daemon) closePluginJobs() {
	d.pluginJobs.mu.Lock()
	defer d.pluginJobs.mu.Unlock()
	d.pluginJobs.rows = nil
}

func (d *Daemon) jobPlugins() map[string]registry.InteractivePlugin {
	plugins := make(map[string]registry.InteractivePlugin)
	if runtime := d.pluginRuntime.Load(); runtime != nil {
		for _, p := range runtime.Interactive() {
			plugins[p.Name] = p
		}
	}
	return plugins
}

// The public ID binds the receipt fingerprint to this particular prepare, its
// owner and all immutable inputs. Copying another owner's file or substituting
// arguments, job or package cannot authorize a different invocation.
func (q *pluginJobQueue) admissionID(r jobs.Record, fingerprint string) string {
	data, _ := json.Marshal([]string{
		q.store.LockPath, r.Board, r.Nonce, r.RequestID, fingerprint, r.Command,
		r.Plugin, r.Job, r.Identity, r.Digest, string(r.Args), r.Created.UTC().Format(time.RFC3339Nano),
	})
	digest := sha256.Sum256(data)
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(digest[:])
}

func (d *Daemon) jobAdmitted(r jobs.Record) (bool, error) {
	record, err := d.pluginReceipts().Lookup("command:"+r.Board, r.RequestID)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var result map[string]string
	return record.Operation == r.Command && r.ID == d.pluginJobs.admissionID(r, record.Fingerprint) && !record.Finished.IsZero() && record.Error == nil &&
		record.Result.IsValid() && json.Unmarshal(record.Result, &result) == nil && len(result) == 1 && result["job_id"] == r.ID, nil
}

func reconcileJob(r *jobs.Record, p registry.InteractivePlugin, matched bool, now time.Time) {
	switch {
	case !now.Before(r.Created.Add(pluginJobLifetime)) || r.Attempt >= pluginJobAttempts || r.Failures > pluginJobRetries:
		r.Status = "failed"
	case !matched || p.Identity != r.Identity || p.Digest != r.Digest || !slices.Contains(p.Grants, "jobs.run"):
		r.Status = "paused"
	default:
		r.Status = "queued"
	}
}

func retryJob(r *jobs.Record, now time.Time) {
	r.Failures++
	if r.Failures > pluginJobRetries {
		r.Status = "failed"
		return
	}
	r.Status = "queued"
	r.Next = now.Add(time.Second << (r.Failures - 1))
}

func (d *Daemon) runPluginJobs(ctx context.Context) {
	q := &d.pluginJobs
	var workers sync.WaitGroup
	defer workers.Wait()
	for ctx.Err() == nil {
		q.mu.Lock()
		delay := q.dispatch(ctx, d, &workers)
		err := q.failure
		q.mu.Unlock()
		if err != nil {
			d.log.Error("plugin jobs suspended until restart", "err", err)
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-q.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (q *pluginJobQueue) dispatch(ctx context.Context, d *Daemon, workers *sync.WaitGroup) time.Duration {
	delay := pluginJobLifetime
	if q.failure != nil {
		return delay
	}
	var pending []jobs.Record
	for _, r := range q.rows {
		if !r.Terminal() && r.Status != "running" {
			pending = append(pending, r)
		}
	}
	if len(pending) == 0 {
		return delay
	}
	// Put a checkpointed step behind work already due, even on the same instance.
	slices.SortFunc(pending, func(a, b jobs.Record) int { return a.Next.Compare(b.Next) })
	plugins := d.jobPlugins()
	for _, r := range pending {
		if ctx.Err() != nil {
			return delay
		}
		p := plugins[r.Plugin]
		now := time.Now().UTC()
		previous := r.Status
		_, busy := q.active[r.Plugin]
		available := !busy && len(q.active) < pluginJobSlots
		// Check the shared receipt on every claim, but don't reread a whole
		// backlog on every checkpoint. Missing receipts pause just that job.
		matched := true
		if previous == "paused" || (available && !now.Before(r.Next)) {
			matched, _ = d.jobAdmitted(r)
		}
		reconcileJob(&r, p, matched, now)
		deadline := r.Created.Add(pluginJobLifetime)
		if !r.Terminal() {
			delay = min(delay, time.Until(deadline))
		}
		if r.Status == "queued" && available {
			if now.Before(r.Next) {
				delay = min(delay, time.Until(r.Next))
			} else {
				r.Status = "running"
				r.Attempt++
			}
		}
		if r.Status == previous {
			continue
		}
		r.Updated = now
		if q.save(r) != nil {
			return delay
		}
		if r.Status != "running" {
			continue
		}
		call, cancel := context.WithTimeout(ctx, min(time.Minute, time.Until(deadline)))
		q.active[r.Plugin] = pluginJobClaim{id: r.ID, attempt: r.Attempt, cancel: cancel}
		workers.Go(func() {
			defer cancel()
			input := pluginwire.JobInput{Args: r.Args, Checkpoint: r.Checkpoint, Attempt: r.Attempt}
			step, err := d.pluginRuntime.Load().JobStep(call, r.Plugin+"/"+r.Job, p.Generation, input)
			q.finish(call, d, r, p.Generation, step, err)
		})
	}
	q.prune()
	return delay
}

func (q *pluginJobQueue) finish(ctx context.Context, d *Daemon, r jobs.Record, generation string, step pluginwire.JobStep, callErr error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if claim := q.active[r.Plugin]; claim.id != r.ID || claim.attempt != r.Attempt {
		return
	}
	delete(q.active, r.Plugin)
	defer q.signal()
	current := q.rows[r.ID]
	if q.failure != nil || current.Status != "running" || current.Attempt != r.Attempt {
		return
	}
	// Do not resurrect a removed or superseded execution claim.
	disk, err := q.store.Get(r.ID)
	if err != nil {
		q.stop(err)
		return
	}
	if disk.Status != "running" || disk.Attempt != r.Attempt || !disk.Updated.Equal(r.Updated) {
		q.stop(errors.New("plugin job claim changed on disk"))
		return
	}
	matched, _ := d.jobAdmitted(r)
	p := d.jobPlugins()[r.Plugin]
	now := time.Now().UTC()
	r.Updated, r.Next = now, now
	switch {
	case !now.Before(r.Created.Add(pluginJobLifetime)):
		r.Status = "failed"
	case !matched || p.Generation != generation || ctx.Err() == context.Canceled:
		reconcileJob(&r, p, matched, now)
	case callErr != nil || ctx.Err() != nil || step.Validate() != nil:
		retryJob(&r, now)
	default:
		r.Failures = 0
		r.Checkpoint, r.Result = step.Checkpoint, step.Result
		if step.Progress != "" {
			r.Progress = step.Progress
		}
		r.Status = "queued"
		if step.Result != "" {
			r.Status = "complete"
		}
	}
	if q.save(r) == nil && r.Terminal() {
		q.prune()
	}
}

func jobUnavailable() error {
	return &pluginwire.ResourceError{Code: "unavailable", Message: "plugin job storage unavailable"}
}

func (q *pluginJobQueue) access(ctx context.Context) error {
	if web.PluginPeer(ctx).Client != "" {
		return &pluginwire.ResourceError{Code: "denied", Message: "plugin jobs require the owning daemon"}
	}
	if q.rows == nil || q.failure != nil {
		return jobUnavailable()
	}
	return nil
}

func (d *Daemon) PluginJobs(ctx context.Context) ([]pluginwire.JobStatus, error) {
	q := &d.pluginJobs
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.access(ctx); err != nil {
		return nil, err
	}
	rows := slices.SortedFunc(maps.Values(q.rows), func(a, b jobs.Record) int { return b.Created.Compare(a.Created) })
	out := make([]pluginwire.JobStatus, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.JobStatus)
	}
	return out, nil
}

func (d *Daemon) PluginJob(ctx context.Context, id string) (pluginwire.JobStatus, error) {
	return d.pluginJob(ctx, id, false)
}

func (d *Daemon) CancelPluginJob(ctx context.Context, id string) (pluginwire.JobStatus, error) {
	return d.pluginJob(ctx, id, true)
}

func (d *Daemon) pluginJob(ctx context.Context, id string, cancel bool) (pluginwire.JobStatus, error) {
	q := &d.pluginJobs
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.access(ctx); err != nil {
		return pluginwire.JobStatus{}, err
	}
	r, ok := q.rows[id]
	if !ok {
		return pluginwire.JobStatus{}, &pluginwire.ResourceError{Code: "not_found", Message: "plugin job not found"}
	}
	if cancel && !r.Terminal() {
		r.Status, r.Updated, r.Checkpoint = "cancelled", time.Now().UTC(), nil
		if err := q.save(r); err != nil {
			return pluginwire.JobStatus{}, jobUnavailable()
		}
		if claim := q.active[r.Plugin]; claim.id == id {
			claim.cancel()
		}
		q.prune()
		q.signal()
	}
	return r.JobStatus, nil
}
