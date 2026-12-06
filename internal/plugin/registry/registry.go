package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/metrics"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// Caller callbacks may call back into the daemon. Do not invoke them under a
// daemon state lock or the board lock. A host method must not call a plugin synchronously.
type Caller interface {
	Probe(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error)
	Action(context.Context, string, pluginwire.ActionInput) (pluginwire.ActionResult, error)
	Deliver(context.Context, pluginwire.Channel, pluginwire.Event) error
	HandleEvent(context.Context, string, event.Event) error
	Doctor(context.Context, string) ([]pluginwire.DoctorRow, error)
	List() []Status
}

type Status struct {
	Name          string   `json:"name"`
	Path          string   `json:"path,omitempty"`
	Bundled       bool     `json:"bundled"`
	State         string   `json:"status"`
	LastError     string   `json:"last_error,omitempty"`
	FailedPath    string   `json:"failed_path,omitempty"`
	Calls         int64    `json:"calls"`
	Errors        int64    `json:"errors"`
	Timeouts      int64    `json:"timeouts"`
	StateResets   int64    `json:"state_resets"`
	ChannelTypes  []string `json:"channel_types,omitempty"`
	WaitModes     []string `json:"wait_modes,omitempty"`
	Actions       []string `json:"actions,omitempty"`
	Events        []string `json:"events,omitempty"`
	EventsDropped int64    `json:"events_dropped"`
}

// SetTypes qualifies the descriptor's types with the registry key, not its declared name.
func (s *Status) SetTypes(d pluginwire.Descriptor) {
	s.ChannelTypes, s.WaitModes, s.Actions = nil, nil, nil
	s.Events = slices.Clone(d.Events)
	for _, ch := range d.ChannelTypes {
		s.ChannelTypes = append(s.ChannelTypes, s.Name+"/"+ch.Type)
	}
	for _, mode := range d.WaitModes {
		s.WaitModes = append(s.WaitModes, s.Name+"/"+mode.Mode)
	}
	for _, action := range d.Actions {
		s.Actions = append(s.Actions, s.Name+"/"+action.Name)
	}
}

type Spec struct {
	Path           string
	ConfiguredPath string
	With           json.RawMessage
	Descriptor     pluginwire.Descriptor
	Runtime        *lua.Plugin
}

func (s Spec) same(next Spec) bool {
	return s.Path == next.Path && s.ConfiguredPath == next.ConfiguredPath &&
		bytes.Equal(s.With, next.With) && s.Runtime.ContentHash() == next.Runtime.ContentHash() &&
		reflect.DeepEqual(s.Descriptor, next.Descriptor)
}

type counters struct {
	calls, errors, timeouts, resets atomic.Int64
}

type entry struct {
	Spec
	counts  *counters
	running bool
	retired bool
}

type NotificationRoute struct {
	channel *pluginwire.Channel
}

type notification struct {
	route *NotificationRoute
	entry *entry
}

type Registry struct {
	ctx      context.Context
	cancel   context.CancelFunc
	instance string
	version  string
	logsDir  string
	log      *slog.Logger
	metrics  *metrics.Recorder

	hostFactory    func(string) pluginwire.Host
	eventDropCount func(string) int64

	mu                   sync.Mutex
	entries              map[string]*entry
	notifications        map[string]notification
	notificationsChanged chan struct{}
	failures             map[string]Status
	// Key running calls by plugin name so removal cannot release the next generation early.
	running  map[string]chan struct{}
	logFiles map[string]*logFile
	logLock  *os.File
	drain    sync.WaitGroup
	closed   bool
	done     chan struct{}
}

func New(ctx context.Context, instance, version, logsDir string, log *slog.Logger, recorder *metrics.Recorder) *Registry {
	ctx, cancel := context.WithCancel(ctx)
	return &Registry{
		ctx: ctx, cancel: cancel, instance: instance, version: version, logsDir: logsDir, log: log, metrics: recorder,
		entries: make(map[string]*entry), notificationsChanged: make(chan struct{}),
		running: make(map[string]chan struct{}), done: make(chan struct{}),
	}
}

// SetHostFactory sets the host for runtimes installed by later calls to Replace.
func (r *Registry) SetHostFactory(factory func(string) pluginwire.Host) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hostFactory = factory
}

func (r *Registry) SetEventDropCount(count func(string) int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.eventDropCount = count
}

// Replace takes ownership of all candidates, including runtimes it does not install.
func (r *Registry) Replace(next map[string]Spec) bool {
	if next == nil {
		next = map[string]Spec{}
	}
	return r.ReplaceWithNotifications(next, nil, nil)
}

// ReplaceWithNotifications takes ownership of the runtimes. A nil next map
// updates only the channels. A route stays current only while its runtime entry
// and immutable channel definition pointer stay the same.
// publish runs under the registry mutex. Do not call the registry or wait for
// work that needs its mutex.
func (r *Registry) ReplaceWithNotifications(next map[string]Spec, channels map[string]*pluginwire.Channel, publish func(map[string]*NotificationRoute)) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		for _, spec := range next {
			_ = spec.Runtime.Close(context.Background())
		}
		return false
	}
	changed := next != nil && r.replacePluginsLocked(next)
	notifications := make(map[string]notification, len(channels))
	routes := make(map[string]*NotificationRoute, len(channels))
	for name, ch := range channels {
		plugin, _ := splitPluginType(ch.Type)
		e := r.entries[plugin]
		current := r.notifications[name]
		if current.route == nil || current.route.channel != ch || current.entry != e {
			current = notification{route: &NotificationRoute{channel: ch}, entry: e}
		}
		notifications[name] = current
		routes[name] = current.route
	}
	r.notifications = notifications
	close(r.notificationsChanged)
	r.notificationsChanged = make(chan struct{})
	if publish != nil {
		publish(routes)
	}
	return changed
}

func (r *Registry) replacePluginsLocked(next map[string]Spec) bool {
	changed := len(r.failures) > 0
	for name, old := range r.entries {
		if _, ok := next[name]; !ok {
			delete(r.entries, name)
			r.retire(old)
			changed = true
		}
	}
	for name, spec := range next {
		old := r.entries[name]
		if old != nil && old.same(spec) {
			_ = spec.Runtime.Close(context.Background())
			continue
		}

		counts := new(counters)
		if old != nil {
			counts = old.counts
			r.retire(old)
		}
		if r.hostFactory != nil {
			spec.Runtime.SetHost(r.hostFactory(name))
		}
		spec.Runtime.Attach(r.logger(name), func() { counts.resets.Add(1) })
		r.drain.Add(1)
		r.entries[name] = &entry{Spec: spec, counts: counts}
		r.metrics.PluginReload(r.ctx, name, "ok")
		changed = true
	}
	clear(r.failures)
	return changed
}

func (r *Registry) ReloadFailed(name, path string, err error) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	changed := false
	if r.failures == nil {
		r.failures = make(map[string]Status)
	}
	for failed := range r.failures {
		if failed != name && r.entries[failed] == nil {
			delete(r.failures, failed)
			changed = true
		}
	}
	fail := func(name, path string) {
		last := r.failures[name]
		message := err.Error()
		changed = changed || last.Path != path || last.LastError != message || last.State != "error"
		r.failures[name] = Status{Name: name, Path: path, Bundled: path == "", State: "error", LastError: message}
		r.metrics.PluginReload(r.ctx, name, "error")
	}
	if name != "" {
		fail(name, path)
	} else {
		for name, e := range r.entries {
			fail(name, e.Path)
		}
	}
	return changed
}

func (r *Registry) List() []Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	statuses := maps.Clone(r.failures)
	if statuses == nil {
		statuses = make(map[string]Status, len(r.entries))
	}
	for name, e := range r.entries {
		status, failed := statuses[name]
		if !failed {
			status = Status{Name: name, State: "loaded"}
		} else if status.Path != e.Path {
			status.FailedPath = status.Path
		}
		status.Path = e.Path
		status.Bundled = e.Path == ""
		status.SetTypes(e.Descriptor)
		status.Calls = e.counts.calls.Load()
		status.Errors = e.counts.errors.Load()
		status.Timeouts = e.counts.timeouts.Load()
		status.StateResets = e.counts.resets.Load()
		if r.eventDropCount != nil {
			status.EventsDropped = r.eventDropCount(name)
		}
		statuses[name] = status
	}
	result := make([]Status, 0, len(statuses))
	for _, name := range slices.Sorted(maps.Keys(statuses)) {
		result = append(result, statuses[name])
	}
	return result
}

func (r *Registry) Close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		r.cancel()
		for _, e := range r.entries {
			r.retire(e)
		}
		clear(r.entries)
		r.notifications = nil
		clear(r.failures)
		go func() {
			r.drain.Wait()
			r.closeLogs()
			close(r.done)
		}()
	}
	r.mu.Unlock()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Registry) retire(e *entry) {
	e.retired = true
	if !e.running {
		r.closeRuntime(e)
	}
}

func (r *Registry) closeRuntime(e *entry) {
	go func() {
		defer r.drain.Done()
		_ = e.Runtime.Close(context.Background())
	}()
}
