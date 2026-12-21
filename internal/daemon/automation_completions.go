package daemon

import (
	"errors"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/event"
)

// One admission can also end older runs. Keep best-effort events local to the
// transaction and save only the durable routes with the terminal runs.
type automationCompletions struct {
	daemon *Daemon
	events []event.Event
}

func (c *automationCompletions) prepare(run automation.Run) []event.Delivery {
	d := c.daemon
	routes := d.pluginSubscriptions.Load()
	if routes == nil || len(routes.byID) == 0 {
		return nil
	}
	c.events = append(c.events, d.automationObservation(event.AutomationCompleted, run))
	return routes.deliveries(c.events[len(c.events)-1:])
}

func (c *automationCompletions) publish() {
	if len(c.events) == 0 {
		return
	}
	d := c.daemon
	if d.pluginJournal != nil {
		if err := d.automationStore.FlushCompletions(d.pluginJournal.Record); err != nil {
			d.log.Error("recording automation completions", "err", err)
		}
	}
	for _, e := range c.events {
		d.events.Publish(e)
	}
}

// Hold automationMu through Resolve so another resolution or reload cannot
// replace the quarantine while we check the store.
func (d *Daemon) completionClearedLocked(route event.Route, eventID string) bool {
	e, ok := d.pluginJournal.QuarantinedEvent(route, eventID)
	if !ok || e.Kind != event.AutomationCompleted || d.automationAvailableLocked() != nil {
		return false
	}
	cleared, err := d.automationStore.CompletionCleared(e)
	return err == nil && cleared
}

func (d *Daemon) recoverAutomationCompletions() error {
	j := d.pluginJournal
	if j == nil {
		return nil
	}
	// The journal commits all routes for an event together. A crash before
	// clearing the snapshot can leave the same event in both stores.
	var recorded map[string]bool
	err := d.automationStore.FlushCompletions(func(deliveries []event.Delivery) error {
		if recorded == nil {
			rows, err := j.Snapshot()
			if err != nil {
				return err
			}
			recorded = make(map[string]bool, len(rows))
			for _, row := range rows {
				recorded[row.Event.ID] = true
			}
		}
		if recorded[deliveries[0].Event.ID] {
			return nil
		}
		return j.Record(deliveries)
	})
	if recorded == nil {
		return err
	}
	// The journal opened before the automation store. Check the restored
	// routes too, so a replacement plugin cannot inherit pending work.
	identities := make(map[string]string)
	if routes := d.pluginSubscriptions.Load(); routes != nil {
		for _, sub := range routes.durable {
			identities[sub.Subscription] = sub.Identity
		}
	}
	return errors.Join(err, j.Reconcile(identities))
}
