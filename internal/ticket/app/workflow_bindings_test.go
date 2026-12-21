package app

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func bindingFixture(t *testing.T, consumer string) (*config.WorkflowGraph, *memRepo, *Service) {
	t.Helper()
	cfg, repo, _, svc := workflowFixture(t)
	tk := repo.tickets["graph-1"].Ticket
	commit := pluginwire.Contract{Version: 1, Fields: []pluginwire.Field{{Name: "commit", Type: "string", Required: true}}}
	passed := pluginwire.Contract{Version: 1, Fields: []pluginwire.Field{{Name: "passed", Type: "bool", Required: true}}}
	graph := cfg.Pipelines[tk.Pipeline].Graph
	graph.Nodes = []config.WorkflowNode{
		{ID: "build", Type: "action", Mode: "build/package", Produces: map[string]pluginwire.Contract{"ready": commit}},
		{ID: "ci", Type: "wait", Mode: "ci/checks", Produces: map[string]pluginwire.Contract{"pass": passed}},
		{ID: "release", Type: consumer, Mode: "release/submit",
			Bindings: map[string]config.WorkflowBinding{"artifact": {Node: "build", Port: "ready"}, "checks": {Node: "ci", Port: "pass"}},
			Accepts:  map[string]pluginwire.Contract{"artifact": commit, "checks": passed}},
	}
	build := ticket.PluginResult{ExecutionID: "run", DefinitionFingerprint: "definition", VisitID: "run.1", InvocationID: "invocation",
		NodeID: "build", Mode: "build/package", Port: "ready", Data: `{"commit":"00123"}`}
	checks := ticket.PluginResult{ExecutionID: "run", DefinitionFingerprint: "definition", VisitID: "run.1", WaitID: "ci-1",
		NodeID: "ci", Mode: "ci/checks", Port: "pass", Data: `{"passed":true}`}
	state := &ticket.GraphState{Version: 2, Revision: 5, ExecutionID: "run", DefinitionFingerprint: "definition", Visit: 1, VisitID: "run.1",
		PluginResults:  map[string]ticket.PluginResult{"build": build, "ci": checks},
		FrozenBindings: map[string]ticket.PluginResult{"artifact": build, "checks": checks},
		WaitHistory:    []ticket.WorkflowWait{{ID: checks.WaitID, NodeID: "ci", Kind: checks.Mode, ExecutionID: "run", VisitID: "run.1"}},
		Transitions: []ticket.GraphTransition{
			{From: "build", Port: "ready", To: "ci", Revision: 2},
			{From: "ci", Port: "pass", To: "release", Revision: 4, PluginResult: &checks},
		},
	}
	if consumer == "wait" {
		state.Wait = &ticket.WorkflowWait{ID: "wait", Kind: "release/submit", NodeID: "release", ExecutionID: "run", VisitID: "run.1",
			Phase: "pending", Disarmed: true, FrozenBindings: maps.Clone(state.FrozenBindings)}
	} else {
		state.Visit, state.VisitID = 2, "run.2"
	}
	require.NoError(t, tk.SetField("stage", "release"))
	require.NoError(t, tk.SetField("graph_state", state))
	require.NoError(t, tk.SetField("history", []ticket.HistoryEntry{{Stage: "build", WorkflowExecutionID: "run", DefinitionFingerprint: "definition",
		NodeVisitID: "run.1", InvocationID: "invocation", RunOutcome: ticket.RunOutcomeComplete, PluginResult: &build}}))
	return graph, repo, svc
}

func TestWorkflowBindingRetry(t *testing.T) {
	for _, consumer := range []string{"action", "wait"} {
		t.Run(consumer, func(t *testing.T) {
			graph, repo, svc := bindingFixture(t, consumer)
			before := repo.tickets["graph-1"].Ticket
			_, err := svc.Retry(before.ID)
			require.NoError(t, err)
			after := repo.tickets[before.ID].Ticket
			require.Equal(t, before.GraphState.FrozenBindings, after.GraphState.FrozenBindings)
			require.Equal(t, before.GraphState.VisitID, after.GraphState.VisitID)
			if consumer == "wait" {
				require.False(t, after.GraphState.Wait.Disarmed)
				require.Equal(t, before.GraphState.Wait.FrozenBindings, after.GraphState.Wait.FrozenBindings)
			}
			values, err := ValidateWorkflowBindings(graph, after, after.GraphState, graph.Nodes[2])
			require.NoError(t, err)
			require.JSONEq(t, `{"passed":true}`, string(values["checks"]))
			require.JSONEq(t, `{"commit":"00123"}`, string(values["artifact"]))
		})
	}
}

func TestWorkflowBindingRetryRefusesStaleEvidence(t *testing.T) {
	for _, tc := range []struct{ name, consumer, binding string }{
		{"missing frozen wait selection", "wait", "checks"},
		{"manual release after earlier success", "action", "checks"},
		{"override after producer", "action", "artifact"},
		{"interrupted invocation", "wait", "artifact"},
		{"imported producer", "action", "artifact"},
		{"changed producer mode", "wait", "checks"},
		{"changed definition", "action", "artifact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph, repo, svc := bindingFixture(t, tc.consumer)
			tk := repo.tickets["graph-1"].Ticket
			s := tk.GraphState.Clone()
			switch tc.name {
			case "missing frozen wait selection":
				delete(s.Wait.FrozenBindings, "checks")
			case "manual release after earlier success":
				manual := s.PluginResults["ci"]
				manual.WaitID, manual.Data = "ci-2", ""
				s.Transitions = append(s.Transitions, ticket.GraphTransition{From: "ci", Port: "pass", To: "release", Revision: 5, PluginResult: &manual})
			case "override after producer":
				s.Overrides = []ticket.GraphOverride{{Kind: "set-stage", To: "ci", Revision: 3}}
			case "interrupted invocation":
				latest := tk.History[0]
				latest.InvocationID, latest.RunOutcome, latest.PluginResult = "interrupted", ticket.RunOutcomeFailed, nil
				require.NoError(t, tk.SetField("history", append(tk.History, latest)))
			case "imported producer":
				require.NoError(t, tk.SetField("imported_history_count", 1))
			case "changed producer mode":
				graph.Nodes[1].Mode = "other/checks"
			case "changed definition":
				s.DefinitionFingerprint = "replacement"
			}
			require.NoError(t, tk.SetField("graph_state", s))
			_, err := svc.Retry(tk.ID)
			require.ErrorIs(t, err, ErrInvalidState)
			require.ErrorContains(t, err, tc.binding)
			require.ErrorContains(t, err, "workflow-restart")
			require.Empty(t, repo.saved)
		})
	}
}

func TestWorkflowBindingReplayUsesJournalDestination(t *testing.T) {
	graph, repo, _ := bindingFixture(t, "wait")
	tk := repo.tickets["graph-1"].Ticket
	journal, err := json.Marshal(tk.GraphState)
	require.NoError(t, err)
	var after ticket.GraphState
	require.NoError(t, json.Unmarshal(journal, &after))
	before := tk.Clone()
	before.Stage = "ci"
	before.GraphState.Wait = &before.GraphState.WaitHistory[0]
	before.GraphState.Transitions = before.GraphState.Transitions[:1]
	delete(before.GraphState.PluginResults, "ci")
	require.NoError(t, ValidateWorkflowWaitEvidence(graph, before, &after))
	after.Transitions[1].PluginResult.WaitID = "other"
	require.ErrorContains(t, ValidateWorkflowWaitEvidence(graph, before, &after), "checks")
}

func TestWorkflowBindingCancellationRetainsOnlyWaitHistory(t *testing.T) {
	_, repo, svc := bindingFixture(t, "wait")
	tk := repo.tickets["graph-1"].Ticket
	_, err := svc.SetStatus(tk.ID, ticket.StatusCancelled)
	require.NoError(t, err)
	cancelled := repo.tickets[tk.ID].Ticket
	require.Nil(t, cancelled.GraphState.FrozenBindings)
	require.Equal(t, tk.GraphState.Wait.FrozenBindings, cancelled.GraphState.WaitHistory[1].FrozenBindings)
	_, err = svc.SetStatus(tk.ID, ticket.StatusTodo)
	require.ErrorIs(t, err, ErrInvalidState)
	require.ErrorContains(t, err, "binding")
}
