package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// The next slot and the receipt for the last slot advance in one durable
// replacement. Older receipts are implicit: a slot before Next is never retried,
// even if the daemon died between admission and the start of the callback.
type pluginScheduleReceipt struct {
	Identity     string    `json:"identity"`
	Next         time.Time `json:"next"`
	ScheduledFor time.Time `json:"scheduled_for,omitzero"`
	Disposition  string    `json:"disposition,omitempty"`
}

type pluginScheduleCall struct {
	id, generation string
	at             time.Time
	timeout        time.Duration
}

// Only the scheduler loop owns these maps. Workers only close their done
// channels. Keep running calls keyed by qualified ID even across a reload.
type pluginSchedules struct {
	path     string
	receipts map[string]pluginScheduleReceipt
	running  map[string]<-chan struct{}
}

func (d *Daemon) newPluginSchedules() *pluginSchedules {
	return &pluginSchedules{
		path:    filepath.Join(expandTilde(d.config().TicketsDir), ".plugin-schedules", d.pluginBoard()+".json"),
		running: make(map[string]<-chan struct{}),
	}
}

func (d *Daemon) runPluginSchedules(ctx context.Context) {
	r := d.pluginRuntime.Load()
	if r == nil {
		return
	}
	s := d.newPluginSchedules()
	defer func() {
		for _, done := range s.running {
			<-done
		}
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		calls, err := s.admit(r.Interactive(), time.Now().UTC())
		if err != nil {
			d.log.Error("plugin schedule admission failed", "err", err)
		}
		for _, call := range calls {
			done := make(chan struct{})
			s.running[call.id] = done
			go func() {
				defer close(done)
				if err := d.invokePluginSchedule(ctx, r, call); err != nil && ctx.Err() == nil {
					// The plugin error may contain credentials. Do not copy it to the daemon log.
					d.log.Warn("scheduled plugin callback failed", "schedule", call.id, "scheduled_for", call.at)
				}
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *Daemon) invokePluginSchedule(ctx context.Context, r *registry.Registry, call pluginScheduleCall) error {
	ctx, cancel := context.WithTimeout(ctx, call.timeout)
	defer cancel()
	key := call.id + "/schedule/" + call.at.UTC().Format(time.RFC3339Nano)
	requestID := fmt.Sprintf("schedule-%x", sha256.Sum256([]byte(key)))
	name, _, _ := strings.CutLast(call.id, "/")
	ctx, c := d.pluginHistory.Start(ctx, pluginwire.Trigger{
		Plugin: name, Kind: "schedule", Callback: call.id, RequestID: requestID,
	})
	_, err := r.Invoke(ctx, "schedule", call.id, call.generation, func(_ context.Context, info pluginwire.PluginContext) (json.RawMessage, error) {
		return json.Marshal(map[string]any{
			"plugin": info, "id": call.id, "source": "primary", "scheduled_for": call.at,
			"request_id": requestID,
		})
	})
	decision := pluginwire.Complete
	if errors.Is(err, registry.ErrUnavailable) {
		decision = pluginwire.Discarded
	} else if err != nil {
		decision = pluginwire.Failed
	}
	c.Finish(pluginwire.Resolution{Decision: decision})
	return err
}

func (s *pluginSchedules) admit(plugins []registry.InteractivePlugin, now time.Time) ([]pluginScheduleCall, error) {
	if s.receipts == nil {
		if !slices.ContainsFunc(plugins, func(p registry.InteractivePlugin) bool { return len(p.Descriptor.Schedules) != 0 }) {
			return nil, nil
		}
		if err := s.load(); err != nil {
			return nil, err
		}
	}
	maps.DeleteFunc(s.running, func(_ string, done <-chan struct{}) bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
	next := make(map[string]pluginScheduleReceipt, len(s.receipts))
	var calls []pluginScheduleCall
	for _, p := range plugins {
		for _, spec := range p.Descriptor.Schedules {
			id := p.Name + "/" + spec.ID
			prior := s.receipts[id]
			if prior.Identity != p.Identity {
				// A changed package, setting or grant starts a new schedule, not
				// a delivery of the previous generation's outstanding slot.
				prior = pluginScheduleReceipt{Identity: p.Identity}
			}
			if prior.Next.After(now) {
				next[id] = prior
				continue
			}
			receipt, err := prior.advance(spec, now, s.running[id] != nil)
			if err != nil {
				return nil, fmt.Errorf("schedule %s: %w", id, err)
			}
			next[id] = receipt
			if receipt.Disposition == "accepted" {
				limit, err := time.ParseDuration(spec.Timeout)
				if err != nil || limit > time.Minute {
					limit = time.Minute
				}
				calls = append(calls, pluginScheduleCall{id: id, generation: p.Generation, at: receipt.ScheduledFor, timeout: limit})
			}
		}
	}
	if err := s.save(next); err != nil {
		return nil, err
	}
	return calls, nil
}

// Match automationTick: allow one minute of lateness, skip missed or
// overlapping slots without a backlog, and preserve the original interval phase.
func (r pluginScheduleReceipt) advance(spec pluginwire.ScheduleDescriptor, now time.Time, busy bool) (pluginScheduleReceipt, error) {
	schedule, err := automation.Compile(spec.Schedule, spec.Timezone)
	if err != nil {
		return r, err
	}
	r.ScheduledFor = r.Next
	r.Next = schedule.Next(now).UTC()
	if !r.Next.After(now) {
		return r, errors.New("no future occurrence")
	}
	if r.ScheduledFor.IsZero() {
		return r, nil
	}
	late := now.Sub(r.ScheduledFor)
	if interval, err := time.ParseDuration(spec.Schedule); err == nil {
		r.Next = now.Add(interval - late%interval).UTC()
	}
	switch {
	case late > time.Minute:
		r.Disposition = "missed"
	case busy:
		r.Disposition = "overlap"
	default:
		r.Disposition = "accepted"
	}
	return r, nil
}

func (s *pluginSchedules) save(next map[string]pluginScheduleReceipt) error {
	if maps.Equal(next, s.receipts) {
		return nil
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := privateAutomationDirectory(filepath.Dir(s.path)); err != nil {
		return err
	}
	if err := durableConfigWrite(s.path, data, 0o600); err != nil {
		return err
	}
	s.receipts = next
	return nil
}

func (s *pluginSchedules) load() error {
	if err := privateAutomationDirectory(filepath.Dir(s.path)); err != nil {
		return err
	}
	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		s.receipts = make(map[string]pluginScheduleReceipt)
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("plugin schedule receipts must be a regular file")
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	var saved map[string]pluginScheduleReceipt
	if err := json.Unmarshal(data, &saved); err != nil || saved == nil {
		return errors.New("invalid plugin schedule receipts")
	}
	for id, r := range saved {
		if r.Identity == "" || !r.Next.After(r.ScheduledFor) {
			return fmt.Errorf("invalid plugin schedule receipt for %q", id)
		}
	}
	s.receipts = saved
	return nil
}
