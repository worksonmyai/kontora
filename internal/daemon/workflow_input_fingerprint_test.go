package daemon

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestWorkflowInputFingerprint(t *testing.T) {
	for _, kind := range []string{"action", "wait"} {
		t.Run(kind, func(t *testing.T) {
			graph := &config.WorkflowGraph{Version: 2, Entry: "checks", Nodes: []config.WorkflowNode{
				{ID: "checks", Type: kind, Mode: "ci/checks"},
			}}
			fingerprint := func() string {
				got, err := workflowFingerprint(&config.Config{}, &ticket.Ticket{}, graph)
				require.NoError(t, err)
				return got
			}
			unbound := fingerprint()
			node := &graph.Nodes[0]
			node.Inputs = []string{"worktree", "commit"}
			checkout := fingerprint()
			require.NotEqual(t, unbound, checkout)
			require.Equal(t, []string{"worktree", "commit"}, node.Inputs)
			slices.Reverse(node.Inputs)
			require.Equal(t, checkout, fingerprint())
			node.Inputs[0] = "delivery.commit"
			require.NotEqual(t, checkout, fingerprint())
		})
	}
}
