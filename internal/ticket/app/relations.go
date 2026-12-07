package app

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/ticket"
)

// ErrRelationCycle is returned when a dependency would close a cycle.
var ErrRelationCycle = errors.New("dependency cycle")

// ErrSelfRelation is returned when both ends of a relation are the same ticket.
var ErrSelfRelation = errors.New("self relation")

// resolveRelation resolves both ends of a relation and rejects a ticket related
// to itself. Every participant is resolved before any file is written, so a
// rejected call leaves the store untouched.
func (s *Service) resolveRelation(ticketID string, relatedIDs []string) (string, []string, error) {
	if len(relatedIDs) == 0 {
		return "", nil, fmt.Errorf("at least one related ticket id is required")
	}
	resolved, err := s.repo.Resolve(ticketID)
	if err != nil {
		return "", nil, err
	}
	var related []string
	for _, id := range relatedIDs {
		other, err := s.repo.Resolve(id)
		if err != nil {
			return "", nil, err
		}
		if other == resolved {
			return "", nil, fmt.Errorf("%w: ticket %s cannot be related to itself", ErrSelfRelation, resolved)
		}
		if !slices.Contains(related, other) {
			related = append(related, other)
		}
	}
	if err := s.ordinaryParticipants(append([]string{resolved}, related...)...); err != nil {
		return "", nil, err
	}
	return resolved, related, nil
}

// index builds the id-keyed ticket set the dependency functions read. The
// tickets in it are the store's own, so callers must not mutate them.
func (s *Service) index() (map[string]*ticket.Ticket, error) {
	stored, err := s.repo.List()
	if err != nil {
		return nil, err
	}
	tickets := make([]*ticket.Ticket, 0, len(stored))
	for _, st := range stored {
		tickets = append(tickets, st.Ticket)
	}
	return ticket.Index(tickets), nil
}

// AddDependency records that ticketID waits on dependencyID. It writes only the
// dependent ticket: the reverse edge is derived, not stored. Adding an edge the
// ticket already has succeeds without a second entry.
func (s *Service) AddDependency(ticketID, dependencyID string) (RelationResult, error) {
	return mutate(s, func(scoped *Service) (RelationResult, error) {
		return scoped.addDependency(ticketID, dependencyID)
	})
}

func (s *Service) addDependency(ticketID, dependencyID string) (RelationResult, error) {
	resolved, related, err := s.resolveRelation(ticketID, []string{dependencyID})
	if err != nil {
		return RelationResult{}, err
	}
	depID := related[0]

	st, err := s.repo.Get(resolved)
	if err != nil {
		return RelationResult{}, err
	}
	if slices.Contains(st.Ticket.Deps, depID) {
		return RelationResult{ID: resolved, Related: related}, nil
	}

	index, err := s.index()
	if err != nil {
		return RelationResult{}, err
	}
	// The new edge points from the dependent to its dependency, so it closes a
	// cycle exactly when the dependency already reaches the dependent.
	if path := ticket.DependencyPath(index, depID, resolved); path != nil {
		return RelationResult{}, fmt.Errorf("%w: %s would close %s", ErrRelationCycle, resolved, strings.Join(append([]string{resolved}, path...), " -> "))
	}

	if err := st.Ticket.SetField("deps", append(slices.Clone(st.Ticket.Deps), depID)); err != nil {
		return RelationResult{}, fmt.Errorf("setting deps: %w", err)
	}
	if err := s.repo.Save(st); err != nil {
		return RelationResult{}, err
	}

	s.runtime.ReconcileDependencies(resolved)
	s.runtime.BroadcastUpdated(resolved)
	return RelationResult{ID: resolved, Related: related, Changed: []string{resolved}}, nil
}

// RemoveDependency drops dependencyID from ticketID's deps. Removing an edge
// that is not there succeeds and writes nothing.
func (s *Service) RemoveDependency(ticketID, dependencyID string) (RelationResult, error) {
	return mutate(s, func(scoped *Service) (RelationResult, error) {
		return scoped.removeDependency(ticketID, dependencyID)
	})
}

func (s *Service) removeDependency(ticketID, dependencyID string) (RelationResult, error) {
	resolved, related, err := s.resolveRelation(ticketID, []string{dependencyID})
	if err != nil {
		return RelationResult{}, err
	}
	depID := related[0]

	st, err := s.repo.Get(resolved)
	if err != nil {
		return RelationResult{}, err
	}
	deps := slices.DeleteFunc(slices.Clone(st.Ticket.Deps), func(id string) bool { return id == depID })
	if len(deps) == len(st.Ticket.Deps) {
		return RelationResult{ID: resolved, Related: related}, nil
	}

	if err := st.Ticket.SetField("deps", deps); err != nil {
		return RelationResult{}, fmt.Errorf("setting deps: %w", err)
	}
	if err := s.repo.Save(st); err != nil {
		return RelationResult{}, err
	}

	s.runtime.ReconcileDependencies(resolved)
	s.runtime.BroadcastUpdated(resolved)
	return RelationResult{ID: resolved, Related: related, Changed: []string{resolved}}, nil
}

// Link records a symmetric "related" edge between ticketID and each of
// relatedIDs. It links the first ticket to each later one and does not link the
// later ones to each other.
func (s *Service) Link(ticketID string, relatedIDs ...string) (RelationResult, error) {
	return mutate(s, func(scoped *Service) (RelationResult, error) {
		return scoped.mutateLinks(ticketID, relatedIDs, true)
	})
}

// Unlink removes the symmetric edge between ticketID and each of relatedIDs.
// Removing an edge that is not there succeeds and writes nothing.
func (s *Service) Unlink(ticketID string, relatedIDs ...string) (RelationResult, error) {
	return mutate(s, func(scoped *Service) (RelationResult, error) {
		return scoped.mutateLinks(ticketID, relatedIDs, false)
	})
}

// mutateLinks adds or removes symmetric link edges. Two markdown files cannot be
// written atomically, so every participant is read and validated first and the
// saves happen one at a time. A failure part-way names the tickets already
// written, and a repeated call repairs whichever side is missing rather than
// stopping at the side that is already correct.
func (s *Service) mutateLinks(ticketID string, relatedIDs []string, add bool) (RelationResult, error) {
	verb := "linking"
	if !add {
		verb = "unlinking"
	}

	resolved, related, err := s.resolveRelation(ticketID, relatedIDs)
	if err != nil {
		return RelationResult{}, err
	}

	stored := make(map[string]*StoredTicket, len(related)+1)
	for _, id := range append([]string{resolved}, related...) {
		st, err := s.repo.Get(id)
		if err != nil {
			return RelationResult{}, err
		}
		stored[id] = st
	}

	changed := map[string]bool{}
	for _, other := range related {
		if applyLink(stored[resolved].Ticket, other, add) {
			changed[resolved] = true
		}
		if applyLink(stored[other].Ticket, resolved, add) {
			changed[other] = true
		}
	}

	// The ticket named on the command line is written first, so a partial
	// failure leaves the edge on the side the caller asked about.
	order := append([]string{resolved}, related...)
	var saved []string
	for _, id := range order {
		if !changed[id] {
			continue
		}
		if err := setLinks(stored[id].Ticket); err != nil {
			return RelationResult{}, err
		}
		if err := s.repo.Save(stored[id]); err != nil {
			return RelationResult{ID: resolved, Related: related, Changed: saved},
				fmt.Errorf("%s %s and %s: saving %s: %w (already changed: %s)",
					verb, resolved, strings.Join(related, ", "), id, err, joinOrNone(saved))
		}
		saved = append(saved, id)
		s.runtime.BroadcastUpdated(id)
	}

	return RelationResult{ID: resolved, Related: related, Changed: saved}, nil
}

// applyLink adds or removes one id in a ticket's in-memory links, reporting
// whether the list changed.
func applyLink(t *ticket.Ticket, other string, add bool) bool {
	if add {
		if slices.Contains(t.Links, other) {
			return false
		}
		t.Links = append(slices.Clone(t.Links), other)
		return true
	}
	links := slices.DeleteFunc(slices.Clone(t.Links), func(id string) bool { return id == other })
	if len(links) == len(t.Links) {
		return false
	}
	t.Links = links
	return true
}

// setLinks writes the in-memory links back into the frontmatter node, which is
// what Marshal encodes.
func setLinks(t *ticket.Ticket) error {
	if err := t.SetField("links", t.Links); err != nil {
		return fmt.Errorf("setting links: %w", err)
	}
	return nil
}

func joinOrNone(ids []string) string {
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

// ErrNotAnEpic is returned when a parent write names a ticket that is not an
// epic, or would make an epic somebody's child.
var ErrNotAnEpic = errors.New("not an epic")

// SetParent files a ticket under an epic. It writes only the child: membership
// is what parent says, and the epic's children list only orders it.
func (s *Service) SetParent(ticketID, epicID string) (RelationResult, error) {
	resolved, related, err := s.resolveRelation(ticketID, []string{epicID})
	if err != nil {
		return RelationResult{}, err
	}
	child, err := s.repo.Get(resolved)
	if err != nil {
		return RelationResult{}, err
	}
	parent, err := s.repo.Get(related[0])
	if err != nil {
		return RelationResult{}, err
	}
	// Git identity resolution must not run while a mutation lock is held.
	if err := ValidateEpicChildRepository(parent.Ticket, child.Ticket); err != nil {
		return RelationResult{}, err
	}
	childInputs, parentInputs := executionInputs(s.cfg(), child.Ticket), executionInputs(s.cfg(), parent.Ticket)
	return mutate(s, func(scoped *Service) (RelationResult, error) {
		scoped.validateExecution = func(t *ticket.Ticket) error {
			freshParent, err := scoped.repo.Get(related[0])
			if err != nil {
				return err
			}
			if executionInputs(scoped.cfg(), t) != childInputs || executionInputs(scoped.cfg(), freshParent.Ticket) != parentInputs {
				return executionChanged(t.ID)
			}
			return nil
		}
		return scoped.setParent(resolved, related[0])
	})
}

func (s *Service) setParent(ticketID, epicID string) (RelationResult, error) {
	resolved, related, err := s.resolveRelation(ticketID, []string{epicID})
	if err != nil {
		return RelationResult{}, err
	}
	parentID := related[0]

	st, err := s.repo.Get(resolved)
	if err != nil {
		return RelationResult{}, err
	}
	parent, err := s.repo.Get(parentID)
	if err != nil {
		return RelationResult{}, err
	}
	if parent.Ticket.Kind != ticket.KindEpic {
		return RelationResult{}, fmt.Errorf("%w: %s is not an epic", ErrNotAnEpic, parentID)
	}
	// Epics do not nest. That keeps the derivation one level deep and removes
	// the cycle class the check below only catches for ordinary tickets.
	if st.Ticket.Kind == ticket.KindEpic {
		return RelationResult{}, fmt.Errorf("%w: %s is an epic, and epics do not nest", ErrNotAnEpic, resolved)
	}
	if err := s.validateExecution(st.Ticket); err != nil {
		return RelationResult{}, err
	}
	if err := s.ordinaryFormerParent(st.Ticket.Parent); err != nil {
		return RelationResult{}, err
	}
	if st.Ticket.Parent == parentID {
		return RelationResult{ID: resolved, Related: related}, nil
	}
	if err := ValidateParentChange(st.Ticket); err != nil {
		return RelationResult{}, err
	}

	index, err := s.index()
	if err != nil {
		return RelationResult{}, err
	}
	if path := parentPath(index, parentID, resolved); path != nil {
		return RelationResult{}, fmt.Errorf("%w: %s would close %s", ErrRelationCycle, resolved, strings.Join(append([]string{resolved}, path...), " -> "))
	}

	if err := st.Ticket.SetField("parent", parentID); err != nil {
		return RelationResult{}, fmt.Errorf("setting parent: %w", err)
	}
	if err := s.repo.Save(st); err != nil {
		return RelationResult{}, err
	}

	s.runtime.ReconcileDependencies(resolved)
	s.runtime.BroadcastUpdated(resolved)
	s.runtime.BroadcastUpdated(parentID)
	return RelationResult{ID: resolved, Related: related, Changed: []string{resolved}}, nil
}

// ClearParent takes a ticket out of its epic. Clearing a parent a ticket does
// not have succeeds and writes nothing.
func (s *Service) ClearParent(ticketID string) (RelationResult, error) {
	return mutate(s, func(scoped *Service) (RelationResult, error) { return scoped.clearParent(ticketID, "") })
}

// ClearParentIf clears only the reviewed membership, comparing the exact
// parent ID inside the same mutation as the write.
func (s *Service) ClearParentIf(ticketID, expectedParent string) (RelationResult, error) {
	if expectedParent == "" {
		return RelationResult{}, fmt.Errorf("%w: expected parent is required", ErrInvalidState)
	}
	return mutate(s, func(scoped *Service) (RelationResult, error) { return scoped.clearParent(ticketID, expectedParent) })
}

func (s *Service) clearParent(ticketID, expectedParent string) (RelationResult, error) {
	resolved, err := s.repo.Resolve(ticketID)
	if err != nil {
		return RelationResult{}, err
	}
	st, err := s.repo.Get(resolved)
	if err != nil {
		return RelationResult{}, err
	}
	was := st.Ticket.Parent
	if err := ordinary(st); err != nil {
		return RelationResult{}, err
	}
	if expectedParent != "" && was != expectedParent {
		return RelationResult{}, fmt.Errorf("%w: parent of %s changed; review its epic membership again", ErrInvalidState, resolved)
	}
	if err := s.ordinaryFormerParent(was); err != nil {
		return RelationResult{}, err
	}
	if was == "" {
		return RelationResult{ID: resolved}, nil
	}
	if err := ValidateParentChange(st.Ticket); err != nil {
		return RelationResult{}, err
	}

	if err := st.Ticket.SetField("parent", ""); err != nil {
		return RelationResult{}, fmt.Errorf("clearing parent: %w", err)
	}
	if err := s.repo.Save(st); err != nil {
		return RelationResult{}, err
	}

	s.runtime.ReconcileDependencies(resolved)
	s.runtime.BroadcastUpdated(resolved)
	s.runtime.BroadcastUpdated(was)
	return RelationResult{ID: resolved, Related: []string{was}, Changed: []string{resolved}}, nil
}

// ValidateParentChange protects the running execution's epic membership.
func ValidateParentChange(t *ticket.Ticket) error {
	if t.IsRunning() && !t.IsPassiveEpic() {
		return fmt.Errorf("%w: cannot change parent of running ticket %s; pause it first", ErrInvalidState, t.ID)
	}
	return nil
}

func (s *Service) ordinaryFormerParent(id string) error {
	if id == "" {
		return nil
	}
	st, err := s.repo.Get(id)
	if errors.Is(err, ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return ordinary(st)
}

// SetChildOrder writes an epic's manual child order. It writes one file, the
// epic's: the list orders, it does not decide membership, so an id it names
// that is not a child is stored and ignored on read.
func (s *Service) SetChildOrder(epicID string, ids []string) (RelationResult, error) {
	return mutate(s, func(scoped *Service) (RelationResult, error) { return scoped.setChildOrder(epicID, ids) })
}

func (s *Service) setChildOrder(epicID string, ids []string) (RelationResult, error) {
	resolved, err := s.repo.Resolve(epicID)
	if err != nil {
		return RelationResult{}, err
	}
	st, err := s.repo.Get(resolved)
	if err != nil {
		return RelationResult{}, err
	}
	if st.Ticket.Kind != ticket.KindEpic {
		return RelationResult{}, fmt.Errorf("%w: %s is not an epic", ErrNotAnEpic, resolved)
	}

	order := make([]string, 0, len(ids))
	for _, id := range ids {
		other, err := s.repo.Resolve(id)
		if err != nil {
			return RelationResult{}, err
		}
		if other == resolved {
			return RelationResult{}, fmt.Errorf("%w: ticket %s cannot be its own child", ErrSelfRelation, resolved)
		}
		if !slices.Contains(order, other) {
			order = append(order, other)
		}
	}

	if err := s.ordinaryParticipants(append([]string{resolved}, order...)...); err != nil {
		return RelationResult{}, err
	}
	if slices.Equal(order, st.Ticket.Children) {
		return RelationResult{ID: resolved, Related: order}, nil
	}
	if err := st.Ticket.SetField("children", order); err != nil {
		return RelationResult{}, fmt.Errorf("setting children: %w", err)
	}
	if err := s.repo.Save(st); err != nil {
		return RelationResult{}, err
	}

	s.runtime.BroadcastUpdated(resolved)
	return RelationResult{ID: resolved, Related: order, Changed: []string{resolved}}, nil
}

// parentPath returns the chain of ids from `from` up the parent edges to `to`,
// or nil when `to` is not above it. It guards the parent write the way
// ticket.DependencyPath guards a dependency write.
func parentPath(index map[string]*ticket.Ticket, from, to string) []string {
	seen := map[string]bool{}
	var path []string
	for id := from; id != ""; {
		if seen[id] {
			return nil
		}
		seen[id] = true
		path = append(path, id)
		if id == to {
			return path
		}
		t, ok := index[id]
		if !ok {
			return nil
		}
		id = t.Parent
	}
	return nil
}
