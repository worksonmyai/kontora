package pipeline

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func actionGraph() *config.WorkflowGraph {
	return &config.WorkflowGraph{
		Version: 2, Entry: "package",
		Nodes: []config.WorkflowNode{
			{ID: "package", Type: "action", Mode: "ci/package"},
			{ID: "choose", Type: "condition", Command: "true"},
			{ID: "finish", Type: "end", Status: "done"},
			{ID: "inspect", Type: "end", Status: "paused"},
		},
		Edges: []config.WorkflowEdge{
			graphEdge("package", "review", "inspect"), graphEdge("package", "uploaded", "choose"),
			graphEdge("choose", "true", "finish"), graphEdge("choose", "false", "inspect"),
		},
	}
}

func TestGraphOverrideCannotSupplyActionProducer(t *testing.T) {
	for _, binding := range []string{"delivery.commit", "previous.outputs"} {
		t.Run(binding, func(t *testing.T) {
			graph := actionGraph()
			graph.Entry = "build"
			graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "build", Type: "agent"})
			graph.Nodes[0].Inputs = []string{binding}
			graph.Edges = append(graph.Edges, graphEdge("build", "complete", "package"))
			start := AdvanceGraph(graph, "", freshGraphState(), nil)
			_, err := SelectGraphNode(graph, start.Stage, start.State, "package")
			require.ErrorContains(t, err, binding)
			_, err = SkipGraphNode(graph, start.Stage, start.State)
			require.ErrorContains(t, err, binding)

			entered := AdvanceGraph(graph, start.Stage, start.State, completeGraphNode(start))
			require.NotNil(t, entered.State.Producer)
			same, err := SelectGraphNode(graph, entered.Stage, entered.State, "package")
			require.NoError(t, err)
			require.Nil(t, same.State)
		})
	}
}

func TestAdvanceGraphActionRoutesAndPreservesSummary(t *testing.T) {
	graph := actionGraph()
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "review", Type: "agent", Handoff: config.WorkflowHandoffPrevious})
	graph.Edges[2].To = "review"
	graph.Edges = append(graph.Edges, graphEdge("review", "complete", "finish"), graphEdge("review", "failed", "inspect"))
	start := AdvanceGraph(graph, "", freshGraphState(), nil)
	require.Equal(t, "action", start.Next.Type)
	require.Equal(t, "execution.1", start.State.VisitID)
	resume := AdvanceGraph(graph, start.Stage, start.State, nil)
	require.Equal(t, start.Next, resume.Next)
	require.Equal(t, start.State.VisitID, resume.State.VisitID)

	completion := completeGraphNode(start)
	completion.Port, completion.Summary = "uploaded", "Published the build artifact."
	completion.HookWarnings = []string{"warned"}
	decision := AdvanceGraph(graph, start.Stage, start.State, completion)
	require.False(t, decision.Rejected, decision.Reason)
	require.Equal(t, "uploaded", decision.Edges[0].Port)
	require.Equal(t, "choose", decision.Condition.ID)
	require.Equal(t, "package", decision.State.LastResult.NodeID)
	require.Equal(t, "complete", decision.State.LastResult.Outcome)
	require.Equal(t, 0, *decision.State.LastResult.ExitCode)
	require.Empty(t, decision.State.Handoff.DestinationVisitID)

	advance := ResolveGraphCondition(graph, decision.Stage, decision.State, GraphConditionResult{
		NodeID: decision.Stage, EvaluationID: "evaluation", ExitCode: 0,
	})
	require.False(t, advance.Rejected, advance.Reason)
	require.Equal(t, "review", advance.Next.ID)
	handoff := advance.State.Handoff
	require.Equal(t, completion.Summary, handoff.Summary)
	require.Empty(t, handoff.Verdict)
	require.Nil(t, handoff.Check)
	require.Equal(t, []string{"warned"}, handoff.HookWarnings)
	require.Equal(t, completion.VisitID, handoff.VisitID)
	require.Equal(t, completion.InvocationID, handoff.InvocationID)
	require.Equal(t, "execution.2", handoff.DestinationVisitID)
	require.Nil(t, advance.State.LastResult)
}

func TestAdvanceGraphActionRejectsInvalidCompletions(t *testing.T) {
	graph := actionGraph()
	for _, tc := range []struct {
		name, reason string
		change       func(*GraphCompletion)
	}{
		{"missing port", "requires a port", func(c *GraphCompletion) { c.Port = "" }},
		{"unknown port", "unknown port", func(c *GraphCompletion) { c.Port = "timeout" }},
		{"failed", "requires outcome complete", func(c *GraphCompletion) { c.Outcome = "failed" }},
		{"nonzero exit", "requires outcome complete", func(c *GraphCompletion) { c.ExitCode = 1 }},
		{"verdict", "requires outcome complete", func(c *GraphCompletion) { c.Verdict = "ok" }},
		{"interruption", "interrupted", func(c *GraphCompletion) { c.Interrupted = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := AdvanceGraph(graph, "", freshGraphState(), nil)
			completion := completeGraphNode(start)
			completion.Port = "uploaded"
			tc.change(completion)
			advance := AdvanceGraph(graph, start.Stage, start.State, completion)
			require.True(t, advance.Rejected)
			require.Contains(t, advance.Reason, tc.reason)
			require.Equal(t, ticket.StatusPaused, advance.Status)
			require.Equal(t, start.Stage, advance.Stage)
			require.Equal(t, start.State.VisitID, advance.State.VisitID)
			require.Empty(t, advance.Edges)
			require.Nil(t, advance.State.LastResult)
			require.Nil(t, advance.State.Handoff)
		})
	}
}

func TestSimulateGraphAction(t *testing.T) {
	graph := actionGraph()
	for _, tc := range []struct{ scenario, stop, cursor, reason string }{
		{`[{"node":"package","port":"review"}]`, "end", "inspect", ""},
		{`[{"node":"package","port":"uploaded"},{"node":"choose","exit_code":0}]`, "end", "finish", ""},
		{`[{"node":"package","port":"uploaded"},{"node":"choose","exit_code":0,"port":null}]`, "rejected", "choose", "port is only valid at an action"},
		{`[{"node":"package","port":"review","outcome":"complete"}]`, "rejected", "package", "action requires port"},
		{`[{"node":"package","port":"review","exit_code":null}]`, "rejected", "package", "action requires port"},
		{`[{"node":"package","port":"review","verdict":null}]`, "rejected", "package", "action requires port"},
		{`[{"node":"package","port":"review","wait":"review"}]`, "rejected", "package", "action requires port"},
		{`[{"node":"package"}]`, "rejected", "package", "action requires port"},
		{`[{"node":"package","port":"unknown"}]`, "rejected", "package", "action returned unknown port"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			var events []GraphScenarioEvent
			require.NoError(t, json.Unmarshal([]byte(tc.scenario), &events))
			result := SimulateGraph(graph, events)
			require.Equal(t, tc.stop, result.Stop, result.Reason)
			require.Equal(t, tc.cursor, result.Cursor)
			if tc.reason != "" {
				require.Contains(t, result.Reason, tc.reason)
			} else {
				require.Equal(t, events[0].Port, result.Transitions[0].Port)
			}
		})
	}
}

func TestPreflightGraphActionExploresEachPort(t *testing.T) {
	graph := actionGraph()
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "deploy", Type: "wait", Mode: "deployment", Environment: "staging"})
	graph.Edges[2].To = "deploy"
	graph.Edges = append(graph.Edges, graphEdge("deploy", "released", "finish"))
	result := PreflightGraph(graph, nil, 10)
	require.False(t, result.Inconclusive)
	require.Empty(t, result.Diagnostics)
	require.Equal(t, 6, result.Explored)
}
