package daemon

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func (d *Daemon) ticketLaunchEvent(ctx context.Context, cfg *config.Config, t *ticket.Ticket, kind event.Kind, path string) event.Event {
	e := ticketLifecycleEvent(cfg, t, expandTilde(t.Path))
	e.Kind, e.Worktree, e.Status = kind, path, string(t.Status)
	// Avoid encoding the ticket a second time on boards without subscribers.
	if routes := d.pluginSubscriptions.Load(); routes != nil && len(routes.byID) != 0 {
		e.Revision = pluginTicketRevision(t)
	}
	e.Stage = cmp.Or(t.Stage, simpleStageName)
	e.RunID, e.InvocationID = strconv.Itoa(stageRunIndex(t, e.Stage)), t.InvocationID
	if state := t.GraphState; state != nil {
		e.ExecutionID, e.VisitID, e.WorkflowRevision = state.ExecutionID, state.VisitID, state.Revision
	}
	e.TriggerChain = slices.Clone(botTriggerChain(ctx))
	e.Plugin = pluginWriter(ctx)
	e.ViaPlugin = e.Plugin != ""
	return e
}

// A created window may still fail the payload gate. Wait for the runner's
// ready signal, and count a refused resume and its fresh fallback as one stage.
func (d *Daemon) bindStageStart(ctx context.Context, cfg *config.Config, t *ticket.Ticket, p *RunnerParams) {
	e := d.ticketLaunchEvent(ctx, cfg, t, event.StageStarted, p.Dir)
	once := new(sync.Once)
	if claim := executionFrom(ctx); claim != nil {
		once = &claim.stageStarted
	}
	ready := p.OnReady
	p.OnReady = func() {
		once.Do(func() { d.publishLaunchObservation(e) })
		if ready != nil {
			ready()
		}
	}
}

func (d *Daemon) publishAutomationObservation(kind event.Kind, run automation.Run) {
	d.publishLaunchObservation(d.automationObservation(kind, run))
}

func (d *Daemon) automationObservation(kind event.Kind, run automation.Run) event.Event {
	project, _, _ := d.config().ProjectFor(run.Spec.Path)
	var writer string
	if kind == event.AutomationCompleted {
		// StopReason is set by the daemon. Result can be supplied by an agent.
		if name, ok := strings.CutPrefix(run.StopReason, "stopped by plugin:"); ok {
			writer = name
		}
	}
	return event.Event{
		Plugin: writer, ViaPlugin: writer != "",
		Kind: kind, AutomationID: run.AutomationID, RunID: strconv.FormatUint(run.N, 10), InvocationID: run.InvocationID,
		Project: project, RepoPath: expandTilde(run.Spec.Path), Worktree: run.Worktree, Branch: run.Branch,
		Revision: strconv.FormatUint(run.Revision, 10), Status: cmp.Or(run.Outcome, run.Phase), RunOutcome: run.Outcome, At: run.CompletedAt.UTC(),
		TriggerChain: append(slices.Clone(run.TriggerChain), run.AutomationID),
	}
}

// These are observations of effects that already happened. A journal error
// must not cause another launch or undo the saved outcome.
func (d *Daemon) publishLaunchObservation(e event.Event) {
	if err := d.publishPluginObservation(e); err != nil {
		d.log.Error("recording plugin observation", "event", e.Kind, "ticket", e.TicketID, "automation", e.AutomationID, "run", e.RunID, "err", err)
	}
}
