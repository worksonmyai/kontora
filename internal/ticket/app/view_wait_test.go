package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestWaitViewPreservesProvenanceAndDetachesEvidence(t *testing.T) {
	cfg := &config.Config{Pipelines: map[string]config.PipelineDefinition{}}
	tk := &ticket.Ticket{Status: ticket.StatusPaused, Stage: "work", GraphState: &ticket.GraphState{ExecutionID: "exec", VisitID: "visit", WakeCount: 2,
		Wait: &ticket.WorkflowWait{ID: "current", Receipt: &ticket.WorkflowReceipt{ID: "current-receipt"}},
		Wake: &ticket.WakeContext{Count: 2}, WaitHistory: []ticket.WorkflowWait{{ID: "past", Receipt: &ticket.WorkflowReceipt{ID: "past-receipt"}}}},
		History: []ticket.HistoryEntry{
			{Stage: "work", WorkflowExecutionID: "exec", NodeVisitID: "visit", RunOutcome: ticket.RunOutcomeWaiting, NextStep: "continue", Wait: &ticket.WorkflowWait{ID: "past"}},
			{Stage: "work", WorkflowExecutionID: "exec", NodeVisitID: "visit", Continuation: true, RunOutcome: ticket.RunOutcomeFailed, Wake: &ticket.WakeContext{Count: 1, Receipt: &ticket.WorkflowReceipt{ID: "wake-receipt"}}},
			{Stage: "work", WorkflowExecutionID: "exec", NodeVisitID: "visit", Verdict: "ok", RunOutcome: ticket.RunOutcomeComplete},
		},
	}
	list := BuildView(cfg, tk, false)
	require.False(t, list.ExecutionActive)
	require.NotNil(t, list.GraphExecution.Wait)
	require.Empty(t, list.GraphExecution.WaitHistory)
	require.Empty(t, list.History)
	detail := BuildView(cfg, tk, true)
	require.Equal(t, []int{1, 1, 2}, []int{detail.History[0].VisitAttempt, detail.History[1].VisitAttempt, detail.History[2].VisitAttempt})
	require.Equal(t, 1, detail.GraphExecution.Attempt)
	require.Equal(t, "continue", detail.History[0].NextStep)
	require.Equal(t, "ok", detail.History[2].Verdict)
	require.True(t, detail.History[1].Continuation)
	detail.GraphExecution.Wait.Receipt.ID = "changed"
	detail.GraphExecution.WaitHistory[0].Receipt.ID = "changed"
	detail.History[1].Wake.Receipt.ID = "changed"
	require.Equal(t, "current-receipt", tk.GraphState.Wait.Receipt.ID)
	require.Equal(t, "past-receipt", tk.GraphState.WaitHistory[0].Receipt.ID)
	require.Equal(t, "wake-receipt", tk.History[1].Wake.Receipt.ID)
}

func TestTicketViewsOmitPluginResults(t *testing.T) {
	cfg := &config.Config{}
	result := ticket.PluginResult{NodeID: "checks", WaitID: "ci", Data: `{"commit":"private-value"}`}
	bindings := map[string]ticket.PluginResult{"checks": result}
	wait := ticket.WorkflowWait{ID: "approve", Kind: "approval/review", FrozenBindings: bindings}
	edges := []ticket.GraphTransition{{From: "checks", Port: "pass", To: "approve", PluginResult: &result}}
	tk := &ticket.Ticket{GraphState: &ticket.GraphState{
		Wait: &wait, WaitHistory: []ticket.WorkflowWait{wait}, PluginResults: bindings, FrozenBindings: bindings, Transitions: edges,
		PreviousExecutions: []ticket.GraphEvidence{{Wait: &wait, WaitHistory: []ticket.WorkflowWait{wait}, Transitions: edges}},
	}, History: []ticket.HistoryEntry{{Wait: &wait, PluginResult: &result}}}
	before := tk.Clone()
	board := NewBoardRecord(tk)
	for name, view := range map[string]View{
		"board": board.View(cfg), "list": BuildView(cfg, tk, false), "overview": BuildOverview(cfg, tk), "detail": BuildView(cfg, tk, true),
	} {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(view)
			require.NoError(t, err)
			require.NotContains(t, string(data), "private-value")
			require.NotContains(t, string(data), "frozen_bindings")
			require.NotContains(t, string(data), "plugin_result")
			require.Equal(t, "approve", view.GraphExecution.Wait.ID)
			require.Equal(t, "pass", view.GraphExecution.SelectedEdges[0].Port)
		})
	}
	require.Equal(t, before, tk)
}

func TestWaitingContinuationDoesNotAdvanceCurrentAttempt(t *testing.T) {
	tk := &ticket.Ticket{Status: ticket.StatusTodo, GraphState: &ticket.GraphState{ExecutionID: "exec", VisitID: "visit", Continuation: true}, History: []ticket.HistoryEntry{{WorkflowExecutionID: "exec", NodeVisitID: "visit", RunOutcome: ticket.RunOutcomeWaiting}}}
	require.Zero(t, graphVisitAttempt(tk))
	tk.GraphState.Continuation = false
	tk.Status = ticket.StatusInProgress
	tk.GraphState.Wake = &ticket.WakeContext{WaitID: "wait"}
	tk.History[0].Wait = &ticket.WorkflowWait{ID: "wait"}
	require.Zero(t, graphVisitAttempt(tk), "binding consumes the flag but does not create a retry")
	require.True(t, graphVisitContinuation(tk))
	tk.Status = ticket.StatusTodo
	tk.History = append(tk.History, ticket.HistoryEntry{WorkflowExecutionID: "exec", NodeVisitID: "visit", Continuation: true, RunOutcome: ticket.RunOutcomeFailed})
	require.Equal(t, 1, graphVisitAttempt(tk))
}

func TestWaitGraphDefinitionProjection(t *testing.T) {
	graph := &config.WorkflowGraph{Nodes: []config.WorkflowNode{
		{ID: "work", Type: "agent", Wake: &config.WorkflowWake{Max: 3, CheckTimeout: config.Duration{Duration: time.Minute}}},
		{ID: "deploy", Type: "wait", Mode: "deployment", Environment: "production", Timeout: config.Duration{Duration: time.Hour}},
		{ID: "ci", Type: "wait", Mode: "ci/checks", Poll: &config.Duration{Duration: 2 * time.Minute}, With: []byte(`{"job":"lint"}`)},
	}}
	view := BuildGraphDefinition(graph)
	require.Equal(t, 3, view.Nodes[0].Wake.Max)
	require.Equal(t, "1m0s", view.Nodes[0].Wake.CheckTimeout)
	require.Equal(t, "deployment", view.Nodes[1].Mode)
	require.Equal(t, "production", view.Nodes[1].Environment)
	require.Equal(t, "1h0m0s", view.Nodes[1].Timeout)
	require.Equal(t, "ci/checks", view.Nodes[2].Mode)
	require.Equal(t, "2m0s", view.Nodes[2].Poll)
	require.JSONEq(t, `{"job":"<redacted>"}`, string(view.Nodes[2].With), "mask settings when no descriptor is available")
	view.Nodes[2].With[0] = ' '
	require.JSONEq(t, `{"job":"lint"}`, string(graph.Nodes[2].With))
}

func TestPluginWaitSettingsRedactedInGraphViews(t *testing.T) {
	const input = `
agents: {claude: {binary: claude}}
plugins: {ci: {}}
pipelines:
  work:
    version: 2
    entry: check
    nodes:
      - {id: check, type: wait, mode: ci/checks, timeout: 1h, with: {token: private-value, job: lint}}
      - {id: end, type: end, status: done}
    edges:
      - {from: {node: check, port: timeout}, to: end}
`
	describe := func(context.Context, string, string) (pluginwire.Descriptor, error) {
		return pluginwire.Descriptor{WaitModes: []pluginwire.WaitModeDescriptor{{
			Mode: "checks", DefaultPoll: "1m", MinPoll: "30s", Fields: []pluginwire.Field{
				{Name: "token", Type: "string", Sensitive: true}, {Name: "job", Type: "string"},
			},
		}}}, nil
	}
	cfg, err := config.LoadReader(strings.NewReader(input), config.WithCatalogResolver(catalog.Resolver(t.Context(), describe)))
	require.NoError(t, err)
	graph := cfg.Pipelines["work"].Graph
	want := `{"token":"<redacted>","job":"lint"}`
	require.JSONEq(t, want, string(BuildGraphDefinitionWithCatalog(graph, cfg.PluginCatalog()).Nodes[0].With))
	for _, detail := range []bool{false, true} {
		v := BuildView(cfg, &ticket.Ticket{Pipeline: "work"}, detail)
		require.JSONEq(t, want, string(v.GraphDefinition.Nodes[0].With))
		data, err := json.Marshal(v)
		require.NoError(t, err)
		require.NotContains(t, string(data), "private-value")
	}
	require.JSONEq(t, `{"token":"private-value","job":"lint"}`, string(graph.Nodes[0].With))
}

func TestPluginWaitProjectionOnlyShowsRunnablePoll(t *testing.T) {
	deadline := time.Date(2030, 1, 1, 0, 0, 0, 1, time.UTC)
	poll := deadline.Add(-time.Nanosecond)
	for _, tc := range []struct {
		name, phase string
		status      ticket.Status
		next        time.Time
		disarmed    bool
		show        bool
	}{
		{name: "before deadline", phase: "pending", status: ticket.StatusPaused, next: poll, show: true},
		{name: "at deadline", phase: "pending", status: ticket.StatusPaused, next: deadline},
		{name: "after deadline", phase: "pending", status: ticket.StatusPaused, next: deadline.Add(time.Second)},
		{name: "disarmed", phase: "pending", status: ticket.StatusPaused, next: poll, disarmed: true},
		{name: "not pending", phase: "ready", status: ticket.StatusPaused, next: poll},
		{name: "archived", phase: "pending", status: ticket.StatusArchived, next: poll},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := ticket.WorkflowWait{Kind: "ci/checks", Phase: tc.phase, Disarmed: tc.disarmed, Deadline: deadline,
				NextPoll: tc.next, ProbeSummary: "short", Output: "short\ndetail"}
			tk := &ticket.Ticket{Status: tc.status, GraphState: &ticket.GraphState{
				Wait: &w, WaitHistory: []ticket.WorkflowWait{w}, PreviousExecutions: []ticket.GraphEvidence{{
					Wait: &w, WaitHistory: []ticket.WorkflowWait{w},
				}},
			}, History: []ticket.HistoryEntry{{Wait: &w}}}
			v := BuildView(&config.Config{}, tk, true)
			x := v.GraphExecution
			waitJSON, err := json.Marshal(x.Wait)
			require.NoError(t, err)
			if tc.show {
				require.Equal(t, tc.next, x.Wait.NextPoll)
				require.Contains(t, string(waitJSON), `"next_poll":`)
			} else {
				require.NotContains(t, string(waitJSON), `"next_poll":`)
			}
			require.Contains(t, string(waitJSON), `"probe_summary":"short"`)
			require.Equal(t, "short\ndetail", x.Wait.Output)
			require.Zero(t, x.WaitHistory[0].NextPoll)
			require.Zero(t, x.PreviousExecutions[0].Wait.NextPoll)
			require.Zero(t, x.PreviousExecutions[0].WaitHistory[0].NextPoll)
			require.Zero(t, v.History[0].Wait.NextPoll)
			require.Equal(t, tc.next, tk.GraphState.Wait.NextPoll)
		})
	}
}
