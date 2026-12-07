package daemon

import (
	"slices"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

// workflowCardPosition places the current node among the graph's work nodes.
// A node is done when this execution's trace leaves it, so a skipped branch
// stays empty even when it sits before the current node.
func workflowCardPosition(graph *config.WorkflowGraph, current string, state *ticket.GraphState) web.WorkflowCardProgress {
	if graph == nil || state == nil || current == "" {
		return web.WorkflowCardProgress{}
	}
	order := workflowWorkOrder(graph)
	index := slices.Index(order, current)
	if index < 0 || len(order) < 2 {
		return web.WorkflowCardProgress{}
	}
	left := make(map[string]bool, len(state.Transitions))
	for _, edge := range state.Transitions {
		left[edge.From] = true
	}
	done := make([]bool, len(order))
	for i, id := range order {
		done[i] = left[id]
	}
	return web.WorkflowCardProgress{Index: index, Total: len(order), Done: done}
}

// workflowWorkOrder lists the work nodes reachable from entry so that every
// edge points forward, except an edge back to a node still on the walk, which
// closes a loop. When edges allow more than one order, work nodes keep their
// declaration order.
func workflowWorkOrder(graph *config.WorkflowGraph) []string {
	declared := make(map[string]int, len(graph.Nodes))
	for i, n := range graph.Nodes {
		if _, exists := declared[n.ID]; exists || n.ID == "" {
			return nil
		}
		declared[n.ID] = i
	}
	if _, ok := declared[graph.Entry]; !ok {
		return nil
	}
	targets := make(map[string][]string, len(graph.Nodes))
	for _, e := range graph.Edges {
		_, from := declared[e.From.Node]
		_, to := declared[e.To]
		if !from || !to {
			return nil
		}
		targets[e.From.Node] = append(targets[e.From.Node], e.To)
	}

	const onWalk, walked = 1, 2
	marks := make(map[string]int, len(graph.Nodes))
	forward := make(map[string][]string, len(graph.Nodes))
	incoming := make(map[string]int, len(graph.Nodes))
	var walk func(string)
	walk = func(id string) {
		marks[id] = onWalk
		for _, to := range targets[id] {
			if marks[to] == onWalk {
				continue
			}
			forward[id] = append(forward[id], to)
			incoming[to]++
			if marks[to] == 0 {
				walk(to)
			}
		}
		marks[id] = walked
	}
	walk(graph.Entry)

	// Control nodes go first, so every work node they lead to is ready before
	// the next work node is chosen.
	rank := func(id string) int {
		if i := declared[id]; graph.Nodes[i].Executable() {
			return i
		}
		return -1
	}
	var order []string
	ready := []string{graph.Entry}
	for len(ready) > 0 {
		first := 0
		for i := range ready {
			if rank(ready[i]) < rank(ready[first]) {
				first = i
			}
		}
		id := ready[first]
		ready = slices.Delete(ready, first, first+1)
		if graph.Nodes[declared[id]].Executable() {
			order = append(order, id)
		}
		for _, to := range forward[id] {
			if incoming[to]--; incoming[to] == 0 {
				ready = append(ready, to)
			}
		}
	}
	return order
}
