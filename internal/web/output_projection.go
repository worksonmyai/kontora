package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"slices"

	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// A ticket edit can replace a report without adding a run or advancing the graph.
// Include the producer and position so a client can reuse reports by index.
func (t *TicketInfo) outputsRevision() string {
	var h hash.Hash
	var enc *json.Encoder
	addReport := func(report ...any) {
		if enc == nil {
			h = sha256.New()
			enc = json.NewEncoder(h)
		}
		_ = enc.Encode(report)
	}
	for i := range t.History {
		row := &t.History[i]
		if row.Outputs != nil || len(row.Captures) > 0 {
			// Imported and failed runs cannot supply artifact revisions, even
			// when the document and capture metadata are unchanged.
			addReport("run", i, row.WorkflowExecutionID, row.DefinitionFingerprint, row.Stage, row.NodeVisitID,
				row.InvocationID, row.Kind, row.Imported, row.RunOutcome, row.ExitCode, row.Outputs, row.Captures)
		}
	}
	if x := t.GraphExecution; x != nil {
		add := func(index int, id string, transitions []ticket.GraphTransition) {
			for i, edge := range transitions {
				if edge.Outputs != nil {
					edge.PluginResult = nil
					addReport("wait", index, id, i, edge)
				}
			}
		}
		add(-1, x.ExecutionID, x.Transitions)
		for i, prev := range x.PreviousExecutions {
			add(i, prev.ExecutionID, prev.Transitions)
		}
	}
	if enc == nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// The remote CLI reads each event on one line with a 1 MiB limit. Keep small
// commit and pull request summaries, but leave lists and captures in detail.
// Clone the changed fields because the secondary board returns the full ticket.
func (t *TicketInfo) trimEventOutputs() {
	budget := 32 << 10
	t.History = slices.Clone(t.History)
	for i := range slices.Backward(t.History) {
		row := &t.History[i]
		row.Wait = eventWait(row.Wait)
		row.Captures = nil
		if row.Review != nil && len(row.Review.Captures) > 0 {
			review := *row.Review
			review.Captures = nil
			row.Review = &review
		}
		out := row.Outputs
		row.Outputs = nil
		if out == nil || budget <= 0 {
			continue
		}
		summary := runoutput.Outputs{Commit: out.Commit, PullRequest: out.PullRequest}
		if !summary.Empty() {
			data, _ := json.Marshal(summary)
			if len(data) <= budget {
				row.Outputs = &summary
				budget -= len(data)
			}
		}
	}
	if t.GraphExecution != nil {
		x := *t.GraphExecution
		x.SelectedEdges = eventTransitions(x.SelectedEdges)
		x.Transitions = eventTransitions(x.Transitions)
		x.Wait = eventWait(x.Wait)
		x.WaitHistory = eventWaitHistory(x.WaitHistory)
		x.PreviousExecutions = slices.Clone(x.PreviousExecutions)
		for i := range x.PreviousExecutions {
			prev := &x.PreviousExecutions[i]
			prev.Transitions = eventTransitions(prev.Transitions)
			prev.Wait = eventWait(prev.Wait)
			prev.WaitHistory = eventWaitHistory(prev.WaitHistory)
		}
		t.GraphExecution = &x
	}
}

func eventTransitions(edges []ticket.GraphTransition) []ticket.GraphTransition {
	edges = slices.Clone(edges)
	for i := range edges {
		edges[i].Outputs = nil
		edges[i].PluginResult = nil
	}
	return edges
}

func eventWaitHistory(waits []ticket.WorkflowWait) []ticket.WorkflowWait {
	waits = slices.Clone(waits)
	for i := range waits {
		waits[i] = *eventWait(&waits[i])
	}
	return waits
}

func eventWait(w *ticket.WorkflowWait) *ticket.WorkflowWait {
	if w == nil || (len(w.FrozenBindings) == 0 && (w.Inputs == nil || w.Inputs.Outputs == nil)) {
		return w
	}
	wait := *w
	wait.FrozenBindings = nil
	if w.Inputs != nil {
		inputs := *w.Inputs
		inputs.Outputs = nil
		wait.Inputs = &inputs
	}
	return &wait
}
