package app

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestArtifactRetryAndWaitPreflight(t *testing.T) {
	cfg, repo, _, svc := workflowFixture(t)
	tk := repo.tickets["graph-1"].Ticket
	graph := cfg.Pipelines["graph"].Graph
	bindings := []string{"previous.outputs", "delivery.commit"}
	graph.Nodes = append(graph.Nodes,
		config.WorkflowNode{ID: "page", Type: "artifact", Agent: "claude-sonnet"},
		config.WorkflowNode{ID: "gate", Type: "wait", Mode: "ci/checks", Inputs: bindings, Timeout: config.Duration{Duration: time.Minute}},
	)
	graph.Edges = []config.WorkflowEdge{
		{From: config.WorkflowPort{Node: "write", Port: "complete"}, To: "page"},
		{From: config.WorkflowPort{Node: "page", Port: "complete"}, To: "gate"},
		{From: config.WorkflowPort{Node: "gate", Port: "timeout"}, To: "stop"},
	}
	start := pipeline.AdvanceGraph(graph, "", &ticket.GraphState{ExecutionID: "exec", DefinitionFingerprint: "fp"}, nil)
	require.False(t, start.Rejected, start.Reason)
	page := pipeline.AdvanceGraph(graph, start.Stage, start.State, &pipeline.GraphCompletion{
		NodeID: "write", VisitID: start.State.VisitID, InvocationID: "work", Outcome: "complete",
	})
	require.False(t, page.Rejected, page.Reason)
	require.NotNil(t, page.State.WorkResult)
	outputs := &runoutput.Outputs{Commit: runoutput.Commit{SHA: strings.Repeat("a", 40), Subject: "reviewed change"}}
	require.NoError(t, tk.SetField("history", []ticket.HistoryEntry{{WorkflowExecutionID: "exec", DefinitionFingerprint: "fp", Stage: "write", NodeVisitID: start.State.VisitID,
		InvocationID: "work", RunOutcome: ticket.RunOutcomeComplete, Outputs: outputs}}))
	require.NoError(t, tk.SetField("stage", page.Stage))
	require.NoError(t, tk.SetField("graph_state", page.State))
	tk.History[0].InvocationID = "other"
	require.ErrorIs(t, ValidateWorkflowReentry(cfg, tk), ErrInvalidState)
	tk.History[0].InvocationID = "work"
	_, err := svc.Retry(tk.ID)
	require.NoError(t, err)
	tk = repo.tickets[tk.ID].Ticket
	require.Equal(t, page.State.WorkResult, tk.GraphState.WorkResult)
	gate := pipeline.AdvanceGraph(graph, tk.Stage, tk.GraphState, &pipeline.GraphCompletion{
		NodeID: "page", VisitID: tk.GraphState.VisitID, InvocationID: "report", Outcome: "complete",
	})
	require.False(t, gate.Rejected, gate.Reason)
	require.NotNil(t, gate.Wait)
	s := gate.State
	s.Wait = &ticket.WorkflowWait{ID: "hold", Kind: "ci/checks", NodeID: "gate", ExecutionID: "exec", VisitID: s.VisitID,
		Repository: "repo", Worktree: "/checkout", RequiredCommit: outputs.Commit.SHA,
		Inputs: &ticket.WorkflowInputs{Bindings: bindings, Repository: "repo", Commit: outputs.Commit.SHA, Producer: s.Producer.Clone(), Outputs: outputs.Clone()}}
	// During replay the disk cursor can still be on the artifact. Its outputs
	// must not shadow the commit or previous.outputs of the work visit.
	tk.History = append(tk.History, ticket.HistoryEntry{WorkflowExecutionID: "exec", DefinitionFingerprint: "fp", Stage: "page", NodeVisitID: s.VisitID,
		InvocationID: "report", RunOutcome: ticket.RunOutcomeComplete, Outputs: &runoutput.Outputs{Documents: []runoutput.Document{{Title: "Page"}}}})
	require.NoError(t, ValidateWorkflowWaitEvidence(graph, tk, s))
	require.Equal(t, "page", tk.Stage)
	for _, corrupt := range []func(*ticket.GraphState){
		func(s *ticket.GraphState) { s.Transitions[0].To = "gate" },
		func(s *ticket.GraphState) { s.WorkResult = nil },
		func(s *ticket.GraphState) { s.Wait.Inputs.Producer.InvocationID = "report" },
		func(s *ticket.GraphState) { s.Wait.Inputs.Outputs = tk.History[1].Outputs },
	} {
		bad := s.Clone()
		corrupt(bad)
		require.Error(t, ValidateWorkflowWaitEvidence(graph, tk, bad))
	}
	// A cursor override cannot make the prior path eligible again.
	tk.GraphState.WorkResult = nil
	tk.GraphState.Overrides = []ticket.GraphOverride{{Kind: "set-stage", To: "page", Revision: tk.GraphState.Revision}}
	require.ErrorIs(t, ValidateWorkflowReentry(cfg, tk), ErrInvalidState)
	graph.Entry = "page"
	tk.GraphState = nil
	require.ErrorIs(t, ValidateWorkflowReentry(cfg, tk), ErrInvalidState)
	graph.Edges[1].To = "stop"
	require.NoError(t, ValidateWorkflowReentry(cfg, tk))
}
