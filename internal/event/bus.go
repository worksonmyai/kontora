// Package event delivers best-effort lifecycle events to independent workers.
package event

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

type Kind string

const (
	TicketCreated       Kind = "ticket_created"
	StatusChanged       Kind = "status_changed"
	TicketUpdated       Kind = "ticket_updated"
	NoteAdded           Kind = "note_added"
	WorktreeCreated     Kind = "worktree_created"
	WorktreeRemoved     Kind = "worktree_removed"
	StageStarted        Kind = "stage_started"
	StageCompleted      Kind = "stage_completed"
	StageFailed         Kind = "stage_failed"
	WaitEntered         Kind = "wait_entered"
	WaitReleased        Kind = "wait_released"
	WorkflowCompleted   Kind = "workflow_completed"
	OutputsPublished    Kind = "outputs_published"
	AutomationCompleted Kind = "automation_completed"
)

type Event struct {
	ID        string    `json:"id"`
	Kind      Kind      `json:"kind"`
	TicketID  string    `json:"ticket_id"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	Title     string    `json:"title"`
	Project   string    `json:"project"`
	RepoPath  string    `json:"repo_path"`
	Pipeline  string    `json:"pipeline"`
	Stage     string    `json:"stage"`
	Branch    string    `json:"branch"`
	Worktree  string    `json:"worktree"`
	At        time.Time `json:"at"`
	ViaPlugin bool      `json:"via_plugin"`
	Plugin    string    `json:"-"`

	Version int             `json:"version,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`

	// Reference the accepted change without copying notes, reports or probe output.
	Revision         string `json:"revision,omitempty"`
	Status           string `json:"status,omitempty"`
	NoteID           string `json:"note_id,omitempty"`
	ExecutionID      string `json:"execution_id,omitempty"`
	WorkflowRevision uint64 `json:"workflow_revision,omitempty"`
	VisitID          string `json:"visit_id,omitempty"`
	InvocationID     string `json:"invocation_id,omitempty"`
	RunOutcome       string `json:"run_outcome,omitempty"`
	WaitID           string `json:"wait_id,omitempty"`
	WaitKind         string `json:"wait_kind,omitempty"`
	Port             string `json:"port,omitempty"`
	AutomationID     string `json:"automation_id,omitempty"`
	RunID            string `json:"run_id,omitempty"`

	// TriggerChain is internal routing metadata, not part of the lifecycle payload.
	// Consumers must treat it as immutable.
	TriggerChain []string `json:"-"`
}

// PluginWrite names the writer to credit when Observe emits an event of the specified Kind.
type PluginWrite struct {
	Name string
	Kind Kind
}

type Consumer struct {
	Name string
	// Accept runs on the publishing path, possibly under the caller's locks.
	// It must only test the event against immutable data and must not do I/O.
	Accept func(Event) bool
	Handle func(context.Context, Event) error
	// Prepare can capture publication-time routing in a handler. Like Accept,
	// it must not do I/O or take caller locks. A nil handler rejects the event.
	Prepare func(Event) func(context.Context, Event) error
}

type Options struct {
	Log      *slog.Logger
	OnResult func(consumer, result string, count int64)
}

const queueCapacity = 64

type delivery struct {
	event    Event
	handle   func(context.Context, Event) error
	enqueued time.Time
}

type QueueStats struct {
	Dropped        int64
	LastQueueDelay time.Duration
	HasQueueDelay  bool
}

type worker struct {
	consumer Consumer
	queue    chan delivery
	cancel   context.CancelFunc
	dropped  atomic.Int64
}

type Bus struct {
	mu       sync.Mutex
	lastSeen map[string]string
	workers  map[string]*worker
	stats    map[string]QueueStats
	idPrefix string
	sequence uint64
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	log      *slog.Logger
	onResult func(consumer, result string, count int64)
}

func New(opts Options) *Bus {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	return &Bus{
		lastSeen: make(map[string]string), workers: make(map[string]*worker), stats: make(map[string]QueueStats),
		idPrefix: rand.Text(), log: log, onResult: opts.OnResult,
	}
}

// Start starts delivery. Observations before Start only seed ticket statuses.
func (b *Bus) Start(ctx context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ctx != nil {
		return
	}
	b.ctx, b.cancel = context.WithCancel(ctx)
	for name, w := range b.workers {
		b.runWorkerLocked(name, w)
	}
}

// Stop cancels deliveries and waits for workers. A stopped bus cannot restart.
func (b *Bus) Stop() {
	b.mu.Lock()
	if b.ctx == nil {
		b.ctx, b.cancel = context.WithCancel(context.Background())
	}
	b.cancel()
	b.workers = nil
	b.mu.Unlock()
	b.wg.Wait()
}

// SetConsumers keeps the queue of each name still registered. Queued deliveries
// keep the handler that accepted them. Removing a name cancels its worker and
// discards its pending deliveries.
func (b *Bus) SetConsumers(consumers []Consumer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ctx != nil && b.ctx.Err() != nil {
		return
	}
	next := make(map[string]*worker, len(consumers))
	for _, c := range consumers {
		w := next[c.Name]
		if w == nil {
			w = b.workers[c.Name]
		}
		if w == nil {
			w = &worker{queue: make(chan delivery, queueCapacity)}
			if b.ctx != nil {
				b.runWorkerLocked(c.Name, w)
			}
		}
		w.consumer = c
		next[c.Name] = w
	}
	for name, w := range b.workers {
		if next[name] == nil && w.cancel != nil {
			w.cancel()
		}
	}
	b.workers = next
}

// Observe diffs the current status (e.To) against the last observation.
func (b *Bus) Observe(e Event, write PluginWrite) {
	b.mu.Lock()
	defer b.mu.Unlock()
	from, seen := b.lastSeen[e.TicketID]
	b.lastSeen[e.TicketID] = e.To
	switch {
	case !seen:
		e.Kind, e.From = TicketCreated, ""
	case from != e.To:
		e.Kind, e.From = StatusChanged, from
	default:
		return
	}
	e.Plugin = ""
	if e.Kind == write.Kind {
		e.Plugin = write.Name
	}
	e.ViaPlugin = e.Plugin != ""
	b.publishLocked(e)
}

// Seed registers an existing ticket without publishing a creation event.
func (b *Bus) Seed(ticketID, status string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastSeen[ticketID] = status
}

func (b *Bus) Forget(ticketID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.lastSeen, ticketID)
}

func (b *Bus) Publish(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.publishLocked(e)
}

func (b *Bus) publishLocked(e Event) {
	if b.ctx == nil || b.ctx.Err() != nil || len(b.workers) == 0 {
		return
	}
	if e.ID == "" {
		b.sequence++
		e.ID = b.idPrefix + "-" + strconv.FormatUint(b.sequence, 10)
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	for name, w := range b.workers {
		c := w.consumer
		if c.Accept != nil && !c.Accept(e) {
			continue
		}
		handle := c.Handle
		if c.Prepare != nil {
			handle = c.Prepare(e)
		}
		if handle == nil {
			continue
		}
		select {
		case w.queue <- delivery{e, handle, time.Now()}:
		default:
			stats := b.stats[name]
			stats.Dropped++
			b.stats[name] = stats
			w.dropped.Add(1)
		}
	}
}

// Dropped returns the number of events rejected by a full queue with this name.
func (b *Bus) Dropped(name string) int64 {
	return b.QueueStats(name).Dropped
}

// QueueStats returns the queue observations for a consumer name since the bus started.
func (b *Bus) QueueStats(name string) QueueStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stats[name]
}

// QueueStatsSnapshot includes observations for consumers removed by a reload.
func (b *Bus) QueueStatsSnapshot() map[string]QueueStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.stats)
}

func (b *Bus) recordDequeue(ctx context.Context, name string, enqueued time.Time) bool {
	delay := time.Since(enqueued)
	b.mu.Lock()
	defer b.mu.Unlock()
	// SetConsumers cancels workers under b.mu. A canceled worker cannot overwrite a new worker's sample.
	if ctx.Err() != nil {
		return false
	}
	stats := b.stats[name]
	stats.LastQueueDelay, stats.HasQueueDelay = delay, true
	b.stats[name] = stats
	return true
}

func (b *Bus) runWorkerLocked(name string, w *worker) {
	ctx, cancel := context.WithCancel(b.ctx)
	w.cancel = cancel
	b.wg.Go(func() {
		log := b.log.With("consumer", name)
		logDrops := func(n int64) {
			if n > 0 {
				log.Warn("lifecycle events dropped: queue full", "count", n)
				b.record(name, "dropped", n)
			}
		}
		defer func() {
			// A publisher may still hold the lock when cancellation reaches the worker.
			b.mu.Lock()
			n := w.dropped.Swap(0)
			b.mu.Unlock()
			logDrops(n)
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case d := <-w.queue:
				if !b.recordDequeue(ctx, name, d.enqueued) {
					return
				}
				logDrops(w.dropped.Swap(0))
				if err := d.handle(ctx, d.event); err != nil {
					if ctx.Err() != nil {
						return
					}
					log.Warn("lifecycle event failed", "event", d.event.Kind, "event_id", d.event.ID, "ticket", d.event.TicketID, "err", err)
					b.record(name, "error", 1)
				} else {
					b.record(name, "ok", 1)
				}
			}
		}
	})
}

func (b *Bus) record(consumer, result string, count int64) {
	if b.onResult != nil {
		b.onResult(consumer, result, count)
	}
}
