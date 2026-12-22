package daemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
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
	specs := pluginSpecs(cfg, plugins)
	r.Replace(specs)
	// Damaged plugin data must not stop the board. Calls to the collection fail
	// with the same message until the operator repairs it.
	if err := d.checkRecordSnapshots(specs); err != nil {
		d.log.Error("plugin records unavailable", "err", err)
	}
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
	return d.pluginEventStatsWithDrops(nil)
}

func (d *Daemon) pluginEventStatsWithDrops(drops map[string][]pluginwire.QueueDrop) map[string]event.QueueStats {
	byPlugin := make(map[string]event.QueueStats)
	for consumer, queue := range d.events.QueueStatsSnapshot() {
		kind, name, ok := strings.Cut(consumer, ":")
		if !ok {
			continue
		}
		if kind == "subscription" {
			name, _, ok = strings.CutLast(name, "/")
			if !ok {
				continue
			}
		} else if kind != "plugin" {
			continue
		}
		stats := byPlugin[name]
		if kind == "plugin" {
			// Only the shared on queue supplies last_event_queue_delay_ms.
			stats.LastQueueDelay, stats.HasQueueDelay = queue.LastQueueDelay, queue.HasQueueDelay
		}
		stats.Dropped += queue.Dropped
		byPlugin[name] = stats
		if drops != nil && queue.Dropped > 0 {
			drops[name] = append(drops[name], pluginwire.QueueDrop{Queue: consumer, Dropped: queue.Dropped})
		}
	}
	return byPlugin
}

func pluginSpecs(cfg *config.Config, plugins configload.Plugins) map[string]registry.Spec {
	specs := make(map[string]registry.Spec, len(plugins))
	for name, plugin := range plugins {
		specs[name] = plugin.Spec(cfg.Plugins[name])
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
