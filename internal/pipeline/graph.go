package pipeline

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type GraphCompletion struct {
	NodeID, VisitID, InvocationID, Outcome, Verdict, Summary, NextStep, Port string
	ExitCode                                                                 int
	HookWarnings                                                             []string
	Interrupted, InfrastructureError, TerminationUncertain                   bool
}

type GraphConditionResult struct {
	NodeID, EvaluationID                                             string
	ExitCode                                                         int
	Interrupted, TimedOut, InfrastructureError, TerminationUncertain bool
}

type GraphAdvance struct {
	Stage     string
	State     *ticket.GraphState
	Next      *config.WorkflowNode
	Condition *config.WorkflowNode
	// Wait is a declared control wait for the daemon to register. Traversal does
	// not assign a wait identity or any timing or workspace evidence.
	Wait     *config.WorkflowNode
	Status   ticket.Status
	Reason   string
	Rejected bool `json:"rejected,omitempty"`
	// PausedInPlace is an accepted failure with no outgoing failure edge.
	// It keeps the current visit and its incoming handoff, unlike an end node.
	PausedInPlace bool `json:"paused_in_place,omitempty"`
	Edges         []ticket.GraphTransition
}

// The persisted state format is independent of the definition version. Do not use this to upgrade existing state.
func GraphStateVersion(graph *config.WorkflowGraph) int {
	for _, node := range graph.Nodes {
		if node.Type == "wait" || node.Wake != nil {
			return 2
		}
	}
	return 1
}

func AdvanceGraph(graph *config.WorkflowGraph, stage string, state *ticket.GraphState, completion *GraphCompletion) GraphAdvance {
	a := GraphAdvance{Stage: stage, State: state.Clone(), Status: ticket.StatusTodo}
	if reason := a.validateInput(graph); reason != "" {
		return a.pause(reason)
	}
	entering := stage == ""
	node, reason := a.prepareCursor(graph, completion)
	if reason != "" {
		return a.pause(reason)
	}
	if a.State.Wait != nil {
		return a.pause("graph has an active wait; release or wake it before advancing")
	}
	if completion != nil {
		if reason := a.complete(graph, node, completion, entering); reason != "" {
			return a.pause(reason)
		}
		if a.PausedInPlace {
			return a
		}
	} else if node.Executable() && !entering {
		if a.State.Visit == 0 || a.State.LastResult != nil {
			return a.pause("invalid executable visit state")
		}
		a.Next = cloneWorkflowNode(node)
		return a
	}
	a = a.traverse(graph)
	if a.Rejected && completion != nil {
		// A failed control traversal did not accept a new producer.
		a.State.Handoff = nil
	}
	return a
}

type GraphSelection struct {
	Stage  string
	State  *ticket.GraphState // nil for a same-visit selection
	Status ticket.Status      // empty for set-stage
}

func SelectGraphNode(graph *config.WorkflowGraph, stage string, state *ticket.GraphState, target string) (GraphSelection, error) {
	return selectGraphCursor(graph, stage, state, target, "set-stage")
}

func SkipGraphNode(graph *config.WorkflowGraph, stage string, state *ticket.GraphState) (GraphSelection, error) {
	return selectGraphCursor(graph, stage, state, "", "skip")
}

func selectGraphCursor(graph *config.WorkflowGraph, stage string, state *ticket.GraphState, target, kind string) (GraphSelection, error) {
	a := GraphAdvance{Stage: stage, State: state.Clone()}
	if reason := a.validateInput(graph); reason != "" {
		return GraphSelection{}, fmt.Errorf("%s", reason)
	}
	source, reason := a.prepareCursor(graph, nil)
	if reason != "" {
		return GraphSelection{}, fmt.Errorf("%s", reason)
	}
	skip := kind == "skip"
	if skip {
		stage = source.ID
		target = graphSkipTarget(graph, source)
	}
	node, found := graph.Node(target)
	var status ticket.Status
	switch {
	case found && node.Executable():
		if !skip && node.ID == stage && state.Visit != 0 {
			return GraphSelection{}, nil
		}
		if input := node.PreviousInput(); input != "" {
			return GraphSelection{}, fmt.Errorf("cannot %s to node %q: input %q requires a preceding executable", kind, node.ID, input)
		}
		if !allocateGraphVisit(a.State) {
			return GraphSelection{}, fmt.Errorf("graph visit overflow")
		}
		if skip {
			status = ticket.StatusTodo
		}
	case skip && found && node.Type == "end":
		status = graphEndStatus(node)
		if status == "" {
			return GraphSelection{}, fmt.Errorf("invalid end status")
		}
	case skip:
		return GraphSelection{}, fmt.Errorf("cannot skip node %q directly to an executable or end node; use set-stage", source.ID)
	default:
		return GraphSelection{}, fmt.Errorf("node %q is not an executable node in this workflow; use kontora view to list nodes", target)
	}
	s := a.State
	if s.Wait != nil {
		s.WaitHistory = append(s.WaitHistory, *s.Wait)
	}
	s.Wait, s.LastResult, s.Handoff, s.Wake = nil, nil, nil, nil
	s.Producer, s.Inputs = nil, nil
	s.WakeCount, s.Continuation = 0, false
	s.Overrides = append(s.Overrides, ticket.GraphOverride{Kind: kind, From: stage, To: target, Revision: s.Revision})
	return GraphSelection{Stage: target, State: s, Status: status}, nil
}

func graphSkipTarget(graph *config.WorkflowGraph, node config.WorkflowNode) string {
	switch node.Type {
	case "agent":
		target, _ := graph.Target(node.ID, "complete")
		return target
	case "check":
		target, _ := graph.Target(node.ID, "pass")
		return target
	case "action", "condition":
		var target string
		for _, edge := range graph.Edges {
			if edge.From.Node != node.ID {
				continue
			}
			if target != "" && target != edge.To {
				return ""
			}
			target = edge.To
		}
		return target
	default:
		return ""
	}
}

// ReleaseGraphWait follows a port of a registered declared wait. The caller owns release authority, timing and
// evidence; this interpreter only validates identity and chooses graph edges.
func ReleaseGraphWait(graph *config.WorkflowGraph, stage string, state *ticket.GraphState, port string) GraphAdvance {
	a := GraphAdvance{Stage: stage, State: state.Clone(), Status: ticket.StatusTodo}
	if reason := a.validateInput(graph); reason != "" {
		return a.pause(reason)
	}
	node, ok := graph.Node(stage)
	if !ok || node.Type != "wait" {
		return a.pause("release requires a declared wait cursor")
	}
	if reason := validateDeclaredWait(graph, node); reason != "" {
		return a.pause(reason)
	}
	s := a.State
	w := s.Wait
	if w == nil || w.ID == "" || w.ExecutionID != s.ExecutionID || w.NodeID != node.ID || w.VisitID != s.VisitID || w.Kind != node.Mode || w.InvocationID != "" || w.Environment != node.Environment {
		return a.pause("release does not match the current declared wait")
	}
	if !ticket.IsPluginWaitKind(node.Mode) && port != "released" && (port != "timeout" || node.Timeout.Duration <= 0) {
		return a.pause("invalid declared wait release port")
	}
	if !a.follow(graph, node.ID, port, 0) {
		return a.pause("missing declared wait transition")
	}
	s.WaitHistory = append(s.WaitHistory, *w)
	s.Wait = nil
	return a.traverse(graph)
}

func ResolveGraphCondition(graph *config.WorkflowGraph, stage string, state *ticket.GraphState, result GraphConditionResult) GraphAdvance {
	a := GraphAdvance{Stage: stage, State: state.Clone(), Status: ticket.StatusTodo}
	if reason := a.validateInput(graph); reason != "" {
		return a.pause(reason)
	}
	s := a.State
	if s.Wait != nil {
		return a.pause("graph has an active wait; release or wake it before advancing")
	}
	node, ok := graph.Node(stage)
	if !ok || !node.CommandCondition() || result.NodeID != stage || result.EvaluationID == "" {
		return a.pause("result does not match the current command condition")
	}
	var port string
	switch {
	case result.TerminationUncertain:
		return a.pause(fmt.Sprintf("condition %s termination is uncertain", stage))
	case result.Interrupted:
		return a.pause(fmt.Sprintf("condition %s interrupted", stage))
	case result.TimedOut:
		return a.pause(fmt.Sprintf("condition %s timed out", stage))
	case result.InfrastructureError:
		return a.pause(fmt.Sprintf("condition %s infrastructure error", stage))
	case result.ExitCode == 0:
		port = "true"
	case result.ExitCode == 1:
		port = "false"
	default:
		return a.pause(fmt.Sprintf("condition %s exited with code %d", stage, result.ExitCode))
	}
	if !a.follow(graph, stage, port, 0) {
		return a.pause(fmt.Sprintf("condition %s is missing its %s transition", stage, port))
	}
	a.Edges[0].EvaluationID = result.EvaluationID
	s.Transitions[len(s.Transitions)-1].EvaluationID = result.EvaluationID
	continuation, wake := s.Continuation, s.Wake
	s.Continuation, s.Wake = false, nil
	a = a.traverse(graph)
	if a.Next != nil || a.Condition != nil {
		s.Continuation, s.Wake = continuation, wake
	}
	return a
}

func validateDeclaredWait(graph *config.WorkflowGraph, node config.WorkflowNode) string {
	if ticket.IsPluginWaitKind(node.Mode) {
		if _, ok := graph.Target(node.ID, "timeout"); !ok || node.Timeout.Duration <= 0 {
			return "invalid declared wait timeout transition"
		}
		return ""
	}
	if (node.Mode != "human" && node.Mode != "deployment") || node.Timeout.Duration < 0 ||
		(node.Mode == "human" && node.Environment != "") ||
		(node.Mode == "deployment" && strings.TrimSpace(node.Environment) == "") {
		return "invalid declared wait configuration"
	}
	if _, ok := graph.Target(node.ID, "released"); !ok {
		return "missing declared wait release transition"
	}
	_, timeout := graph.Target(node.ID, "timeout")
	if timeout != (node.Timeout.Duration > 0) {
		return "invalid declared wait timeout transition"
	}
	return ""
}

func (a GraphAdvance) pause(reason string) GraphAdvance {
	a.Rejected = true
	a.Next = nil
	a.Condition = nil
	a.Wait = nil
	a.Status = ticket.StatusPaused
	a.Reason = reason
	return a
}

func (a *GraphAdvance) validateInput(graph *config.WorkflowGraph) string {
	s := a.State
	if s == nil {
		return "missing graph state"
	}
	if s.Revision == math.MaxUint64 {
		return "graph revision overflow"
	}
	s.Revision++
	if graph == nil || graph.Version != 2 {
		return "unsupported graph definition"
	}
	if s.ExecutionID == "" || s.DefinitionFingerprint == "" {
		return "missing graph execution identity"
	}
	if s.Version == 0 && a.Stage == "" {
		s.Version = GraphStateVersion(graph)
	}
	if s.Version != 1 && s.Version != 2 {
		return "unsupported graph state version"
	}
	if reason := validateGraphStructure(graph); reason != "" {
		return reason
	}
	return validateGraphState(graph, s)
}

func validateGraphStructure(graph *config.WorkflowGraph) string {
	ids := make(map[string]bool, len(graph.Nodes))
	for _, node := range graph.Nodes {
		if node.ID == "" || ids[node.ID] {
			return "invalid graph node identity"
		}
		ids[node.ID] = true
	}
	if !ids[graph.Entry] {
		return "missing graph entry"
	}
	ports := make(map[config.WorkflowPort]bool, len(graph.Edges))
	for _, edge := range graph.Edges {
		if ports[edge.From] || !ids[edge.From.Node] || !ids[edge.To] {
			return "invalid graph edge"
		}
		ports[edge.From] = true
	}
	return ""
}

func validateGraphState(graph *config.WorkflowGraph, s *ticket.GraphState) string {
	if s.WakeCount < 0 {
		return "invalid graph wake count"
	}
	if s.Version == 1 && (s.Wait != nil || s.Wake != nil || s.WakeCount != 0 || len(s.WaitHistory) != 0 || s.Continuation) {
		return "wait metadata requires graph state version 2"
	}
	for id, count := range s.LoopCounts {
		node, ok := graph.Node(id)
		if !ok || node.Type != "loop" || count < 0 || count > node.Max {
			return "invalid graph loop count"
		}
	}
	if (s.Visit == 0 && s.VisitID != "") || (s.Visit > 0 && s.VisitID != graphVisitID(s)) {
		return "invalid graph visit identity"
	}
	if s.LastResult != nil {
		return validateGraphResult(graph, s)
	}
	return ""
}

// StartGraphAt begins a fresh execution at start instead of graph.Entry.
// Traversal assigns visits and follows the current edges from start; nodes
// before it are neither visited nor marked complete.
func StartGraphAt(graph *config.WorkflowGraph, start string, state *ticket.GraphState) GraphAdvance {
	a := GraphAdvance{State: state.Clone(), Status: ticket.StatusTodo}
	if reason := a.validateInput(graph); reason != "" {
		return a.pause(reason)
	}
	if hasExecutionEvidence(a.State) {
		return a.pause("empty cursor with existing execution evidence")
	}
	node, ok := graph.Node(start)
	switch {
	case !ok:
		return a.pause("unknown graph start node")
	case node.Type == "end" || node.Type == "condition":
		return a.pause(fmt.Sprintf("%s node %s cannot start an execution", node.Type, node.ID))
	}
	a.Stage = start
	return a.traverse(graph)
}

func hasExecutionEvidence(s *ticket.GraphState) bool {
	return s.Visit != 0 || s.LastResult != nil || s.Producer != nil || s.Inputs != nil || s.Handoff != nil || len(s.LoopCounts) != 0 || len(s.Transitions) != 0 || len(s.Overrides) != 0 ||
		s.Wait != nil || s.Wake != nil || s.WakeCount != 0 || len(s.WaitHistory) != 0 || s.Continuation
}

func (a *GraphAdvance) prepareCursor(graph *config.WorkflowGraph, completion *GraphCompletion) (config.WorkflowNode, string) {
	if a.Stage == "" {
		if completion != nil || hasExecutionEvidence(a.State) {
			return config.WorkflowNode{}, "empty cursor with existing execution evidence"
		}
		a.Stage = graph.Entry
	}
	node, ok := graph.Node(a.Stage)
	if !ok {
		return config.WorkflowNode{}, "unknown graph cursor"
	}
	return node, ""
}

func (a *GraphAdvance) complete(graph *config.WorkflowGraph, node config.WorkflowNode, completion *GraphCompletion, entering bool) string {
	s := a.State
	if !node.Executable() || entering || s.Visit == 0 || completion.NodeID != node.ID || completion.VisitID != s.VisitID || completion.InvocationID == "" {
		return "completion does not match the current node visit"
	}
	if s.LastResult != nil {
		return "executable cursor already has a result"
	}
	if reason := graphCompletionSafety(completion); reason != "" {
		return reason
	}
	if completion.Outcome == "blocked" {
		if _, ok := graph.Target(node.ID, "blocked"); node.Type != "agent" || !ok {
			return "executable blocked"
		}
	}
	if node.Type == "action" {
		if completion.Port == "" {
			return "action completion requires a port"
		}
		if _, ok := graph.Target(node.ID, completion.Port); !ok {
			return fmt.Sprintf("action returned unknown port %q", completion.Port)
		}
	} else if completion.Port != "" {
		return "port is only valid for action completion"
	}
	exitCode := completion.ExitCode
	s.LastResult = &ticket.GraphResult{
		NodeID: node.ID, VisitID: s.VisitID, InvocationID: completion.InvocationID,
		Outcome: completion.Outcome, Verdict: completion.Verdict, ExitCode: &exitCode,
	}
	if reason := validateGraphResult(graph, s); reason != "" {
		s.LastResult = nil
		return reason
	}
	port := graphCompletionPort(node.Type, completion)
	if !a.follow(graph, node.ID, port, 0) {
		if (node.Type == "agent" && port == "failed") || (node.Type == "check" && port == "fail") {
			// The caller records the failed run. It is not a producer for
			// graph routing or handoff, and Retry can reuse this visit.
			s.LastResult = nil
			a.Status, a.PausedInPlace = ticket.StatusPaused, true
			failure := "reported failure"
			if exitCode != 0 {
				failure = fmt.Sprintf("exited with code %d", exitCode)
			}
			a.Reason = fmt.Sprintf("%s %q %s (no %s edge)", node.Type, node.ID, failure, port)
			return ""
		}
		return "missing executable transition"
	}
	s.Producer, s.Inputs = nil, nil
	s.Handoff = nil
	if graph.UsesPreviousHandoff() {
		handoff := &ticket.GraphHandoff{
			ExecutionID: s.ExecutionID, NodeID: node.ID, VisitID: s.VisitID, InvocationID: completion.InvocationID,
			HookWarnings: slices.Clone(completion.HookWarnings),
		}
		switch {
		case node.Type == "check":
			handoff.Check = &ticket.GraphCheckHandoff{ExitCode: exitCode}
		case port == "blocked" && node.Type == "agent":
			handoff.Summary, handoff.NextStep = completion.Summary, completion.NextStep
		case node.Type == "action" || port == "complete":
			handoff.Summary, handoff.Verdict = completion.Summary, completion.Verdict
		}
		s.Handoff = handoff
	}
	return ""
}

func graphCompletionPort(kind string, completion *GraphCompletion) string {
	switch {
	case kind == "action":
		return completion.Port
	case kind == "check":
		if completion.ExitCode != 0 {
			return "fail"
		}
		return "pass"
	case completion.Outcome == "blocked":
		return "blocked"
	case completion.ExitCode != 0 || completion.Outcome == "failed":
		return "failed"
	default:
		return "complete"
	}
}

func graphCompletionSafety(completion *GraphCompletion) string {
	// Safety evidence takes precedence over exit codes and verdicts.
	switch {
	case completion.TerminationUncertain:
		return "executable termination is uncertain"
	case completion.Interrupted:
		return "executable interrupted"
	case completion.InfrastructureError:
		return "executable infrastructure error"
	case completion.Outcome == "protocol_error":
		return "executable protocol error"
	}
	return ""
}

func (a GraphAdvance) traverse(graph *config.WorkflowGraph) GraphAdvance {
	s := a.State
	for steps := 0; steps <= len(graph.Nodes); steps++ {
		node, ok := graph.Node(a.Stage)
		if !ok {
			return a.pause("unknown graph cursor")
		}
		switch {
		case node.Executable():
			if !allocateGraphVisit(s) {
				return a.pause("graph visit overflow")
			}
			if node.Type == "agent" && node.Handoff == config.WorkflowHandoffPrevious && matchesPendingHandoff(s) {
				s.Handoff.DestinationVisitID = s.VisitID
			} else {
				s.Handoff = nil
			}
			bindProducer(s, node)
			s.LastResult = nil
			s.Wake = nil
			s.WakeCount = 0
			s.Continuation = false
			a.Next = cloneWorkflowNode(node)
			return a
		case node.Type == "wait":
			if s.Version != 2 {
				return a.pause("declared wait requires graph state version 2")
			}
			if reason := validateDeclaredWait(graph, node); reason != "" {
				return a.pause(reason)
			}
			bindProducer(s, node)
			a.Status = ticket.StatusPaused
			a.Wait = cloneWorkflowNode(node)
			return a
		case node.Type == "condition":
			if node.CommandCondition() {
				a.Condition = cloneWorkflowNode(node)
				return a
			}
			port, reason := graphCondition(graph, node, s)
			if reason != "" {
				return a.pause(reason)
			}
			if !a.follow(graph, node.ID, port, 0) {
				return a.pause("missing condition transition")
			}
		case node.Type == "loop":
			if reason := a.advanceLoop(graph, node); reason != "" {
				return a.pause(reason)
			}
		case node.Type == "end":
			status := graphEndStatus(node)
			if status == "" {
				return a.pause("invalid end status")
			}
			s.Handoff = nil
			a.Status = status
			return a
		default:
			return a.pause("unsupported graph node kind")
		}
	}
	return a.pause("graph control traversal limit exceeded")
}

// Control nodes can route through multiple edges before the next executable
// clears LastResult. Bind only the accepted producer, never a history tail.
func bindProducer(s *ticket.GraphState, node config.WorkflowNode) {
	s.Producer, s.Inputs = nil, nil
	if len(node.Inputs) != 0 {
		s.Producer = s.LastResult.Clone()
	}
}

func matchesPendingHandoff(s *ticket.GraphState) bool {
	h, r := s.Handoff, s.LastResult
	return h != nil && h.DestinationVisitID == "" && r != nil && h.ExecutionID == s.ExecutionID &&
		h.NodeID == r.NodeID && h.VisitID == r.VisitID && h.InvocationID == r.InvocationID
}

func (a *GraphAdvance) advanceLoop(graph *config.WorkflowGraph, node config.WorkflowNode) string {
	if node.Max < 0 {
		return "invalid loop allowance"
	}
	s := a.State
	count := s.LoopCounts[node.ID]
	port := "exhausted"
	if count < node.Max {
		port = "repeat"
		count++
	}
	if !a.follow(graph, node.ID, port, count) {
		return "missing loop transition"
	}
	if s.LoopCounts == nil {
		s.LoopCounts = make(map[string]int)
	}
	s.LoopCounts[node.ID] = count
	if port == "exhausted" {
		a.Reason = fmt.Sprintf("loop %s exhausted", node.ID)
	}
	return ""
}

func (a *GraphAdvance) follow(graph *config.WorkflowGraph, from, port string, loopCount int) bool {
	to, ok := graph.Target(from, port)
	if !ok {
		return false
	}
	edge := ticket.GraphTransition{From: from, Port: port, To: to, LoopCount: loopCount, Revision: a.State.Revision}
	a.Edges = append(a.Edges, edge)
	a.State.Transitions = append(a.State.Transitions, edge)
	a.Stage = to
	return true
}

func graphEndStatus(node config.WorkflowNode) ticket.Status {
	status := ticket.Status(node.Status)
	if status == ticket.StatusDone || status == ticket.StatusHumanReview || status == ticket.StatusPaused || ticket.IsCustomRunningStatus(status) {
		return status
	}
	return ""
}

func allocateGraphVisit(s *ticket.GraphState) bool {
	if s.Visit == math.MaxUint64 {
		return false
	}
	s.Visit++
	s.VisitID = graphVisitID(s)
	return true
}

func graphVisitID(s *ticket.GraphState) string {
	return fmt.Sprintf("%s.%d", s.ExecutionID, s.Visit)
}

func cloneWorkflowNode(node config.WorkflowNode) *config.WorkflowNode {
	node.Inputs = slices.Clone(node.Inputs)
	node.Verdicts = slices.Clone(node.Verdicts)
	node.With = slices.Clone(node.With)
	if node.Poll != nil {
		node.Poll = new(*node.Poll)
	}
	if node.Wake != nil {
		wake := *node.Wake
		node.Wake = &wake
	}
	return &node
}

func validateGraphResult(graph *config.WorkflowGraph, s *ticket.GraphState) string {
	r := s.LastResult
	if s.Visit == 0 || r.VisitID != s.VisitID || r.InvocationID == "" {
		return "missing or stale executable result identity"
	}
	producer, ok := graph.Node(r.NodeID)
	if !ok || !producer.Executable() {
		return "result producer is not executable"
	}
	if r.ExitCode == nil {
		return "invalid executable result"
	}
	switch r.Outcome {
	case "complete", "failed":
	case "blocked":
		if producer.Type != "agent" || r.Verdict != "" {
			return "invalid blocked result"
		}
		return ""
	default:
		return "invalid executable result"
	}
	if producer.Type == "check" {
		if r.Verdict != "" || (r.Outcome == "failed" && *r.ExitCode == 0) {
			return "invalid check result"
		}
		return ""
	}
	if producer.Type == "action" {
		if r.Outcome != "complete" || *r.ExitCode != 0 || r.Verdict != "" {
			return "action result requires outcome complete, exit code 0, and no verdict"
		}
		return ""
	}
	if r.Verdict != "" && !slices.Contains(producer.Verdicts, r.Verdict) {
		return "undeclared agent verdict"
	}
	if r.Outcome == "complete" && *r.ExitCode == 0 && len(producer.Verdicts) > 0 && r.Verdict == "" {
		return "missing agent verdict"
	}
	return ""
}

func graphCondition(graph *config.WorkflowGraph, node config.WorkflowNode, s *ticket.GraphState) (string, string) {
	if node.When == nil || s.LastResult == nil {
		return "", "condition requires an executable result"
	}
	if reason := validateGraphResult(graph, s); reason != "" {
		return "", reason
	}
	r := s.LastResult
	producer, _ := graph.Node(r.NodeID)
	switch node.When.Field {
	case "verdict":
		const reason = "condition requires a successful declared agent verdict"
		if producer.Type != "agent" || r.Verdict == "" || r.Outcome != "complete" || *r.ExitCode != 0 {
			return "", reason
		}
		return compareGraphCondition(r.Verdict, node.When, reason)
	case "exit_code":
		const reason = "condition requires a check exit code and integer comparison"
		if producer.Type != "check" {
			return "", reason
		}
		return compareGraphCondition(*r.ExitCode, node.When, reason)
	default:
		return "", "unsupported condition field"
	}
}

func compareGraphCondition[T comparable](value T, when *config.WorkflowCondition, invalid string) (string, string) {
	operator, values := when.Comparison()
	if len(values) == 0 {
		return "", invalid
	}
	matched := false
	for _, candidate := range values {
		expected, ok := candidate.(T)
		if !ok {
			return "", invalid
		}
		matched = matched || value == expected
	}
	if operator == "not_equals" {
		matched = !matched
	}
	if matched {
		return "true", ""
	}
	return "false", ""
}
