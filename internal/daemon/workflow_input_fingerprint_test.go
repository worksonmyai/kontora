package daemon

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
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

			node.Inputs = nil
			node.PackageIdentity = "ci:v1"
			contract := pluginwire.Contract{Version: 1, Fields: []pluginwire.Field{{Name: "sha", Type: "string", Required: true}}}
			node.Produces = map[string]pluginwire.Contract{"pass": contract}
			require.Equal(t, unbound, fingerprint())
			graph.Nodes = append(graph.Nodes, config.WorkflowNode{
				ID: "deploy", Type: "action", Mode: "release/deploy", PackageIdentity: "deployment:v1",
				Bindings: map[string]config.WorkflowBinding{"checks": {Node: "checks", Port: "pass"}},
				Accepts:  map[string]pluginwire.Contract{"checks": contract},
			}, config.WorkflowNode{ID: "other", Type: "wait", Mode: "other/checks"})
			bound := fingerprint()
			graph.Nodes[2].PackageIdentity = "other:v2"
			require.Equal(t, bound, fingerprint())
			for i := range 2 {
				identity := graph.Nodes[i].PackageIdentity
				graph.Nodes[i].PackageIdentity = identity + "-replacement"
				require.NotEqual(t, bound, fingerprint())
				graph.Nodes[i].PackageIdentity = identity
			}
			contract.Version++
			graph.Nodes[0].Produces["pass"] = contract
			require.NotEqual(t, bound, fingerprint())
			graph.Nodes[0].PackageIdentity = ""
			_, err := workflowFingerprint(&config.Config{}, &ticket.Ticket{}, graph)
			require.ErrorContains(t, err, "package identity")
		})
	}
}
