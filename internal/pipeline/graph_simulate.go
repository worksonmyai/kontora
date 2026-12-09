package pipeline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// GraphScenarioEvent supplies synthetic input to an executable, command
// condition, or declared wait.
type GraphScenarioEvent struct {
	Node     string `json:"node"`
	Outcome  string `json:"outcome,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Verdict  string `json:"verdict,omitempty"`
	Wait     string `json:"wait,omitempty"`
	Port     string `json:"port,omitempty"`

	hasOutcomeOrVerdict bool
	hasExitCode         bool
	hasWait             bool
	hasPort             bool
}

func (e *GraphScenarioEvent) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	start, err := dec.Token()
	if err != nil {
		return err
	}
	if start != json.Delim('{') {
		return fmt.Errorf("expected a JSON object")
	}
	var event GraphScenarioEvent
	seen := make(map[string]string)
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		name := token.(string)
		key := strings.ToLower(name)
		if first, ok := seen[key]; ok {
			if first != name {
				return fmt.Errorf("duplicate field %q: matches earlier field %q (case-insensitive)", name, first)
			}
			return fmt.Errorf("duplicate field %q", name)
		}
		seen[key] = name
		var dest any
		switch key {
		case "node":
			dest = &event.Node
		case "outcome":
			dest, event.hasOutcomeOrVerdict = &event.Outcome, true
		case "verdict":
			dest, event.hasOutcomeOrVerdict = &event.Verdict, true
		case "exit_code":
			dest, event.hasExitCode = &event.ExitCode, true
		case "wait":
			dest, event.hasWait = &event.Wait, true
		case "port":
			dest, event.hasPort = &event.Port, true
		default:
			return fmt.Errorf("unknown field %q", name)
		}
		if err := dec.Decode(dest); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	*e = event
	return nil
}

type GraphScenarioResult struct {
	Cursor      string
	Status      ticket.Status
	Stop        string // end, paused, waiting, missing input, or rejected
	Reason      string
	Transitions []ticket.GraphTransition
}

// SimulateGraph feeds the scenario to the same interpreter used by the daemon.
// The graph should already have passed config validation.
func SimulateGraph(graph *config.WorkflowGraph, events []GraphScenarioEvent) GraphScenarioResult {
	a := simulationEntry(graph)
	var result GraphScenarioResult
	for i := 0; ; i++ {
		result.Transitions = append(result.Transitions, a.Edges...)
		result.Cursor, result.Status, result.Reason = a.Stage, a.Status, a.Reason
		switch {
		case a.Rejected:
			result.Stop = "rejected"
			if i > 0 {
				result.Reason = fmt.Sprintf("event %d: %s", i, a.Reason)
			}
			return result
		case a.PausedInPlace:
			result.Stop = "paused"
			if i < len(events) {
				result.Stop = "rejected"
				result.Reason = fmt.Sprintf("event %d: no input expected after pause at node %q", i+1, a.Stage)
			}
			return result
		case a.Next == nil && a.Wait == nil && a.Condition == nil:
			result.Stop = "end"
			if i < len(events) {
				result.Stop = "rejected"
				result.Reason = fmt.Sprintf("event %d: no input expected after end node %q", i+1, a.Stage)
			}
			return result
		case i == len(events):
			result.Stop = "missing input"
			if a.Wait != nil {
				result.Stop = "waiting"
			}
			return result
		default:
			a = simulationStep(graph, a, events[i])
		}
	}
}

func simulationEntry(graph *config.WorkflowGraph) GraphAdvance {
	return AdvanceGraph(graph, "", &ticket.GraphState{ExecutionID: "offline", DefinitionFingerprint: "offline"}, nil)
}

func simulationStep(graph *config.WorkflowGraph, a GraphAdvance, event GraphScenarioEvent) GraphAdvance {
	// Local rejection returns the incoming advance. Clear its edges so that step is not reported twice.
	a.Edges = nil
	if event.Node != a.Stage {
		return a.pause(fmt.Sprintf("expected node %q, got %q", a.Stage, event.Node))
	}
	s := a.State
	hasOutcomeOrVerdict := event.hasOutcomeOrVerdict || event.Outcome != "" || event.Verdict != ""
	hasWait := event.hasWait || event.Wait != ""
	if (event.hasPort || event.Port != "") && (a.Next == nil || a.Next.Type != "action") {
		return a.pause("port is only valid at an action")
	}
	if a.Condition != nil {
		if event.ExitCode == nil || hasOutcomeOrVerdict || hasWait {
			return a.pause("command condition requires exit_code without outcome, verdict, or wait")
		}
		return trimSimulationHistory(ResolveGraphCondition(graph, a.Stage, s, GraphConditionResult{
			NodeID: a.Stage, EvaluationID: fmt.Sprintf("condition-%d", s.Revision), ExitCode: *event.ExitCode,
		}))
	}
	if a.Wait != nil {
		if hasWait && event.Wait == "" {
			return a.pause(`"wait" must be a non-empty string`)
		}
		if !hasWait || hasOutcomeOrVerdict || event.hasExitCode || event.ExitCode != nil {
			if ticket.IsPluginWaitKind(a.Wait.Mode) {
				return a.pause("Set `wait` to an outgoing port and omit `outcome`, `verdict`, and `exit_code`.")
			}
			return a.pause("expected a wait outcome (released or timeout) without completion fields")
		}
		if _, ok := graph.Target(a.Stage, event.Wait); !ok {
			ports := simulationWaitPorts(graph, a.Stage)
			slices.Sort(ports)
			for i, port := range ports {
				ports[i] = strconv.Quote(port)
			}
			return a.pause(fmt.Sprintf("wait %q: unknown port %q; available ports: %s", a.Stage, event.Wait, strings.Join(ports, ", ")))
		}
		state := *s
		state.Wait = &ticket.WorkflowWait{
			ID: fmt.Sprintf("wait-%d", s.Revision), ExecutionID: s.ExecutionID,
			NodeID: a.Stage, VisitID: s.VisitID, Kind: a.Wait.Mode, Environment: a.Wait.Environment,
		}
		return trimSimulationHistory(ReleaseGraphWait(graph, a.Stage, &state, event.Wait))
	}
	if reason := event.completionError(a.Next.Type, hasOutcomeOrVerdict, hasWait); reason != "" {
		return a.pause(reason)
	}
	completion := &GraphCompletion{
		NodeID: a.Stage, VisitID: s.VisitID, InvocationID: fmt.Sprintf("run-%d", s.Revision),
		Outcome: event.Outcome, Verdict: event.Verdict, Port: event.Port,
	}
	if event.ExitCode != nil {
		completion.ExitCode = *event.ExitCode
		if completion.ExitCode < 0 || completion.ExitCode > 255 {
			return a.pause("exit_code must be in 0..255")
		}
	}
	if completion.Outcome == "" {
		completion.Outcome = "complete"
		if completion.ExitCode != 0 {
			completion.Outcome = "failed"
		}
	}
	return trimSimulationHistory(AdvanceGraph(graph, a.Stage, s, completion))
}

func (e GraphScenarioEvent) completionError(nodeType string, hasOutcomeOrVerdict, hasWait bool) string {
	if nodeType == "action" && (e.Port == "" || hasOutcomeOrVerdict || e.hasExitCode || e.ExitCode != nil || hasWait) {
		return "action requires port without outcome, verdict, exit_code, or wait"
	}
	if hasWait {
		return "wait is only valid at a declared wait"
	}
	if nodeType == "check" && e.ExitCode == nil {
		return "check completion requires exit_code"
	}
	return ""
}

// Recorded history does not affect routing. Keep edges in the report rather
// than repeatedly cloning an entire history at each interpreter step.
func trimSimulationHistory(a GraphAdvance) GraphAdvance {
	a.State.Transitions = nil
	a.State.WaitHistory = nil
	return a
}

const GraphPreflightLimit = 4096

type GraphPreflightResult struct {
	Explored     int
	Inconclusive bool
	Diagnostics  []GraphPreflightDiagnostic
}

type GraphPreflightDiagnostic struct {
	Node          string
	Reason        string
	Warning       bool
	PausedInPlace bool // an accepted stop, not a rejected path
	Producer      *ticket.GraphResult
	path          *preflightPath
}

// A nil path means no witness. A non-nil path with zero transitions is a witness at graph entry.
func (d GraphPreflightDiagnostic) Path() []ticket.GraphTransition {
	if d.path == nil {
		return nil
	}
	return d.path.transitions()
}

// PreflightGraph explores normal synthetic outcomes through the interpreter.
// The graph should already have passed config validation. The budget counts
// interpreter calls, including entering the graph.
func PreflightGraph(graph *config.WorkflowGraph, catalog config.Catalog, limit int) GraphPreflightResult {
	var result GraphPreflightResult
	if limit <= 0 {
		result.Inconclusive = true
		return result
	}
	type cursor struct {
		advance     GraphAdvance
		path        *preflightPath
		hasCheckout bool
	}
	type cursorKey struct {
		routing     string
		hasCheckout bool
	}
	var queue []cursor
	seen := make(map[cursorKey]bool)
	reported := make(map[[3]string]bool)
	checkoutWarnings := make(map[string]bool)
	reached := make(map[string]bool)
	taken := make(map[config.WorkflowPort]bool)
	record := func(a GraphAdvance, parent *preflightPath, hasCheckout bool) {
		result.Explored++
		reached[a.Stage] = true
		for _, edge := range a.Edges {
			reached[edge.From], reached[edge.To] = true, true
			taken[config.WorkflowPort{Node: edge.From, Port: edge.Port}] = true
		}
		if a.Rejected || a.PausedInPlace {
			producer := a.State.LastResult
			key := [3]string{a.Stage, a.Reason, ""}
			if producer != nil {
				key[2] = producer.NodeID
			}
			if !reported[key] {
				reported[key] = true
				path := &preflightPath{parent: parent, edges: a.Edges}
				result.Diagnostics = append(result.Diagnostics, GraphPreflightDiagnostic{
					Node: a.Stage, Reason: a.Reason, PausedInPlace: a.PausedInPlace, Producer: producer, path: path,
				})
			}
			return
		}
		if a.Next == nil && a.Wait == nil && a.Condition == nil {
			return
		}
		// Every synthetic executable outcome produces a checkout before routing.
		hasCheckout = hasCheckout || a.Next != nil
		key := cursorKey{preflightCursorKey(a), hasCheckout}
		if seen[key] {
			return
		}
		seen[key] = true
		path := &preflightPath{parent: parent, edges: a.Edges}
		if a.Wait != nil && !hasCheckout && !checkoutWarnings[a.Stage] && preflightWaitNeedsCheckout(a.Wait.Mode, catalog) {
			checkoutWarnings[a.Stage] = true
			result.Diagnostics = append(result.Diagnostics, GraphPreflightDiagnostic{
				Node: a.Stage, Warning: true, path: path,
				Reason: fmt.Sprintf("wait mode %q requires an existing checkout; no agent, check, or action completed on this path", a.Wait.Mode),
			})
		}
		queue = append(queue, cursor{a, path, hasCheckout})
	}
	record(trimSimulationHistory(simulationEntry(graph)), nil, false)
	var codesByCheck map[string][]int
	if len(queue) > 0 {
		codesByCheck = representativeCheckCodes(graph)
	}
	for len(queue) > 0 {
		current := queue[0]
		queue[0] = cursor{}
		queue = queue[1:]
		for _, event := range preflightEvents(graph, current.advance, codesByCheck[current.advance.Stage]) {
			if result.Explored >= limit {
				result.Inconclusive = true
				return result
			}
			record(simulationStep(graph, current.advance, event), current.path, current.hasCheckout)
		}
	}
	if graph != nil {
		for _, node := range graph.Nodes {
			if node.Type != "condition" || !reached[node.ID] {
				continue
			}
			for _, port := range []string{"true", "false"} {
				if !taken[config.WorkflowPort{Node: node.ID, Port: port}] {
					result.Diagnostics = append(result.Diagnostics, GraphPreflightDiagnostic{
						Node: node.ID, Warning: true, Reason: fmt.Sprintf("condition branch never taken: %q", port),
					})
				}
			}
		}
	}
	return result
}

func preflightWaitNeedsCheckout(mode string, catalog config.Catalog) bool {
	if mode == "deployment" {
		return true
	}
	if catalog == nil || !ticket.IsPluginWaitKind(mode) {
		return false
	}
	wait, err := catalog.WaitMode(mode)
	return err == nil && wait != nil && (slices.Contains(wait.Needs, "worktree") || slices.Contains(wait.Needs, "commit"))
}

type preflightPath struct {
	parent *preflightPath
	edges  []ticket.GraphTransition
}

func (p *preflightPath) transitions() []ticket.GraphTransition {
	path := []ticket.GraphTransition{}
	for ; p != nil; p = p.parent {
		for _, edge := range slices.Backward(p.edges) {
			path = append(path, edge)
		}
	}
	slices.Reverse(path)
	return path
}

// Only the cursor, loop counters, and any result crossing a declared wait
// can change future routing. Ignore synthetic identities and revisions.
func preflightCursorKey(a GraphAdvance) string {
	var key strings.Builder
	fmt.Fprintf(&key, "%q", a.Stage)
	for _, id := range slices.Sorted(maps.Keys(a.State.LoopCounts)) {
		if count := a.State.LoopCounts[id]; count != 0 {
			fmt.Fprintf(&key, " %q:%d", id, count)
		}
	}
	if r := a.State.LastResult; r != nil {
		fmt.Fprintf(&key, " result:%q:%q:%q:%d", r.NodeID, r.Outcome, r.Verdict, *r.ExitCode)
	}
	return key.String()
}

func representativeCheckCodes(graph *config.WorkflowGraph) map[string][]int {
	nodes := make(map[string]config.WorkflowNode, len(graph.Nodes))
	for _, node := range graph.Nodes {
		nodes[node.ID] = node
	}
	targets := make(map[string][]string)
	for _, edge := range graph.Edges {
		targets[edge.From.Node] = append(targets[edge.From.Node], edge.To)
	}
	codesByCheck := make(map[string][]int)
	for _, check := range graph.Nodes {
		if check.Type != "check" {
			continue
		}
		if _, ok := graph.Target(check.ID, "fail"); !ok {
			// Every nonzero code pauses here, so no downstream comparison can distinguish them.
			codesByCheck[check.ID] = []int{0, 1}
			continue
		}
		var compared [256]bool
		seen := make(map[string]bool)
		var visit func(string)
		visit = func(id string) {
			if seen[id] {
				return
			}
			seen[id] = true
			node := nodes[id]
			switch node.Type {
			case "condition":
				if node.When != nil && node.When.Field == "exit_code" {
					_, values := node.When.Comparison()
					for _, value := range values {
						if code, ok := value.(int); ok && code > 0 && code < len(compared) {
							compared[code] = true
						}
					}
				}
			case "loop", "wait":
			default:
				return // Stop before another executable replaces the result.
			}
			// Follow every control branch regardless of condition values or loop counts.
			for _, next := range targets[id] {
				visit(next)
			}
		}
		for _, next := range targets[check.ID] {
			visit(next)
		}

		// Zero takes the pass port. Unlisted nonzero codes take the same branches.
		codes := []int{0}
		other := false
		for code := 1; code < len(compared); code++ {
			if compared[code] || !other {
				codes = append(codes, code)
				other = other || !compared[code]
			}
		}
		codesByCheck[check.ID] = codes
	}
	return codesByCheck
}

func simulationWaitPorts(graph *config.WorkflowGraph, node string) []string {
	var ports []string
	for _, edge := range graph.Edges {
		if edge.From.Node == node {
			ports = append(ports, edge.From.Port)
		}
	}
	return ports
}

func preflightEvents(graph *config.WorkflowGraph, a GraphAdvance, codes []int) []GraphScenarioEvent {
	if a.Condition != nil {
		return []GraphScenarioEvent{{Node: a.Stage, ExitCode: new(0)}, {Node: a.Stage, ExitCode: new(1)}}
	}
	if a.Wait != nil {
		if ticket.IsPluginWaitKind(a.Wait.Mode) {
			var events []GraphScenarioEvent
			for _, port := range simulationWaitPorts(graph, a.Stage) {
				events = append(events, GraphScenarioEvent{Node: a.Stage, Wait: port})
			}
			return events
		}
		events := []GraphScenarioEvent{{Node: a.Stage, Wait: "released"}}
		if a.Wait.Timeout.Duration > 0 {
			events = append(events, GraphScenarioEvent{Node: a.Stage, Wait: "timeout"})
		}
		return events
	}
	if a.Next.Type == "action" {
		var events []GraphScenarioEvent
		for _, edge := range graph.Edges {
			if edge.From.Node == a.Stage {
				events = append(events, GraphScenarioEvent{Node: a.Stage, Port: edge.From.Port})
			}
		}
		return events
	}
	if a.Next.Type == "check" {
		events := make([]GraphScenarioEvent, 0, len(codes))
		for _, code := range codes {
			events = append(events, GraphScenarioEvent{Node: a.Stage, ExitCode: new(code)})
		}
		return events
	}
	events := []GraphScenarioEvent{{Node: a.Stage, Outcome: "failed", ExitCode: new(1)}}
	if _, ok := graph.Target(a.Stage, "blocked"); ok {
		events = append(events, GraphScenarioEvent{Node: a.Stage, Outcome: "blocked"})
	}
	if len(a.Next.Verdicts) == 0 {
		return append(events, GraphScenarioEvent{Node: a.Stage})
	}
	for _, verdict := range a.Next.Verdicts {
		if session.GraphVerdictFitsResult(verdict) {
			events = append(events, GraphScenarioEvent{Node: a.Stage, Verdict: verdict})
		}
	}
	return events
}
