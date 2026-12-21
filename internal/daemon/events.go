package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/hook"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func (d *Daemon) initEvents() {
	d.events = event.New(event.Options{
		Log: d.log,
		OnResult: func(consumer, result string, count int64) {
			ctx := context.Background()
			d.metrics.LifecycleEvents(ctx, consumer, result, count)
			if result == "dropped" {
				if name, ok := strings.CutPrefix(consumer, "plugin:"); ok {
					d.metrics.PluginEventsDropped(ctx, name, count)
				} else if id, ok := strings.CutPrefix(consumer, "subscription:"); ok {
					name, _, _ := strings.CutLast(id, "/")
					d.metrics.PluginEventsDropped(ctx, name, count)
				}
			}
		},
	})
}

func (d *Daemon) applyEventConsumers(cfg *config.Config) {
	consumers := []event.Consumer{d.lifecycleHookConsumer(cfg), d.automationEventConsumer()}
	consumers = append(consumers, d.bestEffortSubscriptions()...)
	if plugins := d.plugins(); plugins != nil {
		for _, plugin := range plugins.List() {
			if len(plugin.Events) == 0 {
				continue
			}
			handle := func(ctx context.Context, e event.Event) error { return plugins.HandleEvent(ctx, plugin.Name, e) }
			if live, ok := plugins.(*registry.Registry); ok {
				handle = live.PrepareEventHandler(plugin.Name)
			}
			consumers = append(consumers, event.Consumer{
				Name: "plugin:" + plugin.Name,
				Accept: func(e event.Event) bool {
					return acceptsPluginEvent(plugin.Name, e) && slices.Contains(plugin.Events, string(e.Kind))
				},
				Handle: func(ctx context.Context, e event.Event) error {
					trigger := pluginEventTrigger("event", plugin.Name+"/"+string(e.Kind), e, 1)
					ctx, c := d.pluginHistory.Start(ctx, trigger)
					err := handle(subscriptionContext(ctx, plugin.Name, e), e)
					finishBestEffortEvent(c, err)
					return err
				},
			})
		}
	}
	d.events.SetConsumers(consumers)
}

type automationEventRoutes struct {
	ordered []automation.EventDefinition
	byID    map[string]uint64
}

func (d *Daemon) refreshAutomationEventRoutesLocked() error {
	rows, err := d.automationStore.EventDefinitions()
	if err != nil {
		return err
	}
	routes := &automationEventRoutes{ordered: rows, byID: make(map[string]uint64, len(rows))}
	for _, row := range rows {
		routes.byID[row.ID] = row.Revision
	}
	d.automationEventRoutes.Store(routes)
	return nil
}

func (d *Daemon) automationEventConsumer() event.Consumer {
	return event.Consumer{Name: "automations", Prepare: func(e event.Event) func(context.Context, event.Event) error {
		routes := d.automationEventRoutes.Load()
		if routes == nil {
			return nil
		}
		var matches []automation.EventDefinition
		for _, row := range routes.ordered {
			if slices.Contains(e.TriggerChain, row.ID) {
				continue
			}
			if slices.ContainsFunc(row.On, func(t automation.Trigger) bool {
				return t.Event == string(e.Kind) && (t.Project == "" || t.Project == e.Project) &&
					(len(t.From) == 0 || slices.Contains(t.From, e.From)) && (len(t.To) == 0 || slices.Contains(t.To, e.To))
			}) {
				matches = append(matches, row)
			}
		}
		if len(matches) == 0 {
			return nil
		}
		return func(ctx context.Context, e event.Event) error { return d.triggerAutomations(ctx, e, matches) }
	}}
}

func (d *Daemon) triggerAutomations(ctx context.Context, e event.Event, matches []automation.EventDefinition) error {
	input, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := lockWithContext(ctx, &d.automationMu); err != nil {
		return err
	}
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return err
	}
	routes := d.automationEventRoutes.Load()
	var failures error
	for _, row := range matches {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A queued event cannot cross a pause, deletion or reconfiguration.
		if routes == nil || routes.byID[row.ID] != row.Revision || slices.Contains(e.TriggerChain, row.ID) {
			continue
		}
		if _, err := d.acceptChainedAutomationLocked(row.ID, "event", "event:"+e.ID, "", time.Time{}, time.Time{}, time.Now(), input, e.TriggerChain); err != nil {
			failures = errors.Join(failures, fmt.Errorf("automation %s: %w", row.Key, err))
		} else {
			d.automationChanged()
		}
	}
	return failures
}

func ticketLifecycleEvent(cfg *config.Config, t *ticket.Ticket, repoPath string) event.Event {
	project, _, _ := cfg.ProjectFor(repoPath)
	e := event.Event{
		TicketID: t.ID, Title: t.Title(), Project: project, RepoPath: repoPath,
		Pipeline: t.Pipeline, Stage: t.Stage, Branch: t.Branch,
	}
	if t.GraphState != nil && t.GraphState.Wait != nil {
		e.Worktree = t.GraphState.Wait.Worktree
	}
	return e
}

func (d *Daemon) lifecycleHookConsumer(cfg *config.Config) event.Consumer {
	return event.Consumer{
		Name: "hooks",
		Accept: func(e event.Event) bool {
			if e.Kind != event.TicketCreated && e.Kind != event.StatusChanged && e.Kind != event.WorktreeRemoved {
				return false
			}
			kind := string(e.Kind)
			if len(cfg.Hooks[kind]) > 0 {
				return true
			}
			_, project, ok := cfg.ProjectFor(e.RepoPath)
			return ok && len(project.Hooks[kind]) > 0
		},
		Handle: func(ctx context.Context, e event.Event) error {
			kind := string(e.Kind)
			hooks := cfg.HooksFor(e.RepoPath, kind)
			specs := make([]hook.Spec, len(hooks))
			for i, h := range hooks {
				specs[i] = hook.Spec{Name: h.Name, Run: h.Run, Timeout: h.TimeoutOrDefault()}
			}
			ticketsDir := expandTilde(cfg.TicketsDir)
			project, _, _ := cfg.ProjectFor(e.RepoPath)
			hc := hook.Context{
				Event: kind, From: e.From, To: e.To,
				TicketID: e.TicketID, TicketFile: filepath.Join(ticketsDir, e.TicketID+".md"),
				Dir: cmp.Or(e.RepoPath, ticketsDir), RepoPath: e.RepoPath, Worktree: e.Worktree,
				Branch: e.Branch, Stage: e.Stage, Project: project,
			}
			out, closeOut := openHookLog(cfg, d.ticketLog(e.TicketID), e.TicketID)
			defer closeOut()
			var warnings error
			err := hook.Run(ctx, specs, hc, out, func(_ string, err error) {
				warnings = errors.Join(warnings, err)
			})
			return errors.Join(warnings, err)
		},
	}
}

func (d *Daemon) removeTicketWorktree(cfg *config.Config, t *ticket.Ticket, repoPath string, checkout worktree.Checkout) (bool, error) {
	if t.HasCheckoutInput() && checkout.Path != d.pullRequestCheckoutPath(filepath.Base(repoPath), t.ID) {
		return false, fmt.Errorf("%w: recorded pull request or branch checkout is outside the ticket worktree", worktree.ErrRecoveryRequired)
	}
	removed, err := d.worktrees.TryRemoveCheckout(repoPath, checkout)
	if removed {
		e := ticketLifecycleEvent(cfg, t, repoPath)
		e.Kind, e.Worktree, e.Branch = event.WorktreeRemoved, checkout.Path, checkout.Branch
		e.TriggerChain = t.RunTriggerChain()
		if recordErr := d.publishPluginObservation(e); recordErr != nil {
			d.log.Error("recording worktree removal", "err", recordErr)
		}
	}
	return removed, err
}
