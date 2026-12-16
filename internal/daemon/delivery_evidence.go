package daemon

import (
	"strings"

	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type deliveryEvidence struct {
	execution, fingerprint, node, visit, invocation string
	outputs                                         runoutput.Outputs
}

// A nil producer selects the latest delivery, even if later nodes did not report one.
func selectDelivery(t *ticket.Ticket, state *ticket.GraphState, producer *ticket.GraphResult) deliveryEvidence {
	if state == nil || state.ExecutionID == "" {
		return deliveryEvidence{}
	}
	if producer != nil && (state.DefinitionFingerprint == "" || producer.Outcome != "complete" || producer.ExitCode == nil || *producer.ExitCode != 0) {
		return deliveryEvidence{}
	}
	for i := len(t.History) - 1; i >= 0 && !t.IsImportedHistory(i); i-- {
		h := t.History[i]
		if h.Kind != "" || h.WorkflowExecutionID != state.ExecutionID || h.Stage == "" || h.NodeVisitID == "" || h.InvocationID == "" {
			continue
		}
		if producer != nil && (h.DefinitionFingerprint != state.DefinitionFingerprint ||
			h.Stage != producer.NodeID || h.NodeVisitID != producer.VisitID || h.InvocationID != producer.InvocationID) {
			continue
		}
		if h.RunOutcome != ticket.RunOutcomeComplete || h.ExitCode != 0 || h.Outputs == nil || *h.Outputs == (runoutput.Outputs{}) {
			if producer != nil {
				break
			}
			continue
		}
		return deliveryEvidence{h.WorkflowExecutionID, h.DefinitionFingerprint, h.Stage, h.NodeVisitID, h.InvocationID, *h.Outputs}
	}
	return deliveryEvidence{}
}

func (e deliveryEvidence) commitSHA(branch string) string {
	if pr := e.outputs.PullRequest; pr.HeadBranch == branch {
		return strings.ToLower(pr.HeadSHA)
	}
	return strings.ToLower(e.outputs.Commit.SHA)
}
