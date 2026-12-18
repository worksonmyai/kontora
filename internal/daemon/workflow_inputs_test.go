package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestWorkflowInputsMatchAcceptedProducer(t *testing.T) {
	state := &ticket.GraphState{ExecutionID: "exec", DefinitionFingerprint: "definition", VisitID: "exec.3",
		Producer: &ticket.GraphResult{NodeID: "build", VisitID: "exec.2", InvocationID: "accepted", Outcome: "complete", ExitCode: new(0)}}
	h := ticket.HistoryEntry{Stage: "build", WorkflowExecutionID: "exec", DefinitionFingerprint: "definition", NodeVisitID: "exec.2",
		InvocationID: "accepted", RunOutcome: ticket.RunOutcomeComplete,
		Outputs: &runoutput.Outputs{Issues: []runoutput.Issue{{Title: "Build issue", URL: "https://example.org/1"}}}}
	bindings := []string{"previous.outputs"}
	for _, tc := range []struct {
		name   string
		change func(*ticket.HistoryEntry)
	}{
		{"execution", func(h *ticket.HistoryEntry) { h.WorkflowExecutionID = "old" }},
		{"definition", func(h *ticket.HistoryEntry) { h.DefinitionFingerprint = "old" }},
		{"node", func(h *ticket.HistoryEntry) { h.Stage = "other" }},
		{"visit", func(h *ticket.HistoryEntry) { h.NodeVisitID = "exec.1" }},
		{"attempt", func(h *ticket.HistoryEntry) { h.InvocationID = "retry" }},
		{"outcome", func(h *ticket.HistoryEntry) { h.RunOutcome = ticket.RunOutcomeFailed }},
		{"exit", func(h *ticket.HistoryEntry) { h.ExitCode = 1 }},
		{"no output", func(h *ticket.HistoryEntry) { h.Outputs = nil }},
		{"invalid output", func(h *ticket.HistoryEntry) { h.Outputs = &runoutput.Outputs{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := h
			tc.change(&other)
			tk := &ticket.Ticket{History: []ticket.HistoryEntry{h, other}, ImportedHistoryCount: 1}
			_, err := freezeWorkflowInputs(tk, state, bindings, "")
			require.ErrorContains(t, err, "previous.outputs")
		})
	}
	later := h
	later.InvocationID, later.Outputs = "another", nil
	tk := &ticket.Ticket{History: []ticket.HistoryEntry{h, later}}
	inputs, err := freezeWorkflowInputs(tk, state, bindings, "")
	require.NoError(t, err)
	h.Outputs.Issues[0].Title = "edited"
	state.Producer.InvocationID = "edited"
	bindings[0] = "edited"
	require.Equal(t, "Build issue", inputs.Outputs.Issues[0].Title)
	require.Equal(t, "accepted", inputs.Producer.InvocationID)
	require.Equal(t, []string{"previous.outputs"}, inputs.Bindings)
}

func TestWorkflowInputsDeliveryCommit(t *testing.T) {
	h := newHarness(t)
	head := eventTestGit(t, h.repoDir, "rev-parse", "HEAD")
	branch := eventTestGit(t, h.repoDir, "branch", "--show-current")
	mustGit(t, h.repoDir, "remote", "add", "origin", "https://github.com/example/project.git")
	mustGit(t, h.repoDir, "commit", "--allow-empty", "-m", "local change")
	other := eventTestGit(t, h.repoDir, "commit-tree", "HEAD^{tree}", "-m", "unrelated")
	state := &ticket.GraphState{ExecutionID: "exec", DefinitionFingerprint: "definition",
		Producer: &ticket.GraphResult{NodeID: "build", VisitID: "exec.2", InvocationID: "accepted", Outcome: "complete", ExitCode: new(0)}}
	for _, tc := range []struct{ name, repo, branch, sha, wantErr string }{
		{"PR head before local change", "example/project", branch, head, ""},
		{"repository", "other/project", branch, head, "ticket repository"},
		{"branch", "example/project", "other", head, "ticket branch"},
		{"missing commit", "example/project", branch, strings.Repeat("a", 40), "cannot verify delivery commit"},
		{"unrelated commit", "example/project", branch, other, "not an ancestor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &runoutput.Outputs{
				Commit:      runoutput.Commit{SHA: other, Subject: "Prefer the PR head"},
				PullRequest: runoutput.PullRequest{URL: "https://github.com/" + tc.repo + "/pull/12", BaseBranch: "base", HeadBranch: tc.branch, HeadSHA: tc.sha},
			}
			tk := &ticket.Ticket{Path: h.repoDir, Branch: branch, History: []ticket.HistoryEntry{{Stage: "build", WorkflowExecutionID: "exec",
				DefinitionFingerprint: "definition", NodeVisitID: "exec.2", InvocationID: "accepted", RunOutcome: ticket.RunOutcomeComplete, Outputs: out}}}
			inputs, err := freezeWorkflowInputs(tk, state, []string{"delivery.commit"}, h.repoDir)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, head, inputs.Commit)
			require.Nil(t, inputs.Outputs)
			_, err = freezeWorkflowInputs(tk, &ticket.GraphState{ExecutionID: "exec"}, []string{"delivery.commit"}, h.repoDir)
			require.ErrorContains(t, err, "preceding executable")
		})
	}
}

type inputActionPlugin struct {
	fakePluginRegistry
	run func(pluginwire.ActionInput) pluginwire.ActionResult
}

func (p *inputActionPlugin) Action(_ context.Context, _ string, input pluginwire.ActionInput) (pluginwire.ActionResult, error) {
	return p.run(input), nil
}

func TestWorkflowActionFrozenInputs(t *testing.T) {
	for _, tc := range []struct {
		name, binding string
		missing       bool
	}{
		{name: "checkout at entry", binding: "commit"},
		{name: "delivery at entry", binding: "delivery.commit"},
		{name: "intervening action without report", binding: "delivery.commit", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			const id = "tst-frozen-action"
			action := func(id string, bindings ...string) config.WorkflowNode {
				return config.WorkflowNode{ID: id, Type: "action", Mode: "ci/" + id, Inputs: bindings, Timeout: config.Duration{Duration: 5 * time.Second}}
			}
			graph := &config.WorkflowGraph{Version: 2, Entry: "report", Nodes: []config.WorkflowNode{
				action("report", "worktree", "commit"), action("consume", tc.binding, "previous.outputs"),
				{ID: "end", Type: "end", Status: "human_review"},
			}, Edges: []config.WorkflowEdge{conditionTestEdge("report", "ok", "consume"), conditionTestEdge("consume", "ok", "end")}}
			if tc.missing {
				graph.Nodes = append(graph.Nodes, action("intervene"))
				graph.Edges[0].To = "intervene"
				graph.Edges = append(graph.Edges, conditionTestEdge("intervene", "ok", "consume"))
			}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			report := &runoutput.Outputs{Commit: runoutput.Commit{SHA: eventTestGit(t, h.repoDir, "rev-parse", "HEAD"), Subject: "delivered"}}
			var checkout, want string
			var calls []pluginwire.ActionInput
			plugin := &inputActionPlugin{run: func(input pluginwire.ActionInput) pluginwire.ActionResult {
				switch input.NodeID {
				case "report":
					checkout = input.Worktree
					require.NotEmpty(t, checkout)
					require.Equal(t, report.Commit.SHA, input.Commit)
					mustGit(t, checkout, "commit", "--allow-empty", "-m", "advance before consumer entry")
					want = report.Commit.SHA
					if tc.binding == "commit" {
						want = eventTestGit(t, checkout, "rev-parse", "HEAD")
					}
					return pluginwire.ActionResult{Port: "ok", Outputs: report}
				case "intervene":
					return pluginwire.ActionResult{Port: "ok"}
				default:
					calls = append(calls, input)
					if len(calls) == 1 {
						return pluginwire.ActionResult{Port: "unknown", Outputs: report}
					}
					return pluginwire.ActionResult{Port: "ok"}
				}
			}}
			d := h.newDaemon(h.cfg, WithPluginRegistry(plugin))
			h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
			require.NoError(t, d.initialScan(h.tasksDir))
			d.runTicket(t.Context(), id)
			if tc.missing {
				d.runTicket(t.Context(), id)
			}
			entered := h.readTask(id + ".md")
			require.Equal(t, "consume", entered.Stage, entered.LastError)
			require.Equal(t, report, entered.History[0].Outputs)
			if tc.missing {
				require.Equal(t, ticket.StatusPaused, entered.Status)
				require.Contains(t, entered.LastError, "preceding executable")
				require.Len(t, entered.History, 2)
				require.Nil(t, entered.History[1].Outputs)
				require.ErrorContains(t, d.RetryTicket(id), "workflow-restart")
				require.Equal(t, entered.GraphState, h.readTask(id+".md").GraphState)
				require.Empty(t, calls)
				return
			}
			require.Equal(t, ticket.StatusTodo, entered.Status, entered.LastError)
			require.NotNil(t, entered.GraphState.Inputs)
			require.Equal(t, want, entered.GraphState.Inputs.Commit)
			require.Equal(t, entered.History[0].InvocationID, entered.GraphState.Inputs.Producer.InvocationID)
			mustGit(t, checkout, "commit", "--allow-empty", "-m", "advance before pickup")
			d.runTicket(t.Context(), id)
			paused := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusPaused, paused.Status)
			require.Len(t, paused.History, 2, paused.LastError)
			require.Nil(t, paused.History[1].Outputs, "the graph rejected the action port")
			require.Equal(t, entered.GraphState.Inputs, paused.GraphState.Inputs)
			for _, change := range []func(*ticket.Ticket){
				func(tk *ticket.Ticket) { tk.History[0].InvocationID = "other" },
				func(tk *ticket.Ticket) { tk.GraphState.Inputs.Outputs.Commit.Subject = "changed" },
				func(tk *ticket.Ticket) { tk.GraphState.Inputs.Commit = "" },
				func(tk *ticket.Ticket) { tk.GraphState.Inputs = nil },
			} {
				changed := paused.Clone()
				change(changed)
				require.ErrorContains(t, validateSavedActionInputs(changed, graph), "workflow-restart")
			}
			mustGit(t, checkout, "commit", "--allow-empty", "-m", "advance before retry")
			restarted := h.newDaemon(h.cfg, WithPluginRegistry(plugin))
			require.NoError(t, restarted.initialScan(h.tasksDir))
			require.NoError(t, restarted.RetryTicket(id))
			restarted.runTicket(t.Context(), id)
			finished := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusHumanReview, finished.Status, finished.LastError)
			require.Nil(t, finished.GraphState.Inputs)
			require.Len(t, calls, 2)
			for _, input := range calls {
				require.Empty(t, input.Worktree)
				require.NotEmpty(t, input.Repository)
				require.Equal(t, want, input.Commit)
				require.Equal(t, report, input.PreviousOutputs)
				require.Equal(t, entered.GraphState.VisitID, input.VisitID)
			}
			require.NotEqual(t, calls[0].InvocationID, calls[1].InvocationID)
		})
	}
}
