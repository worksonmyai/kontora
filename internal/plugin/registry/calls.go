package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// ProbeBudget is the default timeout for a probe.
const ProbeBudget = 60 * time.Second

var (
	ErrUnavailable              = errors.New("plugin unavailable")
	ErrNotificationRouteChanged = errors.New("notification route changed")
)

type unavailableError struct {
	name         string
	shuttingDown bool
}

func (e *unavailableError) Error() string {
	if e.shuttingDown {
		return fmt.Sprintf("plugin %q is unavailable: registry is shutting down", e.name)
	}
	return fmt.Sprintf("plugin %q is not loaded", e.name)
}

func (e *unavailableError) Unwrap() error { return ErrUnavailable }

// A standalone script can have a slash in its descriptor name. Only the type suffix cannot.
func splitPluginType(qualified string) (name, kind string) {
	name, kind, _ = strings.CutLast(qualified, "/")
	return name, kind
}

// PrepareProbe prevents queued input from reaching a replacement plugin after reload.
func (r *Registry) PrepareProbe(input pluginwire.ProbeInput) func(context.Context) (pluginwire.ProbeResult, error) {
	name, _ := splitPluginType(input.Mode)
	r.mu.Lock()
	expected := r.entries[name]
	r.mu.Unlock()
	return func(ctx context.Context) (pluginwire.ProbeResult, error) {
		if expected == nil {
			observe.From(ctx).Outcome(pluginwire.Unavailable)
			return pluginwire.ProbeResult{}, &unavailableError{name: name}
		}
		return r.probe(ctx, input, expected)
	}
}

func (r *Registry) Probe(ctx context.Context, input pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
	return r.probe(ctx, input, nil)
}

func (r *Registry) probe(ctx context.Context, input pluginwire.ProbeInput, expected *entry) (pluginwire.ProbeResult, error) {
	ctx, cancel := withFallbackTimeout(ctx, ProbeBudget)
	defer cancel()
	name, mode := splitPluginType(input.Mode)
	return call(ctx, r, name, "probe", nil, expected, func(ctx context.Context, e *entry, info pluginwire.PluginContext) (result pluginwire.ProbeResult, err error) {
		input.Plugin = info
		for _, wait := range e.Descriptor.WaitModes {
			if wait.Mode == mode {
				input.Settings, err = e.settings(input.Settings, wait.Fields)
				if err != nil {
					return result, err
				}
				break
			}
		}
		return e.Runtime.Probe(ctx, input)
	})
}

// PrepareAction binds the runtime generation. before runs after dispatch, with no registry lock held.
func (r *Registry) PrepareAction(mode string) func(context.Context, pluginwire.ActionInput, func(context.Context) error) (pluginwire.ActionResult, error) {
	name, _ := splitPluginType(mode)
	r.mu.Lock()
	expected := r.entries[name]
	r.mu.Unlock()
	return func(ctx context.Context, input pluginwire.ActionInput, before func(context.Context) error) (pluginwire.ActionResult, error) {
		if expected == nil {
			observe.From(ctx).Outcome(pluginwire.Unavailable)
			return pluginwire.ActionResult{}, &unavailableError{name: name}
		}
		return r.action(ctx, mode, input, expected, before)
	}
}

func (r *Registry) Action(ctx context.Context, mode string, input pluginwire.ActionInput) (pluginwire.ActionResult, error) {
	return r.action(ctx, mode, input, nil, nil)
}

func (r *Registry) action(ctx context.Context, mode string, input pluginwire.ActionInput, expected *entry, before func(context.Context) error) (pluginwire.ActionResult, error) {
	ctx, cancel := withFallbackTimeout(ctx, 60*time.Second)
	defer cancel()
	name, kind := splitPluginType(mode)
	return call(ctx, r, name, "action", nil, expected, func(ctx context.Context, e *entry, info pluginwire.PluginContext) (result pluginwire.ActionResult, err error) {
		input.Plugin, input.Mode = info, mode
		for _, action := range e.Descriptor.Actions {
			if action.Name == kind {
				input.Settings, err = e.settings(input.Settings, action.Fields)
				if err != nil {
					return result, err
				}
				break
			}
		}
		if before != nil {
			if err := before(ctx); err != nil {
				return result, err
			}
		}
		return e.Runtime.Action(ctx, input)
	})
}

func (r *Registry) PrepareEventHandler(name string) func(context.Context, event.Event) error {
	r.mu.Lock()
	expected := r.entries[name]
	r.mu.Unlock()
	return func(ctx context.Context, e event.Event) error {
		if expected == nil {
			observe.From(ctx).Outcome(pluginwire.Unavailable)
			return &unavailableError{name: name}
		}
		return r.handleEvent(ctx, name, e, expected)
	}
}

func (r *Registry) HandleEvent(ctx context.Context, name string, e event.Event) error {
	return r.handleEvent(ctx, name, e, nil)
}

func (r *Registry) handleEvent(ctx context.Context, name string, e event.Event, expected *entry) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := call(ctx, r, name, "on."+string(e.Kind), nil, expected, func(ctx context.Context, entry *entry, plugin pluginwire.PluginContext) (struct{}, error) {
		return struct{}{}, entry.Runtime.HandleEvent(ctx, e, plugin)
	})
	return err
}

func (r *Registry) Deliver(ctx context.Context, channel pluginwire.Channel, event pluginwire.Event) error {
	return r.deliver(ctx, channel, event, nil)
}

// DeliverNotification rechecks the route after waiting for the plugin slot,
// before admitting the attempt.
func (r *Registry) DeliverNotification(ctx context.Context, route *NotificationRoute, event pluginwire.Event) error {
	return r.deliver(ctx, *route.channel, event, route)
}

func (r *Registry) deliver(ctx context.Context, channel pluginwire.Channel, event pluginwire.Event, route *NotificationRoute) error {
	ctx, cancel := withFallbackTimeout(ctx, 10*time.Second)
	defer cancel()
	name, _ := splitPluginType(channel.Type)
	_, err := call(ctx, r, name, "deliver", route, nil, func(ctx context.Context, e *entry, info pluginwire.PluginContext) (struct{}, error) {
		_, kind := splitPluginType(channel.Type)
		channel.Plugin = info
		for _, desc := range e.Descriptor.ChannelTypes {
			if desc.Type == kind {
				var err error
				channel.Settings, err = e.settings(channel.Settings, desc.Fields)
				if err != nil {
					return struct{}{}, err
				}
				break
			}
		}
		return struct{}{}, e.Runtime.Deliver(ctx, channel, event)
	})
	if errors.Is(err, ErrNotificationRouteChanged) {
		return ErrNotificationRouteChanged
	}
	return redactSecret(err, channel.Secret)
}

func (r *Registry) Doctor(ctx context.Context, name string) ([]pluginwire.DoctorRow, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return call(ctx, r, name, "doctor", nil, nil, func(ctx context.Context, e *entry, info pluginwire.PluginContext) ([]pluginwire.DoctorRow, error) {
		return e.Runtime.Doctor(ctx, info)
	})
}

func withFallbackTimeout(ctx context.Context, fallback time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, fallback)
}

type resourceCallerKey struct{}

// ActiveCaller checks that the callback belongs to the currently installed API 2
// instance. A replacement gets a new entry even if it restores identical grants.
// Callers must serialize this check and publication with registry replacement.
func (r *Registry) ActiveCaller(ctx context.Context, name string) bool {
	generation, _ := ctx.Value(resourceCallerKey{}).(string)
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.entries[name]
	return e != nil && e.Descriptor.APIVersion == 2 && e.identity.InstallID == generation && e.life.Err() == nil
}

type publisherKey struct{}

// PublisherGeneration identifies the installation that entered the callback.
// A reload can retire it before the worker makes its first host call.
func PublisherGeneration(ctx context.Context) string {
	generation, _ := ctx.Value(publisherKey{}).(string)
	return generation
}

type callback[T any] func(context.Context, *entry, pluginwire.PluginContext) (T, error)

func call[T any](ctx context.Context, r *Registry, name, method string, route *NotificationRoute, expected *entry, invoke callback[T]) (T, error) {
	return callQueued(ctx, r, time.Now(), name, method, route, expected, invoke)
}

// Interactive calls start waiting before they acquire the lock to pin a generation.
func callQueued[T any](ctx context.Context, r *Registry, start time.Time, name, method string, route *NotificationRoute, expected *entry, invoke callback[T]) (result T, err error) {
	slot := callbackSlot{name: name}
	switch method {
	case "subscription", "schedule":
		slot.group = "background"
	case "tool", "job":
		slot.group = method
	case pluginwire.TelegramRender, pluginwire.TelegramClick:
		slot.group = "telegram"
	}
	e, counts, err := r.dispatch(ctx, slot, route, expected)
	if counts != nil {
		defer r.drain.Done()
	}
	if e != nil {
		defer r.finish(slot, e)
	}
	c := observe.From(ctx)
	var attempted bool
	defer func() {
		outcome := "unavailable"
		if name != "" {
			outcome = callOutcome(counts, method, attempted, err)
			r.metrics.PluginCall(ctx, name, method, outcome, time.Since(start))
		}
		observeOutcome(c, outcome, err)
	}()
	var execution time.Time
	if c != nil {
		c.Phase(ctx, "registry_queue", time.Since(start))
		if e != nil {
			execution = time.Now()
			defer func() { c.Phase(ctx, "execution", time.Since(execution)) }()
		}
	}
	if err != nil {
		return result, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(e.life, cancel)
	defer stop()
	if e.life.Err() != nil {
		return result, context.Canceled
	}
	ctx = e.trackHandlerEntry(ctx, c, execution, &attempted)
	if method == "tool" || method == "job" || pluginwire.IsTelegramKind(method) {
		return invoke(ctx, e, pluginwire.PluginContext{})
	}
	settings, err := e.settings(e.With, e.Descriptor.Settings)
	if err != nil {
		return result, err
	}
	ctx = context.WithValue(ctx, resourceCallerKey{}, e.identity.InstallID)
	switch method {
	case "action", "command", "schedule":
		ctx = context.WithValue(ctx, publisherKey{}, e.identity.InstallID)
	}
	return invoke(ctx, e, pluginwire.PluginContext{Name: name, Instance: r.instance, KontoraVersion: r.version, APIVersion: e.Descriptor.APIVersion, Settings: settings})
}

func (e *entry) trackHandlerEntry(ctx context.Context, c *observe.Collector, start time.Time, attempted *bool) context.Context {
	return lua.WithCallbackAttempt(ctx, func() {
		*attempted = true
		// Workers time their own entry frame. In-process scripts reach this
		// point only after preflight and input conversion have succeeded.
		if _, local := e.Runtime.(*lua.Plugin); local && c != nil {
			c.Phase(ctx, "handler_entry", time.Since(start))
		}
	})
}

func (r *Registry) dispatch(ctx context.Context, slot callbackSlot, route *NotificationRoute, expected *entry) (*entry, *counters, error) {
	// Rejections belong to the original target. Only an admitted, unpinned
	// call can follow a replacement while waiting for a slot.
	selected := expected
	if c := observe.From(ctx); c != nil {
		defer func() {
			if selected != nil {
				c.Runtime(selected.identity.InstallID, selected.identity.Version)
			} else if route != nil {
				c.Runtime(route.installID, route.version)
			}
		}()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	name := slot.name
	var counts *counters
	var waitCounts *counters
	var waitStart time.Time
	endWait := func() {
		if waitCounts != nil {
			waitCounts.queueDelay = time.Since(waitStart)
			waitCounts.hasQueueDelay = true
			waitCounts = nil
		}
	}
	defer endWait()
	for {
		if r.ctx.Err() != nil {
			return nil, counts, &unavailableError{name: name, shuttingDown: true}
		}
		var changed <-chan struct{}
		if route != nil {
			if r.notifications[route.channel.Name].route != route {
				return nil, counts, ErrNotificationRouteChanged
			}
			changed = r.notificationsChanged
		} else if expected != nil {
			changed = expected.life.Done()
		}
		e := r.entries[name]
		if expected != nil && e != expected {
			return nil, counts, fmt.Errorf("plugin %q changed since the call was scheduled: %w", name, ErrUnavailable)
		}
		if e == nil {
			return nil, counts, &unavailableError{name: name}
		}
		if counts == nil {
			r.drain.Add(1)
			selected = e
		}
		counts = e.counts
		if err := ctx.Err(); err != nil {
			return nil, counts, err
		}
		done := r.running[slot]
		if done == nil {
			selected = e
			r.running[slot] = make(chan struct{})
			e.running++
			return e, counts, nil
		}
		// A new holder changes the wake channel, not the slot the caller needs.
		if counts != waitCounts {
			endWait()
			waitCounts, waitStart = counts, time.Now()
		}
		r.mu.Unlock()
		select {
		case <-done:
		case <-changed:
		case <-ctx.Done():
		case <-r.ctx.Done():
		}
		r.mu.Lock()
	}
}

func (r *Registry) finish(slot callbackSlot, e *entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releaseLocked(e)
	close(r.running[slot])
	delete(r.running, slot)
}

func observeOutcome(c *observe.Collector, outcome string, err error) {
	if c == nil {
		return
	}
	// Existing call metrics count cancellations as errors.
	if outcome == "error" && errors.Is(err, context.Canceled) {
		c.Outcome(pluginwire.Canceled)
		return
	}
	c.Outcome(pluginwire.Reason(outcome))
}

func callOutcome(counts *counters, method string, attempted bool, err error) string {
	if errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotificationRouteChanged) {
		return "unavailable"
	}
	counts.calls.Add(1)
	outcome := "ok"
	if _, refused := errors.AsType[*pluginwire.CommandRefusal](err); refused {
		outcome = "refused"
	} else if err != nil {
		counts.errors.Add(1)
		if attempted {
			counts.callbackFailures.Add(1)
		}
		outcome = "error"
		if errors.Is(err, context.DeadlineExceeded) {
			counts.timeouts.Add(1)
			outcome = "timeout"
		}
	}
	counts.log(method + ": " + outcome)
	return outcome
}

func (e *entry) settings(settings json.RawMessage, fields []pluginwire.Field) (json.RawMessage, error) {
	if e.Descriptor.APIVersion == 2 {
		return pluginwire.ValidateFields(fields, settings)
	}
	return withDefaults(settings, fields)
}

func withDefaults(settings json.RawMessage, fields []pluginwire.Field) (json.RawMessage, error) {
	var values map[string]json.RawMessage
	for _, field := range fields {
		if field.Default == nil {
			continue
		}
		if values == nil {
			if len(settings) != 0 {
				if err := json.Unmarshal(settings, &values); err != nil {
					return nil, errors.New("plugin settings must be a JSON object")
				}
			}
			if values == nil {
				values = make(map[string]json.RawMessage)
			}
		}
		if _, ok := values[field.Name]; !ok {
			value, err := json.Marshal(field.Default)
			if err != nil {
				return nil, fmt.Errorf("encode default for plugin field %q: %w", field.Name, err)
			}
			values[field.Name] = value
		}
	}
	if values == nil {
		return settings, nil
	}
	return json.Marshal(values)
}

func redactSecret(err error, secret string) error {
	if err == nil || secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	var cause error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		cause = context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		cause = context.Canceled
	case errors.Is(err, ErrUnavailable):
		cause = ErrUnavailable
	}
	message := strings.ReplaceAll(err.Error(), secret, "[redacted]")
	redacted := &redactedError{message: message, cause: cause}
	if call, ok := errors.AsType[*pluginwire.CallError](err); ok {
		return &pluginwire.CallError{Permanent: call.Permanent, RetryAfter: call.RetryAfter, Err: redacted}
	}
	return redacted
}

type redactedError struct {
	message string
	cause   error
}

func (e *redactedError) Error() string { return e.message }
func (e *redactedError) Unwrap() error { return e.cause }
