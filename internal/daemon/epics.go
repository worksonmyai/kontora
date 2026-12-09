package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
)

// Epic activation publishes under the same board mutation lock. Read the
// bound child and its parent from disk, not from the pre-hook scope or cache.
func (d *Daemon) withExitCodeLaunchScope(ctx context.Context, t *ticket.Ticket, path string, rec *executionRecord, release func() error) error {
	return d.withTicketMutationScope(ctx, notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(t.ID)
		if err != nil {
			return err
		}
		child := st.Ticket
		if st.FilePath != path || child.InvocationID != rec.Invocation.ID || !d.executionMatchesLocked(ctx, t, child) {
			return errExecutionChanged
		}
		if rec.EpicID != "" || child.IsAgentEpic() {
			return errEpicExitCodeCompletion
		}
		if child.Parent != "" {
			parent, err := repo.Get(child.Parent)
			switch {
			case errors.Is(err, app.ErrNotFound): // A missing parent has no supervision authority.
			case err != nil:
				return fmt.Errorf("read supervision scope: %w", err)
			case parent.Ticket.IsAgentEpic():
				return errEpicExitCodeCompletion
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return release()
	})
}

// epicPromptContext supplies descriptive context for children of any epic,
// including passive epics. It must not grant supervised implementation authority;
// that belongs to supervisedInstructions, bound from the invocation's scope.
func (d *Daemon) epicPromptContext(parentID string) string {
	if parentID == "" {
		return ""
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	parent, ok := d.tickets[parentID]
	if !ok || parent.ticket.Kind != ticket.KindEpic {
		return ""
	}
	return fmt.Sprintf(`

## Epic context
This ticket is part of an epic.
- Epic ID: %s
- Epic title: %s

Before starting work, read the epic brief with:
  kontora view --body -- %s

Keep your work scoped to this child ticket; the epic provides shared context.`,
		parentID, parent.ticket.Title(), shellQuote(parentID))
}

// ticketIndexLocked snapshots the tracked tickets as a dependency index. Must
// be called with d.mu held.
func (d *Daemon) ticketIndexLocked() map[string]*ticket.Ticket {
	index := make(map[string]*ticket.Ticket, len(d.tickets))
	for id, ts := range d.tickets {
		index[id] = ts.ticket
	}
	return index
}

type epicPluginChange struct {
	writer       string
	beforeChild  *ticket.Ticket
	triggerChain []string
}

// rederiveParentEpicLocked recomputes the epic a ticket belongs to, if it
// belongs to one. It walks exactly one level: epics do not nest, so a parent
// that is itself parented is a hand-edited file and is left alone. Must be
// called with d.mu held.
func (d *Daemon) rederiveParentEpicLocked(t *ticket.Ticket, change epicPluginChange) {
	if t == nil || t.Parent == "" || t.Kind == ticket.KindEpic {
		return
	}
	parent, ok := d.tickets[t.Parent]
	if !ok || parent.ticket.Kind != ticket.KindEpic {
		return
	}
	d.rederiveEpicLocked(t.Parent, t.ID, change)
}

// rederiveEpicMoveLocked recomputes the current parent from t and the former
// parent from prev if it differs. Call with d.mu held after updating the cache.
func (d *Daemon) rederiveEpicMoveLocked(prev, t *ticket.Ticket, change epicPluginChange) {
	if t == nil || t.Kind == ticket.KindEpic {
		return
	}
	d.rederiveParentEpicLocked(t, change)
	if prev == nil || prev.Parent == "" || prev.Parent == t.Parent {
		return
	}
	d.rederiveEpicLocked(prev.Parent, "", epicPluginChange{triggerChain: change.triggerChain})
}

// rederiveEpicLocked recomputes a passive epic's status from its children and writes
// it back. lastChild names the child whose change triggered the pass, for the
// note an epic that closes itself carries; it may be empty. Must be called with
// d.mu held.
func (d *Daemon) rederiveEpicLocked(epicID, lastChild string, change epicPluginChange) {
	ts, ok := d.tickets[epicID]
	if !ok {
		return
	}
	log := d.ticketLog(epicID)

	// The file is what a pickup and every other reader act on, and the watcher
	// is debounced, so the derivation is run against a fresh read rather than
	// the cached copy.
	t2, err := ticket.ParseFile(ts.filePath)
	if err != nil {
		log.Error("epic derivation: re-reading the epic failed", "err", err)
		return
	}
	if !t2.IsPassiveEpic() {
		// Leave agent epic status changes for the epic's own watcher event;
		// adopting them here can hide a transition that needs to be enqueued.
		return
	}
	// Archived is terminal for an epic as it is for anything else. The archive
	// stamps say which status it was filed away from, and a derivation on top
	// of them would put it back on the board carrying stamps that contradict
	// the status it now has.
	if t2.Status == ticket.StatusArchived {
		d.setTicketState(epicID, t2, ts.filePath)
		return
	}

	index := d.ticketIndexLocked()
	index[epicID] = t2
	derived := ticket.DeriveEpicStatus(index, epicID)
	if derived == t2.Status {
		// Adopt the fresh read anyway, so the next pass does not ask the same
		// question of a stale copy.
		d.setTicketState(epicID, t2, ts.filePath)
		return
	}

	write := ticketWrite{triggerChain: change.triggerChain}
	if change.writer != "" {
		// With no lastChild, the plugin created the passive epic itself.
		if lastChild != "" {
			if change.beforeChild == nil {
				delete(index, lastChild)
			} else {
				index[lastChild] = change.beforeChild
			}
		}
		if lastChild == "" || ticket.DeriveEpicStatus(index, epicID) != derived {
			write.plugin = event.PluginWrite{Name: change.writer, Kind: event.StatusChanged}
		}
	}

	if err := t2.SetField("status", string(derived)); err != nil {
		log.Error("epic derivation: setting status failed", "err", err)
		return
	}
	if derived == ticket.StatusDone && lastChild != "" {
		if _, err := t2.AddNote(ticket.AddNoteOptions{
			Text:   "closed itself when " + lastChild + " landed",
			Author: ticket.SystemAuthor,
			At:     time.Now(),
		}); err != nil {
			log.Error("epic derivation: writing the lifecycle note failed", "err", err)
		}
	}
	// OriginDerived seeds the remembered status without sending: the change a
	// person asked to hear about is the child's, and that one sent on its own.
	if err := d.writeAttributedTicketLocked(t2, ts.filePath, notify.OriginDerived, write); err != nil {
		log.Error("epic derivation: write failed", "err", err)
		return
	}
	log.Info("epic status derived", "from", string(ts.ticket.Status), "to", string(derived))
	d.setTicketState(epicID, t2, ts.filePath)
	d.broadcastTicketUpdate(epicID)
}

// rederiveAllEpicsLocked runs the derivation over every tracked epic. The
// startup scan needs it because an epic is read before the children it derives
// from. Must be called with d.mu held.
func (d *Daemon) rederiveAllEpicsLocked() {
	var ids []string
	for id, ts := range d.tickets {
		if ts.ticket.Kind == ticket.KindEpic {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		d.rederiveEpicLocked(id, "", epicPluginChange{})
	}
}
