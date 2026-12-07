package daemon

import (
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func flatWorkflowPosition(graph *config.WorkflowGraph, current string, state *ticket.GraphState) (index, total int) {
	if graph == nil || state == nil || current == "" {
		return 0, 0
	}
	nodes := make(map[string]config.WorkflowNode, len(graph.Nodes))
	workCount := 0
	for _, n := range graph.Nodes {
		if _, exists := nodes[n.ID]; exists || n.ID == "" {
			return 0, 0
		}
		nodes[n.ID] = n
		if n.Type != "end" {
			workCount++
		}
	}
	if workCount < 2 {
		return 0, 0
	}
	outgoing := make(map[string]map[string]string, workCount)
	for _, e := range graph.Edges {
		from, ok := nodes[e.From.Node]
		if !ok || from.Type == "end" || nodes[e.To].ID == "" {
			return 0, 0
		}
		ports := outgoing[from.ID]
		if ports == nil {
			ports = make(map[string]string, 2)
			outgoing[from.ID] = ports
		}
		if _, duplicate := ports[e.From.Port]; duplicate {
			return 0, 0
		}
		ports[e.From.Port] = e.To
	}

	trace := state.Transitions
	index = -1
	for id := graph.Entry; ; {
		node := nodes[id]
		if node.Type == "end" {
			break
		}
		if total == workCount {
			return 0, 0 // The success path did not terminate.
		}
		success, failure := flatWorkflowPorts(node)
		ports := outgoing[id]
		next := ports[success]
		if success == "" || len(ports) != 2 || next == "" || nodes[ports[failure]].Type != "end" {
			return 0, 0
		}
		if id == current {
			index = total
		}
		if total < len(trace) {
			edge := trace[total]
			if edge.From != id || edge.Port != success || edge.To != next {
				return 0, 0
			}
		}
		total++
		id = next
	}
	if total != workCount || index != len(trace) {
		return 0, 0
	}
	return index, total
}

func flatWorkflowPorts(node config.WorkflowNode) (success, failure string) {
	switch node.Type {
	case "agent":
		if node.Wake == nil {
			return "complete", "failed"
		}
	case "check":
		return "pass", "fail"
	}
	return "", ""
}
