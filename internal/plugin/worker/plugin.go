// Package worker runs each Lua package callback in a fresh process.
package worker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

var _ pluginwire.Runtime = (*Plugin)(nil)

const loadBudget = 2 * time.Second

type Plugin struct {
	setup          []byte
	digest         [sha256.Size]byte
	descriptor     json.RawMessage
	opts           lua.Options
	allowed        map[string]bool
	topics         map[string]pluginwire.Contract
	tools          []pluginwire.ToolDescriptor
	timeouts       map[string]time.Duration
	onReset        func()
	life           context.Context
	revoke         context.CancelFunc
	slot           chan struct{}
	backgroundSlot chan struct{}
	viewSlot       chan struct{}
	toolSlot       chan struct{}
	jobSlot        chan struct{}
	telegramSlot   chan struct{}
}

func Load(ctx context.Context, snapshot packagefs.Snapshot, opts lua.Options, grants []string) (*Plugin, pluginwire.Descriptor, error) {
	var desc pluginwire.Descriptor
	ctx, cancel := context.WithTimeout(ctx, loadBudget)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, desc, err
	}
	if _, ok := snapshot.Files["plugin.lua"]; !ok {
		return nil, desc, errors.New("package is missing plugin.lua")
	}
	// Encode once so later calls cannot see edits to the source files or the snapshot map.
	data, err := json.Marshal(setup{
		Files: snapshot.Files, Name: opts.Name, SourcePath: opts.SourcePath,
		CallStackSize: opts.CallStackSize, RegistryMaxSize: opts.RegistryMaxSize,
		FixtureClock: opts.FixtureClock != nil,
	})
	if err != nil {
		return nil, desc, err
	}
	p := &Plugin{
		setup: data, digest: snapshot.Digest, opts: opts,
		slot: make(chan struct{}, 1), backgroundSlot: make(chan struct{}, 1),
		viewSlot: make(chan struct{}, 1), toolSlot: make(chan struct{}, 1), jobSlot: make(chan struct{}, 1),
		telegramSlot: make(chan struct{}, 1),
	}
	m, err := p.run(ctx, request{Method: "load"})
	if err != nil {
		return nil, desc, err
	}
	if err := m.result(&desc); err != nil {
		return nil, pluginwire.Descriptor{}, err
	}
	if desc.APIVersion != 2 {
		return nil, pluginwire.Descriptor{}, fmt.Errorf("%w: packages require api_version = 2", lua.ErrInvalidDescriptor)
	}
	p.opts.StateVersion = desc.StateVersion
	if opts.MemoryState != nil {
		if err := opts.MemoryState.CheckVersion(desc.StateVersion); err != nil {
			return nil, pluginwire.Descriptor{}, err
		}
	}
	p.descriptor = m.Data
	if len(desc.Topics) > 0 || len(desc.Tools) > 0 {
		// Keep the parent's contracts independent of the descriptor returned to the caller.
		var frozen struct {
			Topics map[string]pluginwire.Contract `json:"topics"`
			Tools  []pluginwire.ToolDescriptor    `json:"tools"`
		}
		if err := m.result(&frozen); err != nil {
			return nil, pluginwire.Descriptor{}, err
		}
		p.topics, p.tools = frozen.Topics, frozen.Tools
	}
	if p.opts.Name == "" {
		p.opts.Name = desc.Name
	}
	p.timeouts = callbackTimeouts(desc)
	p.allowed = make(map[string]bool)
	for _, permission := range desc.Permissions {
		if slices.Contains(grants, permission) {
			p.allowed[permission] = true
		}
	}
	p.life, p.revoke = context.WithCancel(context.Background())
	return p, desc, nil
}

// The child cannot interrupt a host call while it waits for the parent's reply.
// Enforce the callback deadline in the parent too. IDs are unique across kinds.
func callbackTimeouts(desc pluginwire.Descriptor) map[string]time.Duration {
	limits := make(map[string]time.Duration)
	add := func(id, timeout string) {
		if d, err := time.ParseDuration(timeout); err == nil {
			limits[id] = d
		}
	}
	for _, c := range desc.Commands {
		add(c.ID, c.Timeout)
	}
	for _, c := range desc.Hooks {
		add(c.ID, c.Timeout)
	}
	for _, c := range desc.Schedules {
		add(c.ID, c.Timeout)
	}
	for _, c := range desc.Subscriptions {
		add(c.ID, c.Timeout)
	}
	return limits
}

func (p *Plugin) ContentHash() [sha256.Size]byte { return p.digest }

func (p *Plugin) Attach(logger *slog.Logger, onReset func()) {
	p.opts.Logger, p.onReset = logger, onReset
}

func (p *Plugin) SetHost(host pluginwire.Host) { p.opts.Host = host }

// Revoke does not wait for the worker. The registry can retire a generation
// while a host call still needs the registry lock to finish.
func (p *Plugin) Revoke() { p.revoke() }

func (p *Plugin) Close(ctx context.Context) error {
	p.Revoke()
	for _, slot := range []chan struct{}{p.slot, p.backgroundSlot, p.viewSlot, p.toolSlot, p.jobSlot, p.telegramSlot} {
		select {
		case slot <- struct{}{}:
			<-slot
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (p *Plugin) call(ctx context.Context, timeout time.Duration, req request, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(p.life, cancel)
	defer stop()
	slot := p.slot
	view := req.Method == "invoke" && req.Kind == "view"
	switch req.Method {
	case "job":
		slot = p.jobSlot
	case "invoke":
		switch req.Kind {
		case "view":
			slot = p.viewSlot
		case "tool":
			slot = p.toolSlot
		case "subscription", "schedule":
			slot = p.backgroundSlot
		case pluginwire.TelegramRender, pluginwire.TelegramClick:
			slot = p.telegramSlot
		}
	}
	queued := time.Now()
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		observe.From(ctx).Phase(ctx, "worker_queue", time.Since(queued))
		return ctx.Err()
	}
	observe.From(ctx).Phase(ctx, "worker_queue", time.Since(queued))
	if p.life.Err() != nil {
		return fmt.Errorf("plugin is closed: %w", context.Canceled)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if view {
		projection := *p
		projection.opts.Logger = nil
		if p.allowed["state.read"] {
			snapshot, err := p.opts.StateSnapshot(ctx)
			if err != nil {
				return errors.New("cannot read view state")
			}
			projection.opts.MemoryState = snapshot
		}
		p = &projection
	}
	req.Log = req.Method != "job" && !isolatedKind(req.Kind) && p.opts.Logger != nil
	req.Deadline, _ = ctx.Deadline()
	m, err := p.run(ctx, req)
	if (err != nil || m.Reset) && p.onReset != nil {
		p.onReset()
	}
	if err != nil {
		return &pluginwire.CallError{Err: fmt.Errorf("plugin %q %s worker: %w", p.opts.Name, req.Method, err)}
	}
	if m.Refusal != "" {
		if err := ctx.Err(); err != nil {
			return err
		}
		return &pluginwire.CommandRefusal{ID: m.Refusal}
	}
	if err := m.result(out); err != nil {
		return &pluginwire.CallError{Permanent: m.Permanent, RetryAfter: m.RetryAfter, Err: err}
	}
	return nil
}

func (p *Plugin) Action(ctx context.Context, input pluginwire.ActionInput) (pluginwire.ActionResult, error) {
	ctx = pluginwire.WithScope(ctx, pluginwire.Scope{Ticket: input.TicketID})
	var out pluginwire.ActionResult
	if err := pluginwire.CheckBindingSize(input.Bindings); err != nil {
		return out, err
	}
	err := p.call(ctx, time.Minute, request{Method: "action", Action: &input}, &out)
	return out, err
}

func (p *Plugin) Probe(ctx context.Context, input pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
	ctx = pluginwire.WithScope(ctx, pluginwire.Scope{Ticket: input.TicketID})
	var out pluginwire.ProbeResult
	if err := pluginwire.CheckBindingSize(input.Bindings); err != nil {
		return out, err
	}
	err := p.call(ctx, time.Minute, request{Method: "probe", Probe: &input}, &out)
	return out, err
}

func (p *Plugin) Deliver(ctx context.Context, channel pluginwire.Channel, e pluginwire.Event) error {
	return p.call(ctx, 10*time.Second, request{Method: "deliver", Channel: &channel, Delivery: &e}, nil)
}

func (p *Plugin) HandleEvent(ctx context.Context, e event.Event, plugin pluginwire.PluginContext) error {
	return p.call(ctx, 30*time.Second, request{Method: "event", Event: &e, Plugin: &plugin}, nil)
}

func (p *Plugin) Doctor(ctx context.Context, plugin pluginwire.PluginContext) ([]pluginwire.DoctorRow, error) {
	var out []pluginwire.DoctorRow
	err := p.call(ctx, 10*time.Second, request{Method: "doctor", Plugin: &plugin}, &out)
	return out, err
}

func (p *Plugin) JobStep(ctx context.Context, id string, input pluginwire.JobInput) (pluginwire.JobStep, error) {
	if !p.allowed["jobs.run"] {
		return pluginwire.JobStep{}, errDenied
	}
	var step pluginwire.JobStep
	err := p.call(ctx, time.Minute, request{Method: "job", ID: id, Job: &input}, &step)
	if ctx.Err() != nil {
		return pluginwire.JobStep{}, ctx.Err()
	}
	if p.life.Err() != nil {
		return pluginwire.JobStep{}, context.Canceled
	}
	if err != nil {
		return pluginwire.JobStep{}, err
	}
	if err := step.Validate(); err != nil {
		return pluginwire.JobStep{}, err
	}
	return step, nil
}

func (p *Plugin) Invoke(ctx context.Context, kind, id string, input json.RawMessage) (json.RawMessage, error) {
	if kind == "job" {
		return nil, errDenied
	}
	if kind == "tool" {
		return p.invokeTool(ctx, id, input)
	}
	if pluginwire.IsTelegramKind(kind) {
		return p.invokeTelegram(ctx, kind, id, input)
	}
	var out json.RawMessage
	limit := p.timeouts[strings.TrimPrefix(id, p.opts.Name+"/")]
	if limit <= 0 || limit > time.Minute {
		limit = time.Minute
	}
	err := p.call(ctx, limit, request{Method: "invoke", Kind: kind, ID: id, Input: input}, &out)
	return out, err
}
