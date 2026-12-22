package pipeline

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// RequiresWorkProducer checks all paths out of a fresh cursor, including
// optional failed edges and named bindings. The definition has already been
// validated; use the same path walk as a selected-node restart.
func RequiresWorkProducer(graph *config.WorkflowGraph, start string) bool {
	if graph == nil {
		return false
	}
	node, ok := graph.Node(start)
	if !ok || node.Type == "end" {
		return false
	}
	// A ticket-field condition can be the configured entry even though
	// condition nodes are never selectable restart targets.
	if node.Type == "condition" {
		return node.When == nil || !strings.HasPrefix(node.When.Field, "ticket_fields.")
	}
	return graph.ValidateStart(start) != nil
}

// Unlike a restart, an override retains spent loop budgets. ValidateStart's
// fresh path walk takes repeat first, so route that first (and only) choice
// directly to the exhausted destination for loops with no repeats left.
func validateOverrideStart(graph *config.WorkflowGraph, start string, counts map[string]int) error {
	routes := *graph
	if len(counts) != 0 {
		routes.Edges = slices.Clone(graph.Edges)
		for i, edge := range routes.Edges {
			id := edge.From.Node
			if edge.From.Port != "repeat" || counts[id] == 0 {
				continue
			}
			loop, _ := graph.Node(id)
			if counts[id] == loop.Max {
				routes.Edges[i].To, _ = graph.Target(id, "exhausted")
			}
		}
	}
	return routes.ValidateStart(start)
}

func sameResult(a, b *ticket.GraphResult) bool {
	return reflect.DeepEqual(a, b)
}

// ValidateArtifactEvidence checks the persisted producer before admitting a
// retry, wait release or continuation. The interpreter can verify the route by
// itself; only the ticket has the history needed to authenticate the invocation.
func ValidateArtifactEvidence(t *ticket.Ticket, graph *config.WorkflowGraph) error {
	if t == nil || t.GraphState == nil {
		return nil
	}
	s := t.GraphState
	if graph == nil {
		return fmt.Errorf("missing workflow definition")
	}
	if reason := validateArtifactPath(graph, t.Stage, s); reason != "" {
		return fmt.Errorf("%s", reason)
	}
	r := s.WorkResult
	if r == nil {
		return nil
	}
	for i, h := range slices.Backward(t.History) {
		if t.IsImportedHistory(i) {
			break
		}
		if h.Kind != "" || h.WorkflowExecutionID != s.ExecutionID || h.NodeVisitID != r.VisitID {
			continue
		}
		// Only the final attempt of this exact work visit could have taken
		// the edge. Never fall back to a different attempt or node.
		if h.Stage == r.NodeID && h.InvocationID == r.InvocationID && h.DefinitionFingerprint == s.DefinitionFingerprint &&
			string(h.RunOutcome) == r.Outcome && h.Verdict == r.Verdict && h.ExitCode == *r.ExitCode && matchesWorkHandoff(graph, s, h) {
			return nil
		}
		break
	}
	return fmt.Errorf("artifact work producer %q does not match accepted history", r.NodeID)
}

// The validated report summary is recorded in OutcomeReason. Summary is the
// runner's final message and is not necessarily the accepted handoff text.
func matchesWorkHandoff(graph *config.WorkflowGraph, s *ticket.GraphState, row ticket.HistoryEntry) bool {
	h := s.WorkHandoff
	if h == nil {
		h = s.Handoff
	}
	if h == nil {
		return true
	}
	switch {
	case h.Check != nil:
		return h.Check.ExitCode == row.ExitCode
	case row.RunOutcome == ticket.RunOutcomeBlocked:
		return h.NextStep == row.NextStep && row.OutcomeReason == h.Summary+" Next step: "+h.NextStep
	case row.RunOutcome == ticket.RunOutcomeComplete && row.ExitCode == 0:
		if h.Verdict != row.Verdict || h.NextStep != "" {
			return false
		}
		if h.Summary == row.OutcomeReason {
			return true
		}
		// A clean exit without a report records a reason, not a report summary.
		producer, _ := graph.Node(row.Stage)
		return producer.Type == "agent" && producer.Completion == config.WorkflowCompletionExitCode &&
			h.Summary == "" && row.OutcomeReason == "agent exited with code 0"
	default:
		return h.Summary == "" && h.Verdict == "" && h.NextStep == ""
	}
}

const invalidWorkPath = "artifact work producer does not match the recorded path"

func validateArtifactPath(graph *config.WorkflowGraph, stage string, s *ticket.GraphState) string {
	cursor, known := graph.Node(stage)
	if r := s.WorkResult; r != nil {
		if !known || s.ExecutionID == "" || s.DefinitionFingerprint == "" || s.VisitID != graphVisitID(s) {
			return invalidWorkPath
		}
		if reason := validateResult(graph, r); reason != "" {
			return reason
		}
		if reason := validateWorkBindings(graph, cursor, s); reason != "" {
			return reason
		}
	} else if s.WorkHandoff != nil {
		return invalidWorkPath
	} else if cursor.Executable() && cursor.Type != "artifact" && len(cursor.Inputs) == 0 && cursor.Handoff == "" && s.Handoff == nil && s.Producer == nil {
		return ""
	}
	if !matchesWorkPath(graph, cursor, s) {
		return invalidWorkPath
	}
	return ""
}

// Validate only the suffix since the most recent work executable. Each
// artifact on that path consumes one visit; controls and retries consume none.
// An override starts a new path even if it happens to select the same node.
func matchesWorkPath(graph *config.WorkflowGraph, cursor config.WorkflowNode, s *ticket.GraphState) bool {
	r := s.WorkResult
	var boundary uint64
	if n := len(s.Overrides); n != 0 {
		boundary = s.Overrides[n-1].Revision
	}
	visit := s.Visit
	if cursor.Executable() && visit > 0 {
		visit--
	}
	artifact := cursor.Type == "artifact"
	revision := s.Revision
	to := cursor.ID
	for _, edge := range slices.Backward(s.Transitions) {
		if edge.Revision <= boundary {
			break
		}
		node, ok := graph.Node(edge.From)
		artifact = artifact || node.Type == "artifact"
		if r != nil || artifact {
			target, found := graph.Target(edge.From, edge.Port)
			if !ok || !found || edge.Revision > revision || edge.To != to || target != to {
				return false
			}
		}
		to, revision = edge.From, edge.Revision
		if !node.Executable() {
			continue
		}
		if node.Type == "artifact" {
			if visit == 0 {
				return false
			}
			visit--
			continue
		}
		if !artifact {
			return r == nil
		}
		if r == nil || visit == 0 || r.NodeID != node.ID || r.VisitID != fmt.Sprintf("%s.%d", s.ExecutionID, visit) {
			return false
		}
		return node.Type == "action" || edge.Port == graphCompletionPort(node.Type, &GraphCompletion{Outcome: r.Outcome, ExitCode: *r.ExitCode})
	}
	// A path starting with artifacts has no work to restore.
	return r == nil && (!artifact || s.LastResult == nil && s.Producer == nil && s.Handoff == nil && (boundary != 0 || visit == 0))
}

func validateWorkBindings(graph *config.WorkflowGraph, cursor config.WorkflowNode, s *ticket.GraphState) string {
	r := s.WorkResult
	wantLast := r
	if cursor.Executable() {
		wantLast = nil
	}
	if !sameResult(s.LastResult, wantLast) || (len(cursor.Inputs) != 0 || s.Producer != nil) && !sameResult(s.Producer, r) {
		return "artifact work result does not match the selected producer"
	}
	h := s.WorkHandoff
	var destination string
	switch {
	case cursor.Type == "end":
		return ""
	case cursor.Type == "artifact":
		if s.Handoff != nil {
			return "artifact cannot bind a work handoff"
		}
	case cursor.Executable():
		if h != nil || cursor.Handoff != config.WorkflowHandoffPrevious && s.Handoff != nil {
			return "unexpected artifact work handoff"
		}
		if cursor.Handoff != config.WorkflowHandoffPrevious {
			return ""
		}
		h, destination = s.Handoff, s.VisitID
	default:
		if !reflect.DeepEqual(h, s.Handoff) {
			return "artifact pending handoff changed"
		}
	}
	if h == nil && !graph.UsesPreviousHandoff() {
		return ""
	}
	producer, _ := graph.Node(r.NodeID)
	if h == nil || (producer.Type == "check") != (h.Check != nil) || h.ExecutionID != s.ExecutionID || h.NodeID != r.NodeID || h.VisitID != r.VisitID ||
		h.InvocationID != r.InvocationID || h.DestinationVisitID != destination {
		return "artifact handoff does not match its work producer"
	}
	return ""
}
