package daemon

import (
	"context"
	"encoding/json"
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

func TestFlatWorkflowPosition(t *testing.T) {
	first := ticket.GraphTransition{From: "write", Port: "complete", To: "verify", Revision: 2}
	second := ticket.GraphTransition{From: "verify", Port: "pass", To: "finish", Revision: 4}
	for _, tc := range []struct {
		name, current string
		trace         []ticket.GraphTransition
		change        func(*config.WorkflowGraph)
		index, total  int
	}{
		{name: "entry", current: "write", total: 3},
		{name: "shuffled nodes and shared failure exits", current: "verify", trace: []ticket.GraphTransition{first}, index: 1, total: 3},
		{name: "reused agent template", current: "finish", trace: []ticket.GraphTransition{first, second}, index: 2, total: 3},
		{name: "end is not a work node", current: "done", trace: []ticket.GraphTransition{first, second}},
		{name: "jump past unvisited work", current: "verify"},
		{name: "return to entry after a transition", current: "write", trace: []ticket.GraphTransition{first}},
		{name: "repeated work", current: "finish", trace: []ticket.GraphTransition{first, first, second}},
		{name: "different source", current: "verify", trace: []ticket.GraphTransition{{From: "plan", Port: "complete", To: "verify"}}},
		{name: "different port", current: "verify", trace: []ticket.GraphTransition{{From: "write", Port: "failed", To: "verify"}}},
		{name: "different destination", current: "verify", trace: []ticket.GraphTransition{{From: "write", Port: "complete", To: "old-check"}}},
		{name: "wake", current: "write", change: func(g *config.WorkflowGraph) { g.Nodes[4].Wake = &config.WorkflowWake{Max: 1} }},
		{name: "additional agent port", current: "write", change: func(g *config.WorkflowGraph) {
			g.Edges = append(g.Edges, cardProgressEdge("write", "blocked", "stop"))
		}},
		{name: "failure detour", current: "write", change: func(g *config.WorkflowGraph) { g.Edges[1].To = "finish" }},
		{name: "cycle", current: "write", change: func(g *config.WorkflowGraph) { g.Edges[2].To = "write" }},
		{name: "unknown destination", current: "write", change: func(g *config.WorkflowGraph) { g.Edges[2].To = "unknown" }},
		{name: "outgoing edge from end", current: "write", change: func(g *config.WorkflowGraph) {
			g.Edges = append(g.Edges, cardProgressEdge("stop", "next", "finish"))
		}},
		{name: "duplicate port", current: "write", change: func(g *config.WorkflowGraph) { g.Edges = append(g.Edges, g.Edges[1]) }},
		{name: "missing failure edge", current: "write", change: func(g *config.WorkflowGraph) { g.Edges = g.Edges[:5] }},
		{name: "extra work", current: "write", change: func(g *config.WorkflowGraph) {
			g.Nodes = append(g.Nodes, config.WorkflowNode{ID: "other", Type: "agent", Stage: "work"})
		}},
		{name: "one work node", current: "write", change: func(g *config.WorkflowGraph) {
			g.Nodes = []config.WorkflowNode{g.Nodes[4], g.Nodes[1], g.Nodes[3]}
			g.Edges = []config.WorkflowEdge{g.Edges[1], cardProgressEdge("write", "complete", "done")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := cardProgressGraph()
			if tc.change != nil {
				tc.change(g)
			}
			index, total := flatWorkflowPosition(g, tc.current, &ticket.GraphState{Transitions: tc.trace})
			require.Equal(t, tc.total, total)
			require.Equal(t, tc.index, index)
		})
	}
	for _, kind := range []string{"condition", "wait", "action", "loop"} {
		t.Run(kind, func(t *testing.T) {
			g := cardProgressGraph()
			g.Nodes[2].Type = kind
			_, total := flatWorkflowPosition(g, "write", &ticket.GraphState{})
			require.Zero(t, total)
		})
	}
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
			d.tickets[id] = newTicketState(h.readTask(id+".md"), path)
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
			want := &web.WorkflowCardProgress{Index: 1, Total: 3}
			admitted := awaitEvent(t, events, "ticket_updated", id).Ticket
			require.Equal(t, want, admitted.WorkflowCardProgress)
			require.Equal(t, "verify", admitted.Stage)
			require.True(t, admitted.ExecutionActive)
			require.Empty(t, admitted.Stages)

			changed := cardProgressGraph()
			changed.Edges[1].To = "finish"
			next := *h.cfg
			next.Pipelines = map[string]config.PipelineDefinition{"graph": {Graph: changed}}
			d.cfg.Store(&next)
			list := d.ListTickets(web.ListTicketsOptions{})
			require.Len(t, list, 1)
			require.Equal(t, want, list[0].WorkflowCardProgress)
			detail, err := d.GetTicket(id)
			require.NoError(t, err)
			require.Equal(t, want, detail.WorkflowCardProgress)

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
					require.Contains(t, string(data), `"workflow_card_progress":{"index":1,"total":3}`)
				} else {
					require.NotContains(t, string(data), `"workflow_card_progress"`)
				}
			}
		})
	}
}
