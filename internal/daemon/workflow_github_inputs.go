package daemon

import (
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// A fork can contain the same commit. Give the probe the repository from the
// verified delivery without exposing the rest of the producer's outputs.
func workflowDeliveryRepository(t *ticket.Ticket, state *ticket.GraphState, node config.WorkflowNode) string {
	if node.PreviousInput() != "delivery.commit" {
		return ""
	}
	outputs := workflowProducerOutputs(t, state)
	if outputs == nil || outputs.PullRequest.URL == "" {
		return ""
	}
	link, ok := parseGitHubPRURL(outputs.PullRequest.URL)
	if !ok {
		return ""
	}
	return "github.com/" + link.repo
}
