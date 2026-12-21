package daemon

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func actionBindingGraph() *config.WorkflowGraph {
	contract := pluginwire.Contract{Version: 1, Fields: []pluginwire.Field{
		{Name: "commit", Type: "string", Required: true},
		{Name: "attempt", Type: "int", Required: true},
		{Name: "approved", Type: "bool", Required: true},
	}}
	return &config.WorkflowGraph{Version: 2, Entry: "approve", Nodes: []config.WorkflowNode{
		{ID: "approve", Type: "action", Mode: "gate/approve", Timeout: config.Duration{Duration: time.Minute},
			PackageIdentity: "gate-v1", Produces: map[string]pluginwire.Contract{"ok": contract}},
		{ID: "deploy", Type: "action", Mode: "release/deploy", Timeout: config.Duration{Duration: time.Minute},
			PackageIdentity: "release-v1", Accepts: map[string]pluginwire.Contract{"approval": contract},
			Bindings: map[string]config.WorkflowBinding{"approval": {Node: "approve", Port: "ok"}}},
		{ID: "stop", Type: "end", Status: "human_review"},
	}, Edges: []config.WorkflowEdge{conditionTestEdge("approve", "ok", "deploy"), conditionTestEdge("deploy", "ok", "stop")}}
}

func TestWorkflowActionBindingReplay(t *testing.T) {
	const id = "tst-action-replay"
	const data = `{"commit":"00123","attempt":2,"approved":true}`
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	graph := actionBindingGraph()
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
	path := h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
	var producer pluginwire.ActionInput
	var consumers []pluginwire.ActionInput
	plugin := &inputActionPlugin{run: func(input pluginwire.ActionInput) pluginwire.ActionResult {
		if input.NodeID == "approve" {
			require.Empty(t, producer.InvocationID)
			producer = input
			// Stop after the daemon saves the transition journal but before it updates the ticket.
			require.NoError(t, os.Chmod(path, 0o444))
			return pluginwire.ActionResult{Port: "ok", Data: json.RawMessage(data)}
		}
		consumers = append(consumers, input)
		if len(consumers) == 1 {
			return pluginwire.ActionResult{Port: "unknown"}
		}
		return pluginwire.ActionResult{Port: "ok"}
	}}
	restart := func() *Daemon {
		d := h.newDaemon(h.cfg, WithPluginRegistry(plugin))
		require.NoError(t, d.initialScan(h.tasksDir))
		return d
	}
	restart().runTicket(t.Context(), id)
	require.NoError(t, os.Chmod(path, 0o644))
	rec, err := loadExecution(h.cfg, id)
	require.NoError(t, err)
	require.NotNil(t, rec.Transition)
	result := rec.Transition.History.PluginResult
	require.NotNil(t, result)
	require.JSONEq(t, data, result.Data)
	require.Equal(t, ticket.PluginResult{ExecutionID: producer.ExecutionID, DefinitionFingerprint: rec.Invocation.DefinitionFingerprint,
		NodeID: producer.NodeID, Mode: producer.Mode, Port: "ok", VisitID: producer.VisitID, InvocationID: producer.InvocationID, Data: result.Data}, *result)
	require.Empty(t, h.readTask(id+".md").History)

	d := restart()
	entered := h.readTask(id + ".md")
	require.Equal(t, ticket.StatusTodo, entered.Status, entered.LastError)
	require.Equal(t, "deploy", entered.Stage)
	require.Len(t, entered.History, 1)
	require.Equal(t, result, entered.History[0].PluginResult)
	require.Equal(t, *result, entered.GraphState.PluginResults["approve"])
	require.Equal(t, *result, entered.GraphState.FrozenBindings["approval"])

	changed := entered.Clone()
	changed.History[0].PluginResult = nil
	require.NoError(t, changed.SetField("history", changed.History))
	saveWorkflowWaitTestTicket(t, path, changed)
	d.runTicket(t.Context(), id)
	refused := h.readTask(id + ".md")
	require.Equal(t, ticket.StatusPaused, refused.Status)
	require.Contains(t, refused.LastError, "approval")
	require.Empty(t, consumers)

	saveWorkflowWaitTestTicket(t, path, entered)
	d = restart()
	d.runTicket(t.Context(), id)
	paused := h.readTask(id + ".md")
	require.Equal(t, ticket.StatusPaused, paused.Status)
	require.Len(t, consumers, 1, paused.LastError)
	require.Equal(t, entered.GraphState.FrozenBindings, paused.GraphState.FrozenBindings)

	graph.Nodes[0].PackageIdentity = "gate-v2"
	require.ErrorContains(t, restart().RetryTicket(id), "workflow definition changed")
	graph.Nodes[0].PackageIdentity = "gate-v1"
	d = restart()
	require.NoError(t, d.RetryTicket(id))
	d.runTicket(t.Context(), id)
	finished := h.readTask(id + ".md")
	require.Equal(t, ticket.StatusHumanReview, finished.Status, finished.LastError)
	require.Empty(t, finished.GraphState.FrozenBindings)
	require.Len(t, consumers, 2)
	for _, input := range consumers {
		require.Equal(t, entered.GraphState.VisitID, input.VisitID)
		require.Len(t, input.Bindings, 1)
		require.JSONEq(t, data, string(input.Bindings["approval"]))
	}
	require.NotEqual(t, consumers[0].InvocationID, consumers[1].InvocationID)
}

func TestWorkflowActionMissingBindingOnLoop(t *testing.T) {
	const id = "tst-action-loop"
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	graph := actionBindingGraph()
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "again", Type: "loop", Max: 1})
	graph.Edges[1].To = "again"
	graph.Edges = append(graph.Edges, conditionTestEdge("again", "repeat", "approve"), conditionTestEdge("again", "exhausted", "stop"))
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
	h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
	var calls []string
	plugin := &inputActionPlugin{run: func(input pluginwire.ActionInput) pluginwire.ActionResult {
		calls = append(calls, input.NodeID)
		if len(calls) == 1 {
			return pluginwire.ActionResult{Port: "ok", Data: json.RawMessage(`{"commit":"first","attempt":1,"approved":true}`)}
		}
		return pluginwire.ActionResult{Port: "ok"}
	}}
	d := h.newDaemon(h.cfg, WithPluginRegistry(plugin))
	require.NoError(t, d.initialScan(h.tasksDir))
	for range 3 {
		d.runTicket(t.Context(), id)
	}
	paused := h.readTask(id + ".md")
	require.Equal(t, ticket.StatusPaused, paused.Status, paused.LastError)
	require.Equal(t, "deploy", paused.Stage)
	require.Contains(t, paused.LastError, "approval")
	require.Len(t, paused.History, 3)
	first, last := paused.History[0].PluginResult, paused.History[2].PluginResult
	require.NotNil(t, first)
	require.NotNil(t, last)
	require.NotEqual(t, first.VisitID, last.VisitID)
	require.Equal(t, paused.History[2].InvocationID, last.InvocationID)
	require.Equal(t, ticket.RunOutcomeComplete, paused.History[2].RunOutcome)
	require.Empty(t, paused.History[2].OutcomeReason)
	require.Empty(t, last.Data)
	require.Equal(t, *last, paused.GraphState.PluginResults["approve"])
	require.Empty(t, paused.GraphState.FrozenBindings)
	d = h.newDaemon(h.cfg, WithPluginRegistry(plugin))
	require.NoError(t, d.initialScan(h.tasksDir))
	require.ErrorContains(t, d.RetryTicket(id), "approval")
	require.Equal(t, []string{"approve", "deploy", "approve"}, calls)
}

func TestWorkflowActionBindingRejectedResult(t *testing.T) {
	for _, reason := range []string{"invalid data", "failed stage_end"} {
		t.Run(reason, func(t *testing.T) {
			const id = "tst-action-reject"
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: actionBindingGraph()}
			h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
			data := json.RawMessage(`{"commit":"unaccepted","attempt":1,"approved":true}`)
			if reason == "invalid data" {
				data = json.RawMessage(`{"commit":"unaccepted","attempt":"1","approved":true}`)
			} else {
				h.cfg.Hooks = config.Hooks{config.HookStageEnd: {{Run: "exit 7", OnFailure: "pause"}}}
			}
			d := h.newDaemon(h.cfg, WithPluginRegistry(&inputActionPlugin{run: func(input pluginwire.ActionInput) pluginwire.ActionResult {
				require.Equal(t, "approve", input.NodeID)
				return pluginwire.ActionResult{Port: "ok", Data: data}
			}}))
			require.NoError(t, d.initialScan(h.tasksDir))
			d.runTicket(t.Context(), id)
			got := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusPaused, got.Status)
			require.Equal(t, "approve", got.Stage)
			require.Len(t, got.History, 1)
			require.Equal(t, ticket.RunOutcomeFailed, got.History[0].RunOutcome)
			require.Nil(t, got.History[0].PluginResult)
			require.Empty(t, got.GraphState.PluginResults)
			require.Empty(t, got.GraphState.Transitions)
			require.NotContains(t, got.LastError, "unaccepted")
		})
	}
}

func TestWorkflowActionBindingDeploymentRetry(t *testing.T) {
	const id = "tst-action-wait"
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	graph := actionBindingGraph()
	graph.Nodes[1].Inputs = []string{"worktree"}
	graph.Nodes[1].Produces = graph.Nodes[0].Produces
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "verify", Type: "wait", Mode: "deployment", Environment: "staging"})
	graph.Edges[1].To = "verify"
	graph.Edges = append(graph.Edges, conditionTestEdge("verify", "released", "stop"))
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
	h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
	var checkout string
	plugin := &inputActionPlugin{run: func(input pluginwire.ActionInput) pluginwire.ActionResult {
		if input.NodeID == "deploy" {
			require.Empty(t, checkout)
			checkout = input.Worktree
			mustGit(t, checkout, "checkout", "--detach")
			return pluginwire.ActionResult{Port: "ok", Data: input.Bindings["approval"]}
		}
		return pluginwire.ActionResult{Port: "ok", Data: json.RawMessage(`{"commit":"first","attempt":1,"approved":true}`)}
	}}
	d := h.newDaemon(h.cfg, WithPluginRegistry(plugin))
	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(t.Context(), id)
	d.runTicket(t.Context(), id)
	paused := h.readTask(id + ".md")
	require.NotNil(t, paused.GraphState.PendingDeployment, paused.LastError)
	require.NotNil(t, savedDeploymentDestination(graph, paused))
	require.Len(t, paused.History, 2)
	for i := range paused.History {
		require.NotNil(t, paused.History[i].PluginResult)
		changed := paused.Clone()
		changed.History[i].PluginResult.Data = ""
		require.Nil(t, savedDeploymentDestination(graph, changed))
	}
	mustGit(t, checkout, "checkout", paused.Branch)
	d = h.newDaemon(h.cfg, WithPluginRegistry(plugin))
	require.NoError(t, d.initialScan(h.tasksDir))
	require.NoError(t, d.RetryTicket(id))
	parked := h.readTask(id + ".md")
	require.NotNil(t, parked.GraphState.Wait)
	require.Equal(t, "verify", parked.GraphState.Wait.NodeID)
	require.Equal(t, paused.History, parked.History)
	require.Equal(t, paused.GraphState.PluginResults, parked.GraphState.PluginResults)
}
