package pipeline

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func artifactReviewGraph() *config.WorkflowGraph {
	return &config.WorkflowGraph{Version: 2, Entry: "review", Nodes: []config.WorkflowNode{
		{ID: "review", Type: "agent", Verdicts: []string{"approve", "changes"}},
		{ID: "map", Type: "artifact"}, {ID: "replay", Type: "artifact"},
		{ID: "approved", Type: "condition", When: &config.WorkflowCondition{Field: "verdict", Equals: "approve"}},
		{ID: "commit", Type: "agent", Handoff: config.WorkflowHandoffPrevious},
		{ID: "repair", Type: "agent", Handoff: config.WorkflowHandoffPrevious},
		{ID: "done", Type: "end", Status: "done"},
	}, Edges: []config.WorkflowEdge{
		graphEdge("review", "complete", "map"), graphEdge("map", "complete", "replay"),
		graphEdge("replay", "complete", "approved"), graphEdge("approved", "true", "commit"), graphEdge("approved", "false", "repair"),
		graphEdge("commit", "complete", "done"), graphEdge("repair", "complete", "done"),
	}}
}

func TestArtifactVisitsPreserveReview(t *testing.T) {
	g := artifactReviewGraph()
	for verdict, target := range map[string]string{"approve": "commit", "changes": "repair"} {
		t.Run(verdict, func(t *testing.T) {
			a := AdvanceGraph(g, "", freshGraphState(), nil)
			c := completeGraphNode(a)
			c.Verdict, c.Summary, c.HookWarnings = verdict, "review evidence", []string{"warn"}
			a = AdvanceGraph(g, a.Stage, a.State, c)
			for _, id := range []string{"map", "replay"} {
				require.Equal(t, id, a.Stage, a.Reason)
				require.Nil(t, a.State.LastResult)
				require.Equal(t, c.InvocationID, a.State.WorkResult.InvocationID)
				require.Equal(t, c.VisitID, a.State.WorkResult.VisitID)
				require.Empty(t, a.State.WorkHandoff.DestinationVisitID)
				page := completeGraphNode(a)
				page.Summary = "not a review"
				a = AdvanceGraph(g, id, reloadReleaseState(t, a.State), page)
			}
			require.Equal(t, target, a.Stage, a.Reason)
			require.Equal(t, "execution.4", a.State.VisitID)
			require.Equal(t, &ticket.GraphHandoff{ExecutionID: "execution", NodeID: "review", VisitID: c.VisitID,
				InvocationID: c.InvocationID, Verdict: verdict, Summary: c.Summary, DestinationVisitID: a.State.VisitID, HookWarnings: c.HookWarnings}, a.State.Handoff)
			done := AdvanceGraph(g, a.Stage, a.State, completeGraphNode(a))
			require.Equal(t, ticket.StatusDone, done.Status, done.Reason)
			require.Nil(t, done.State.WorkResult)
			require.Equal(t, target, done.State.LastResult.NodeID)
			sim := SimulateGraph(g, []GraphScenarioEvent{{Node: "review", Verdict: verdict}, {Node: "map"}, {Node: "replay"}})
			require.Equal(t, target, sim.Cursor, sim.Reason)
		})
	}
	for _, diagnostic := range PreflightGraph(g, nil, GraphPreflightLimit).Diagnostics {
		require.True(t, diagnostic.PausedInPlace, diagnostic.Reason)
	}
}

func TestArtifactFailureRetryAndOverride(t *testing.T) {
	g := artifactReviewGraph()
	a := AdvanceGraph(g, "", freshGraphState(), nil)
	c := completeGraphNode(a)
	c.Verdict = "changes"
	a = AdvanceGraph(g, a.Stage, a.State, c)
	failed := completeGraphNode(a)
	failed.Outcome = "failed"
	paused := AdvanceGraph(g, a.Stage, a.State, failed)
	require.True(t, paused.PausedInPlace, paused.Reason)
	require.Empty(t, paused.Edges)
	retry := AdvanceGraph(g, paused.Stage, paused.State, nil)
	require.Equal(t, a.State.VisitID, retry.State.VisitID)
	require.Equal(t, a.State.WorkResult, retry.State.WorkResult)
	require.Equal(t, a.State.WorkHandoff, retry.State.WorkHandoff)
	_, err := SkipGraphNode(g, a.Stage, a.State)
	require.Error(t, err, "skip to replay would orphan the condition")
	_, err = SelectGraphNode(g, a.Stage, a.State, "replay")
	require.Error(t, err)
	require.True(t, RequiresWorkProducer(g, "map"))
	require.False(t, RequiresWorkProducer(g, "review"))
	require.True(t, StartGraphAt(g, "map", freshGraphState()).Rejected)
	selection, err := SelectGraphNode(g, a.Stage, a.State, "review")
	require.NoError(t, err)
	require.Nil(t, selection.State.WorkResult)
	require.Nil(t, selection.State.WorkHandoff)
	g.Edges = append(g.Edges, graphEdge("map", "failed", "approved"))
	routed := AdvanceGraph(g, a.Stage, a.State, failed)
	require.Equal(t, "repair", routed.Stage, routed.Reason)
	require.Equal(t, "failed", routed.Edges[0].Port)
	require.Equal(t, c.InvocationID, routed.State.Handoff.InvocationID)
	g.Edges[1].To = "done"
	skip, err := SkipGraphNode(g, a.Stage, a.State)
	require.NoError(t, err)
	require.Equal(t, ticket.StatusDone, skip.Status)
	require.Nil(t, skip.State.WorkResult)
}

func TestArtifactStartsWithoutWork(t *testing.T) {
	g := artifactReviewGraph()
	g.Entry = "map"
	require.True(t, AdvanceGraph(g, "", freshGraphState(), nil).Rejected)
	g.Edges[2].To = "done"
	a := StartGraphAt(g, "map", freshGraphState())
	require.False(t, a.Rejected, a.Reason)
	for _, id := range []string{"map", "replay"} {
		require.Nil(t, a.State.WorkResult)
		a = AdvanceGraph(g, id, a.State, completeGraphNode(a))
	}
	require.Equal(t, ticket.StatusDone, a.Status, a.Reason)
	require.Nil(t, a.State.LastResult)
	sim := SimulateGraph(g, []GraphScenarioEvent{{Node: "map"}, {Node: "replay"}})
	require.Equal(t, "end", sim.Stop, sim.Reason)
}

func TestArtifactOverrideRespectsSpentLoop(t *testing.T) {
	g := artifactReviewGraph()
	g.Nodes = append(g.Nodes, config.WorkflowNode{ID: "budget", Type: "loop", Max: 1})
	g.Edges[1].To = "budget"
	g.Edges = append(g.Edges, graphEdge("budget", "repeat", "review"), graphEdge("budget", "exhausted", "replay"))
	// A fresh map visit goes through review before the condition. An
	// override after the repeat was spent would reach it without review.
	require.False(t, StartGraphAt(g, "map", freshGraphState()).Rejected)
	a := AdvanceGraph(g, "", freshGraphState(), nil)
	a.State.LoopCounts = map[string]int{"budget": 1}
	_, err := SelectGraphNode(g, a.Stage, a.State, "map")
	require.ErrorContains(t, err, "condition")
	require.Equal(t, "review", g.Edges[len(g.Edges)-2].To)
}

func TestArtifactEvidenceRequiresAcceptedPathAndHistory(t *testing.T) {
	g := artifactReviewGraph()
	a := AdvanceGraph(g, "", freshGraphState(), nil)
	c := completeGraphNode(a)
	c.Verdict = "changes"
	a = AdvanceGraph(g, a.Stage, a.State, c)
	a = AdvanceGraph(g, a.Stage, a.State, completeGraphNode(a))
	tk := &ticket.Ticket{Stage: a.Stage, GraphState: a.State, History: []ticket.HistoryEntry{
		{Stage: c.NodeID, InvocationID: c.InvocationID, WorkflowExecutionID: "execution", NodeVisitID: c.VisitID,
			DefinitionFingerprint: "definition", RunOutcome: ticket.RunOutcomeComplete, Verdict: c.Verdict},
		{Stage: "map", InvocationID: "page", NodeVisitID: "execution.2", WorkflowExecutionID: "execution", RunOutcome: ticket.RunOutcomeComplete},
	}}
	require.NoError(t, ValidateArtifactEvidence(tk, g))
	for name, mutate := range map[string]func(*ticket.Ticket){
		"missing path":       func(tk *ticket.Ticket) { tk.GraphState.Transitions = nil },
		"wrong edge":         func(tk *ticket.Ticket) { tk.GraphState.Transitions[0].To = "replay" },
		"wrong port":         func(tk *ticket.Ticket) { tk.GraphState.Transitions[1].Port = "failed" },
		"override":           func(tk *ticket.Ticket) { tk.GraphState.Overrides = []ticket.GraphOverride{{Revision: 2}} },
		"missing work":       func(tk *ticket.Ticket) { tk.GraphState.WorkResult = nil },
		"wrong visit":        func(tk *ticket.Ticket) { tk.GraphState.WorkResult.VisitID = "execution.2" },
		"wrong invocation":   func(tk *ticket.Ticket) { tk.History[0].InvocationID = "earlier" },
		"changed verdict":    func(tk *ticket.Ticket) { tk.History[0].Verdict = "approve" },
		"foreign history":    func(tk *ticket.Ticket) { tk.History[0].WorkflowExecutionID = "another" },
		"changed definition": func(tk *ticket.Ticket) { tk.History[0].DefinitionFingerprint = "changed" },
		"rejected run":       func(tk *ticket.Ticket) { tk.History[0].RunOutcome = ticket.RunOutcomeProtocolError },
		"wrong handoff":      func(tk *ticket.Ticket) { tk.GraphState.WorkHandoff.InvocationID = "page" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := tk.Clone()
			mutate(changed)
			require.Error(t, ValidateArtifactEvidence(changed, g))
			require.NoError(t, ValidateArtifactEvidence(tk, g))
		})
	}
}

func TestArtifactExitCodeHandoff(t *testing.T) {
	g := artifactReviewGraph()
	g.Nodes[0].Verdicts = nil
	g.Nodes[0].Completion = config.WorkflowCompletionExitCode
	g.Edges[2].To = "commit"
	a := AdvanceGraph(g, "", freshGraphState(), nil)
	c := completeGraphNode(a)
	tk := &ticket.Ticket{History: []ticket.HistoryEntry{{
		Stage: c.NodeID, InvocationID: c.InvocationID, WorkflowExecutionID: "execution", NodeVisitID: c.VisitID,
		DefinitionFingerprint: "definition", RunOutcome: ticket.RunOutcomeComplete,
		OutcomeReason: "agent exited with code 0", Summary: "runner message",
	}}}
	for _, stage := range []string{"map", "replay", "commit"} {
		a = AdvanceGraph(g, a.Stage, a.State, c)
		require.Equal(t, stage, a.Stage, a.Reason)
		tk.Stage, tk.GraphState = stage, a.State
		require.NoError(t, ValidateArtifactEvidence(tk, g))
		g.Nodes[0].Completion = ""
		require.Error(t, ValidateArtifactEvidence(tk, g))
		g.Nodes[0].Completion = config.WorkflowCompletionExitCode
		changed := tk.Clone()
		changed.History[0].OutcomeReason = "reported summary"
		require.Error(t, ValidateArtifactEvidence(changed, g))
		c = completeGraphNode(a)
	}
}

func TestArtifactSimulationKeepsWorkAndPluginInputs(t *testing.T) {
	g := releaseGraph()
	g.Nodes = append(g.Nodes, config.WorkflowNode{ID: "report", Type: "artifact"}, config.WorkflowNode{ID: "probe", Type: "condition", Command: "true"})
	g.Nodes[1].Inputs = []string{"delivery.commit"}
	g.Nodes[3].Inputs = []string{"previous.outputs"}
	g.Edges[0].To = "report"
	g.Edges = append(g.Edges, graphEdge("report", "complete", "probe"), graphEdge("probe", "true", "approve"), graphEdge("probe", "false", "end"))
	work := &runoutput.Outputs{Commit: runoutput.Commit{SHA: strings.Repeat("a", 40), Subject: "work"}}
	page := &runoutput.Outputs{Documents: []runoutput.Document{{Title: "Page", Path: "report.html"}}}
	sim := SimulateGraph(g, []GraphScenarioEvent{
		{Node: "ci", Port: "pass", Data: json.RawMessage(`{"commit":"first","attempt":1}`), Outputs: work},
		{Node: "report", Outputs: page}, {Node: "probe", ExitCode: new(0)}, {Node: "approve", Wait: "approved", Data: json.RawMessage(`{"approved":true}`)},
	})
	require.Equal(t, "deploy", sim.Cursor, sim.Reason)
	require.Len(t, sim.Bindings, 2)
	require.Equal(t, work.Commit.SHA, sim.Bindings[0].Inputs.Commit)
	require.Equal(t, work, sim.Bindings[1].Inputs.Outputs)
	require.Equal(t, "run-1", sim.Bindings[1].Inputs.Producer.InvocationID)
	require.Len(t, sim.PluginBindings, 3)
	require.Equal(t, "run-1", sim.PluginBindings[2].Occurrence)
	require.True(t, StartGraphAt(g, "report", freshGraphState()).Rejected)
}

func TestArtifactCheckPreflight(t *testing.T) {
	g := artifactReviewGraph()
	g.Nodes[0] = config.WorkflowNode{ID: "review", Type: "check"}
	g.Nodes[3].When = &config.WorkflowCondition{Field: "exit_code", Equals: 42}
	g.Edges[0].From.Port = "fail"
	g.Edges = append(g.Edges, graphEdge("review", "pass", "done"))
	for _, d := range PreflightGraph(g, nil, GraphPreflightLimit).Diagnostics {
		require.True(t, d.PausedInPlace, d.Reason)
	}
	sim := SimulateGraph(g, []GraphScenarioEvent{{Node: "review", ExitCode: new(42)}, {Node: "map"}, {Node: "replay"}})
	require.Equal(t, "commit", sim.Cursor, sim.Reason)
}
