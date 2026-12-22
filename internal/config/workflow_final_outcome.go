package config

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/session"
)

// Bound config validation even when loop allowances admit many states.
const finalOutcomeStateLimit = 16384
const loopCountBytes = 8

type finalOutcomeState struct {
	nodeID     string
	finalAgent string
	result     any    // string verdict, int check exit code, or nil
	loopCounts string // one uint64 per loop, encoded so the state is comparable
}

type finalOutcomeInputs struct {
	loopIndex  map[string]int
	verdicts   map[string][]string
	checkCodes []int
	fields     map[string]any
}

func validateWorkflowFinalOutcomes(g *WorkflowGraph, nodes map[string]WorkflowNode, adjacent map[string][]WorkflowEdge) error {
	missing := make(map[string]bool)
	for _, n := range g.Nodes {
		if n.FinalOutcome {
			missing[n.ID] = true
		}
	}
	if len(missing) == 0 {
		return nil
	}
	inputs := newFinalOutcomeInputs(g.Nodes)
	cases, complete := WorkflowFieldCases(g)
	remaining := finalOutcomeStateLimit
	for fields := range cases {
		inputs.fields = fields
		remaining -= inputs.explore(g.Entry, nodes, adjacent, missing, remaining)
		if len(missing) == 0 {
			return nil
		}
		if remaining == 0 {
			break
		}
	}
	for _, n := range g.Nodes {
		if !missing[n.ID] {
			continue
		}
		if remaining == 0 {
			return fmt.Errorf("node %q: cannot verify final_outcome within %d workflow states; reduce loop allowances or remove final_outcome", n.ID, finalOutcomeStateLimit)
		}
		if !complete {
			return fmt.Errorf("node %q: cannot verify final_outcome for constrained ticket fields", n.ID)
		}
		return fmt.Errorf("node %q: final_outcome requires a path from an accepted complete result to a non-paused end through only when conditions, loops and successful artifacts", n.ID)
	}
	return nil
}

func (inputs finalOutcomeInputs) explore(start string, nodes map[string]WorkflowNode, adjacent map[string][]WorkflowEdge, missing map[string]bool, limit int) int {
	entry := finalOutcomeState{nodeID: start, loopCounts: strings.Repeat("\x00", loopCountBytes*len(inputs.loopIndex))}
	pending := []finalOutcomeState{entry}
	seen := map[finalOutcomeState]bool{entry: true}
	enqueue := func(next finalOutcomeState) {
		if seen[next] {
			return
		}
		if len(seen) == limit {
			return
		}
		seen[next] = true
		pending = append(pending, next)
	}
	for len(pending) > 0 {
		at := pending[0]
		pending[0] = finalOutcomeState{}
		pending = pending[1:]
		node := nodes[at.nodeID]
		if node.Type == "end" && node.Status != "paused" {
			delete(missing, at.finalAgent)
			if len(missing) == 0 {
				break
			}
		}
		inputs.advance(at, node, adjacent[at.nodeID], enqueue)
	}
	return len(seen)
}

func newFinalOutcomeInputs(nodes []WorkflowNode) finalOutcomeInputs {
	inputs := finalOutcomeInputs{loopIndex: make(map[string]int), verdicts: make(map[string][]string)}
	var compared [256]bool
	for _, node := range nodes {
		switch node.Type {
		case "loop":
			inputs.loopIndex[node.ID] = len(inputs.loopIndex)
		case "agent":
			if !slices.ContainsFunc(node.Verdicts, func(v string) bool { return !utf8.ValidString(v) }) {
				inputs.verdicts[node.ID] = slices.DeleteFunc(slices.Clone(node.Verdicts), func(v string) bool {
					return !session.GraphVerdictFitsResult(v)
				})
				if len(node.Verdicts) == 0 {
					inputs.verdicts[node.ID] = []string{""}
				}
			}
		case "condition":
			if node.When != nil && node.When.Field == "exit_code" {
				_, values := node.When.Comparison()
				for _, value := range values {
					compared[value.(int)] = true
				}
			}
		}
	}
	// Unlisted nonzero exit codes all take the same branches.
	inputs.checkCodes = []int{0}
	other := false
	for code := 1; code < len(compared); code++ {
		if compared[code] || !other {
			inputs.checkCodes = append(inputs.checkCodes, code)
			other = other || !compared[code]
		}
	}
	return inputs
}

func (inputs finalOutcomeInputs) advance(at finalOutcomeState, node WorkflowNode, edges []WorkflowEdge, enqueue func(finalOutcomeState)) {
	follow := func(port string) {
		for _, edge := range edges {
			if edge.From.Port == port {
				at.nodeID = edge.To
				enqueue(at)
				return
			}
		}
	}
	switch node.Type {
	case "agent":
		at.finalAgent, at.result = "", nil
		follow("failed")
		follow("blocked")
		if node.FinalOutcome {
			at.finalAgent = node.ID
		}
		for _, verdict := range inputs.verdicts[node.ID] {
			if verdict != "" {
				at.result = verdict
			}
			follow("complete")
		}
	case "artifact":
		follow("complete")
		at.finalAgent = ""
		follow("failed")
	case "check":
		at.finalAgent = ""
		for _, code := range inputs.checkCodes {
			at.result = code
			port := "fail"
			if code == 0 {
				port = "pass"
			}
			follow(port)
		}
	case "condition":
		if node.When == nil {
			at.finalAgent = ""
			follow("true")
			follow("false")
		} else if alias, ok := strings.CutPrefix(node.When.Field, "ticket_fields."); ok {
			follow(node.When.ticketFieldPort(inputs.fields[alias]))
		} else if port := finalOutcomeConditionPort(node.When, at.result); port != "" {
			follow(port)
		}
	case "wait", "action":
		at.finalAgent = ""
		if node.Type == "action" {
			at.result = nil
		}
		for _, edge := range edges {
			at.nodeID = edge.To
			enqueue(at)
		}
	case "loop":
		offset := loopCountBytes * inputs.loopIndex[node.ID]
		count := binary.LittleEndian.Uint64([]byte(at.loopCounts[offset : offset+loopCountBytes]))
		if count == uint64(node.Max) {
			follow("exhausted")
			return
		}
		counts := []byte(at.loopCounts)
		binary.LittleEndian.PutUint64(counts[offset:], count+1)
		at.loopCounts = string(counts)
		follow("repeat")
	}
}

func finalOutcomeConditionPort(when *WorkflowCondition, result any) string {
	switch result.(type) {
	case string:
		if when.Field != "verdict" {
			return ""
		}
	case int:
		if when.Field != "exit_code" {
			return ""
		}
	default:
		return ""
	}
	operator, values := when.Comparison()
	return strconv.FormatBool(slices.Contains(values, result) != (operator == "not_equals"))
}
