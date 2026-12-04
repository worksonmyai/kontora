package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

var ErrUnavailable = errors.New("plugin unavailable")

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

func (r *Registry) Probe(ctx context.Context, input pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
	ctx, cancel := withFallbackTimeout(ctx, 60*time.Second)
	defer cancel()
	name, mode, _ := strings.Cut(input.Mode, "/")
	return call(ctx, r, name, "probe", func(ctx context.Context, e *entry, info pluginwire.PluginContext) (result pluginwire.ProbeResult, err error) {
		input.Plugin = info
		for _, wait := range e.Descriptor.WaitModes {
			if wait.Mode == mode {
				input.Settings, err = withDefaults(input.Settings, wait.Fields)
				if err != nil {
					return result, err
				}
				break
			}
		}
		return e.Runtime.Probe(ctx, input)
	})
}

func (r *Registry) Deliver(ctx context.Context, channel pluginwire.Channel, event pluginwire.Event) error {
	ctx, cancel := withFallbackTimeout(ctx, 10*time.Second)
	defer cancel()
	name, kind, _ := strings.Cut(channel.Type, "/")
	_, err := call(ctx, r, name, "deliver", func(ctx context.Context, e *entry, info pluginwire.PluginContext) (struct{}, error) {
		channel.Plugin = info
		for _, desc := range e.Descriptor.ChannelTypes {
			if desc.Type == kind {
				var err error
				channel.Settings, err = withDefaults(channel.Settings, desc.Fields)
				if err != nil {
					return struct{}{}, err
				}
				break
			}
		}
		return struct{}{}, e.Runtime.Deliver(ctx, channel, event)
	})
	return redactSecret(err, channel.Secret)
}

func (r *Registry) Doctor(ctx context.Context, name string) ([]pluginwire.DoctorRow, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return call(ctx, r, name, "doctor", func(ctx context.Context, e *entry, info pluginwire.PluginContext) ([]pluginwire.DoctorRow, error) {
		return e.Runtime.Doctor(ctx, info)
	})
}

func withFallbackTimeout(ctx context.Context, fallback time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, fallback)
}

func call[T any](ctx context.Context, r *Registry, name, method string, invoke func(context.Context, *entry, pluginwire.PluginContext) (T, error)) (result T, err error) {
	start := time.Now()
	e, counts, err := r.dispatch(ctx, name)
	if counts != nil {
		defer r.drain.Done()
	}
	if e != nil {
		defer r.finish(name, e)
	}
	defer func() {
		r.metrics.PluginCall(ctx, name, method, callOutcome(counts, err), time.Since(start))
	}()
	if err != nil {
		return result, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	if r.ctx.Err() != nil {
		cancel()
	}
	settings, err := withDefaults(e.With, e.Descriptor.Settings)
	if err != nil {
		return result, err
	}
	return invoke(ctx, e, pluginwire.PluginContext{Name: name, Instance: r.instance, KontoraVersion: r.version, Settings: settings})
}

func (r *Registry) dispatch(ctx context.Context, name string) (*entry, *counters, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var counts *counters
	for {
		if r.ctx.Err() != nil {
			return nil, counts, &unavailableError{name: name, shuttingDown: true}
		}
		if counts == nil {
			e := r.entries[name]
			if e == nil {
				return nil, nil, &unavailableError{name: name}
			}
			counts = e.counts
			r.drain.Add(1)
		}
		if err := ctx.Err(); err != nil {
			return nil, counts, err
		}
		done := r.running[name]
		if done == nil {
			e := r.entries[name]
			if e == nil {
				return nil, counts, &unavailableError{name: name}
			}
			r.running[name] = make(chan struct{})
			e.running = true
			return e, e.counts, nil
		}
		r.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		case <-r.ctx.Done():
		}
		r.mu.Lock()
	}
}

func (r *Registry) finish(name string, e *entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e.retired {
		r.closeRuntime(e)
	}
	e.running = false
	close(r.running[name])
	delete(r.running, name)
}

func callOutcome(counts *counters, err error) string {
	if errors.Is(err, ErrUnavailable) {
		return "unavailable"
	}
	counts.calls.Add(1)
	if err == nil {
		return "ok"
	}
	counts.errors.Add(1)
	if errors.Is(err, context.DeadlineExceeded) {
		counts.timeouts.Add(1)
		return "timeout"
	}
	return "error"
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
