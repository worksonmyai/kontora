package automation

import (
	"errors"
	"slices"
	"strconv"

	"github.com/worksonmyai/kontora/internal/event"
)

// CompletionFunc prepares deliveries for one terminal transition under the store lock.
// The caller must wait for the snapshot to commit before publishing the event.
type CompletionFunc func(Run) []event.Delivery

type pendingCompletion struct {
	Event  event.Event   `json:"event"`
	Routes []event.Route `json:"routes"`
	// The public event omits the writer and trigger chain.
	Writer string   `json:"writer,omitempty"`
	Chain  []string `json:"chain,omitempty"`
}

func storeRun(st *snapshotUpdate, run Run, prepare CompletionFunc) {
	key := runKey(run.AutomationID, run.N)
	wasTerminal := st.Runs[key].Phase == "terminal"
	st.Runs[key] = run
	if st.changed == nil {
		st.changed = make(map[string]Run)
	}
	st.changed[key] = run
	if prepare == nil || wasTerminal || run.Phase != "terminal" {
		return
	}
	deliveries := prepare(cloneRun(run))
	if len(deliveries) == 0 {
		return
	}
	e := deliveries[0].Event
	pending := pendingCompletion{Event: e, Writer: e.Plugin, Chain: slices.Clone(e.TriggerChain), Routes: make([]event.Route, len(deliveries))}
	for i, delivery := range deliveries {
		pending.Routes[i] = delivery.Route
	}
	st.Pending = append(st.Pending, pending)
}

func matchesTerminalRun(st snapshot, e event.Event) bool {
	n, err := strconv.ParseUint(e.RunID, 10, 64)
	run := st.Runs[runKey(e.AutomationID, n)]
	return err == nil && e.Kind == event.AutomationCompleted && e.ID != "" && run.Phase == "terminal" &&
		run.InvocationID == e.InvocationID && run.Outcome == e.RunOutcome
}

func validateCompletions(st snapshot) error {
	seen := make(map[string]bool, len(st.Pending))
	for _, pending := range st.Pending {
		e := pending.Event
		if !matchesTerminalRun(st, e) || seen[e.ID] || len(pending.Routes) == 0 {
			return errors.New("invalid pending automation completion")
		}
		seen[e.ID] = true
		for _, route := range pending.Routes {
			if route.Subscription == "" || route.Identity == "" {
				return errors.New("invalid automation completion route")
			}
		}
	}
	return nil
}

// Config paths can share a journal but use different stores. Before the journal
// can prune an event, verify the run and its pending state against disk.
func (s *Store) CompletionCleared(e event.Event) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkSnapshot(true); err != nil {
		return false, err
	}
	return matchesTerminalRun(s.state, e) && !slices.ContainsFunc(s.state.Pending, func(c pendingCompletion) bool {
		return c.Event.ID == e.ID || c.Event.InvocationID == e.InvocationID
	}), nil
}

// FlushCompletions calls record in commit order under the store lock.
// A crash before the next snapshot can repeat an event ID on startup.
func (s *Store) FlushCompletions(record func([]event.Delivery) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.state.Pending) == 0 {
		return nil
	}
	if err := s.checkSnapshot(true); err != nil {
		return err
	}
	var err error
	st := s.beginUpdate()
	for _, pending := range s.state.Pending {
		e := pending.Event
		e.Plugin, e.TriggerChain = pending.Writer, slices.Clone(pending.Chain)
		deliveries := make([]event.Delivery, len(pending.Routes))
		for i, route := range pending.Routes {
			deliveries[i] = event.Delivery{Route: route, Event: e}
		}
		if err = record(deliveries); err != nil {
			break
		}
		st.Pending = st.Pending[1:]
	}
	if len(st.Pending) == len(s.state.Pending) {
		return err
	}
	return errors.Join(err, s.commit(st))
}
