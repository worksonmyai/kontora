package daemon

import (
	"strings"

	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type deliveryEvidence struct {
	execution, fingerprint, node, visit, invocation string
	commit                                          runoutput.Commit
	pullRequest                                     runoutput.PullRequest
}

// A nil producer selects the latest report with Git evidence, even if later nodes report other outputs.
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
		out := h.Outputs
		if h.RunOutcome != ticket.RunOutcomeComplete || h.ExitCode != 0 || out == nil ||
			(out.Commit == (runoutput.Commit{}) && out.PullRequest == (runoutput.PullRequest{})) {
			if producer != nil {
				break
			}
			continue
		}
		return deliveryEvidence{h.WorkflowExecutionID, h.DefinitionFingerprint, h.Stage, h.NodeVisitID, h.InvocationID, out.Commit, out.PullRequest}
	}
	return deliveryEvidence{}
}

func (e deliveryEvidence) validate() error {
	return session.ValidateOutputs(&runoutput.Outputs{Commit: e.commit, PullRequest: e.pullRequest})
}

func (e deliveryEvidence) commitSHA(branch string) string {
	if e.pullRequest.HeadBranch == branch {
		return strings.ToLower(e.pullRequest.HeadSHA)
	}
	return strings.ToLower(e.commit.SHA)
}
