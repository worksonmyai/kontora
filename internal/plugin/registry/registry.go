package registry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/metrics"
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
	Grants        []string `json:"grants,omitempty"`

	Subscriptions            []SubscriptionStatus `json:"subscriptions,omitempty"`
	ActiveRuntime            *RuntimeIdentity     `json:"active_runtime,omitempty"`
	ReloadError              *ReloadError         `json:"reload_error,omitempty"`
	CallbackFailures         int64                `json:"callback_failures"`
	LastRegistryQueueDelayMS *float64             `json:"last_registry_queue_delay_ms,omitempty"`
	LastEventQueueDelayMS    *float64             `json:"last_event_queue_delay_ms,omitempty"`
}

type SubscriptionStatus struct {
	ID      string `json:"id"`
	Event   string `json:"event,omitempty"`
	Topic   string `json:"topic,omitempty"`
	Durable bool   `json:"durable"`
}

type RuntimeIdentity struct {
	InstallID    string `json:"install_id"`
	Name         string `json:"name"`
	Version      string `json:"version"`
	SourceSHA256 string `json:"source_sha256"`
	APIVersion   int    `json:"api_version,omitempty"`
}

type ReloadError struct {
	Message string `json:"message"`
	Scope   string `json:"scope"`
}

// SetTypes qualifies the descriptor's types with the registry key, not its declared name.
func (s *Status) SetTypes(d pluginwire.Descriptor) {
	s.ChannelTypes, s.WaitModes, s.Actions = nil, nil, nil
	s.Events = slices.Clone(d.Events)
	s.Subscriptions = nil
	for _, sub := range d.Subscriptions {
		s.Subscriptions = append(s.Subscriptions, SubscriptionStatus{ID: s.Name + "/" + sub.ID, Event: sub.Event, Topic: sub.Topic, Durable: sub.Durable})
	}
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
	Runtime        pluginwire.Runtime
	Grants         []string
	Providers      pluginwire.ProviderPolicy
	// Configured names. Collections holds the same names resolved to their
	// owners, so an owner's change also replaces its consumers.
	Datasets, CollectionReads map[string]string
	Collections               map[string]pluginwire.CollectionBinding
}

func (s Spec) same(next Spec) bool {
	return s.Path == next.Path && s.ConfiguredPath == next.ConfiguredPath && slices.Equal(s.Grants, next.Grants) &&
		s.Providers.Equal(next.Providers) && bytes.Equal(s.With, next.With) && s.Runtime.ContentHash() == next.Runtime.ContentHash() &&
		maps.Equal(s.Datasets, next.Datasets) && maps.Equal(s.CollectionReads, next.CollectionReads) &&
		reflect.DeepEqual(s.Collections, next.Collections) && reflect.DeepEqual(s.Descriptor, next.Descriptor)
}

type counters struct {
	calls, errors, timeouts, resets, callbackFailures      atomic.Int64
	workerResets, retries, uncertainCommands, viewFailures atomic.Int64
	logMu                                                  sync.Mutex
	logs                                                   []pluginwire.DiagnosticLog
	// Registry.mu protects queue samples, including those for retired entries.
	queueDelay    time.Duration
	hasQueueDelay bool
}

type entry struct {
	Spec
	identity  RuntimeIdentity
	packageID string
	counts    *counters
	life      context.Context
	cancel    context.CancelFunc
	running   int
	retired   bool
}

// A replacement must wait for the previous holder of the same slot, even
// across removal and reinstallation. Background work and tools have separate slots.
type callbackSlot struct {
	name  string
	group string
}

type NotificationRoute struct {
	channel            *pluginwire.Channel
	installID, version string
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

	hostFactory func(string) pluginwire.Host
	eventStats  func() map[string]event.QueueStats

	mu                   sync.Mutex
	entries              map[string]*entry
	notifications        map[string]notification
	notificationsChanged chan struct{}
	failures             map[string]Status
	running              map[callbackSlot]chan struct{}
	logFiles             map[string]*logFile
	logLock              *os.File
	drain                sync.WaitGroup
	closed               bool
	done                 chan struct{}
}

func New(ctx context.Context, instance, version, logsDir string, log *slog.Logger, recorder *metrics.Recorder) *Registry {
	ctx, cancel := context.WithCancel(ctx)
	return &Registry{
		ctx: ctx, cancel: cancel, instance: instance, version: version, logsDir: logsDir, log: log, metrics: recorder,
		entries: make(map[string]*entry), notificationsChanged: make(chan struct{}),
		running: make(map[callbackSlot]chan struct{}), done: make(chan struct{}),
	}
}

// SetHostFactory sets the host for runtimes installed by later calls to Replace.
func (r *Registry) SetHostFactory(factory func(string) pluginwire.Host) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hostFactory = factory
}

func (r *Registry) SetEventStats(stats func() map[string]event.QueueStats) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.eventStats = stats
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
			if e != nil {
				current.route.installID, current.route.version = e.identity.InstallID, e.identity.Version
			}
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
		counts.log("runtime installed")
		spec.Runtime.Attach(r.logger(name), func() {
			counts.resets.Add(1)
			if spec.Descriptor.APIVersion == 2 {
				counts.workerResets.Add(1)
				counts.log("worker reset")
				r.metrics.PluginWorkerReset(r.ctx, name)
			}
		})
		r.drain.Add(1)
		hash := spec.Runtime.ContentHash()
		e := &entry{Spec: spec, counts: counts, life: r.ctx, identity: RuntimeIdentity{
			InstallID: rand.Text(), Name: spec.Descriptor.Name, Version: spec.Descriptor.Version,
			SourceSHA256: hex.EncodeToString(hash[:]), APIVersion: spec.Descriptor.APIVersion,
		}}
		if spec.Descriptor.APIVersion == 2 {
			e.packageID = spec.PackageIdentity()
			e.life, e.cancel = context.WithCancel(r.ctx)
		}
		r.entries[name] = e
		r.metrics.PluginReload(r.ctx, name, "ok")
		changed = true
	}
	clear(r.failures)
	return changed
}

func (r *Registry) ReloadFailed(name, path string, err error) bool {
	return r.reloadFailed(name, path, name, path, err)
}

// CandidateValidationFailed scopes the diagnostic to the candidate. Legacy
// status and metrics treat path and settings validation as config-wide failures.
func (r *Registry) CandidateValidationFailed(name, path string, err error) bool {
	return r.reloadFailed("", "", name, path, err)
}

func (r *Registry) reloadFailed(legacyName, legacyPath, candidateName, candidatePath string, err error) bool {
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
		if failed != candidateName && r.entries[failed] == nil {
			delete(r.failures, failed)
			changed = true
		}
	}
	message := err.Error()
	scope := "plugin"
	if candidateName == "" {
		scope = "config"
	}
	fail := func(name, path string) {
		last, exists := r.failures[name]
		diagnostic := last.ReloadError
		if candidateName == "" || name == candidateName {
			next := ReloadError{Message: message, Scope: scope}
			if diagnostic == nil || *diagnostic != next {
				diagnostic = &next
				if e := r.entries[name]; e != nil {
					e.counts.log("reload failed; previous runtime retained")
				}
				changed = true
			}
		}
		changed = changed || !exists || last.Path != path || last.LastError != message
		r.failures[name] = Status{
			Name: name, Path: path, Bundled: path == "", State: "error", LastError: message, ReloadError: diagnostic,
		}
	}
	if legacyName != "" {
		fail(legacyName, legacyPath)
		r.metrics.PluginReload(r.ctx, legacyName, "error")
	} else {
		for name, e := range r.entries {
			fail(name, e.Path)
			r.metrics.PluginReload(r.ctx, name, "error")
		}
		if candidateName != "" && r.entries[candidateName] == nil {
			fail(candidateName, candidatePath)
		}
	}
	return changed
}

func (r *Registry) List() []Status {
	r.mu.Lock()
	eventStats := r.eventStats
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
		status.Grants = e.effectiveGrants()
		status.ActiveRuntime = new(e.identity)
		status.Calls = e.counts.calls.Load()
		status.Errors = e.counts.errors.Load()
		status.Timeouts = e.counts.timeouts.Load()
		status.StateResets = e.counts.resets.Load()
		status.CallbackFailures = e.counts.callbackFailures.Load()
		if e.counts.hasQueueDelay {
			status.LastRegistryQueueDelayMS = delayMillis(e.counts.queueDelay)
		}
		statuses[name] = status
	}
	r.mu.Unlock()

	var queues map[string]event.QueueStats
	if eventStats != nil {
		queues = eventStats()
	}
	result := make([]Status, 0, len(statuses))
	for _, name := range slices.Sorted(maps.Keys(statuses)) {
		status := statuses[name]
		if status.ReloadError != nil {
			status.ReloadError = new(*status.ReloadError)
		}
		if stats, ok := queues[name]; ok && status.ActiveRuntime != nil {
			status.EventsDropped = stats.Dropped
			if stats.HasQueueDelay {
				status.LastEventQueueDelayMS = delayMillis(stats.LastQueueDelay)
			}
		}
		result = append(result, status)
	}
	return result
}

func delayMillis(delay time.Duration) *float64 {
	return new(float64(delay) / float64(time.Millisecond))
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
	// Cancel package preparation and wake generation-bound waiters too. Legacy
	// scripts still finish their active call on reload.
	if e.cancel != nil {
		e.cancel()
	}
	if worker, ok := e.Runtime.(interface{ Revoke() }); ok {
		worker.Revoke()
	}
	if e.running == 0 {
		r.closeRuntime(e)
	}
}

func (r *Registry) releaseLocked(e *entry) {
	e.running--
	if e.running == 0 && e.retired {
		r.closeRuntime(e)
	}
}

func (r *Registry) closeRuntime(e *entry) {
	go func() {
		defer r.drain.Done()
		_ = e.Runtime.Close(context.Background())
	}()
}
