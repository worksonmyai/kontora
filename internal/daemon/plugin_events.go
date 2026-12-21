package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type pluginSubscription struct {
	event.Route
	name, generation string
	kind             event.Kind
	topic            string
}

type pluginSubscriptions struct {
	plugins map[string]registry.InteractivePlugin
	byID    map[string]pluginSubscription
	durable []pluginSubscription
}

func (d *Daemon) openPluginJournal(dir string) error {
	board, err := config.DirectoryIdentity(dir)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("%s.events-%x", expandTilde(d.lockPath), sha256.Sum256([]byte(board)))
	j, err := event.OpenJournal(path, dir)
	if err != nil {
		return err
	}
	routes := d.installedSubscriptions()
	identities := make(map[string]string, len(routes.durable))
	for _, s := range routes.durable {
		identities[s.Subscription] = s.Identity
	}
	if err := j.Reconcile(identities); err != nil {
		return err
	}
	d.pluginJournal = j
	d.pluginSubscriptions.Store(routes)
	return nil
}

func (d *Daemon) installedSubscriptions() *pluginSubscriptions {
	routes := &pluginSubscriptions{byID: make(map[string]pluginSubscription), plugins: make(map[string]registry.InteractivePlugin)}
	if r := d.pluginRuntime.Load(); r != nil {
		for _, plugin := range r.Interactive() {
			routes.plugins[plugin.Name] = plugin
			for _, sub := range plugin.Descriptor.Subscriptions {
				id := plugin.Name + "/" + sub.ID
				s := pluginSubscription{
					Subscription: id, Identity: plugin.Identity,
					name: plugin.Name, generation: plugin.Generation, kind: event.Kind(sub.Event), topic: sub.Topic,
				}
				routes.byID[id] = s
				if sub.Durable {
					routes.durable = append(routes.durable, s)
				}
			}
		}
	}
	return routes
}

// Only a subscription that keeps its package identity can own work from the current journal.
// A new runtime gets its generation when the registry installs it.
func (d *Daemon) prepareSubscriptionReload(specs map[string]registry.Spec) (func(commit bool) error, error) {
	if d.pluginJournal == nil {
		return nil, nil
	}
	identities := make(map[string]string)
	for name, spec := range specs {
		if spec.Descriptor.APIVersion != 2 {
			continue
		}
		identity := spec.PackageIdentity()
		for _, sub := range spec.Descriptor.Subscriptions {
			if sub.Durable {
				identities[name+"/"+sub.ID] = identity
			}
		}
	}
	return d.pluginJournal.PrepareReconcile(identities)
}

func acceptsPluginEvent(name string, e event.Event) bool {
	return e.Plugin != name && !slices.Contains(e.TriggerChain, "plugin:"+name) && len(e.TriggerChain) < maxTriggerChainDepth
}

func subscriptionContext(ctx context.Context, name string, e event.Event) context.Context {
	chain := slices.Clone(e.TriggerChain)
	if writer := "plugin:" + e.Plugin; e.Plugin != "" && !slices.Contains(chain, writer) {
		chain = append(chain, writer)
	}
	ctx = context.WithValue(ctx, activeSubscriberKey{}, name)
	return context.WithValue(ctx, botTriggerChainKey{}, append(chain, "plugin:"+name))
}

func pluginEventTrigger(kind, callback string, e event.Event, attempt int) pluginwire.Trigger {
	name, _, _ := strings.CutLast(callback, "/")
	return pluginwire.Trigger{
		Plugin: name, Kind: kind, Callback: callback, EventID: e.ID, Attempt: attempt,
		TicketID: e.TicketID, Workflow: e.Pipeline, ExecutionID: e.ExecutionID,
		NodeID: e.Stage, InvocationID: e.InvocationID, WaitID: e.WaitID,
	}
}

func finishBestEffortEvent(c *observe.Collector, err error) {
	decision := pluginwire.Accepted
	if err != nil {
		c.Outcome(pluginwire.Error)
		decision = pluginwire.Stopped
	} else {
		c.Outcome(pluginwire.OK)
	}
	c.Finish(pluginwire.Resolution{Decision: decision, Policy: "best_effort"})
}

func (d *Daemon) invokeSubscription(ctx context.Context, s pluginSubscription, e event.Event, attempt int) error {
	ctx = subscriptionContext(ctx, s.name, e)
	if s.topic != "" {
		ctx = context.WithValue(ctx, topicSubscriptionKey{}, true)
	}
	_, err := d.pluginRuntime.Load().Invoke(ctx, "subscription", s.Subscription, s.generation, func(_ context.Context, info pluginwire.PluginContext) (json.RawMessage, error) {
		return json.Marshal(struct {
			Plugin  pluginwire.PluginContext `json:"plugin"`
			Event   event.Event              `json:"event"`
			Attempt int                      `json:"attempt"`
		}{info, e, attempt})
	})
	return err
}

func (d *Daemon) bestEffortSubscriptions() []event.Consumer {
	routes := d.pluginSubscriptions.Load()
	if routes == nil {
		return nil
	}
	var consumers []event.Consumer
	for _, s := range routes.byID {
		if slices.Contains(routes.durable, s) {
			continue
		}
		consumers = append(consumers, event.Consumer{
			Name:   "subscription:" + s.Subscription,
			Accept: func(e event.Event) bool { return e.Kind == s.kind && acceptsPluginEvent(s.name, e) },
			Handle: func(ctx context.Context, e event.Event) error {
				ctx, c := d.pluginHistory.Start(ctx, pluginEventTrigger("subscription", s.Subscription, e, 1))
				err := d.invokeSubscription(ctx, s, e, 1)
				finishBestEffortEvent(c, err)
				return err
			},
		})
	}
	return consumers
}

func (s *pluginSubscriptions) deliveries(events []event.Event) []event.Delivery {
	var deliveries []event.Delivery
	for i := range events {
		e := &events[i]
		if e.ID == "" {
			e.ID = rand.Text()
		}
		if e.At.IsZero() {
			e.At = time.Now().UTC()
		}
		for _, sub := range s.durable {
			if sub.topic == "" && sub.kind == e.Kind && acceptsPluginEvent(sub.name, *e) {
				deliveries = append(deliveries, event.Delivery{Route: sub.Route, Event: *e})
			}
		}
	}
	return deliveries
}

func (d *Daemon) replacePluginTicket(t *ticket.Ticket, path string, data []byte, creation bool, attribution ticketWrite, write func() error) ([]event.Event, error) {
	replace := func(raw []byte, deliveries []event.Delivery) error {
		// PublishNew already syncs creations. Plugin edits must reach disk before
		// the request receipt, even when no subscription matches the edit.
		if len(deliveries) == 0 && (creation || attribution.plugin.Name == "") {
			return write()
		}
		published := false
		err := d.pluginJournal.Replace(path, raw, data, deliveries, func() error {
			err := write()
			published = err == nil
			return err
		})
		if published && err != nil {
			d.forgetSelfWrite(path)
			return fmt.Errorf("%w (%s): %w", ticket.ErrPublished, t.ID, err)
		}
		return err
	}
	routes := d.pluginSubscriptions.Load()
	if routes == nil || len(routes.byID) == 0 {
		return nil, replace(nil, nil)
	}
	var before *ticket.Ticket
	var raw []byte
	if !creation {
		var err error
		raw, err = os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if bytes.Equal(raw, data) {
			return nil, replace(raw, nil)
		}
		before, err = ticket.ParseBytes(raw)
		if err != nil {
			return nil, err
		}
	}
	events := ticketMutationEvents(d.config(), before, t, attribution)
	return events, replace(raw, routes.deliveries(events))
}

func (d *Daemon) recordObservedTicket(before, after *ticket.Ticket) []event.Event {
	routes := d.pluginSubscriptions.Load()
	if routes == nil || len(routes.byID) == 0 {
		return nil
	}
	events := ticketMutationEvents(d.config(), before, after, ticketWrite{})
	if err := d.pluginJournal.Record(routes.deliveries(events)); err != nil {
		d.log.Error("recording external ticket observation", "ticket", after.ID, "err", err)
	}
	return events
}

func (d *Daemon) publishPluginObservation(e event.Event) error {
	routes := d.pluginSubscriptions.Load()
	if routes == nil || len(routes.byID) == 0 {
		if e.Kind == event.WorktreeRemoved {
			d.events.Publish(e)
		}
		return nil
	}
	events := []event.Event{e}
	err := d.pluginJournal.Record(routes.deliveries(events))
	d.events.Publish(events[0])
	return err
}

func (d *Daemon) runPluginDeliveries(ctx context.Context) {
	var running sync.WaitGroup
	defer running.Wait()
	j := d.pluginJournal
	slots := make(chan struct{}, 8)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-j.Wake():
		}
		for ctx.Err() == nil && len(slots) < cap(slots) {
			item, ok, err := j.Claim(time.Now().UTC())
			if err != nil {
				d.log.Error("plugin delivery journal stopped; repair storage and restart", "err", err)
				return
			}
			if !ok {
				break
			}
			slots <- struct{}{}
			running.Go(func() {
				defer func() { <-slots }()
				d.deliverPluginEvent(ctx, item)
			})
		}
	}
}

func (d *Daemon) deliverPluginEvent(ctx context.Context, item event.Delivery) {
	s := d.pluginSubscriptions.Load().byID[item.Subscription]
	ctx, c := d.pluginHistory.Start(ctx, pluginEventTrigger("subscription", item.Subscription, item.Event, item.Attempts))
	outcome := event.Outcome{Stale: s.Identity != item.Identity}
	if outcome.Stale {
		c.Outcome(pluginwire.Unavailable)
	} else {
		d.pluginRuntime.Load().RecordDeliveryAttempt(s.name, time.Since(item.Event.At), item.Attempts)
		err := d.invokeSubscription(ctx, s, item.Event, item.Attempts)
		if s.topic != "" {
			// Reload skips active claims. Do not wake or acknowledge for a retired subscriber.
			if lockWithContext(ctx, &d.reloadMu) != nil {
				c.Finish(pluginwire.Resolution{Decision: pluginwire.Canceled, Policy: "durable"})
				return
			}
			defer d.reloadMu.Unlock()
			outcome.Stale = d.pluginSubscriptions.Load().byID[item.Subscription].Identity != item.Identity
			if err == nil && !outcome.Stale && item.WakeMode != "" {
				var hint struct {
					Commit string `json:"commit"`
				}
				if err = jsonv2.Unmarshal(item.Event.Data, &hint); err == nil && hint.Commit != "" {
					err = d.wakePluginWait(ctx, item.WakeMode, hint.Commit)
				}
			}
		}
		if ctx.Err() != nil {
			c.Finish(pluginwire.Resolution{Decision: pluginwire.Canceled, Policy: "durable"})
			return
		}
		if err != nil {
			outcome.Failed = true
			outcome.Stale = d.pluginSubscriptions.Load().byID[item.Subscription].Identity != item.Identity
			if call, ok := errors.AsType[*pluginwire.CallError](err); ok {
				outcome.Permanent, outcome.RetryAfter = call.Permanent, call.RetryAfter
			}
			d.log.Warn("plugin subscription failed", "subscription", item.Subscription, "event_id", item.Event.ID, "attempt", item.Attempts)
		}
	}
	saved, err := d.pluginJournal.FinishAndReport(item, time.Now().UTC(), outcome)
	result := pluginwire.Resolution{Policy: "durable"}
	switch {
	case err != nil:
		d.log.Error("recording plugin delivery result", "err", err)
		result.Decision = pluginwire.SaveFailed
	case saved.State == "acked":
		result.Decision = pluginwire.Acknowledged
	case saved.State == "pending":
		result.Decision, result.RetryAt = pluginwire.Retry, saved.Next
	case saved.State == "failed":
		result.Decision = pluginwire.Exhausted
	case saved.State == "quarantined":
		result.Decision = pluginwire.Quarantined
	}
	c.Finish(result)
}

func (d *Daemon) PluginDeliveries(_ context.Context) ([]pluginwire.DeliveryStatus, error) {
	if d.pluginJournal == nil {
		return nil, registry.ErrUnavailable
	}
	rows, err := d.pluginJournal.Snapshot()
	if err != nil {
		return nil, err
	}
	out := make([]pluginwire.DeliveryStatus, 0, len(rows))
	for _, row := range rows {
		out = append(out, pluginwire.DeliveryStatus{
			Subscription: row.Subscription, Identity: row.Identity, EventID: row.Event.ID, Kind: string(row.Event.Kind),
			State: row.State, Reason: row.Reason, Attempts: row.Attempts, Created: row.Event.At, Next: row.Next,
			ResolvedAt: row.ResolvedAt, Resolution: row.Resolution,
		})
	}
	return out, nil
}

func (d *Daemon) ResolvePluginDelivery(ctx context.Context, subscription, eventID, identity string) error {
	// Reload holds automationMu from preparation through rollback. Never
	// acknowledge a quarantine that rollback can turn back into pending work.
	if err := lockWithContext(ctx, &d.automationMu); err != nil {
		return err
	}
	defer d.automationMu.Unlock()
	if d.pluginJournal == nil {
		return registry.ErrUnavailable
	}
	route := event.Route{Subscription: subscription, Identity: identity}
	cleared := d.completionClearedLocked(route, eventID)
	if err := ctx.Err(); err != nil {
		return err
	}
	err := d.pluginJournal.Resolve(route, eventID, time.Now().UTC(), cleared)
	if errors.Is(err, event.ErrNotResolvable) {
		return &pluginwire.ResourceError{Code: "conflict", Message: err.Error()}
	}
	return err
}

func (d *Daemon) RedeliverPlugin(ctx context.Context, subscription, eventID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	routes := d.pluginSubscriptions.Load()
	if d.pluginJournal == nil || routes == nil {
		return registry.ErrUnavailable
	}
	s := routes.byID[subscription]
	err := d.pluginJournal.Redeliver(s.Route, eventID)
	if errors.Is(err, event.ErrNotRedeliverable) || errors.Is(err, event.ErrDeliveryCapacity) {
		return &pluginwire.ResourceError{Code: "conflict", Message: err.Error()}
	}
	return err
}
