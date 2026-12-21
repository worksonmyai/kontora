package registry

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// Descriptors are immutable. Consumers must copy slices before qualifying IDs.
type InteractivePlugin struct {
	Name, Generation string
	// Identity binds durable routes across restarts. Generation pins a live call.
	Identity   string
	Descriptor pluginwire.Descriptor
	Grants     []string
}

func (s Spec) PackageIdentity() string {
	path := s.ConfiguredPath
	if path == "" {
		path = s.Path
	}
	grants := slices.Clone(s.Grants)
	slices.Sort(grants)
	// The config loader already normalizes settings to deterministic JSON.
	data, _ := json.Marshal(struct {
		Name, Version, Path string
		Source, Settings    [sha256.Size]byte
		Grants              []string                  `json:",omitempty"`
		Providers           pluginwire.ProviderPolicy `json:",omitzero"`
	}{s.Descriptor.Name, s.Descriptor.Version, path, s.Runtime.ContentHash(), sha256.Sum256(s.With), grants, s.Providers})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (r *Registry) Interactive() []InteractivePlugin {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.interactiveLocked(slices.Sorted(maps.Keys(r.entries)))
}

// InteractiveCatalog reads commands and active package versions under the same lock.
// The package list also includes plugins that use API 1.
func (r *Registry) InteractiveCatalog() ([]InteractivePlugin, []pluginwire.PeerPackage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := slices.Sorted(maps.Keys(r.entries))
	packages := make([]pluginwire.PeerPackage, 0, len(names))
	for _, name := range names {
		packages = append(packages, pluginwire.PeerPackage{
			Name: name, Version: r.entries[name].identity.Version, Status: cmp.Or(r.failures[name].State, "loaded"),
		})
	}
	return r.interactiveLocked(names), packages
}

func (r *Registry) interactiveLocked(names []string) []InteractivePlugin {
	out := make([]InteractivePlugin, 0, len(names))
	for _, name := range names {
		e := r.entries[name]
		if e.Descriptor.APIVersion != 2 {
			continue
		}
		p := InteractivePlugin{Name: name, Generation: e.identity.InstallID, Identity: e.packageID, Descriptor: e.Descriptor}
		p.Grants = e.effectiveGrants()
		out = append(out, p)
	}
	return out
}

func (r *Registry) Invoke(ctx context.Context, kind, id, generation string, prepare func(context.Context, pluginwire.PluginContext) (json.RawMessage, error)) (json.RawMessage, error) {
	queued := time.Now()
	name, _ := splitPluginType(id)
	r.mu.Lock()
	expected := r.entries[name]
	r.mu.Unlock()
	// Only InvokeTool accepts a tool call. It checks the snapshot and arguments before dispatch.
	if kind == "tool" || expected == nil || expected.identity.InstallID != generation || expected.Descriptor.APIVersion != 2 {
		observeRejected(ctx, expected, generation, "registry_queue", queued)
		return nil, ErrUnavailable
	}
	return callQueued(ctx, r, queued, name, kind, nil, expected, func(ctx context.Context, e *entry, info pluginwire.PluginContext) (json.RawMessage, error) {
		input, err := prepare(ctx, info)
		if err != nil {
			return nil, err
		}
		if e.life.Err() != nil {
			return nil, context.Canceled
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return e.Runtime.Invoke(ctx, kind, id, input)
	})
}

func observeRejected(ctx context.Context, e *entry, generation, phase string, queued time.Time) {
	c := observe.From(ctx)
	c.Phase(ctx, phase, time.Since(queued))
	var version string
	if e != nil && e.identity.InstallID == generation {
		version = e.identity.Version
	}
	c.Runtime(generation, version)
	c.Outcome(pluginwire.Unavailable)
}

// A projection runs in its own worker. It cannot take a workflow's callback slot.
func (r *Registry) Project(ctx context.Context, id, generation string, input json.RawMessage) (out json.RawMessage, err error) {
	queued := time.Now()
	name, local := splitPluginType(id)
	r.mu.Lock()
	e := r.entries[name]
	if r.ctx.Err() != nil || e == nil || e.identity.InstallID != generation || e.Descriptor.APIVersion != 2 || !slices.ContainsFunc(e.Descriptor.Views, func(v pluginwire.ViewDescriptor) bool { return v.ID == local }) {
		r.mu.Unlock()
		observeRejected(ctx, e, generation, "projection_queue", queued)
		return nil, ErrUnavailable
	}
	r.drain.Add(1)
	e.running++
	r.mu.Unlock()
	defer r.drain.Done()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.releaseLocked(e)
		if r.entries[name] != e {
			out, err = nil, ErrUnavailable
		}
	}()
	c := observe.From(ctx)
	c.Phase(ctx, "projection_queue", time.Since(queued))
	c.Runtime(e.identity.InstallID, e.identity.Version)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	stop := context.AfterFunc(e.life, cancel)
	defer stop()
	start := time.Now()
	var attempted bool
	ctx = e.trackHandlerEntry(ctx, c, start, &attempted)
	out, err = e.Runtime.Invoke(ctx, "view", id, input)
	// Cleanup can discard a successful projection. Record what the runtime returned.
	elapsed := time.Since(start)
	outcome := callOutcome(e.counts, "view", attempted, err)
	r.metrics.PluginCall(ctx, name, "view", outcome, time.Since(start))
	observeOutcome(c, outcome, err)
	c.Phase(ctx, "execution", elapsed)
	return out, err
}
