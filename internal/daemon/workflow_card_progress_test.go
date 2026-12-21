package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func cardProgressEdge(from, port, to string) config.WorkflowEdge {
	return config.WorkflowEdge{From: config.WorkflowPort{Node: from, Port: port}, To: to}
}

func cardProgressGraph() *config.WorkflowGraph {
	return &config.WorkflowGraph{
		Version: 2, Entry: "write",
		Nodes: []config.WorkflowNode{
			{ID: "finish", Type: "agent", Stage: "step1", Agent: "agent1"},
			{ID: "done", Type: "end", Status: "done"},
			{ID: "verify", Type: "check", Command: "true"},
			{ID: "stop", Type: "end", Status: "paused"},
			{ID: "write", Type: "agent", Stage: "step1", Agent: "agent1"},
		},
		Edges: []config.WorkflowEdge{
			cardProgressEdge("verify", "pass", "finish"),
			cardProgressEdge("write", "failed", "stop"),
			cardProgressEdge("finish", "complete", "done"),
			cardProgressEdge("write", "complete", "verify"),
			cardProgressEdge("verify", "fail", "stop"),
			cardProgressEdge("finish", "failed", "stop"),
		},
	}
}

// reviewWorkflowGraph has a review retry, a verdict branch and a fix loop.
func reviewWorkflowGraph() *config.WorkflowGraph {
	return &config.WorkflowGraph{
		Version: 2, Entry: "implement",
		Nodes: []config.WorkflowNode{
			{ID: "implement", Type: "agent", Stage: "implement", Agent: "agent1"},
			{ID: "review", Type: "agent", Stage: "review", Agent: "agent1", Verdicts: []string{"approved", "changes_requested"}},
			{ID: "review-retry", Type: "loop", Max: 1},
			{ID: "fix-review", Type: "agent", Stage: "fix", Agent: "agent1"},
			{ID: "commit", Type: "agent", Stage: "commit", Agent: "agent1"},
			{ID: "is-approved", Type: "condition", When: &config.WorkflowCondition{Field: "verdict", Equals: "approved"}},
			{ID: "fix-budget", Type: "loop", Max: 1},
			{ID: "finish", Type: "end", Status: "human_review"},
			{ID: "inspect", Type: "end", Status: "paused"},
		},
		Edges: []config.WorkflowEdge{
			cardProgressEdge("implement", "complete", "review"),
			cardProgressEdge("implement", "failed", "inspect"),
			cardProgressEdge("review", "complete", "is-approved"),
			cardProgressEdge("review", "failed", "review-retry"),
			cardProgressEdge("review-retry", "repeat", "review"),
			cardProgressEdge("review-retry", "exhausted", "inspect"),
			cardProgressEdge("fix-review", "complete", "commit"),
			cardProgressEdge("fix-review", "failed", "inspect"),
			cardProgressEdge("commit", "complete", "finish"),
			cardProgressEdge("commit", "failed", "inspect"),
			cardProgressEdge("is-approved", "true", "commit"),
			cardProgressEdge("is-approved", "false", "fix-budget"),
			cardProgressEdge("fix-budget", "repeat", "fix-review"),
			cardProgressEdge("fix-budget", "exhausted", "inspect"),
		},
	}
}

func cardProgressTrace(steps ...string) []ticket.GraphTransition {
	trace := make([]ticket.GraphTransition, 0, len(steps))
	for i, step := range steps {
		from, rest, _ := strings.Cut(step, ".")
		port, to, _ := strings.Cut(rest, ">")
		trace = append(trace, ticket.GraphTransition{From: from, Port: port, To: to, Revision: uint64(i + 2)})
	}
	return trace
}

func TestWorkflowCardPosition(t *testing.T) {
	for _, tc := range []struct {
		name, current string
		graph         func() *config.WorkflowGraph
		trace         []ticket.GraphTransition
		change        func(*config.WorkflowGraph)
		want          web.WorkflowCardProgress
	}{
		{name: "entry", current: "write", want: web.WorkflowCardProgress{Index: 0, Total: 3, Done: []bool{false, false, false}}},
		{name: "shuffled nodes and shared failure exits", current: "verify", trace: cardProgressTrace("write.complete>verify"),
			want: web.WorkflowCardProgress{Index: 1, Total: 3, Done: []bool{true, false, false}}},
		{name: "reused agent template", current: "finish", trace: cardProgressTrace("write.complete>verify", "verify.pass>finish"),
			want: web.WorkflowCardProgress{Index: 2, Total: 3, Done: []bool{true, true, false}}},
		{name: "end is not a work node", current: "done", trace: cardProgressTrace("write.complete>verify", "verify.pass>finish")},
		{name: "start past unvisited work", current: "verify",
			want: web.WorkflowCardProgress{Index: 1, Total: 3, Done: []bool{false, false, false}}},
		{name: "return to entry", current: "write", trace: cardProgressTrace("write.complete>verify", "verify.fail>write"),
			want: web.WorkflowCardProgress{Index: 0, Total: 3, Done: []bool{true, true, false}}},
		{name: "trace from another definition", current: "verify", trace: cardProgressTrace("plan.complete>verify"),
			want: web.WorkflowCardProgress{Index: 1, Total: 3, Done: []bool{false, false, false}}},
		{name: "wake and blocked port", current: "write", change: func(g *config.WorkflowGraph) {
			g.Nodes[4].Wake = &config.WorkflowWake{Max: 1}
			g.Edges = append(g.Edges, cardProgressEdge("write", "blocked", "stop"))
		}, want: web.WorkflowCardProgress{Index: 0, Total: 3, Done: []bool{false, false, false}}},
		{name: "unreachable work", current: "write", change: func(g *config.WorkflowGraph) {
			g.Nodes = append(g.Nodes, config.WorkflowNode{ID: "other", Type: "agent", Stage: "work"})
		}, want: web.WorkflowCardProgress{Index: 0, Total: 3, Done: []bool{false, false, false}}},
		{name: "action is work", current: "verify", change: func(g *config.WorkflowGraph) { g.Nodes[2].Type = "action" },
			want: web.WorkflowCardProgress{Index: 1, Total: 3, Done: []bool{false, false, false}}},
		{name: "condition is not work", current: "finish", change: func(g *config.WorkflowGraph) { g.Nodes[2].Type = "condition" },
			want: web.WorkflowCardProgress{Index: 1, Total: 2, Done: []bool{false, false}}},
		{name: "unknown destination", current: "write", change: func(g *config.WorkflowGraph) { g.Edges[2].To = "unknown" }},
		{name: "unknown entry", current: "write", change: func(g *config.WorkflowGraph) { g.Entry = "unknown" }},
		{name: "duplicate node", current: "write", change: func(g *config.WorkflowGraph) { g.Nodes = append(g.Nodes, g.Nodes[0]) }},
		{name: "one work node", current: "write", change: func(g *config.WorkflowGraph) {
			g.Nodes = []config.WorkflowNode{g.Nodes[4], g.Nodes[1], g.Nodes[3]}
			g.Edges = []config.WorkflowEdge{g.Edges[1], cardProgressEdge("write", "complete", "done")}
		}},
		{name: "review graph at entry", graph: reviewWorkflowGraph, current: "implement",
			want: web.WorkflowCardProgress{Index: 0, Total: 4, Done: []bool{false, false, false, false}}},
		{name: "review retried", graph: reviewWorkflowGraph, current: "review",
			trace: cardProgressTrace("implement.complete>review", "review.failed>review-retry", "review-retry.repeat>review"),
			want:  web.WorkflowCardProgress{Index: 1, Total: 4, Done: []bool{true, true, false, false}}},
		{name: "approved review skips the fix", graph: reviewWorkflowGraph, current: "commit",
			trace: cardProgressTrace("implement.complete>review", "review.complete>is-approved", "is-approved.true>commit"),
			want:  web.WorkflowCardProgress{Index: 3, Total: 4, Done: []bool{true, true, false, false}}},
		{name: "commit after a fix", graph: reviewWorkflowGraph, current: "commit",
			trace: cardProgressTrace("implement.complete>review", "review.complete>is-approved", "is-approved.false>fix-budget",
				"fix-budget.repeat>fix-review", "fix-review.complete>commit"),
			want: web.WorkflowCardProgress{Index: 3, Total: 4, Done: []bool{true, true, true, false}}},
		{name: "loop node is not work", graph: reviewWorkflowGraph, current: "review-retry"},
		{name: "fix loops back to review", graph: reviewWorkflowGraph, current: "review",
			change: func(g *config.WorkflowGraph) { g.Edges[6].To = "review" },
			trace: cardProgressTrace("implement.complete>review", "review.complete>is-approved", "is-approved.false>fix-budget",
				"fix-budget.repeat>fix-review", "fix-review.complete>review"),
			want: web.WorkflowCardProgress{Index: 1, Total: 4, Done: []bool{true, true, true, false}}},
		{name: "separate branches follow declaration order", graph: reviewWorkflowGraph, current: "fix-review",
			change: func(g *config.WorkflowGraph) { g.Edges[6].To = "finish" },
			want:   web.WorkflowCardProgress{Index: 2, Total: 4, Done: []bool{false, false, false, false}}},
		{name: "separate branches declared in reverse", graph: reviewWorkflowGraph, current: "fix-review",
			change: func(g *config.WorkflowGraph) {
				g.Edges[6].To = "finish"
				g.Nodes[3], g.Nodes[4] = g.Nodes[4], g.Nodes[3]
			},
			want: web.WorkflowCardProgress{Index: 3, Total: 4, Done: []bool{false, false, false, false}}},
		{name: "edges override declaration order", graph: reviewWorkflowGraph, current: "fix-review",
			change: func(g *config.WorkflowGraph) { g.Nodes[3], g.Nodes[4] = g.Nodes[4], g.Nodes[3] },
			want:   web.WorkflowCardProgress{Index: 2, Total: 4, Done: []bool{false, false, false, false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := cardProgressGraph()
			if tc.graph != nil {
				g = tc.graph()
			}
			if tc.change != nil {
				tc.change(g)
			}
			require.Equal(t, tc.want, workflowCardPosition(g, tc.current, &ticket.GraphState{Transitions: tc.trace}))
		})
	}
	for _, kind := range []string{"condition", "wait", "loop"} {
		t.Run("current "+kind, func(t *testing.T) {
			g := cardProgressGraph()
			g.Nodes[2].Type = kind
			require.Zero(t, workflowCardPosition(g, "verify", &ticket.GraphState{}).Total)
		})
	}
}

func TestWorkflowWorkOrder(t *testing.T) {
	require.Equal(t, []string{"implement", "review", "fix-review", "commit"}, workflowWorkOrder(reviewWorkflowGraph()))
	require.Equal(t, []string{"write", "verify", "finish"}, workflowWorkOrder(cardProgressGraph()))
}

func TestWorkflowCardProgressProjection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		retainClaim bool
		withdraw    func(*Daemon, context.Context, context.CancelFunc, *ticket.Ticket, string, string)
	}{
		{name: "transfer to recovery", withdraw: func(d *Daemon, ctx context.Context, _ context.CancelFunc, current *ticket.Ticket, _, _ string) {
			d.retainFinalizationReservation(ctx, current)
		}},
		{name: "remove claim", withdraw: func(d *Daemon, ctx context.Context, cancel context.CancelFunc, current *ticket.Ticket, path, branch string) {
			d.finishOrdinaryRun(ctx, cancel, current.ID, branch, path, d.ticketLog(current.ID))
		}},
		{name: "retain claim after unconfirmed termination", retainClaim: true, withdraw: func(d *Daemon, ctx context.Context, cancel context.CancelFunc, current *ticket.Ticket, path, branch string) {
			d.retainUncertainExecution(ctx, current, nil)
			d.finishOrdinaryRun(ctx, cancel, current.ID, branch, path, d.ticketLog(current.ID))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			const id = "tst-progress"
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: cardProgressGraph()}
			d := h.newDaemon(h.cfg)
			draft := h.taskMD(id, "todo", "graph")
			path := h.writeTicket(id+".md", draft)
			d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
			require.NoError(t, d.mutateTicket(id, func(current *ticket.Ticket) error {
				require.NoError(t, current.SetField("stage", "verify"))
				return current.SetField("graph_state", &ticket.GraphState{
					Version: 2, ExecutionID: "exec", Revision: 2, Visit: 2, VisitID: "exec.2",
					Transitions: []ticket.GraphTransition{{From: "write", Port: "complete", To: "verify", Revision: 2}},
				})
			}))
			events, unsubscribe := d.Subscribe()
			defer unsubscribe()
			root := context.WithValue(context.Background(), ordinaryReservationKey{}, &atomic.Bool{})
			ctx, cancel, current, file, branch, err := d.claimExecution(root, h.cfg, id, d.ticketLog(id))
			require.NoError(t, err)
			defer cancel()
			want := &web.WorkflowCardProgress{Index: 1, Total: 3, Done: []bool{true, false, false}}
			admitted := awaitEvent(t, events, "ticket_updated", id).Ticket
			require.Equal(t, want, admitted.WorkflowCardProgress)
			require.Equal(t, "verify", admitted.Stage)
			require.True(t, admitted.ExecutionActive)
			require.Empty(t, admitted.Stages)

			changed := cardProgressGraph()
			changed.Entry = "verify"
			next := *h.cfg
			next.Pipelines = map[string]config.PipelineDefinition{"graph": {Graph: changed}}
			d.cfg.Store(&next)
			list := d.ListTickets(web.ListTicketsOptions{})
			require.Len(t, list, 1)
			require.Equal(t, want, list[0].WorkflowCardProgress)
			detail, err := d.GetTicket(id)
			require.NoError(t, err)
			require.Equal(t, want, detail.WorkflowCardProgress)
			exact, err := d.GetTicketDetail(id)
			require.NoError(t, err)
			require.Equal(t, want, exact.WorkflowCardProgress)

			tc.withdraw(d, ctx, cancel, current, file, branch)
			event := awaitEvent(t, events, "ticket_updated", id).Ticket
			require.Nil(t, event.WorkflowCardProgress)
			require.Equal(t, admitted.Status, event.Status)
			require.Equal(t, admitted.Stage, event.Stage)
			require.True(t, event.ExecutionActive)
			list = d.ListTickets(web.ListTicketsOptions{})
			require.Len(t, list, 1)
			require.Nil(t, list[0].WorkflowCardProgress)
			detail, err = d.GetTicket(id)
			require.NoError(t, err)
			require.Nil(t, detail.WorkflowCardProgress)
			if tc.retainClaim {
				require.Same(t, executionFrom(ctx), d.executions[id])
				require.Contains(t, d.running, id)
				require.Equal(t, id, d.runningBranches[branch])
			}
			for _, info := range []web.TicketInfo{admitted, event} {
				data, err := json.Marshal(info)
				require.NoError(t, err)
				if info.WorkflowCardProgress != nil {
					require.Contains(t, string(data), `"workflow_card_progress":{"index":1,"total":3,"done":[true,false,false]}`)
				} else {
					require.NotContains(t, string(data), `"workflow_card_progress"`)
				}
			}
		})
	}
}
