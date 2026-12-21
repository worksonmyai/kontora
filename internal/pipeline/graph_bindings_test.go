package pipeline

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func releaseGraph() *config.WorkflowGraph {
	checks := pluginwire.Contract{Version: 1, Fields: []pluginwire.Field{
		{Name: "commit", Type: "string", Required: true}, {Name: "attempt", Type: "int", Required: true},
	}}
	approval := pluginwire.Contract{Version: 1, Fields: []pluginwire.Field{{Name: "approved", Type: "bool", Required: true}}}
	ci := config.WorkflowBinding{Node: "ci", Port: "pass"}
	return &config.WorkflowGraph{Version: 2, Entry: "ci", Nodes: []config.WorkflowNode{
		{ID: "ci", Type: "action", Mode: "ci/checks", Produces: map[string]pluginwire.Contract{"pass": checks}},
		{ID: "approve", Type: "wait", Mode: "review/decision", Timeout: config.Duration{Duration: time.Hour},
			Bindings: map[string]config.WorkflowBinding{"checks": ci}, Accepts: map[string]pluginwire.Contract{"checks": checks},
			Produces: map[string]pluginwire.Contract{"approved": approval}},
		{ID: "budget", Type: "loop", Max: 2},
		{ID: "deploy", Type: "action", Mode: "release/deploy",
			Bindings: map[string]config.WorkflowBinding{"checks": ci, "approval": {Node: "approve", Port: "approved"}},
			Accepts:  map[string]pluginwire.Contract{"checks": checks, "approval": approval}},
		{ID: "end", Type: "end", Status: "done"},
	}, Edges: []config.WorkflowEdge{
		graphEdge("ci", "pass", "approve"), graphEdge("approve", "approved", "budget"), graphEdge("approve", "timeout", "end"),
		graphEdge("budget", "repeat", "deploy"), graphEdge("budget", "exhausted", "end"), graphEdge("deploy", "again", "ci"),
	}}
}

func completeReleaseAction(graph *config.WorkflowGraph, a GraphAdvance, port string, data json.RawMessage) GraphAdvance {
	c := completeGraphNode(a)
	c.Port, c.Data = port, data
	return AdvanceGraph(graph, a.Stage, a.State, c)
}

func reloadReleaseState(t *testing.T, s *ticket.GraphState) *ticket.GraphState {
	t.Helper()
	var saved ticket.GraphState
	require.NoError(t, yaml.Unmarshal(graphBytes(t, s), &saved))
	require.Equal(t, s, &saved)
	return &saved
}

func armApproval(a GraphAdvance, id string) *ticket.GraphState {
	s := registerGraphWait(a)
	s.Wait.ID, s.Wait.Receipt = id, nil
	s.Wait.FrozenBindings = maps.Clone(s.FrozenBindings)
	return s
}

func TestGraphBindingsFreezeExactOccurrences(t *testing.T) {
	graph := releaseGraph()
	start := AdvanceGraph(graph, "", freshGraphState(), nil)
	data := json.RawMessage(`{"commit":"00123","attempt":1}`)
	wait := completeReleaseAction(graph, start, "pass", data)
	require.NotNil(t, wait.Wait, wait.Reason)
	checks := ticket.PluginResult{ExecutionID: "execution", DefinitionFingerprint: "definition", Mode: "ci/checks",
		NodeID: "ci", Port: "pass", VisitID: "execution.1", InvocationID: "invocation-execution.1", Data: `{"attempt":1,"commit":"00123"}`}
	clear(data)
	require.Equal(t, checks, wait.State.PluginResults["ci"])
	require.Equal(t, checks, wait.State.FrozenBindings["checks"])
	require.Nil(t, wait.Edges[0].PluginResult)
	require.Nil(t, start.State.PluginResults)

	armed := armApproval(wait, "approval-1")
	armed.FrozenBindings = nil
	armed = reloadReleaseState(t, armed)
	values, err := ValidateFrozenBindings(armed, *wait.Wait)
	require.NoError(t, err)
	require.JSONEq(t, checks.Data, string(values["checks"]))
	clear(values["checks"])
	const accepted = `{"approved":true}`
	deploy := ReleaseGraphWaitWithData(graph, wait.Stage, armed, "approved", json.RawMessage(accepted))
	require.NotNil(t, deploy.Next, deploy.Reason)
	approval := ticket.PluginResult{ExecutionID: "execution", DefinitionFingerprint: "definition", Mode: "review/decision",
		NodeID: "approve", Port: "approved", VisitID: checks.VisitID, WaitID: "approval-1", Data: accepted}
	require.Len(t, deploy.Edges, 2)
	require.Equal(t, &approval, deploy.Edges[0].PluginResult)
	require.Nil(t, deploy.Edges[1].PluginResult)
	require.Equal(t, deploy.Edges, deploy.State.Transitions[1:])
	require.Equal(t, checks, deploy.State.WaitHistory[0].FrozenBindings["checks"])
	want := map[string]ticket.PluginResult{"checks": checks, "approval": approval}
	require.Equal(t, want, deploy.State.FrozenBindings)
	deploy.Edges[0].PluginResult.Data = ""
	require.Equal(t, &approval, deploy.State.Transitions[1].PluginResult)

	interrupted := completeGraphNode(deploy)
	interrupted.Interrupted = true
	paused := AdvanceGraph(graph, deploy.Stage, deploy.State, interrupted)
	require.True(t, paused.Rejected)
	retry := AdvanceGraph(graph, deploy.Stage, reloadReleaseState(t, paused.State), nil)
	require.NotNil(t, retry.Next, retry.Reason)
	require.Equal(t, deploy.State.VisitID, retry.State.VisitID)
	require.Equal(t, want, retry.State.FrozenBindings)
	values, err = ValidateFrozenBindings(retry.State, *retry.Next)
	require.NoError(t, err)
	require.JSONEq(t, checks.Data, string(values["checks"]))
	require.JSONEq(t, accepted, string(values["approval"]))
}

func TestGraphBindingsNeverFallBackToPreviousLoop(t *testing.T) {
	graph := releaseGraph()
	start := AdvanceGraph(graph, "", freshGraphState(), nil)
	first := completeReleaseAction(graph, start, "pass", json.RawMessage(`{"commit":"first","attempt":1}`))
	deploy := ReleaseGraphWaitWithData(graph, first.Stage, armApproval(first, "first"), "approved", json.RawMessage(`{"approved":true}`))
	require.NotNil(t, deploy.Next, deploy.Reason)
	next := completeReleaseAction(graph, deploy, "again", nil)
	require.Nil(t, next.State.FrozenBindings)
	missing := completeReleaseAction(graph, next, "pass", nil)
	require.True(t, missing.PausedInPlace)
	require.False(t, missing.Rejected)
	require.Nil(t, missing.Wait)
	require.Contains(t, missing.Reason, "checks")
	require.Equal(t, next.State.VisitID, missing.State.PluginResults["ci"].VisitID)
	require.Empty(t, missing.State.PluginResults["ci"].Data)
	require.Nil(t, AdvanceGraph(graph, missing.Stage, reloadReleaseState(t, missing.State), nil).Wait)

	second := completeReleaseAction(graph, next, "pass", json.RawMessage(`{"commit":"second","attempt":2}`))
	require.NotNil(t, second.Wait, second.Reason)
	require.Equal(t, next.State.VisitID, second.State.FrozenBindings["checks"].VisitID)
	armed := armApproval(second, "second")
	for _, port := range []string{"approved", "timeout"} {
		t.Run(port, func(t *testing.T) {
			s := armed.Clone()
			if port == "approved" {
				s.Wait.Receipt = &ticket.WorkflowReceipt{ID: "manual"}
			}
			forged := ReleaseGraphWaitWithData(graph, second.Stage, s, port, json.RawMessage(`{"approved":true}`))
			require.True(t, forged.Rejected)
			require.Empty(t, forged.Edges)
			gone := ReleaseGraphWait(graph, second.Stage, s, port)
			require.False(t, gone.Rejected, gone.Reason)
			require.Nil(t, gone.Next)
			require.Nil(t, gone.State.FrozenBindings)
			latest := gone.State.PluginResults["approve"]
			require.Equal(t, "second", latest.WaitID)
			require.Equal(t, port, latest.Port)
			require.Empty(t, latest.Data)
			require.Equal(t, &latest, gone.Edges[0].PluginResult)
			require.NotEmpty(t, gone.State.Transitions[1].PluginResult.Data)
			if port == "timeout" {
				require.Equal(t, ticket.StatusDone, gone.Status)
				return
			}
			require.Equal(t, ticket.StatusPaused, gone.Status)
			require.True(t, gone.PausedInPlace)
			require.Contains(t, gone.Reason, "approval")
			require.Nil(t, AdvanceGraph(graph, gone.Stage, reloadReleaseState(t, gone.State), nil).Next)
		})
	}
}

func TestGraphBindingOverridesAndInvalidSelections(t *testing.T) {
	graph := releaseGraph()
	start := AdvanceGraph(graph, "", freshGraphState(), nil)
	wait := completeReleaseAction(graph, start, "pass", json.RawMessage(`{"commit":"00123","attempt":1}`))
	armed := armApproval(wait, "approval")
	_, err := SelectGraphNode(graph, wait.Stage, armed, "deploy")
	require.ErrorContains(t, err, "bindings")
	override, err := SelectGraphNode(graph, wait.Stage, armed, "ci")
	require.NoError(t, err)
	require.Nil(t, override.State.PluginResults)
	require.Nil(t, override.State.FrozenBindings)
	require.Equal(t, armed.Wait.FrozenBindings, override.State.WaitHistory[0].FrozenBindings)

	deploy := ReleaseGraphWaitWithData(graph, wait.Stage, armed, "approved", json.RawMessage(`{"approved":true}`))
	skip, err := SkipGraphNode(graph, deploy.Stage, deploy.State)
	require.NoError(t, err)
	require.Nil(t, skip.State.PluginResults)
	require.Nil(t, skip.State.FrozenBindings)
	require.NotNil(t, skip.State.Transitions[1].PluginResult)
	fresh := freshGraphState()
	fresh.ExecutionID = "new"
	fresh.RetainExecution(deploy.State)
	startAtConsumer := StartGraphAt(graph, deploy.Stage, fresh)
	require.Nil(t, startAtConsumer.Next)
	require.Contains(t, startAtConsumer.Reason, "approval")
	require.Nil(t, startAtConsumer.State.PluginResults)

	for _, tc := range []struct {
		name   string
		change func(*ticket.GraphState)
	}{
		{"wait lost selection", func(s *ticket.GraphState) { s.Wait.FrozenBindings = nil }},
		{"changed definition", func(s *ticket.GraphState) { s.DefinitionFingerprint = "other" }},
		{"changed execution", func(s *ticket.GraphState) { s.ExecutionID = "other" }},
		{"different invocation", func(s *ticket.GraphState) {
			r := s.PluginResults["ci"]
			r.InvocationID = "earlier"
			s.PluginResults["ci"] = r
		}},
		{"wrong data type", func(s *ticket.GraphState) {
			r := s.PluginResults["ci"]
			r.Data = `{"attempt":"1","commit":"00123"}`
			s.PluginResults["ci"], s.Wait.FrozenBindings["checks"] = r, r
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := armed.Clone()
			tc.change(s)
			_, err := ValidateFrozenBindings(s, *wait.Wait)
			require.ErrorContains(t, err, "checks")
		})
	}
}

func TestGraphBindingsFromEntryWait(t *testing.T) {
	graph := releaseGraph()
	graph.Nodes[0].Type = "wait"
	graph.Nodes[0].Timeout.Duration = time.Hour
	graph.Edges = append(graph.Edges, graphEdge("ci", "timeout", "end"))
	start := AdvanceGraph(graph, "", freshGraphState(), nil)
	checks := armApproval(start, "ci-1")
	approve := ReleaseGraphWaitWithData(graph, start.Stage, checks, "pass", json.RawMessage(`{"commit":"first","attempt":1}`))
	require.NotNil(t, approve.Wait, approve.Reason)
	deploy := ReleaseGraphWaitWithData(graph, approve.Stage, armApproval(approve, "approval-1"), "approved", json.RawMessage(`{"approved":true}`))
	require.NotNil(t, deploy.Next, deploy.Reason)
	require.Empty(t, deploy.State.FrozenBindings["checks"].VisitID)
	require.Empty(t, deploy.State.FrozenBindings["approval"].VisitID)
	require.Equal(t, "ci-1", deploy.State.FrozenBindings["checks"].WaitID)
	require.Equal(t, "approval-1", deploy.State.FrozenBindings["approval"].WaitID)
}

func TestGraphBindingLimitsKeepAcceptedProducer(t *testing.T) {
	graph := releaseGraph()
	consumer := &graph.Nodes[1]
	for _, name := range []string{"second", "third"} {
		consumer.Bindings[name], consumer.Accepts[name] = consumer.Bindings["checks"], consumer.Accepts["checks"]
	}
	start := AdvanceGraph(graph, "", freshGraphState(), nil)
	invalid := completeReleaseAction(graph, start, "pass", json.RawMessage(`{"attempt":1}`))
	require.True(t, invalid.Rejected)
	require.Empty(t, invalid.Edges)
	require.Nil(t, invalid.State.PluginResults)
	require.Nil(t, invalid.State.LastResult)
	data := json.RawMessage(`{"commit":"` + strings.Repeat("a", 24<<10) + `","attempt":1}`)
	paused := completeReleaseAction(graph, start, "pass", data)
	require.False(t, paused.Rejected)
	require.Contains(t, paused.Reason, "64 KiB")
	require.Nil(t, paused.Wait)
	require.Nil(t, paused.State.FrozenBindings)
	require.JSONEq(t, string(data), paused.State.PluginResults["ci"].Data)
}
