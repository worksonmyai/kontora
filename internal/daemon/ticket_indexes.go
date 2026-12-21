package daemon

import (
	"slices"

	"github.com/worksonmyai/kontora/internal/ticket"
)

// ticketIndexes describes accepted primary state and is guarded by d.mu.
// Reverse edges belong to the referring ticket, even if the target is missing.
// The outgoing snapshot does not alias ticket fields: recovery may overwrite a
// cached ticket in place before publishing it again.
type ticketIndexes struct {
	dependents, children map[string]map[string]struct{}
	outgoing             map[string]ticketEdges
	archived             map[string]*ticketState
	nonarchived          map[string]boardEntry
	reviewCount          int
}

type ticketEdges struct {
	deps   []string
	parent string
}

// installTicketLocked publishes accepted primary state. Callers hold d.mu and
// are responsible for any notifications, scheduling, and epic derivation.
func (d *Daemon) installTicketLocked(id string, ts *ticketState) {
	if d.tickets == nil {
		d.tickets = make(map[string]*ticketState)
	}
	d.pluginViews.changingBoard()
	d.tickets[id] = ts
	t := ts.ticket
	x := &d.ticketIndexes
	x.setEdges(id, t.Deps, t.Parent)
	if x.nonarchived[id].isReview() {
		x.reviewCount--
	}
	switch {
	case t.Status != ticket.StatusArchived:
		delete(x.archived, id)
		if x.nonarchived == nil {
			x.nonarchived = make(map[string]boardEntry)
		}
		entry := newBoardEntry(ts)
		x.nonarchived[id] = entry
		if entry.isReview() {
			x.reviewCount++
		}
	default:
		delete(x.nonarchived, id)
		if t.ID != "" {
			if x.archived == nil {
				x.archived = make(map[string]*ticketState)
			}
			x.archived[id] = ts
		} else {
			delete(x.archived, id)
		}
	}
}

// removeTicketLocked removes the accepted row and its outgoing edges. Keep
// incoming edges so a missing primary can be resolved again or fall back to a
// secondary prerequisite. Callers hold d.mu.
func (d *Daemon) removeTicketLocked(id string) {
	d.pluginViews.changingBoard()
	delete(d.tickets, id)
	x := &d.ticketIndexes
	x.setEdges(id, nil, "")
	if x.nonarchived[id].isReview() {
		x.reviewCount--
	}
	delete(x.archived, id)
	delete(x.nonarchived, id)
}

func (x *ticketIndexes) setEdges(id string, deps []string, parent string) {
	old := x.outgoing[id]
	depsChanged := !slices.Equal(old.deps, deps)
	if !depsChanged && old.parent == parent {
		return
	}
	if depsChanged {
		for _, dep := range old.deps {
			removeTicketEdge(x.dependents, dep, id)
		}
		for _, dep := range deps {
			addTicketEdge(&x.dependents, dep, id)
		}
		old.deps = slices.Clone(deps)
	}
	if old.parent != parent {
		if old.parent != "" {
			removeTicketEdge(x.children, old.parent, id)
		}
		if parent != "" {
			addTicketEdge(&x.children, parent, id)
		}
		old.parent = parent
	}
	if len(deps) == 0 && parent == "" {
		delete(x.outgoing, id)
	} else {
		if x.outgoing == nil {
			x.outgoing = make(map[string]ticketEdges)
		}
		x.outgoing[id] = old
	}
}

func addTicketID(set *map[string]struct{}, id string) {
	if *set == nil {
		*set = make(map[string]struct{})
	}
	(*set)[id] = struct{}{}
}

func addTicketEdge(edges *map[string]map[string]struct{}, target, id string) {
	if *edges == nil {
		*edges = make(map[string]map[string]struct{})
	}
	set := (*edges)[target]
	addTicketID(&set, id)
	(*edges)[target] = set
}

func removeTicketEdge(edges map[string]map[string]struct{}, target, id string) {
	set := edges[target]
	delete(set, id)
	if len(set) == 0 {
		delete(edges, target)
	}
}
