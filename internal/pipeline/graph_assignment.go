package pipeline

import (
	"errors"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// ValidateSavedGraphAssignment checks whether a graph can represent a saved
// execution and cursor without following any edges or changing its state. It
// is not an admission check: paused and terminal cursors are valid to store.
func ValidateSavedGraphAssignment(graph *config.WorkflowGraph, stage string, state *ticket.GraphState) error {
	if state == nil || stage == "" {
		return errors.New("missing graph execution or cursor")
	}
	// validateInput updates revision/version on its working copy; nested saved
	// state is only read here.
	snapshot := *state
	a := GraphAdvance{Stage: stage, State: &snapshot}
	if reason := a.validateInput(graph); reason != "" {
		return errors.New(reason)
	}
	node, reason := a.prepareCursor(graph, nil)
	if reason != "" {
		return errors.New(reason)
	}
	if node.Type == "condition" && !node.CommandCondition() {
		// Being a valid result is not enough: declarative conditions also
		// constrain which producer and result they can interpret at this cursor.
		if _, reason := graphCondition(graph, node, a.State); reason != "" {
			return errors.New(reason)
		}
	}
	return nil
}
