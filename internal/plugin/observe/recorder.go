package observe

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	maxActive   = 256
	maxAttempts = 1000
	maxBytes    = 16 << 20
	maxHost     = 64
)

var ErrExpired = errors.New("plugin history expired or unavailable")

var requestID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

type record struct {
	summary pluginwire.Attempt
	detail  []byte
}

// The summary and encoded detail share a retention budget. Charge the encoded
// length twice to cover the summary strings as well as the detail.
func (r record) size() int { return 512 + 2*cap(r.detail) }

type Recorder struct {
	mu               sync.Mutex
	started          time.Time
	active, bytes    int
	omitted, evicted uint64
	entries          []record
	phase            func(context.Context, string, time.Duration)
}

func New(phase func(context.Context, string, time.Duration)) *Recorder {
	return &Recorder{started: time.Now().UTC(), phase: phase}
}

type key struct{}

type Collector struct {
	mu       sync.Mutex
	r        *Recorder
	start    time.Time
	trace    pluginwire.Trace
	finished bool
}

func From(ctx context.Context) *Collector {
	c, _ := ctx.Value(key{}).(*Collector)
	return c
}

func (r *Recorder) Start(ctx context.Context, trigger pluginwire.Trigger) (context.Context, *Collector) {
	return r.start(ctx, trigger, time.Now())
}

// A reload identifies the affected installs only after validation and publication.
func (r *Recorder) Reload(start time.Time, name, installID, version string, decision pluginwire.Reason) {
	_, c := r.start(context.Background(), pluginwire.Trigger{Plugin: name, Kind: "reload"}, start)
	c.Runtime(installID, version)
	c.Finish(pluginwire.Resolution{Decision: decision})
}

func (r *Recorder) start(ctx context.Context, trigger pluginwire.Trigger, start time.Time) (context.Context, *Collector) {
	if r == nil {
		return ctx, nil
	}
	r.mu.Lock()
	if r.active >= maxActive {
		r.omitted++
		r.mu.Unlock()
		return context.WithValue(ctx, key{}, (*Collector)(nil)), nil
	}
	r.active++
	r.mu.Unlock()
	trigger.Plugin = pluginwire.DiagnosticPlugin(trigger.Plugin)
	trigger.Kind = pluginwire.DiagnosticID(trigger.Kind)
	trigger.Callback = pluginwire.DiagnosticCallback(trigger.Callback)
	trigger.TicketID = pluginwire.DiagnosticID(trigger.TicketID)
	trigger.Workflow = pluginwire.DiagnosticID(trigger.Workflow)
	trigger.ExecutionID = pluginwire.DiagnosticID(trigger.ExecutionID)
	trigger.NodeID = pluginwire.DiagnosticID(trigger.NodeID)
	trigger.InvocationID = pluginwire.DiagnosticID(trigger.InvocationID)
	trigger.WaitID = pluginwire.DiagnosticID(trigger.WaitID)
	trigger.EventID = pluginwire.DiagnosticID(trigger.EventID)
	if trigger.RequestID != "" && !requestID.MatchString(trigger.RequestID) {
		trigger.RequestID = ""
	}
	trigger.RequestID = pluginwire.DiagnosticID(trigger.RequestID)
	c := &Collector{r: r, start: start}
	c.trace.Attempt = pluginwire.Attempt{Trigger: trigger, TraceID: rand.Text(), StartedAt: c.start.UTC()}
	c.trace.PhasesMS = make(map[string]float64)
	return context.WithValue(ctx, key{}, c), c
}

func (c *Collector) Runtime(installID, version string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.finished {
		c.trace.InstallID = pluginwire.DiagnosticID(installID)
		c.trace.Version = pluginwire.DiagnosticID(version)
	}
}

func (c *Collector) Outcome(outcome pluginwire.Reason) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.finished && c.trace.Outcome == "" {
		c.trace.Outcome = outcome
	}
}

func (c *Collector) Phase(ctx context.Context, name string, duration time.Duration) {
	if c == nil {
		return
	}
	switch name {
	case "registry_queue", "projection_queue", "execution", "worker_queue", "startup", "handler_entry", "handler", "host":
	default:
		return
	}
	c.mu.Lock()
	if c.finished {
		c.mu.Unlock()
		return
	}
	if name == "handler_entry" {
		c.trace.HandlerEntered = true
	}
	c.trace.PhasesMS[name] += float64(duration) / float64(time.Millisecond)
	c.mu.Unlock()
	if c.r.phase != nil {
		c.r.phase(ctx, name, duration)
	}
}

func (c *Collector) Host(ctx context.Context, operation string, duration time.Duration, status pluginwire.Reason, httpStatus int) {
	if c == nil {
		return
	}
	if grant, _ := pluginwire.ResourcePermissions(operation); grant == "" {
		switch operation {
		case "http", "exec", "state", "log", "env", "credential", "provider.http", "provider.exec", "events.emit":
		default:
			operation = "other"
		}
	}
	c.mu.Lock()
	if c.finished {
		c.mu.Unlock()
		return
	}
	if len(c.trace.Host) == maxHost {
		c.trace.HostOmitted++
	} else {
		c.trace.Host = append(c.trace.Host, pluginwire.HostOperation{Operation: operation, DurationMS: float64(duration) / float64(time.Millisecond), Status: status, HTTPStatus: httpStatus})
	}
	c.trace.PhasesMS["host"] += float64(duration) / float64(time.Millisecond)
	c.mu.Unlock()
	if c.r.phase != nil {
		c.r.phase(ctx, "host", duration)
	}
}

func failure(reason pluginwire.Reason) bool {
	switch reason {
	case "", pluginwire.OK, pluginwire.Complete, pluginwire.Accepted, pluginwire.Pending, pluginwire.Released,
		pluginwire.Acknowledged, pluginwire.Applied, pluginwire.Removed, pluginwire.Skipped, pluginwire.Allowed:
		return false
	case pluginwire.Failed, pluginwire.Error, pluginwire.Timeout, pluginwire.Canceled, pluginwire.Denied,
		pluginwire.Unavailable, pluginwire.Refused, pluginwire.Uncertain, pluginwire.Discarded, pluginwire.SaveFailed,
		pluginwire.Disarmed, pluginwire.Retry, pluginwire.Exhausted, pluginwire.Quarantined, pluginwire.Rejected, pluginwire.Stopped:
		return true
	}
	return true
}

func (c *Collector) Finish(result pluginwire.Resolution) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.finished {
		c.mu.Unlock()
		return
	}
	c.finished = true
	t := &c.trace
	result.Port = pluginwire.DiagnosticID(result.Port)
	result.Policy = pluginwire.DiagnosticID(result.Policy)
	t.Resolution = result
	t.Failed = failure(t.Outcome) || failure(result.Decision)
	t.ElapsedMS = float64(time.Since(c.start)) / float64(time.Millisecond)
	c.mu.Unlock()

	data, err := json.Marshal(t)
	e := record{summary: t.Attempt, detail: data}
	r := c.r
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active--
	if err != nil || e.size() > maxBytes {
		r.omitted++
		return
	}
	for len(r.entries) >= maxAttempts || r.bytes+e.size() > maxBytes {
		r.bytes -= r.entries[0].size()
		r.entries[0] = record{}
		r.entries = r.entries[1:]
		r.evicted++
	}
	r.entries = append(r.entries, e)
	r.bytes += e.size()
}

func (r *Recorder) Trace(id string) (pluginwire.Trace, error) {
	r.mu.Lock()
	var data []byte
	for _, e := range r.entries {
		if e.summary.TraceID == id {
			data = e.detail
			break
		}
	}
	r.mu.Unlock()
	var trace pluginwire.Trace
	if data == nil {
		return trace, ErrExpired
	}
	err := json.Unmarshal(data, &trace)
	return trace, err
}

func (r *Recorder) History(q pluginwire.HistoryQuery) (pluginwire.History, error) {
	if q.Limit == 0 {
		q.Limit = 50
	}
	if q.Limit < 1 || q.Limit > 100 {
		return pluginwire.History{}, errors.New("limit must be between 1 and 100")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	h := pluginwire.History{StartedAt: r.started, Omitted: r.omitted, Evicted: r.evicted, Attempts: []pluginwire.Attempt{}}
	found := q.Cursor == ""
	for _, entry := range slices.Backward(r.entries) {
		a := entry.summary
		if q.Plugin != "" && a.Plugin != q.Plugin || q.TicketID != "" && a.TicketID != q.TicketID || q.Failures && !a.Failed {
			continue
		}
		if !found && a.TraceID != q.Cursor {
			continue
		}
		found = true
		if len(h.Attempts) == q.Limit {
			// The last returned match can survive eviction of the first unread one.
			h.NextCursor = a.TraceID
			break
		}
		h.Attempts = append(h.Attempts, a)
	}
	if !found {
		return pluginwire.History{}, ErrExpired
	}
	return h, nil
}
