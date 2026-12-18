package daemon

import (
	"context"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func (d *Daemon) PluginDiagnostics(ctx context.Context) (pluginwire.Diagnostics, error) {
	var out pluginwire.Diagnostics
	if err := ctx.Err(); err != nil {
		return out, err
	}
	r := d.pluginRuntime.Load()
	if r == nil {
		return out, registry.ErrUnavailable
	}
	out.Plugins = r.Diagnostics()
	byName := make(map[string]*pluginwire.PluginDiagnostics, len(out.Plugins))
	for i := range out.Plugins {
		p := &out.Plugins[i]
		byName[p.Name] = p
		p.EventsDropped = d.events.Dropped("plugin:" + p.Name)
	}
	if routes := d.pluginSubscriptions.Load(); routes != nil {
		for id, route := range routes.byID {
			if p := byName[route.name]; p != nil {
				p.EventsDropped += d.events.Dropped("subscription:" + id)
			}
		}
	}
	if d.pluginJournal == nil {
		return out, nil
	}
	rows, err := d.pluginJournal.Snapshot()
	if err != nil {
		return pluginwire.Diagnostics{}, &pluginwire.ResourceError{Code: "unavailable", Message: "plugin delivery journal unavailable"}
	}
	now := time.Now()
	for _, row := range rows {
		name, _, _ := strings.CutLast(row.Subscription, "/")
		p := byName[name]
		if p == nil {
			continue
		}
		switch row.State {
		case "pending":
			p.Pending++
			p.QueueAgeSeconds = max(p.QueueAgeSeconds, now.Sub(row.Event.At).Seconds())
		case "failed":
			p.Failed++
		case "quarantined":
			p.Quarantined++
		}
	}
	return out, nil
}
