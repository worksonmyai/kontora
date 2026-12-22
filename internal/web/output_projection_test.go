package web

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
)

func TestDeliverablesJS(t *testing.T) {
	if out, err := nodeTest(t, "deliverables.test.mjs").CombinedOutput(); err != nil {
		t.Fatalf("deliverables tests failed:\n%s", out)
	}
}

func TestOutputEvents(t *testing.T) {
	out := &runoutput.Outputs{CI: []runoutput.CIRun{{Name: strings.Repeat("large", 5000)}}}
	result := ticket.PluginResult{Data: `{"commit":"private-binding"}`}
	wait := &ticket.WorkflowWait{ID: "checks", Inputs: &ticket.WorkflowInputs{Outputs: out}, FrozenBindings: map[string]ticket.PluginResult{"checks": result}}
	edges := []ticket.GraphTransition{{From: "checks", Port: "failed", Revision: 5, Outputs: out, PluginResult: &result}}
	detail := TicketInfoFromView(app.View{
		History: []app.HistoryView{{Wait: wait, Outputs: out, Captures: []runoutput.Capture{{Path: "test"}},
			Review: &ticket.ReviewEvidence{ID: "saved", Captures: []runoutput.Capture{{Path: "legacy"}}}}},
		GraphExecution: &GraphExecutionInfo{
			ExecutionID: "current", SelectedEdges: edges, Transitions: edges, Wait: wait,
			WaitHistory: []ticket.WorkflowWait{*wait}, PreviousExecutions: []ticket.GraphEvidence{{
				ExecutionID: "before", Transitions: edges, Wait: wait, WaitHistory: []ticket.WorkflowWait{*wait},
			}},
		},
	})
	before, err := json.Marshal(detail)
	require.NoError(t, err)
	broker := NewSSEBroker()
	events, closeEvents := broker.Subscribe()
	defer closeEvents()
	for _, kind := range []string{"ticket_updated", "secondary_ticket_updated"} {
		broker.Broadcast(TicketEvent{Type: kind, Ticket: detail})
		compact := (<-events).Ticket
		require.Equal(t, detail.OutputsRevision, compact.OutputsRevision)
		require.Empty(t, compact.History[0].Captures)
		require.Equal(t, "saved", compact.History[0].Review.ID)
		require.Nil(t, compact.History[0].Review.Captures)
		require.Len(t, detail.History[0].Review.Captures, 1)
		require.Equal(t, "failed", compact.GraphExecution.Transitions[0].Port)
		data, err := json.Marshal(compact)
		require.NoError(t, err)
		require.NotContains(t, string(data), `"outputs":`)
		require.NotContains(t, string(data), "private-binding")
		require.Less(t, len(data), 4096)
	}
	after, err := json.Marshal(detail)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestArtifactProjection(t *testing.T) {
	cfg, err := config.LoadReader(strings.NewReader(`
tickets_dir: /tmp/tasks
default_agent: writer
agents:
  writer: {binary: pi}
  alternate: {binary: pi}
pipelines:
  work:
    version: 2
    entry: replay-job
    nodes:
      - {id: replay-job, type: artifact, template: recovery-replay, format: presentation-deck, style: blueprint, prompt: private-brief}
      - {id: done, type: end, status: done}
    edges:
      - {from: {node: replay-job, port: complete}, to: done}
`))
	require.NoError(t, err)
	digest := strings.Repeat("a", 64)
	tk := &ticket.Ticket{Pipeline: "work", Stage: "replay-job", Agent: "alternate",
		GraphState: &ticket.GraphState{ExecutionID: "exec", WorkResult: &ticket.GraphResult{NodeID: "review", InvocationID: "original"},
			WorkHandoff: &ticket.GraphHandoff{Summary: "private-handoff"}},
		History: []ticket.HistoryEntry{{WorkflowExecutionID: "exec", Stage: "replay-job", NodeVisitID: "exec.2", InvocationID: "report", RunOutcome: ticket.RunOutcomeComplete,
			Outputs:  &runoutput.Outputs{Documents: []runoutput.Document{{Kind: "kontora-page-v1", Path: "page.html", Title: "Saved page", SHA256: digest}}},
			Captures: []runoutput.Capture{{ID: "documents-0", Path: "page.html", Output: "documents", SHA256: digest}},
		}},
	}
	info := TicketInfoFromView(app.BuildView(cfg, tk, true))
	require.Equal(t, "alternate", info.Agent)
	node := info.GraphDefinition.Nodes[0]
	require.True(t, node.Executable())
	require.Equal(t, "writer", node.Agent)
	require.Equal(t, "Replay Job", node.Title)
	require.Equal(t, "recovery-replay", node.Template)
	require.Equal(t, "presentation-deck", node.Format)
	require.Equal(t, "auto", node.Runtime)
	require.Equal(t, "blueprint", node.Style)
	data, err := json.Marshal(info)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-")
	var detail TicketInfo
	require.NoError(t, json.Unmarshal(data, &detail))
	require.Equal(t, "original", detail.GraphExecution.WorkResult.InvocationID)
	require.Equal(t, "report", detail.History[0].InvocationID)
	require.Equal(t, tk.History[0].Outputs, detail.History[0].Outputs)
	require.Equal(t, tk.History[0].Captures, detail.History[0].Captures)
	detail.trimEventOutputs()
	require.Empty(t, detail.History[0].Captures)
	require.Nil(t, detail.History[0].Outputs)
	require.Equal(t, info.OutputsRevision, detail.OutputsRevision)
	info.History[0].Imported = true
	require.NotEqual(t, detail.OutputsRevision, info.outputsRevision())
}

func TestEventCommitBudget(t *testing.T) {
	info := TicketInfo{History: make([]HistoryInfo, 50)}
	for i := range info.History {
		info.History[i].Outputs = &runoutput.Outputs{Commit: runoutput.Commit{SHA: strings.Repeat("a", 40), Subject: strings.Repeat("x", 28<<10)}}
	}
	info.trimEventOutputs()
	require.NotNil(t, info.History[len(info.History)-1].Outputs)
	data, err := json.Marshal(info)
	require.NoError(t, err)
	require.Less(t, len(data), 40<<10)
}

func TestOutputsRevision(t *testing.T) {
	report := func(name string) *runoutput.Outputs {
		return &runoutput.Outputs{Issues: []runoutput.Issue{{Title: name}}}
	}
	require.Empty(t, TicketInfoFromView(app.View{}).OutputsRevision)
	x := &GraphExecutionInfo{ExecutionID: "now", Transitions: []ticket.GraphTransition{{From: "wait", Outputs: report("a")}},
		PreviousExecutions: []ticket.GraphEvidence{{ExecutionID: "before", Transitions: []ticket.GraphTransition{{From: "wait", Outputs: report("b")}}}}}
	info := TicketInfoFromView(app.View{GraphExecution: x})
	revision := info.OutputsRevision
	require.NotEmpty(t, revision)
	info.Title = "unrelated"
	info.GraphExecution.Revision++
	require.Equal(t, revision, info.outputsRevision())
	for _, change := range []func(){
		func() { x.Transitions[0].Outputs = report("c") },
		func() { x.PreviousExecutions[0].Transitions[0].Outputs = report("d") },
		func() { info.History = []HistoryInfo{{InvocationID: "run", Outputs: report("e")}} },
		func() { info.History[0].Outputs = report("f") },
		func() { info.History[0].Captures = []runoutput.Capture{{ID: "file"}} },
		func() { info.History[0].InvocationID = "other" },
		func() { x.Transitions = nil },
	} {
		change()
		next := info.outputsRevision()
		require.NotEqual(t, revision, next)
		revision = next
	}
}
