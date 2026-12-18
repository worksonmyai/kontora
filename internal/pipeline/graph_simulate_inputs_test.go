package pipeline

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func simulationInputsGraph() *config.WorkflowGraph {
	return &config.WorkflowGraph{Version: 2, Entry: "build", Nodes: []config.WorkflowNode{
		{ID: "build", Type: "agent"},
		{ID: "publish", Type: "action", Mode: "ci/publish", Inputs: []string{"worktree", "commit", "previous.outputs"}},
		{ID: "choose", Type: "condition", Command: "true"},
		{ID: "checks", Type: "wait", Mode: "ci/checks", Timeout: config.Duration{Duration: time.Hour}, Inputs: []string{"delivery.commit"}},
		{ID: "report", Type: "action", Mode: "ci/report", Inputs: []string{"previous.outputs"}},
		{ID: "end", Type: "end", Status: "done"},
	}, Edges: []config.WorkflowEdge{
		graphEdge("build", "complete", "publish"), graphEdge("build", "failed", "end"),
		graphEdge("publish", "ok", "choose"), graphEdge("choose", "true", "checks"), graphEdge("choose", "false", "end"),
		graphEdge("checks", "pass", "report"), graphEdge("checks", "timeout", "end"), graphEdge("report", "ok", "end"),
	}}
}

func TestSimulateWorkflowInputs(t *testing.T) {
	const scenario = `[
		{"node":"build","outputs":{"commit":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","subject":"Build"}}},
		{"node":"publish","port":"ok","outputs":{"pull_request":{"url":"https://github.com/test/repo/pull/42","head_branch":"test","base_branch":"main","head_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}},
		{"node":"choose","exit_code":0},
		{"node":"checks","wait":"pass","outputs":{"ci":[{"name":"build","status":"passed","sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","url":"https://ci.test/42"}]}},
		{"node":"report","port":"ok"}
	]`
	var events []GraphScenarioEvent
	require.NoError(t, json.Unmarshal([]byte(scenario), &events))
	graph := simulationInputsGraph()
	result := SimulateGraph(graph, events)
	require.Equal(t, "end", result.Stop, result.Reason)
	require.Len(t, result.Bindings, 3)
	publish, checks, report := result.Bindings[0], result.Bindings[1], result.Bindings[2]
	require.Equal(t, graph.Nodes[1].Inputs, publish.Inputs.Bindings)
	require.Equal(t, "build", publish.Inputs.Producer.NodeID)
	require.Equal(t, events[0].Outputs, publish.Inputs.Outputs)
	require.Empty(t, publish.Inputs.Commit, "commit selects checkout HEAD, not the preceding delivery")
	require.Equal(t, "publish", checks.Inputs.Producer.NodeID)
	require.Equal(t, strings.Repeat("b", 40), checks.Inputs.Commit)
	require.Nil(t, checks.Inputs.Outputs, "delivery.commit does not bind the full report")
	require.Equal(t, events[3].Outputs, result.Transitions[3].Outputs)
	require.Equal(t, checks.Inputs.Producer, report.Inputs.Producer)
	require.Equal(t, events[1].Outputs, report.Inputs.Outputs, "the probe does not replace the preceding executable")
	events[1].Outputs.PullRequest.HeadSHA = "changed"
	events[3].Outputs.CI[0].Status = "changed"
	require.Equal(t, checks.Inputs.Commit, report.Inputs.Outputs.PullRequest.HeadSHA)
	require.Equal(t, "passed", result.Transitions[3].Outputs.CI[0].Status)
}

func TestSimulateMissingWorkflowEvidence(t *testing.T) {
	commit := &runoutput.Outputs{Commit: runoutput.Commit{SHA: strings.Repeat("a", 40), Subject: "Build"}}
	document := &runoutput.Outputs{Documents: []runoutput.Document{{Title: "Report", Path: "report.txt"}}}
	for _, tc := range []struct {
		name           string
		build, publish *runoutput.Outputs
		cursor, reason string
	}{
		{"missing outputs", nil, nil, "publish", "previous.outputs"},
		{"earlier commit", commit, nil, "checks", "delivery.commit"},
		{"wrong report", commit, document, "checks", "delivery.commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := []GraphScenarioEvent{{Node: "build", Outputs: tc.build}}
			if tc.build != nil {
				events = append(events, GraphScenarioEvent{Node: "publish", Port: "ok", Outputs: tc.publish}, GraphScenarioEvent{Node: "choose", ExitCode: new(0)})
			}
			result := SimulateGraph(simulationInputsGraph(), events)
			require.Equal(t, "paused", result.Stop)
			require.Equal(t, ticket.StatusPaused, result.Status)
			require.Equal(t, tc.cursor, result.Cursor)
			require.Contains(t, result.Reason, tc.reason)
			require.Len(t, result.Transitions, len(events))
		})
	}
}

func TestSimulateRejectsInvalidOutputs(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"other":1}`, `{"commit":{},"commit":{}}`, `{"commit":{"sha":"bad","subject":"test"}}`, `{"commit":{"sha":"` + strings.Repeat("a", 40) + `","subject":"` + strings.Repeat("x", session.MaxResultBytes) + `"}}`} {
		var event GraphScenarioEvent
		require.Error(t, json.Unmarshal([]byte(`{"node":"test","outputs":`+raw+`}`), &event))
	}
	for _, tc := range []struct {
		name  string
		graph *config.WorkflowGraph
		event GraphScenarioEvent
	}{
		{"failed agent", simulationInputsGraph(), GraphScenarioEvent{Node: "build", Outcome: "failed"}},
		{"check", commandConditionSimulationGraph(), GraphScenarioEvent{Node: "check", ExitCode: new(0)}},
		{"timeout", declaredWaitGraph("ci/checks"), GraphScenarioEvent{Node: "wait", Wait: "timeout"}},
		{"manual", declaredWaitGraph("human"), GraphScenarioEvent{Node: "wait", Wait: "released"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.event.Outputs = &runoutput.Outputs{Commit: runoutput.Commit{SHA: strings.Repeat("a", 40), Subject: "Build"}}
			result := SimulateGraph(tc.graph, []GraphScenarioEvent{tc.event})
			require.Equal(t, "rejected", result.Stop)
			require.Contains(t, result.Reason, "outputs require")
			require.Empty(t, result.Transitions)
		})
	}
}

func TestPreflightWorkflowInputs(t *testing.T) {
	for _, binding := range []string{"worktree", "commit"} {
		graph := declaredWaitGraph("ci/checks")
		graph.Nodes[0].Inputs = []string{binding}
		result := PreflightGraph(graph, nil, GraphPreflightLimit)
		require.Len(t, result.Diagnostics, 1)
		require.Contains(t, result.Diagnostics[0].Reason, "requires an existing checkout")
	}
	graph := simulationInputsGraph()
	require.Empty(t, PreflightGraph(graph, nil, GraphPreflightLimit).Diagnostics)
	graph.Edges[1].To = "publish"
	result := PreflightGraph(graph, nil, GraphPreflightLimit)
	require.Len(t, result.Diagnostics, 1)
	d := result.Diagnostics[0]
	require.True(t, d.Warning)
	require.Equal(t, "publish", d.Node)
	require.Equal(t, "failed", d.Producer.Outcome)
	require.Contains(t, d.Reason, "previous.outputs")
	require.Equal(t, "failed", d.Path()[0].Port)
	graph.Edges[1].To = "end"
	graph.Nodes[1] = config.WorkflowNode{ID: "publish", Type: "check"}
	graph.Edges[2].From.Port = "pass"
	graph.Edges = append(graph.Edges, graphEdge("publish", "fail", "end"))
	result = PreflightGraph(graph, nil, GraphPreflightLimit)
	require.Len(t, result.Diagnostics, 1)
	d = result.Diagnostics[0]
	require.Equal(t, "checks", d.Node)
	require.Equal(t, "publish", d.Producer.NodeID)
	require.Contains(t, d.Reason, "delivery.commit")
}
