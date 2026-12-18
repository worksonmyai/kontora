package daemon

import (
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// ticketMutationEvents orders a single replacement: legacy status observation,
// update, notes, run results, wait transitions, then workflow completion. Results
// precede their outputs and a wait release precedes entry to its destination.
// Publication assigns event IDs and timestamps, not the diff.
func ticketMutationEvents(cfg *config.Config, before, after *ticket.Ticket, write ticketWrite) []event.Event {
	if after == nil || before == after {
		return nil
	}
	revision := pluginTicketRevision(after)
	// Compare persisted revisions, not file paths, YAML node positions or mtimes.
	// Avoid encoding the old ticket for changes already evident in the snapshots.
	if before != nil && before.Status == after.Status && before.Stage == after.Stage && before.Body == after.Body &&
		len(before.History) == len(after.History) && reflect.DeepEqual(before.GraphState, after.GraphState) && pluginTicketRevision(before) == revision {
		return nil
	}
	base := ticketLifecycleEvent(cfg, after, config.ExpandTilde(after.Path))
	base.Revision, base.Status = revision, string(after.Status)
	base.Plugin, base.ViaPlugin = write.plugin.Name, write.plugin.Name != ""
	base.TriggerChain = slices.Clone(write.triggerChain)
	if state := after.GraphState; state != nil {
		base.ExecutionID, base.WorkflowRevision = state.ExecutionID, state.Revision
	}
	var events []event.Event
	if before == nil || before.Status != after.Status {
		e := base
		e.Kind, e.To = event.TicketCreated, base.Status
		if before != nil {
			e.Kind, e.From = event.StatusChanged, string(before.Status)
		}
		// Match Bus.Observe: an edit must not take credit for an unseen status.
		if write.plugin.Kind != e.Kind {
			e.Plugin, e.ViaPlugin = "", false
		}
		events = append(events, e)
	}
	if before == nil {
		// A first observation does not replay the ticket's entire history.
		return events
	}
	base.Kind = event.TicketUpdated
	events = append(events, base)
	if before.Body != after.Body {
		events = appendNoteEvents(events, base, before.Body, after.Body)
	}
	events = appendRunEvents(events, base, before, after)
	if exit := write.simpleExit; exit != nil {
		e := base
		e.Stage, e.RunID = simpleStageName, strconv.Itoa(exit.run)
		e.Kind, e.RunOutcome = event.StageCompleted, string(ticket.RunOutcomeComplete)
		if exit.failed {
			e.Kind, e.RunOutcome = event.StageFailed, string(ticket.RunOutcomeFailed)
		}
		events = append(events, e)
	}
	if after.GraphState != nil {
		events = appendWaitEvents(events, base, before.GraphState, after.GraphState)
	}
	if workflowCompleted(cfg, before, after) {
		base.Kind = event.WorkflowCompleted
		events = append(events, base)
	}
	return events
}

func appendNoteEvents(events []event.Event, base event.Event, before, after string) []event.Event {
	previous := ticket.ParseNotes(before)
	seen := make(map[string]bool, len(previous))
	legacy := make(map[string]int)
	for _, n := range previous {
		if strings.HasPrefix(n.ID, "#") {
			legacy[n.At]++
		} else {
			seen[n.ID] = true
		}
	}
	for _, n := range ticket.ParseNotes(after) {
		if seen[n.ID] {
			continue
		}
		// A legacy reference is positional: deletion can shift it and editing,
		// reacting or replying can mint an ID. The original byline survives both.
		if n.Author == "" && legacy[n.At] > 0 {
			legacy[n.At]--
			continue
		}
		base.Kind, base.NoteID = event.NoteAdded, n.ID
		events = append(events, base)
	}
	return events
}

func appendRunEvents(events []event.Event, base event.Event, before, after *ticket.Ticket) []event.Event {
	// The cursor may already be on the next visit, with LastResult cleared.
	// Only local rows appended to history are new accepted run records.
	start := max(len(before.History), after.ImportedHistoryCount)
	if start >= len(after.History) {
		return events
	}
	// Match stageRunIndex and runs.get even for legacy rows with Run unset.
	runs := make(map[string]int)
	for i := range after.History {
		h := &after.History[i]
		run := runs[h.Stage]
		runs[h.Stage]++
		if i < start || h.Kind == ticket.KindAnnotation || h.Stage == "" || h.RunOutcome == ticket.RunOutcomeWaiting {
			continue
		}
		e := base
		e.Stage, e.RunID = h.Stage, strconv.Itoa(run)
		e.InvocationID, e.RunOutcome = h.InvocationID, string(h.RunOutcome)
		e.ExecutionID, e.VisitID = h.WorkflowExecutionID, h.NodeVisitID
		if h.Kind == "" {
			e.Kind = event.StageFailed
			if stageSucceeded(h) {
				e.Kind = event.StageCompleted
			}
			events = append(events, e)
		}
		if h.RunOutcome == ticket.RunOutcomeComplete && h.ExitCode == 0 && !h.Outputs.Empty() {
			e.Kind = event.OutputsPublished
			events = append(events, e)
		}
	}
	return events
}

// Legacy pipeline stages can complete by exit code alone. This is not a
// verified report and cannot publish outputs.
func stageSucceeded(h *ticket.HistoryEntry) bool {
	return h.ExitCode == 0 && (h.RunOutcome == ticket.RunOutcomeComplete || h.RunOutcome == "" && h.WorkflowExecutionID == "")
}

func waitEvent(base event.Event, kind event.Kind, w *ticket.WorkflowWait) event.Event {
	base.Kind, base.WaitID, base.WaitKind = kind, w.ID, w.Kind
	base.Stage, base.VisitID, base.InvocationID = w.NodeID, w.VisitID, w.InvocationID
	base.Worktree = w.Worktree
	return base
}

func appendWaitEvents(events []event.Event, base event.Event, before, after *ticket.GraphState) []event.Event {
	if before == nil || before.ExecutionID != after.ExecutionID {
		before = &ticket.GraphState{}
	}
	// A declared wait takes a graph edge. Cancellation and cursor overrides
	// also archive a wait, but they do not accept a release or publish outputs.
	edges := after.Transitions[min(len(before.Transitions), len(after.Transitions)):]
	for i := len(before.WaitHistory); i < len(after.WaitHistory); i++ {
		w := &after.WaitHistory[i]
		if w.InvocationID != "" {
			// An external observation can span both the wake and the run
			// that retires it. Do not lose the accepted wake in that case.
			if w.Phase == "ready" && before.Wait != nil && before.Wait.ID == w.ID && before.Wait.Phase != "ready" {
				events = append(events, waitEvent(base, event.WaitReleased, w))
			}
			continue
		}
		idx := slices.IndexFunc(edges, func(edge ticket.GraphTransition) bool { return edge.From == w.NodeID })
		if idx < 0 {
			continue
		}
		edge := edges[idx]
		edges = edges[idx+1:]
		e := waitEvent(base, event.WaitReleased, w)
		e.Port, e.WorkflowRevision = edge.Port, edge.Revision
		events = append(events, e)
		if w.Receipt == nil && edge.Port != "timeout" && !edge.Outputs.Empty() {
			e.Kind = event.OutputsPublished
			events = append(events, e)
		}
	}
	if w := after.Wait; w != nil && w.ID != "" {
		same := before.Wait != nil && before.Wait.ID == w.ID
		if !same {
			events = append(events, waitEvent(base, event.WaitEntered, w))
		}
		// Agent suspensions become ready in place. Retiring the ready wait on
		// the next run is not another release.
		if w.Phase == "ready" && (!same || before.Wait.Phase != "ready") {
			events = append(events, waitEvent(base, event.WaitReleased, w))
		}
	}
	return events
}

func workflowCompleted(cfg *config.Config, before, after *ticket.Ticket) bool {
	definition := cfg.Pipelines[after.Pipeline]
	if state := after.GraphState; state != nil {
		if definition.Graph == nil || before.GraphState != nil && before.GraphState.ExecutionID == state.ExecutionID && before.Stage == after.Stage {
			return false
		}
		// An end node may deliberately park at paused or a custom status.
		node, ok := definition.Graph.Node(after.Stage)
		return ok && node.Type == "end" && node.Status == string(after.Status)
	}
	// A manual move to done is not a legacy pipeline completion.
	if len(after.History) <= max(len(before.History), after.ImportedHistoryCount) {
		return false
	}
	h := &after.History[len(after.History)-1]
	return h.Kind == "" && stageSucceeded(h) &&
		slices.ContainsFunc(definition.Legacy, func(step config.PipelineStep) bool {
			return step.Stage == h.Stage && step.OnSuccess == string(after.Status)
		})
}
