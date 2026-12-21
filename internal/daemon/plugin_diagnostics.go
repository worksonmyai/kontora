package daemon

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func (d *Daemon) PluginHistory(ctx context.Context, q pluginwire.HistoryQuery) (pluginwire.History, error) {
	if err := ctx.Err(); err != nil {
		return pluginwire.History{}, err
	}
	return d.pluginHistory.History(q)
}

func (d *Daemon) PluginTrace(ctx context.Context, id string) (pluginwire.Trace, error) {
	if err := ctx.Err(); err != nil {
		return pluginwire.Trace{}, err
	}
	return d.pluginHistory.Trace(id)
}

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
	drops := make(map[string][]pluginwire.QueueDrop)
	stats := d.pluginEventStatsWithDrops(drops)
	byName := make(map[string]*pluginwire.PluginDiagnostics, len(out.Plugins))
	for i := range out.Plugins {
		p := &out.Plugins[i]
		byName[p.Name] = p
		p.EventsDropped = stats[p.Name].Dropped
		setPluginQueueDrops(p, drops[p.Name])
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

func setPluginQueueDrops(p *pluginwire.PluginDiagnostics, drops []pluginwire.QueueDrop) {
	if len(drops) == 0 {
		return
	}
	active := map[string]bool{"plugin:" + p.Name: len(p.Events) > 0}
	for _, sub := range p.Subscriptions {
		active["subscription:"+sub.ID] = !sub.Durable
	}
	for i := range drops {
		drops[i].Historical = !active[drops[i].Queue]
	}
	slices.SortFunc(drops, func(a, b pluginwire.QueueDrop) int { return strings.Compare(a.Queue, b.Queue) })
	p.QueueDrops = drops
}
