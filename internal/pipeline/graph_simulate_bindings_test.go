package pipeline

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestSimulatePluginBindingsAcrossLoop(t *testing.T) {
	const scenario = `[
		{"node":"ci","port":"pass","data":{"commit":"first","attempt":1}},
		{"node":"approve","wait":"approved","data":{"approved":true}},
		{"node":"deploy","port":"again"},
		{"node":"ci","port":"pass","data":{"commit":"second","attempt":2}},
		{"node":"approve","wait":"approved","data":{"approved":true}},
		{"node":"deploy","port":"ok"}
	]`
	var events []GraphScenarioEvent
	require.NoError(t, json.Unmarshal([]byte(scenario), &events))
	graph := releaseGraph()
	graph.Edges = append(graph.Edges, graphEdge("deploy", "ok", "end"))
	result := SimulateGraph(graph, events)
	require.Equal(t, "end", result.Stop, result.Reason)
	var occurrences []string
	for _, binding := range result.PluginBindings {
		occurrences = append(occurrences, binding.Node+"/"+binding.Name+"/"+binding.Occurrence)
	}
	require.Equal(t, []string{
		"approve/checks/run-1", "deploy/approval/wait-2", "deploy/checks/run-1",
		"approve/checks/run-4", "deploy/approval/wait-5", "deploy/checks/run-4",
	}, occurrences)

	for _, tc := range []struct {
		index         int
		node, binding string
	}{
		{3, "approve", "checks"}, {4, "deploy", "approval"},
	} {
		t.Run("missing "+tc.binding, func(t *testing.T) {
			missing := slices.Clone(events)
			missing[tc.index].Data = nil
			result := SimulateGraph(graph, missing[:tc.index+1])
			require.Equal(t, "paused", result.Stop, result.Reason)
			require.Equal(t, tc.node, result.Cursor)
			require.Equal(t, ticket.StatusPaused, result.Status)
			require.Contains(t, result.Reason, tc.binding)
			require.NotContains(t, result.Reason, "workflow-restart")
			require.Equal(t, tc.node, result.Transitions[len(result.Transitions)-1].To)
			trailing := SimulateGraph(graph, missing)
			require.Equal(t, "rejected", trailing.Stop)
			require.Contains(t, trailing.Reason, tc.binding)
			require.Equal(t, result.Transitions, trailing.Transitions)
		})
	}
}

func TestSimulatePluginDataRejections(t *testing.T) {
	for _, tc := range []struct {
		name  string
		graph *config.WorkflowGraph
		event GraphScenarioEvent
		data  string
	}{
		{"null", releaseGraph(), GraphScenarioEvent{Node: "ci", Port: "pass"}, `null`},
		{"wrong type", releaseGraph(), GraphScenarioEvent{Node: "ci", Port: "pass"}, `{"commit":"first","attempt":"1"}`},
		{"missing field", releaseGraph(), GraphScenarioEvent{Node: "ci", Port: "pass"}, `{}`},
		{"too large", releaseGraph(), GraphScenarioEvent{Node: "ci", Port: "pass"}, `{"commit":"` + strings.Repeat("a", pluginwire.MaxResultDataBytes) + `","attempt":1}`},
		{"undeclared action", actionGraph(), GraphScenarioEvent{Node: "package", Port: "uploaded"}, `{}`},
		{"undeclared wait", declaredWaitGraph("ci/checks"), GraphScenarioEvent{Node: "wait", Wait: "pass"}, `{}`},
		{"timeout", declaredWaitGraph("ci/checks"), GraphScenarioEvent{Node: "wait", Wait: "timeout"}, `{}`},
		{"human release", declaredWaitGraph("human"), GraphScenarioEvent{Node: "wait", Wait: "released"}, `{}`},
		{"agent", simulationInputsGraph(), GraphScenarioEvent{Node: "build"}, `{}`},
		{"check", commandConditionSimulationGraph(), GraphScenarioEvent{Node: "check", ExitCode: new(0)}, `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.event.Data = json.RawMessage(tc.data)
			result := SimulateGraph(tc.graph, []GraphScenarioEvent{tc.event})
			require.Equal(t, "rejected", result.Stop, result.Reason)
			require.Contains(t, result.Reason, "event 1:")
			require.Contains(t, result.Reason, "data")
			require.Empty(t, result.Transitions)
		})
	}
	result := SimulateGraph(commandConditionSimulationGraph(), []GraphScenarioEvent{
		{Node: "check", ExitCode: new(1)}, {Node: "probe", ExitCode: new(0), Data: json.RawMessage(`{}`)},
	})
	require.Equal(t, "rejected", result.Stop)
	require.Contains(t, result.Reason, "event 2: data")
}

func TestPreflightPluginBindings(t *testing.T) {
	graph := releaseGraph()
	result := PreflightGraph(graph, nil, GraphPreflightLimit)
	require.False(t, result.Inconclusive)
	require.Empty(t, result.Diagnostics)
	require.Equal(t, 12, result.Explored, "entry, three CI runs with two approval ports each, and two deployments")
	require.Equal(t, releaseGraph(), graph)

	// Both CI ports reach the same wait. Only one can supply the next binding.
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "gate", Type: "wait", Mode: "human"})
	graph.Edges[0].To = "gate"
	graph.Edges = append(graph.Edges, graphEdge("ci", "fail", "gate"), graphEdge("gate", "released", "approve"))
	result = PreflightGraph(graph, nil, GraphPreflightLimit)
	require.Len(t, result.Diagnostics, 1)
	d := result.Diagnostics[0]
	require.True(t, d.Warning)
	require.Equal(t, "approve", d.Node)
	require.Contains(t, d.Reason, `binding "checks"`)
	require.Equal(t, "fail", d.Path()[0].Port)
}

func TestPreflightUnusedPluginResultsDoNotSplitPaths(t *testing.T) {
	graph := actionGraph()
	graph.Nodes[0].Produces = map[string]pluginwire.Contract{"uploaded": releaseGraph().Nodes[0].Produces["pass"]}
	graph.Edges[0].To = "choose"
	result := PreflightGraph(graph, nil, 5)
	require.False(t, result.Inconclusive, "the two action ports lead to the same command condition")
	require.Equal(t, 5, result.Explored)
}
