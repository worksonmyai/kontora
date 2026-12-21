package daemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
)

func WithPluginRegistry(plugins registry.Caller) Option {
	return func(d *Daemon) { d.pluginOverride = plugins }
}

func (d *Daemon) plugins() registry.Caller {
	if d.pluginOverride != nil {
		return d.pluginOverride
	}
	if r := d.pluginRuntime.Load(); r != nil {
		return r
	}
	return nil
}

func (d *Daemon) startPlugins(ctx context.Context, cfg *config.Config, plugins configload.Plugins) (func(), error) {
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()
	d.reloadCtx = ctx
	if d.pluginOverride != nil {
		d.scriptPaths = scriptPaths(plugins)
		plugins.Close()
		return func() {}, nil
	}
	for name := range cfg.Plugins {
		if _, ok := plugins[name]; !ok {
			return nil, fmt.Errorf("plugin %q: no runtime from the startup config load", name)
		}
	}
	r := registry.New(ctx, d.instanceName, d.version, expandTilde(cfg.LogsDir), d.log, d.metrics)
	r.SetHostFactory(d.pluginHost)
	r.SetEventStats(d.pluginEventStats)
	d.scriptPaths = scriptPaths(plugins)
	r.Replace(pluginSpecs(cfg, plugins))
	d.pluginRuntime.Store(r)
	closeRegistry := sync.OnceFunc(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.Close(ctx); err != nil {
			d.log.Warn("plugin registry did not close", "err", err)
		}
	})
	stop := context.AfterFunc(ctx, closeRegistry)
	return func() {
		stop()
		closeRegistry()
	}, nil
}

func (d *Daemon) pluginEventStats() map[string]event.QueueStats {
	byPlugin := make(map[string]event.QueueStats)
	for consumer, queue := range d.events.QueueStatsSnapshot() {
		kind, name, ok := strings.Cut(consumer, ":")
		if !ok {
			continue
		}
		switch kind {
		case "plugin":
			// Only the shared on queue supplies last_event_queue_delay_ms.
			queue.Dropped += byPlugin[name].Dropped
			byPlugin[name] = queue
		case "subscription":
			plugin, _, ok := strings.CutLast(name, "/")
			if !ok {
				continue
			}
			stats := byPlugin[plugin]
			stats.Dropped += queue.Dropped
			byPlugin[plugin] = stats
		}
	}
	return byPlugin
}

func pluginSpecs(cfg *config.Config, plugins configload.Plugins) map[string]registry.Spec {
	specs := make(map[string]registry.Spec, len(plugins))
	for name, plugin := range plugins {
		entry := cfg.Plugins[name]
		specs[name] = registry.Spec{
			Path: plugin.Path, ConfiguredPath: entry.SourcePath(), With: entry.With,
			Grants:     slices.Clone(entry.Grants),
			Descriptor: plugin.Descriptor, Runtime: plugin.Runtime,
		}
	}
	return specs
}

func scriptPaths(plugins configload.Plugins) []string {
	paths := make([]string, 0, len(plugins))
	for _, plugin := range plugins {
		if plugin.Path != "" {
			paths = append(paths, plugin.Path)
		}
	}
	return paths
}

type scriptSnapshot struct {
	path      string
	hash      [sha256.Size]byte
	isPackage bool
}

func (s scriptSnapshot) changed(ctx context.Context) bool {
	if !s.isPackage {
		return configload.ScriptChanged(ctx, s.path, s.hash)
	}
	snapshot, err := packagefs.Load(s.path)
	return err != nil || snapshot.Digest != s.hash
}

func scriptSnapshots(plugins configload.Plugins) []scriptSnapshot {
	snapshots := make([]scriptSnapshot, 0, len(plugins))
	for _, plugin := range plugins {
		if plugin.Path != "" {
			snapshots = append(snapshots, scriptSnapshot{
				path: plugin.Path, hash: plugin.Runtime.ContentHash(), isPackage: plugin.Descriptor.APIVersion == 2,
			})
		}
	}
	return snapshots
}
