package daemon

import (
	"github.com/worksonmyai/kontora/internal/ticket"
)

// daemonRuntime implements app.RuntimeHooks for daemon-mode operation.
type daemonRuntime struct {
	d *Daemon
}

func (r *daemonRuntime) Enqueue(t *ticket.Ticket) {
	if t == nil || !t.Kontora {
		return
	}
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	if current, ok := r.d.tickets[t.ID]; ok {
		if state := current.ticket.GraphState; state != nil && state.Wait != nil {
			r.d.signalWorkflowWait()
			if state.Wait.Disarmed || state.Wait.Phase != "ready" || !state.Continuation {
				return
			}
		}
		if current.ticket.Status == ticket.StatusTodo {
			r.d.enqueue(current.ticket)
		}
	}
}

func (r *daemonRuntime) Cancel(ticketID string) {
	r.d.mu.Lock()
	cancel := r.d.ticketCancellationLocked(ticketID)
	r.d.mu.Unlock()
	cancel()
	r.d.signalWorkflowWait()
}

func (d *Daemon) ticketCancellationLocked(id string) func() {
	run := d.running[id]
	var plugin, probe func()
	if p := d.workflowPluginPolls[id]; p != nil {
		plugin = p.cancel
	}
	if p := d.workflowProbes[id]; p != nil {
		probe = p.cancel
	}
	return func() {
		for _, cancel := range [...]func(){run, plugin, probe} {
			if cancel != nil {
				cancel()
			}
		}
	}
}

func (r *daemonRuntime) ReconcileDependencies(ticketID string) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	r.d.reconcileDependenciesLocked(ticketID)
}

func (r *daemonRuntime) BroadcastUpdated(ticketID string) {
	r.d.signalWorkflowWait()
	r.d.broadcastTicketUpdateLocking(ticketID)
}

func (r *daemonRuntime) BroadcastDeleted(ticketID string) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	ts, ok := r.d.tickets[ticketID]
	if ok {
		r.d.broadcastTicketDeleted(ts)
	}
}
