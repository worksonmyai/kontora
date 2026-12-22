package daemon

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestArtifactDeploymentReplay(t *testing.T) {
	graph := &config.WorkflowGraph{Version: 2, Entry: "ship", Nodes: []config.WorkflowNode{
		{ID: "ship", Type: "agent", Agent: "dev", Stage: "ship"},
		{ID: "map", Type: "artifact", Agent: "dev"},
		{ID: "verify", Type: "wait", Mode: "deployment", Environment: "staging"},
		{ID: "end", Type: "end", Status: "done"},
	}, Edges: []config.WorkflowEdge{
		conditionTestEdge("ship", "complete", "map"), conditionTestEdge("map", "complete", "verify"),
		conditionTestEdge("verify", "released", "end"),
	}}
	state := &ticket.GraphState{Version: 2, ExecutionID: "exec", DefinitionFingerprint: "definition"}
	step := pipeline.AdvanceGraph(graph, "", state, nil)
	parked := &ticket.Ticket{Status: ticket.StatusPaused}
	for _, id := range []string{"ship", "map"} {
		require.Equal(t, id, step.Stage, step.Reason)
		invocation := "run-" + id
		visit := step.State.VisitID
		parked.History = append(parked.History, ticket.HistoryEntry{
			Stage: id, WorkflowExecutionID: state.ExecutionID, DefinitionFingerprint: state.DefinitionFingerprint,
			NodeVisitID: visit, InvocationID: invocation, RunOutcome: ticket.RunOutcomeComplete,
		})
		step = pipeline.AdvanceGraph(graph, id, step.State, &pipeline.GraphCompletion{
			NodeID: id, VisitID: visit, InvocationID: invocation, Outcome: "complete",
		})
	}
	require.NotNil(t, step.Wait, step.Reason)
	parked.Stage, parked.GraphState = step.Stage, step.State
	parked.GraphState.PendingDeployment = &ticket.DeploymentRegistration{NodeID: "verify", InvocationID: "run-map"}
	parked.History[0].Outputs = &runoutput.Outputs{Commit: runoutput.Commit{SHA: "0123456789012345678901234567890123456789", Subject: "Ship"}}
	require.NotNil(t, savedDeploymentDestination(graph, parked))
	require.Equal(t, parked.History[0].Outputs, workflowProducerOutputs(parked, &ticket.GraphState{
		ExecutionID: state.ExecutionID, DefinitionFingerprint: state.DefinitionFingerprint, Producer: step.State.WorkResult,
	}))
	for _, change := range []func(*ticket.Ticket){
		func(tk *ticket.Ticket) { tk.History[0].InvocationID = "other" },
		func(tk *ticket.Ticket) { tk.GraphState.WorkResult.VisitID = "other" },
		func(tk *ticket.Ticket) { tk.GraphState.Transitions[0].From = "other" },
	} {
		changed := parked.Clone()
		change(changed)
		require.Nil(t, savedDeploymentDestination(graph, changed))
	}
}
