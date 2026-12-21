package pipeline

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func toolAgentGraph() *config.WorkflowGraph {
	graph := releaseGraph()
	graph.Nodes[3] = config.WorkflowNode{
		ID: "review", Type: "agent", Stage: "review", Agent: "pi",
		Bindings: map[string]config.WorkflowBinding{"ci__": {Node: "ci", Port: "pass"}, "reviewer": {Node: "approve", Port: "approved"}},
		Accepts:  map[string]pluginwire.Contract{"ci__": graph.Nodes[0].Produces["pass"], "reviewer": graph.Nodes[1].Produces["approved"]},
	}
	graph.Edges[3] = graphEdge("budget", "repeat", "review")
	graph.Edges[5] = graphEdge("review", "complete", "ci")
	graph.Edges = append(graph.Edges, graphEdge("review", "failed", "end"))
	return graph
}

func TestAgentToolSnapshots(t *testing.T) {
	graph := toolAgentGraph()
	start := AdvanceGraph(graph, "", freshGraphState(), nil)
	ci := json.RawMessage(`{"commit":"first","attempt":1}`)
	wait := completeReleaseAction(graph, start, "pass", ci)
	review := ReleaseGraphWaitWithData(graph, wait.Stage, armApproval(wait, "approval-1"), "approved", json.RawMessage(`{"approved":true}`))
	require.NotNil(t, review.Next, review.Reason)
	state := reloadReleaseState(t, review.State)
	require.Equal(t, "approval-1", state.FrozenBindings["reviewer"].WaitID)
	require.Equal(t, "invocation-execution.1", state.FrozenBindings["ci__"].InvocationID)
	values, err := ValidateFrozenBindings(state, *review.Next)
	require.NoError(t, err)
	require.JSONEq(t, string(ci), string(values["ci__"]))
	require.JSONEq(t, `{"approved":true}`, string(values["reviewer"]))
	for _, kind := range []string{"timer", "check"} {
		t.Run(kind+" resume", func(t *testing.T) {
			ready := state.Clone()
			ready.Continuation = true
			ready.Wait = &ticket.WorkflowWait{ID: "wake", Kind: kind, Phase: "ready", ExecutionID: ready.ExecutionID,
				NodeID: review.Stage, VisitID: ready.VisitID, InvocationID: "review-1"}
			resumed, err := ValidateFrozenBindings(reloadReleaseState(t, ready), *review.Next)
			require.NoError(t, err)
			require.Equal(t, values, resumed)

			ready.Wait.FrozenBindings, ready.FrozenBindings = ready.FrozenBindings, nil
			_, err = ValidateFrozenBindings(ready, *review.Next)
			require.ErrorContains(t, err, `binding "ci__"`)
		})
	}
	retry := AdvanceGraph(graph, review.Stage, state, nil)
	require.NotNil(t, retry.Next, retry.Reason)
	require.Equal(t, review.State.FrozenBindings, retry.State.FrozenBindings)
	next := AdvanceGraph(graph, review.Stage, retry.State, completeGraphNode(retry))
	require.Empty(t, next.State.FrozenBindings)
	_, err = SelectGraphNode(graph, next.Stage, next.State, "review")
	require.ErrorContains(t, err, "bindings require results")

	for _, data := range []string{`{"commit":"first","attempt":1,"secret":"hidden"}`, `{"commit":1,"attempt":1}`} {
		result := state.PluginResults["ci"]
		result.Data = data
		state.PluginResults["ci"], state.FrozenBindings["ci__"] = result, result
		_, err := ValidateFrozenBindings(state, *review.Next)
		require.ErrorContains(t, err, `binding "ci__"`)
	}
	large := json.RawMessage(`{"commit":"` + strings.Repeat("a", 24<<10) + `","attempt":1}`)
	for _, alias := range []string{"extra", "more"} {
		review.Next.Bindings[alias] = review.Next.Bindings["ci__"]
		review.Next.Accepts[alias] = review.Next.Accepts["ci__"]
	}
	result := state.PluginResults["ci"]
	result.Data = string(large)
	state.PluginResults["ci"] = result
	for _, alias := range []string{"ci__", "extra", "more"} {
		state.FrozenBindings[alias] = result
	}
	_, err = ValidateFrozenBindings(state, *review.Next)
	require.ErrorContains(t, err, "64 KiB")
}

func TestSimulateAgentTools(t *testing.T) {
	graph := toolAgentGraph()
	events := []GraphScenarioEvent{
		{Node: "ci", Port: "pass", Data: json.RawMessage(`{"commit":"first","attempt":1}`)},
		{Node: "approve", Wait: "approved", Data: json.RawMessage(`{"approved":true}`)},
		{Node: "review", Outcome: "complete"},
		{Node: "ci", Port: "pass", Data: json.RawMessage(`{"commit":"next","attempt":2}`)},
		{Node: "approve", Wait: "approved"},
	}
	result := SimulateGraph(graph, events)
	require.Equal(t, "paused", result.Stop, result.Reason)
	require.Equal(t, ticket.StatusPaused, result.Status)
	require.Equal(t, "review", result.Cursor)
	require.Contains(t, result.Reason, `binding "reviewer"`)
	require.Len(t, result.PluginBindings, 4)
	require.Equal(t, []GraphScenarioPluginBinding{
		{Node: "review", Name: "ci__", Source: config.WorkflowBinding{Node: "ci", Port: "pass"}, Occurrence: "run-1"},
		{Node: "review", Name: "reviewer", Source: config.WorkflowBinding{Node: "approve", Port: "approved"}, Occurrence: "wait-2"},
	}, result.PluginBindings[1:3])
	require.Empty(t, PreflightGraph(graph, nil, GraphPreflightLimit).Diagnostics)
}
