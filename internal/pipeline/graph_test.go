package pipeline

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func graphEdge(from, port, to string) config.WorkflowEdge {
	return config.WorkflowEdge{From: config.WorkflowPort{Node: from, Port: port}, To: to}
}

func executableGraph(kind string) *config.WorkflowGraph {
	success, failure := "complete", "failed"
	if kind == "check" {
		success, failure = "pass", "fail"
	}
	return &config.WorkflowGraph{
		Version: 2, Entry: "run",
		Nodes: []config.WorkflowNode{{ID: "run", Type: kind, Stage: "shared", Command: "true"}, {ID: "yes", Type: "end", Status: "done"}, {ID: "no", Type: "end", Status: "paused"}},
		Edges: []config.WorkflowEdge{graphEdge("run", success, "yes"), graphEdge("run", failure, "no")},
	}
}

func freshGraphState() *ticket.GraphState {
	return &ticket.GraphState{ExecutionID: "execution", DefinitionFingerprint: "definition"}
}

func completeGraphNode(a GraphAdvance) *GraphCompletion {
	return &GraphCompletion{NodeID: a.Stage, VisitID: a.State.VisitID, InvocationID: "invocation-" + a.State.VisitID, Outcome: "complete"}
}

func graphBytes(t *testing.T, value any) []byte {
	t.Helper()
	data, err := yaml.Marshal(value)
	require.NoError(t, err)
	return data
}

func TestGraphCursorSelection(t *testing.T) {
	for _, tc := range []struct {
		name, source, target, want string
		status                     ticket.Status
		skip, reject, noOp         bool
	}{
		{name: "first visit", target: "other", want: "other"},
		{name: "parked end", source: "done", target: "run", want: "run"},
		{name: "backward repeated template", source: "other", target: "run", want: "run"},
		{name: "cross branch repeated template", source: "run", target: "other", want: "other"},
		{name: "same visit", source: "run", target: "run", noOp: true},
		{name: "no direct control selection", source: "run", target: "wait", reject: true},
		{name: "no unknown selection", source: "run", target: "missing", reject: true},
		{name: "no end selection", source: "run", target: "done", reject: true},
		{name: "agent complete", source: "run", skip: true, want: "other", status: ticket.StatusTodo},
		{name: "check pass to done", source: "check", skip: true, want: "done", status: ticket.StatusDone},
		{name: "action converges to review", source: "action", skip: true, want: "review", status: ticket.StatusHumanReview},
		{name: "condition converges to paused", source: "condition", skip: true, want: "paused", status: ticket.StatusPaused},
		{name: "custom end", source: "other", skip: true, want: "custom", status: "custom_status"},
		{name: "ambiguous action", source: "ambiguous", skip: true, reject: true},
		{name: "destination needs evidence", source: "needs-result", skip: true, reject: true},
		{name: "wait cannot skip", source: "wait", skip: true, reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph := &config.WorkflowGraph{Version: 2, Entry: "run", Nodes: []config.WorkflowNode{
				{ID: "run", Type: "agent", Stage: "shared"}, {ID: "other", Type: "agent", Stage: "shared"},
				{ID: "check", Type: "check"}, {ID: "action", Type: "action"}, {ID: "ambiguous", Type: "action"},
				{ID: "condition", Type: "condition"}, {ID: "needs-result", Type: "agent"}, {ID: "wait", Type: "wait"},
				{ID: "loop", Type: "loop", Max: 3}, {ID: "done", Type: "end", Status: "done"},
				{ID: "review", Type: "end", Status: "human_review"}, {ID: "paused", Type: "end", Status: "paused"},
				{ID: "custom", Type: "end", Status: "custom_status"},
			}, Edges: []config.WorkflowEdge{
				graphEdge("run", "complete", "other"), graphEdge("run", "failed", "paused"), graphEdge("other", "complete", "custom"),
				graphEdge("check", "pass", "done"), graphEdge("check", "fail", "paused"),
				graphEdge("action", "yes", "review"), graphEdge("action", "no", "review"),
				graphEdge("condition", "true", "paused"), graphEdge("condition", "false", "paused"),
				graphEdge("ambiguous", "yes", "done"), graphEdge("ambiguous", "no", "paused"),
				graphEdge("needs-result", "complete", "condition"), graphEdge("wait", "released", "run"),
			}}
			state := freshGraphState()
			state.Version = 2
			if tc.source != "" {
				state.Revision, state.Visit, state.VisitID = 5, 2, "execution.2"
				state.LoopCounts = map[string]int{"loop": 2}
				state.Transitions = []ticket.GraphTransition{{From: "loop", Port: "repeat", To: "run", Revision: 3}}
				state.LastResult = &ticket.GraphResult{NodeID: "run", VisitID: state.VisitID, InvocationID: "old", Outcome: "complete", ExitCode: new(0)}
				state.Handoff = &ticket.GraphHandoff{InvocationID: "old"}
				state.Wake = &ticket.WakeContext{WaitID: "old-wait"}
				state.WakeCount, state.Continuation = 1, true
			}
			before := graphBytes(t, state)
			kind := "set-stage"
			var got GraphSelection
			var err error
			if tc.skip {
				kind = "skip"
				got, err = SkipGraphNode(graph, tc.source, state)
			} else {
				got, err = SelectGraphNode(graph, tc.source, state, tc.target)
			}
			require.Equal(t, before, graphBytes(t, state))
			if tc.reject {
				require.Error(t, err)
				if tc.skip {
					require.ErrorContains(t, err, "use set-stage")
				}
				require.Nil(t, got.State)
				return
			}
			require.NoError(t, err)
			if tc.noOp {
				require.Nil(t, got.State)
				return
			}
			require.Equal(t, tc.want, got.Stage)
			require.Equal(t, tc.status, got.Status)
			require.Equal(t, state.ExecutionID, got.State.ExecutionID)
			require.Equal(t, state.LoopCounts, got.State.LoopCounts)
			require.Equal(t, state.Transitions, got.State.Transitions)
			require.Equal(t, []ticket.GraphOverride{{Kind: kind, From: tc.source, To: tc.want, Revision: state.Revision + 1}}, got.State.Overrides)
			require.Equal(t, state.Revision+1, got.State.Revision)
			if node, _ := graph.Node(tc.want); node.Executable() {
				require.Equal(t, state.Visit+1, got.State.Visit)
				require.Equal(t, fmt.Sprintf("execution.%d", state.Visit+1), got.State.VisitID)
			} else {
				require.Equal(t, state.VisitID, got.State.VisitID)
			}
			require.Nil(t, got.State.LastResult)
			require.Nil(t, got.State.Handoff)
			require.Nil(t, got.State.Wake)
			require.False(t, got.State.Continuation)
		})
	}
}

func TestAdvanceGraphExecutable(t *testing.T) {
	for _, tc := range []struct {
		name, kind, outcome, verdict, port string
		exit                               int
		declared                           []string
	}{
		{name: "agent success", kind: "agent", outcome: "complete", port: "complete"},
		{name: "agent nonzero", kind: "agent", outcome: "complete", exit: 1, port: "failed", declared: []string{"approve"}},
		{name: "agent failed outcome", kind: "agent", outcome: "failed", port: "failed"},
		{name: "agent blocked", kind: "agent", outcome: "blocked", port: "blocked", declared: []string{"approve"}},
		{name: "agent blocked nonzero", kind: "agent", outcome: "blocked", exit: 7, port: "blocked"},
		{name: "changes is success", kind: "agent", outcome: "complete", verdict: "changes", declared: []string{"approve", "changes"}, port: "complete"},
		{name: "check zero", kind: "check", outcome: "complete", port: "pass"},
		{name: "check nonzero", kind: "check", outcome: "complete", exit: 7, port: "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph := executableGraph(tc.kind)
			graph.Nodes[0].Verdicts = tc.declared
			if tc.port == "blocked" {
				graph.Edges = append(graph.Edges, graphEdge("run", "blocked", "yes"))
			}
			state := freshGraphState()
			graphBefore, stateBefore := graphBytes(t, graph), state.Clone()
			start := AdvanceGraph(graph, "", state, nil)
			require.Equal(t, ticket.StatusTodo, start.Status)
			require.Equal(t, "run", start.Stage)
			require.Equal(t, uint64(1), start.State.Revision)
			require.Equal(t, uint64(1), start.State.Visit)
			require.Equal(t, "execution.1", start.State.VisitID)
			require.Equal(t, 1, start.State.Version)
			require.Equal(t, stateBefore, state)

			again := AdvanceGraph(graph, start.Stage, start.State, nil)
			require.Equal(t, start.Next, again.Next)
			require.Equal(t, start.State.VisitID, again.State.VisitID)
			require.Equal(t, uint64(2), again.State.Revision)
			completion := completeGraphNode(start)
			completion.Outcome, completion.Verdict, completion.ExitCode = tc.outcome, tc.verdict, tc.exit
			completionBefore := *completion
			result := AdvanceGraph(graph, start.Stage, start.State, completion)
			require.Nil(t, result.Next)
			require.Len(t, result.Edges, 1)
			require.Equal(t, tc.port, result.Edges[0].Port)
			require.Equal(t, uint64(2), result.Edges[0].Revision)
			require.Equal(t, result.Edges, result.State.Transitions)
			require.Equal(t, tc.outcome, result.State.LastResult.Outcome)
			require.Equal(t, tc.verdict, result.State.LastResult.Verdict)
			require.Equal(t, tc.exit, *result.State.LastResult.ExitCode)
			require.Equal(t, completionBefore, *completion)
			require.Equal(t, graphBefore, graphBytes(t, graph))
			require.Nil(t, start.State.LastResult)
			require.Empty(t, start.State.Transitions)
			want := ticket.StatusDone
			if tc.port == "fail" || tc.port == "failed" {
				want = ticket.StatusPaused
			}
			require.Equal(t, want, result.Status)
		})
	}
}

func TestAdvanceGraphFailureWithoutEdge(t *testing.T) {
	for _, tc := range []struct {
		name, kind, outcome, reason string
		exitCode                    int
	}{
		{"reported failure with zero exit", "agent", "failed", `agent "run" reported failure (no failed edge)`, 0},
		{"nonzero agent exit", "agent", "complete", `agent "run" exited with code 7 (no failed edge)`, 7},
		{"nonzero check exit", "check", "failed", `check "run" exited with code 2 (no fail edge)`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph := executableGraph(tc.kind)
			graph.Entry = "prepare"
			graph.Edges = append(graph.Edges[:1], graphEdge("prepare", "complete", "budget"),
				graphEdge("budget", "repeat", "run"), graphEdge("budget", "exhausted", "no"))
			graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "prepare", Type: "agent"}, config.WorkflowNode{ID: "budget", Type: "loop", Max: 1})
			if tc.kind == "agent" {
				graph.Nodes[0].Handoff = config.WorkflowHandoffPrevious
			}
			start := AdvanceGraph(graph, "", freshGraphState(), nil)
			prepare := completeGraphNode(start)
			prepare.Summary = "incoming context"
			current := AdvanceGraph(graph, start.Stage, start.State, prepare)
			require.Equal(t, "run", current.Stage)
			require.Equal(t, 1, current.State.LoopCounts["budget"])
			if tc.kind == "agent" {
				require.NotNil(t, current.State.Handoff)
				require.Equal(t, prepare.Summary, current.State.Handoff.Summary)
			}

			failure := completeGraphNode(current)
			failure.Outcome, failure.ExitCode, failure.Summary = tc.outcome, tc.exitCode, "not a downstream handoff"
			before := current.State.Clone()
			paused := AdvanceGraph(graph, current.Stage, current.State, failure)
			require.True(t, paused.PausedInPlace)
			require.False(t, paused.Rejected)
			require.Equal(t, ticket.StatusPaused, paused.Status)
			require.Equal(t, tc.reason, paused.Reason)
			require.Equal(t, current.Stage, paused.Stage)
			require.Empty(t, paused.Edges)
			require.Nil(t, paused.Next)
			require.Nil(t, paused.Wait)
			require.Nil(t, paused.Condition)
			require.Equal(t, before, current.State)
			before.Revision++
			require.Equal(t, before, paused.State, "only the revision changes on pause")

			retry := AdvanceGraph(graph, paused.Stage, paused.State, nil)
			require.Equal(t, current.Next, retry.Next)
			require.Equal(t, current.State.VisitID, retry.State.VisitID)
			require.Equal(t, current.State.Handoff, retry.State.Handoff)
			success := completeGraphNode(retry)
			success.InvocationID += "-retry"
			end := AdvanceGraph(graph, retry.Stage, retry.State, success)
			require.Equal(t, "yes", end.Stage)
			require.Equal(t, ticket.StatusDone, end.Status)
			require.Equal(t, success.InvocationID, end.State.LastResult.InvocationID)
		})
	}
}

func TestGraphPredecessorHandoffVisits(t *testing.T) {
	graph := &config.WorkflowGraph{Version: 2, Entry: "tests", Nodes: []config.WorkflowNode{
		{ID: "tests", Type: "check"},
		{ID: "repairable", Type: "condition", When: &config.WorkflowCondition{Field: "exit_code", Equals: 1}},
		{ID: "budget", Type: "loop", Max: 2},
		{ID: "repair", Type: "agent", Handoff: config.WorkflowHandoffPrevious},
		{ID: "stop", Type: "end", Status: "paused"},
	}, Edges: []config.WorkflowEdge{
		graphEdge("tests", "pass", "stop"), graphEdge("tests", "fail", "repairable"),
		graphEdge("repairable", "true", "budget"), graphEdge("repairable", "false", "stop"),
		graphEdge("budget", "repeat", "repair"), graphEdge("budget", "exhausted", "stop"),
		graphEdge("repair", "complete", "tests"), graphEdge("repair", "failed", "stop"),
	}}
	tests := AdvanceGraph(graph, "", freshGraphState(), nil)
	for range 2 {
		require.Nil(t, tests.State.Handoff, "a check visit cannot inherit agent input")
		completion := completeGraphNode(tests)
		completion.ExitCode = 1
		repair := AdvanceGraph(graph, tests.Stage, tests.State, completion)
		require.Equal(t, "repair", repair.Stage)
		want := &ticket.GraphHandoff{ExecutionID: tests.State.ExecutionID, NodeID: "tests", VisitID: tests.State.VisitID,
			InvocationID: completion.InvocationID, DestinationVisitID: repair.State.VisitID, Check: &ticket.GraphCheckHandoff{ExitCode: 1}}
		require.Equal(t, want, repair.State.Handoff)
		require.NotEqual(t, want.VisitID, want.DestinationVisitID)
		stale := AdvanceGraph(graph, repair.Stage, repair.State, completion)
		require.True(t, stale.Rejected)
		require.Equal(t, want, stale.State.Handoff)
		retry := AdvanceGraph(graph, repair.Stage, repair.State, nil)
		require.Equal(t, repair.State.VisitID, retry.State.VisitID)
		require.Equal(t, want, retry.State.Handoff)
		tests = AdvanceGraph(graph, retry.Stage, retry.State, completeGraphNode(retry))
		require.Equal(t, "tests", tests.Stage)
	}
	completion := completeGraphNode(tests)
	completion.ExitCode = 1
	end := AdvanceGraph(graph, tests.Stage, tests.State, completion)
	require.Equal(t, "stop", end.Stage)
	require.Nil(t, end.State.Handoff)

	// A check is not an accepted producer if control traversal fails.
	graph.Nodes[1].When = &config.WorkflowCondition{Field: "verdict", Equals: "approve"}
	rejected := AdvanceGraph(graph, tests.Stage, tests.State, completion)
	require.True(t, rejected.Rejected)
	require.Nil(t, rejected.State.Handoff)
	graph.Nodes[1].When = &config.WorkflowCondition{Field: "exit_code", Equals: 1}
	graph.Nodes[3].Handoff = ""
	tests = AdvanceGraph(graph, "", freshGraphState(), nil)
	completion = completeGraphNode(tests)
	completion.ExitCode = 1
	repair := AdvanceGraph(graph, tests.Stage, tests.State, completion)
	require.Equal(t, "repair", repair.Stage)
	require.Nil(t, repair.State.Handoff)
	require.Nil(t, repair.State.Producer)

	graph.Nodes[3] = config.WorkflowNode{ID: "repair", Type: "action", Mode: "ci/fix", Inputs: []string{"previous.outputs"}}
	tests = AdvanceGraph(graph, "", freshGraphState(), nil)
	completion = completeGraphNode(tests)
	completion.ExitCode = 1
	repair = AdvanceGraph(graph, tests.Stage, tests.State, completion)
	require.Equal(t, "repair", repair.Stage)
	require.Nil(t, repair.State.Handoff)
	require.Nil(t, repair.State.LastResult)
	require.NotNil(t, repair.State.Producer)
	require.Equal(t, completion.InvocationID, repair.State.Producer.InvocationID)
	require.Equal(t, tests.State.VisitID, repair.State.Producer.VisitID)
	retry := AdvanceGraph(graph, repair.Stage, repair.State, nil)
	require.Equal(t, repair.State.Producer, retry.State.Producer)
}

func TestAdvanceGraphSafetyPrecedence(t *testing.T) {
	for _, kind := range []string{"agent", "check"} {
		for _, tc := range []struct {
			name   string
			change func(*GraphCompletion)
		}{
			{"blocked without edge", func(c *GraphCompletion) { c.Outcome = "blocked" }},
			{"blocked with verdict", func(c *GraphCompletion) { c.Outcome, c.Verdict = "blocked", "approve" }},
			{"protocol error", func(c *GraphCompletion) { c.Outcome = "protocol_error" }},
			{"cancelled", func(c *GraphCompletion) { c.Outcome = "cancelled" }},
			{"missing report", func(c *GraphCompletion) { c.Outcome = "" }},
			{"unknown outcome", func(c *GraphCompletion) { c.Outcome = "unknown" }},
			{"interrupted", func(c *GraphCompletion) { c.Outcome, c.Interrupted = "blocked", true }},
			{"infrastructure", func(c *GraphCompletion) { c.Outcome, c.InfrastructureError = "blocked", true }},
			{"uncertain termination", func(c *GraphCompletion) { c.Outcome, c.TerminationUncertain = "blocked", true }},
			{"wrong producer", func(c *GraphCompletion) { c.NodeID = "other" }},
			{"wrong visit", func(c *GraphCompletion) { c.VisitID = "execution.0" }},
			{"missing invocation", func(c *GraphCompletion) { c.InvocationID = "" }},
			{"undeclared verdict", func(c *GraphCompletion) { c.Verdict = "surprise" }},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				for _, exit := range []int{0, 1} {
					graph := executableGraph(kind)
					if exit != 0 {
						graph.Edges = graph.Edges[:1] // Safety rejection still wins over the default failure pause.
					}
					if kind == "agent" && tc.name != "blocked without edge" {
						graph.Edges = append(graph.Edges, graphEdge("run", "blocked", "yes"))
					}
					start := AdvanceGraph(graph, "", freshGraphState(), nil)
					completion := completeGraphNode(start)
					completion.ExitCode = exit
					tc.change(completion)
					result := AdvanceGraph(graph, start.Stage, start.State, completion)
					require.True(t, result.Rejected)
					require.False(t, result.PausedInPlace)
					require.Equal(t, ticket.StatusPaused, result.Status)
					require.NotEmpty(t, result.Reason)
					require.Equal(t, "run", result.Stage)
					require.Equal(t, start.State.VisitID, result.State.VisitID)
					require.Nil(t, result.Next)
					require.Empty(t, result.Edges)
					require.Nil(t, result.State.LastResult)
				}
			})
		}
	}
}

func conditionGraph(field string, equals any) *config.WorkflowGraph {
	graph := executableGraph("agent")
	graph.Nodes[0].Verdicts = []string{"approve", "changes"}
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "condition", Type: "condition", When: &config.WorkflowCondition{Field: field, Equals: equals}})
	graph.Edges[0].To = "condition"
	graph.Edges = append(graph.Edges, graphEdge("condition", "true", "yes"), graphEdge("condition", "false", "no"))
	return graph
}

func persistedResultState() *ticket.GraphState {
	s := freshGraphState()
	s.Version, s.Visit, s.VisitID = 1, 1, "execution.1"
	exit := 0
	s.LastResult = &ticket.GraphResult{NodeID: "run", VisitID: s.VisitID, InvocationID: "invocation", Verdict: "approve", Outcome: "complete", ExitCode: &exit}
	return s
}

func TestAdvanceGraphConditions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*config.WorkflowGraph, *ticket.GraphState)
		port   string
	}{
		{"verdict true", func(_ *config.WorkflowGraph, _ *ticket.GraphState) {}, "true"},
		{"verdict false", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.Verdict = "changes" }, "false"},
		{"missing result", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult = nil }, ""},
		{"missing verdict", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.Verdict = "" }, ""},
		{"undeclared verdict", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.Verdict = "unknown" }, ""},
		{"producer has no declaration", func(g *config.WorkflowGraph, _ *ticket.GraphState) {
			g.Nodes[0].Verdicts = nil
			g.Nodes[3].Verdicts = []string{"approve"}
		}, ""},
		{"stale result", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.VisitID = "execution.0" }, ""},
		{"no invocation", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.InvocationID = "" }, ""},
		{"unknown producer", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.NodeID = "absent" }, ""},
		{"control producer", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.NodeID = "condition" }, ""},
		{"blocked persisted", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.Outcome = "blocked" }, ""},
		{"unknown outcome", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.Outcome = "unknown" }, ""},
		{"failed verdict", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.Outcome = "failed" }, ""},
		{"nonzero agent verdict", func(_ *config.WorkflowGraph, s *ticket.GraphState) { *s.LastResult.ExitCode = 1 }, ""},
		{"missing exit", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.LastResult.ExitCode = nil }, ""},
		{"wrong verdict comparison type", func(g *config.WorkflowGraph, _ *ticket.GraphState) { g.Nodes[3].When.Equals = 0 }, ""},
		{"unknown field", func(g *config.WorkflowGraph, _ *ticket.GraphState) { g.Nodes[3].When.Field = "summary" }, ""},
		{"missing predicate", func(g *config.WorkflowGraph, _ *ticket.GraphState) { g.Nodes[3].When = nil }, ""},
		{"agent exit code forbidden", func(g *config.WorkflowGraph, _ *ticket.GraphState) {
			g.Nodes[3].When = &config.WorkflowCondition{Field: "exit_code", Equals: 0}
		}, ""},
		{"check exit true", func(g *config.WorkflowGraph, s *ticket.GraphState) {
			g.Nodes[0].Type = "check"
			s.LastResult.Verdict = ""
			g.Nodes[3].When = &config.WorkflowCondition{Field: "exit_code", Equals: 0}
		}, "true"},
		{"check exit false", func(g *config.WorkflowGraph, s *ticket.GraphState) {
			g.Nodes[0].Type = "check"
			s.LastResult.Verdict = ""
			*s.LastResult.ExitCode = 5
			g.Nodes[3].When = &config.WorkflowCondition{Field: "exit_code", Equals: 0}
		}, "false"},
		{"string exit comparison", func(g *config.WorkflowGraph, s *ticket.GraphState) {
			g.Nodes[0].Type = "check"
			s.LastResult.Verdict = ""
			g.Nodes[3].When = &config.WorkflowCondition{Field: "exit_code", Equals: "0"}
		}, ""},
		{"float exit comparison", func(g *config.WorkflowGraph, s *ticket.GraphState) {
			g.Nodes[0].Type = "check"
			s.LastResult.Verdict = ""
			g.Nodes[3].When = &config.WorkflowCondition{Field: "exit_code", Equals: float64(0)}
		}, ""},
		{"check cannot report verdict", func(g *config.WorkflowGraph, _ *ticket.GraphState) { g.Nodes[0].Type = "check" }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph, state := conditionGraph("verdict", "approve"), persistedResultState()
			tc.change(graph, state)
			before := state.Clone()
			result := AdvanceGraph(graph, "condition", state, nil)
			require.Equal(t, before, state)
			require.Equal(t, state.Visit, result.State.Visit)
			if tc.port == "" {
				require.Equal(t, ticket.StatusPaused, result.Status)
				require.Equal(t, "condition", result.Stage)
				require.Empty(t, result.Edges)
				require.NotEmpty(t, result.Reason)
			} else {
				require.Len(t, result.Edges, 1)
				require.Equal(t, tc.port, result.Edges[0].Port)
			}
		})
	}

	for _, tc := range []struct {
		name                  string
		when                  config.WorkflowCondition
		exit                  int
		verdict, port, reason string
	}{
		{name: "check in", when: config.WorkflowCondition{Field: "exit_code", In: []any{1, 2}}, exit: 2, port: "true"},
		{name: "check outside set", when: config.WorkflowCondition{Field: "exit_code", In: []any{1, 2}}, exit: 3, port: "false"},
		{name: "check not equal", when: config.WorkflowCondition{Field: "exit_code", NotEquals: 0}, exit: 2, port: "true"},
		{name: "check equals excluded value", when: config.WorkflowCondition{Field: "exit_code", NotEquals: 0}, port: "false"},
		{name: "verdict in", when: config.WorkflowCondition{Field: "verdict", In: []any{"approved", "minor"}}, verdict: "approved", port: "true"},
		{name: "verdict outside set", when: config.WorkflowCondition{Field: "verdict", In: []any{"approved", "minor"}}, verdict: "changes_requested", port: "false"},
		{name: "verdict not equal", when: config.WorkflowCondition{Field: "verdict", NotEquals: "approved"}, verdict: "changes_requested", port: "true"},
		{name: "verdict equals excluded value", when: config.WorkflowCondition{Field: "verdict", NotEquals: "approved"}, verdict: "approved", port: "false"},
		{name: "failed agent cannot compare inequality", when: config.WorkflowCondition{Field: "verdict", NotEquals: "approved"}, exit: 1, reason: "condition requires a successful declared agent verdict"},
		{name: "failed agent cannot compare membership", when: config.WorkflowCondition{Field: "verdict", In: []any{"approved", "minor"}}, exit: 1, reason: "condition requires a successful declared agent verdict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph := conditionGraph(tc.when.Field, nil)
			graph.Nodes[3].When = &tc.when
			graph.Edges[1].To = "condition"
			if tc.when.Field == "exit_code" {
				graph.Nodes[0].Type = "check"
				graph.Edges[0].From.Port, graph.Edges[1].From.Port = "pass", "fail"
			} else {
				graph.Nodes[0].Verdicts = []string{"approved", "minor", "changes_requested"}
			}
			start := AdvanceGraph(graph, "", freshGraphState(), nil)
			completion := completeGraphNode(start)
			completion.ExitCode, completion.Verdict = tc.exit, tc.verdict
			if tc.reason != "" {
				completion.Outcome = "failed"
			}
			result := AdvanceGraph(graph, start.Stage, start.State, completion)
			if tc.reason != "" {
				require.Equal(t, ticket.StatusPaused, result.Status)
				require.Equal(t, "condition", result.Stage)
				require.Equal(t, tc.reason, result.Reason)
				require.Len(t, result.Edges, 1)
				return
			}
			require.Len(t, result.Edges, 2)
			require.Equal(t, tc.port, result.Edges[1].Port)
		})
	}
}

func TestAdvanceGraphMissingVerdict(t *testing.T) {
	graph := conditionGraph("verdict", "approve")
	start := AdvanceGraph(graph, "", freshGraphState(), nil)
	result := AdvanceGraph(graph, start.Stage, start.State, completeGraphNode(start))
	require.Equal(t, ticket.StatusPaused, result.Status)
	require.Equal(t, "missing agent verdict", result.Reason)
	require.Empty(t, result.Edges)
}

func TestAdvanceGraphSharedResultAndRepeatedTemplates(t *testing.T) {
	graph := conditionGraph("verdict", "approve")
	graph.Nodes = append(graph.Nodes,
		config.WorkflowNode{ID: "condition2", Type: "condition", When: &config.WorkflowCondition{Field: "verdict", Equals: "approve"}},
		config.WorkflowNode{ID: "other-review", Type: "agent", Stage: "shared"},
	)
	graph.Edges[2].To = "condition2"
	graph.Edges = append(graph.Edges, graphEdge("condition2", "true", "other-review"), graphEdge("condition2", "false", "no"), graphEdge("other-review", "complete", "yes"), graphEdge("other-review", "failed", "no"))
	start := AdvanceGraph(graph, "", freshGraphState(), nil)
	completion := completeGraphNode(start)
	completion.Verdict = "approve"
	result := AdvanceGraph(graph, start.Stage, start.State, completion)
	require.Equal(t, "other-review", result.Stage)
	require.Equal(t, start.Next.Stage, result.Next.Stage)
	require.NotEqual(t, start.Next.ID, result.Next.ID)
	require.Equal(t, "execution.2", result.State.VisitID)
	require.Nil(t, result.State.LastResult)
	require.Len(t, result.Edges, 3)
	for _, edge := range result.Edges {
		require.Equal(t, uint64(2), edge.Revision)
	}
	stale := AdvanceGraph(graph, result.Stage, result.State, completion)
	require.Equal(t, ticket.StatusPaused, stale.Status)
	require.Empty(t, stale.Edges)
	start.Next.Verdicts[0] = "changed"
	require.Equal(t, "approve", graph.Nodes[0].Verdicts[0])
}

func TestAdvanceGraphLoopAllowance(t *testing.T) {
	for _, max := range []int{0, 1, 3} {
		t.Run(fmt.Sprint(max), func(t *testing.T) {
			graph := executableGraph("agent")
			graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "repair", Type: "loop", Max: max})
			graph.Edges[0].To = "repair"
			graph.Edges = append(graph.Edges, graphEdge("repair", "repeat", "run"), graphEdge("repair", "exhausted", "yes"))
			current := AdvanceGraph(graph, "", freshGraphState(), nil)
			for repeats := 0; repeats <= max; repeats++ {
				require.NotNil(t, current.Next)
				require.Equal(t, uint64(repeats+1), current.State.Visit)
				before := current.State.Clone()
				next := AdvanceGraph(graph, current.Stage, current.State, completeGraphNode(current))
				require.Equal(t, before, current.State)
				require.Len(t, next.Edges, 2)
				if repeats < max {
					require.Equal(t, "repeat", next.Edges[1].Port)
					require.Equal(t, repeats+1, next.State.LoopCounts["repair"])
					require.Equal(t, repeats+1, next.Edges[1].LoopCount)
				} else {
					require.Equal(t, "exhausted", next.Edges[1].Port)
					require.Equal(t, max, next.State.LoopCounts["repair"])
					require.Equal(t, max, next.Edges[1].LoopCount)
					require.Equal(t, ticket.StatusDone, next.Status)
					require.Contains(t, next.Reason, "exhausted")
					require.Nil(t, next.Next)
				}
				// Reloading state does not replenish the allowance.
				var reloaded ticket.GraphState
				require.NoError(t, yaml.Unmarshal(graphBytes(t, next.State), &reloaded))
				next.State = &reloaded
				current = next
			}
			require.Len(t, current.State.Transitions, 2*(max+1))
		})
	}
}

func TestAdvanceGraphMultipleLoops(t *testing.T) {
	graph := &config.WorkflowGraph{Version: 2, Entry: "a", Nodes: []config.WorkflowNode{
		{ID: "a", Type: "agent", Stage: "shared"}, {ID: "b", Type: "agent", Stage: "shared"},
		{ID: "l1", Type: "loop", Max: 1}, {ID: "l2", Type: "loop", Max: 2}, {ID: "end", Type: "end", Status: "done"},
	}, Edges: []config.WorkflowEdge{
		graphEdge("a", "complete", "l1"), graphEdge("a", "failed", "end"),
		graphEdge("b", "complete", "l2"), graphEdge("b", "failed", "end"),
		graphEdge("l1", "repeat", "b"), graphEdge("l1", "exhausted", "l2"),
		graphEdge("l2", "repeat", "a"), graphEdge("l2", "exhausted", "end"),
	}}
	current := AdvanceGraph(graph, "", freshGraphState(), nil)
	for _, stage := range []string{"a", "b", "a", "a"} {
		require.Equal(t, stage, current.Stage)
		current = AdvanceGraph(graph, current.Stage, current.State, completeGraphNode(current))
	}
	require.Nil(t, current.Next)
	require.Equal(t, ticket.StatusDone, current.Status)
	require.Equal(t, map[string]int{"l1": 1, "l2": 2}, current.State.LoopCounts)
	require.Equal(t, uint64(4), current.State.Visit)
	require.Len(t, current.Edges, 3)
	require.Equal(t, "exhausted", current.Edges[1].Port)
	require.Equal(t, "exhausted", current.Edges[2].Port)
}

func TestAdvanceGraphEntryControlsAndEnds(t *testing.T) {
	for _, status := range []string{"done", "human_review", "paused", "awaiting_release"} {
		t.Run(status, func(t *testing.T) {
			graph := &config.WorkflowGraph{Version: 2, Entry: "loop", Nodes: []config.WorkflowNode{{ID: "loop", Type: "loop", Max: 0}, {ID: "end", Type: "end", Status: status}}, Edges: []config.WorkflowEdge{graphEdge("loop", "exhausted", "end")}}
			result := AdvanceGraph(graph, "", freshGraphState(), nil)
			require.Equal(t, ticket.Status(status), result.Status)
			require.Equal(t, "end", result.Stage)
			require.Nil(t, result.Next)
			require.Zero(t, result.State.Visit)
			require.Empty(t, result.State.VisitID)
			require.Len(t, result.Edges, 1)
		})
	}
}

func TestAdvanceGraphInvalidState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(**config.WorkflowGraph, *string, **ticket.GraphState, **GraphCompletion)
	}{
		{"nil graph", func(g **config.WorkflowGraph, _ *string, _ **ticket.GraphState, _ **GraphCompletion) { *g = nil }},
		{"graph version", func(g **config.WorkflowGraph, _ *string, _ **ticket.GraphState, _ **GraphCompletion) {
			(*g).Version = 99
		}},
		{"nil state", func(_ **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) { *s = nil }},
		{"missing execution", func(_ **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*s).ExecutionID = ""
		}},
		{"missing fingerprint", func(_ **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*s).DefinitionFingerprint = ""
		}},
		{"state version", func(_ **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*s).Version = 99
		}},
		{"revision overflow", func(_ **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*s).Revision = math.MaxUint64
		}},
		{"cursor missing", func(_ **config.WorkflowGraph, stage *string, _ **ticket.GraphState, _ **GraphCompletion) {
			*stage = "absent"
		}},
		{"cursor reset", func(_ **config.WorkflowGraph, stage *string, _ **ticket.GraphState, _ **GraphCompletion) { *stage = "" }},
		{"missing visit", func(_ **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*s).Visit = 0
			(*s).VisitID = ""
		}},
		{"visit mismatch", func(_ **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*s).VisitID = "execution.2"
		}},
		{"unknown loop", func(_ **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*s).LoopCounts = map[string]int{"missing": 1}
		}},
		{"nonloop counter", func(_ **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*s).LoopCounts = map[string]int{"run": 1}
		}},
		{"negative counter", func(g **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*g).Nodes = append((*g).Nodes, config.WorkflowNode{ID: "loop", Type: "loop", Max: 1})
			(*s).LoopCounts = map[string]int{"loop": -1}
		}},
		{"excess counter", func(g **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*g).Nodes = append((*g).Nodes, config.WorkflowNode{ID: "loop", Type: "loop", Max: 1})
			(*s).LoopCounts = map[string]int{"loop": 2}
		}},
		{"duplicate node", func(g **config.WorkflowGraph, _ *string, _ **ticket.GraphState, _ **GraphCompletion) {
			(*g).Nodes = append((*g).Nodes, (*g).Nodes[0])
		}},
		{"duplicate edge", func(g **config.WorkflowGraph, _ *string, _ **ticket.GraphState, _ **GraphCompletion) {
			(*g).Edges = append((*g).Edges, (*g).Edges[0])
		}},
		{"missing target", func(g **config.WorkflowGraph, _ *string, _ **ticket.GraphState, _ **GraphCompletion) {
			(*g).Edges[0].To = "missing"
		}},
		{"missing entry", func(g **config.WorkflowGraph, _ *string, _ **ticket.GraphState, _ **GraphCompletion) {
			(*g).Entry = "missing"
		}},
		{"missing port", func(g **config.WorkflowGraph, _ *string, _ **ticket.GraphState, _ **GraphCompletion) {
			(*g).Edges = (*g).Edges[1:]
		}},
		{"unknown kind", func(g **config.WorkflowGraph, _ *string, _ **ticket.GraphState, c **GraphCompletion) {
			(*g).Nodes[0].Type = "unknown"
			*c = nil
		}},
		{"completion on control", func(g **config.WorkflowGraph, _ *string, _ **ticket.GraphState, _ **GraphCompletion) {
			(*g).Nodes[0].Type = "loop"
		}},
		{"already completed", func(_ **config.WorkflowGraph, _ *string, s **ticket.GraphState, _ **GraphCompletion) {
			(*s).LastResult = persistedResultState().LastResult
			(*s).LastResult.Verdict = ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph := executableGraph("agent")
			start := AdvanceGraph(graph, "", freshGraphState(), nil)
			stage, state, completion := start.Stage, start.State, completeGraphNode(start)
			tc.change(&graph, &stage, &state, &completion)
			before := state.Clone()
			result := AdvanceGraph(graph, stage, state, completion)
			require.Equal(t, ticket.StatusPaused, result.Status)
			require.NotEmpty(t, result.Reason)
			require.Nil(t, result.Next)
			require.Empty(t, result.Edges)
			require.Equal(t, before, state)
		})
	}
}

func TestAdvanceGraphControlSafety(t *testing.T) {
	for _, tc := range []struct {
		name string
		node config.WorkflowNode
	}{
		{name: "entry condition without result", node: config.WorkflowNode{ID: "entry", Type: "condition", When: &config.WorkflowCondition{Field: "verdict", Equals: "approve"}}},
		{name: "negative allowance", node: config.WorkflowNode{ID: "entry", Type: "loop", Max: -1}},
		{name: "missing repeat edge", node: config.WorkflowNode{ID: "entry", Type: "loop", Max: 1}},
		{name: "missing exhausted edge", node: config.WorkflowNode{ID: "entry", Type: "loop", Max: 0}},
		{name: "unknown kind", node: config.WorkflowNode{ID: "entry", Type: "unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph := &config.WorkflowGraph{Version: 2, Entry: "entry", Nodes: []config.WorkflowNode{tc.node}}
			result := AdvanceGraph(graph, "", freshGraphState(), nil)
			require.Equal(t, ticket.StatusPaused, result.Status)
			require.NotEmpty(t, result.Reason)
			require.Nil(t, result.Next)
			require.Empty(t, result.Edges)
		})
	}
	for _, status := range []string{"", "todo", "open", "in_progress", "cancelled", "archived", "closed", "next", "bad-status"} {
		t.Run("end/"+status, func(t *testing.T) {
			graph := &config.WorkflowGraph{Version: 2, Entry: "end", Nodes: []config.WorkflowNode{{ID: "end", Type: "end", Status: status}}}
			result := AdvanceGraph(graph, "", freshGraphState(), nil)
			require.Equal(t, ticket.StatusPaused, result.Status)
			require.Equal(t, "invalid end status", result.Reason)
		})
	}
}

func TestAdvanceGraphMissingConditionEdge(t *testing.T) {
	graph := conditionGraph("verdict", "approve")
	graph.Edges = graph.Edges[:2]
	result := AdvanceGraph(graph, "condition", persistedResultState(), nil)
	require.Equal(t, ticket.StatusPaused, result.Status)
	require.Equal(t, "missing condition transition", result.Reason)
	require.Empty(t, result.Edges)
}

func TestAdvanceGraphVisitOverflow(t *testing.T) {
	graph := executableGraph("agent")
	graph.Edges[0].To = "run"
	state := persistedResultState()
	state.LastResult = nil
	state.Visit = math.MaxUint64
	state.VisitID = graphVisitID(state)
	completion := &GraphCompletion{NodeID: "run", VisitID: state.VisitID, InvocationID: "invocation", Outcome: "complete"}
	result := AdvanceGraph(graph, "run", state, completion)
	require.Equal(t, ticket.StatusPaused, result.Status)
	require.Equal(t, "graph visit overflow", result.Reason)
	require.Equal(t, uint64(math.MaxUint64), result.State.Visit)
	require.Nil(t, result.Next)
}

func declaredWaitGraph(mode string) *config.WorkflowGraph {
	node := config.WorkflowNode{ID: "wait", Type: "wait", Mode: mode}
	if mode == "deployment" {
		node.Environment = "production"
	}
	graph := &config.WorkflowGraph{Version: 2, Entry: "wait", Nodes: []config.WorkflowNode{
		node, {ID: "done", Type: "end", Status: "done"}, {ID: "expired", Type: "end", Status: "human_review"},
	}, Edges: []config.WorkflowEdge{graphEdge("wait", "released", "done")}}
	if ticket.IsPluginWaitKind(mode) {
		graph.Nodes[0].Timeout.Duration = time.Hour
		graph.Edges = []config.WorkflowEdge{graphEdge("wait", "pass", "done"), graphEdge("wait", "fail", "expired"), graphEdge("wait", "timeout", "expired")}
	}
	return graph
}

// The daemon supplies identity, timing and release evidence, not traversal.
func registerGraphWait(a GraphAdvance) *ticket.GraphState {
	s := a.State.Clone()
	s.Wait = &ticket.WorkflowWait{
		ID: "wait-id", Kind: a.Wait.Mode, Phase: "pending", ExecutionID: s.ExecutionID,
		NodeID: a.Stage, VisitID: s.VisitID, Environment: a.Wait.Environment,
		Receipt: &ticket.WorkflowReceipt{ID: "receipt"},
	}
	return s
}

func TestAdvanceGraphEntryWait(t *testing.T) {
	for _, mode := range []string{"human", "deployment", "ci/checks"} {
		t.Run(mode, func(t *testing.T) {
			graph, state := declaredWaitGraph(mode), freshGraphState()
			state.Version = 2
			before := state.Clone()
			graphBefore := graphBytes(t, graph)
			parked := AdvanceGraph(graph, "", state, nil)
			require.Equal(t, ticket.StatusPaused, parked.Status)
			require.Empty(t, parked.Reason)
			require.Equal(t, "wait", parked.Stage)
			require.Equal(t, &graph.Nodes[0], parked.Wait)
			require.Nil(t, parked.Next)
			require.Nil(t, parked.State.Wait)
			require.Nil(t, parked.State.LastResult)
			require.Zero(t, parked.State.Visit)
			require.Empty(t, parked.State.VisitID)
			require.Empty(t, parked.State.Transitions)
			require.Empty(t, parked.State.WaitHistory)
			require.Equal(t, uint64(1), parked.State.Revision)
			require.Equal(t, before, state)
			require.Equal(t, graphBefore, graphBytes(t, graph))

			registered := registerGraphWait(parked)
			registeredBefore := registered.Clone()
			blocked := AdvanceGraph(graph, parked.Stage, registered, nil)
			require.Equal(t, ticket.StatusPaused, blocked.Status)
			require.NotEmpty(t, blocked.Reason)
			require.Nil(t, blocked.Next)
			require.Nil(t, blocked.Wait)
			require.Empty(t, blocked.Edges)
			require.Equal(t, registered.Wait, blocked.State.Wait)

			port := graph.Edges[0].From.Port
			done := ReleaseGraphWait(graph, parked.Stage, registered, port)
			require.Equal(t, ticket.StatusDone, done.Status)
			require.Equal(t, "done", done.Stage)
			require.Nil(t, done.Next)
			require.Nil(t, done.Wait)
			require.Nil(t, done.State.Wait)
			require.Zero(t, done.State.Visit)
			require.Nil(t, done.State.LastResult)
			require.Equal(t, []ticket.WorkflowWait{*registered.Wait}, done.State.WaitHistory)
			require.Equal(t, uint64(2), done.State.Revision)
			require.Equal(t, []ticket.GraphTransition{{From: "wait", Port: port, To: "done", Revision: 2}}, done.Edges)
			require.Equal(t, done.Edges, done.State.Transitions)
			require.Equal(t, registeredBefore, registered)
			done.State.WaitHistory[0].Receipt.ID = "changed"
			require.Equal(t, "receipt", registered.Wait.Receipt.ID)
			parked.Wait.Environment = "changed"
			require.Equal(t, graphBefore, graphBytes(t, graph))
		})
	}
}

func TestReleaseGraphWaitRouting(t *testing.T) {
	for _, tc := range []struct {
		name, port, target string
		status             ticket.Status
	}{
		{"release", "released", "done", ticket.StatusDone},
		{"timeout", "timeout", "expired", ticket.StatusHumanReview},
		{"release through loop", "released", "loop", ticket.StatusDone},
		{"release to another wait", "released", "second", ticket.StatusPaused},
		{"release to executable", "released", "run", ticket.StatusTodo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph := declaredWaitGraph("human")
			graph.Nodes[0].Timeout = config.Duration{Duration: time.Hour}
			graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "loop", Type: "loop"}, config.WorkflowNode{ID: "second", Type: "wait", Mode: "human"}, config.WorkflowNode{ID: "run", Type: "agent"})
			graph.Edges[0].To = tc.target
			graph.Edges = append(graph.Edges, graphEdge("wait", "timeout", "expired"), graphEdge("loop", "exhausted", "done"), graphEdge("second", "released", "done"))
			state := freshGraphState()
			state.Version = 2
			parked := AdvanceGraph(graph, "", state, nil)
			require.NotNil(t, parked.Wait)
			result := ReleaseGraphWait(graph, parked.Stage, registerGraphWait(parked), tc.port)
			require.False(t, result.Rejected)
			require.Equal(t, tc.status, result.Status)
			if tc.target == "loop" {
				require.Equal(t, "loop loop exhausted", result.Reason)
			} else {
				require.Empty(t, result.Reason)
			}
			if tc.target == "run" {
				require.Equal(t, "run", result.Next.ID)
				require.Equal(t, uint64(1), result.State.Visit)
			} else {
				require.Nil(t, result.Next)
				require.Zero(t, result.State.Visit)
			}
			require.Len(t, result.State.WaitHistory, 1)
			require.Nil(t, result.State.Wait)
			require.Equal(t, tc.port, result.Edges[0].Port)
			if tc.target == "second" {
				require.Equal(t, "second", result.Wait.ID)
			} else {
				require.Nil(t, result.Wait)
			}
		})
	}
}

func TestAdvanceGraphWaitPreservesResult(t *testing.T) {
	for _, verdict := range []string{"approve", "changes"} {
		t.Run(verdict, func(t *testing.T) {
			graph := conditionGraph("verdict", "approve")
			graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "wait", Type: "wait", Mode: "human"})
			graph.Edges[0].To = "wait"
			graph.Edges = append(graph.Edges, graphEdge("wait", "released", "condition"))
			state := freshGraphState()
			state.Version = 2
			start := AdvanceGraph(graph, "", state, nil)
			completion := completeGraphNode(start)
			completion.Verdict = verdict
			parked := AdvanceGraph(graph, start.Stage, start.State, completion)
			require.Equal(t, ticket.StatusPaused, parked.Status)
			require.Equal(t, "wait", parked.Stage)
			require.Nil(t, parked.Next)
			require.NotNil(t, parked.Wait)
			require.Equal(t, start.State.VisitID, parked.State.VisitID)
			require.Equal(t, verdict, parked.State.LastResult.Verdict)
			require.Len(t, parked.Edges, 1)
			registered := registerGraphWait(parked)
			result := ReleaseGraphWait(graph, parked.Stage, registered, "released")
			require.Equal(t, registered.LastResult, result.State.LastResult)
			require.Equal(t, start.State.Visit, result.State.Visit)
			require.Len(t, result.Edges, 2)
			if verdict == "approve" {
				require.Equal(t, ticket.StatusDone, result.Status)
				require.Equal(t, "true", result.Edges[1].Port)
			} else {
				require.Equal(t, ticket.StatusPaused, result.Status)
				require.Equal(t, "false", result.Edges[1].Port)
			}
		})
	}
}

func TestReleaseGraphWaitInvalidState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*config.WorkflowGraph, *string, *ticket.GraphState, *string)
	}{
		{"missing wait", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) { s.Wait = nil }},
		{"missing wait ID", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) { s.Wait.ID = "" }},
		{"wrong execution", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) { s.Wait.ExecutionID = "old" }},
		{"wrong node", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) { s.Wait.NodeID = "other" }},
		{"wrong visit", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) {
			s.Wait.VisitID = "execution.1"
		}},
		{"wrong kind", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) { s.Wait.Kind = "timer" }},
		{"agent invocation", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) {
			s.Wait.InvocationID = "invocation"
		}},
		{"wrong environment", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) {
			s.Wait.Environment = "other"
		}},
		{"wrong cursor", func(_ *config.WorkflowGraph, stage *string, _ *ticket.GraphState, _ *string) { *stage = "done" }},
		{"empty cursor", func(_ *config.WorkflowGraph, stage *string, _ *ticket.GraphState, _ *string) { *stage = "" }},
		{"unknown cursor", func(_ *config.WorkflowGraph, stage *string, _ *ticket.GraphState, _ *string) { *stage = "unknown" }},
		{"legacy state", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) { s.Version = 1 }},
		{"unsupported state", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) { s.Version = 3 }},
		{"revision overflow", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) { s.Revision = math.MaxUint64 }},
		{"missing execution", func(_ *config.WorkflowGraph, _ *string, s *ticket.GraphState, _ *string) { s.ExecutionID = "" }},
		{"invalid port", func(_ *config.WorkflowGraph, _ *string, _ *ticket.GraphState, port *string) { *port = "complete" }},
		{"timeout disabled", func(_ *config.WorkflowGraph, _ *string, _ *ticket.GraphState, port *string) { *port = "timeout" }},
		{"missing release edge", func(g *config.WorkflowGraph, _ *string, _ *ticket.GraphState, _ *string) { g.Edges = nil }},
		{"missing timeout edge", func(g *config.WorkflowGraph, _ *string, _ *ticket.GraphState, _ *string) {
			g.Nodes[0].Timeout.Duration = time.Hour
		}},
		{"unexpected timeout edge", func(g *config.WorkflowGraph, _ *string, _ *ticket.GraphState, _ *string) {
			g.Edges = append(g.Edges, graphEdge("wait", "timeout", "expired"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph, state := declaredWaitGraph("human"), freshGraphState()
			state.Version = 2
			parked := AdvanceGraph(graph, "", state, nil)
			state, stage, port := registerGraphWait(parked), parked.Stage, "released"
			tc.change(graph, &stage, state, &port)
			before := state.Clone()
			result := ReleaseGraphWait(graph, stage, state, port)
			require.True(t, result.Rejected)
			require.Equal(t, ticket.StatusPaused, result.Status)
			require.NotEmpty(t, result.Reason)
			require.Nil(t, result.Next)
			require.Nil(t, result.Wait)
			require.Empty(t, result.Edges)
			require.Empty(t, result.State.WaitHistory)
			require.Equal(t, before.Wait, result.State.Wait)
			require.Equal(t, before, state)
		})
	}
}

func TestAdvanceGraphWaitSafety(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*config.WorkflowGraph, *ticket.GraphState)
	}{
		{"legacy state", func(_ *config.WorkflowGraph, s *ticket.GraphState) { s.Version = 1 }},
		{"unknown mode", func(g *config.WorkflowGraph, _ *ticket.GraphState) { g.Nodes[0].Mode = "timer" }},
		{"human environment", func(g *config.WorkflowGraph, _ *ticket.GraphState) { g.Nodes[0].Environment = "production" }},
		{"deployment environment missing", func(g *config.WorkflowGraph, _ *ticket.GraphState) { g.Nodes[0].Mode = "deployment" }},
		{"negative timeout", func(g *config.WorkflowGraph, _ *ticket.GraphState) { g.Nodes[0].Timeout.Duration = -time.Second }},
		{"missing release edge", func(g *config.WorkflowGraph, _ *ticket.GraphState) { g.Edges = nil }},
		{"missing timeout edge", func(g *config.WorkflowGraph, _ *ticket.GraphState) { g.Nodes[0].Timeout.Duration = time.Hour }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph, state := declaredWaitGraph("human"), freshGraphState()
			state.Version = 2
			tc.change(graph, state)
			result := AdvanceGraph(graph, "", state, nil)
			require.Equal(t, ticket.StatusPaused, result.Status)
			require.NotEmpty(t, result.Reason)
			require.Nil(t, result.Next)
			require.Nil(t, result.Wait)
			require.Empty(t, result.Edges)
			require.Zero(t, result.State.Visit)
		})
	}
	for _, kind := range []string{"agent", "check"} {
		for _, completion := range []bool{false, true} {
			t.Run(fmt.Sprintf("active wait cannot bypass/%s/completion=%t", kind, completion), func(t *testing.T) {
				graph, state := executableGraph(kind), freshGraphState()
				state.Version = 2
				start := AdvanceGraph(graph, "", state, nil)
				// Even malformed wait metadata must never permit normal pickup.
				start.State.Wait = &ticket.WorkflowWait{}
				var c *GraphCompletion
				if completion {
					c = completeGraphNode(start)
				}
				result := AdvanceGraph(graph, start.Stage, start.State, c)
				require.Equal(t, ticket.StatusPaused, result.Status)
				require.NotEmpty(t, result.Reason)
				require.Nil(t, result.Next)
				require.Empty(t, result.Edges)
				require.Nil(t, result.State.LastResult)
			})
		}
	}
}

func TestAdvanceGraphContinuation(t *testing.T) {
	for _, kind := range []string{"agent", "check"} {
		t.Run(kind, func(t *testing.T) {
			graph, state := executableGraph(kind), freshGraphState()
			graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "other", Type: kind})
			if kind == "agent" {
				graph.Nodes[0].Wake = &config.WorkflowWake{Max: 3}
			}
			graph.Edges[0].To = "other"
			state.Version = 2
			start := AdvanceGraph(graph, "", state, nil)
			start.State.Wake = &ticket.WakeContext{Reason: "ready", Count: 2, WaitID: "wait-id", Next: "Continue"}
			start.State.WakeCount = 2
			start.State.Continuation = true
			start.State.WaitHistory = []ticket.WorkflowWait{{ID: "previous-wait"}}
			before := start.State.Clone()
			resumed := AdvanceGraph(graph, start.Stage, start.State, nil)
			require.Equal(t, ticket.StatusTodo, resumed.Status)
			require.Equal(t, start.Next, resumed.Next)
			require.Equal(t, start.State.Visit, resumed.State.Visit)
			require.Equal(t, start.State.VisitID, resumed.State.VisitID)
			require.Equal(t, start.State.Wake, resumed.State.Wake)
			require.Equal(t, 2, resumed.State.WakeCount)
			require.True(t, resumed.State.Continuation)
			require.Equal(t, before, start.State)
			if kind == "agent" {
				resumed.Next.Wake.Max = 99
				require.Equal(t, 3, graph.Nodes[0].Wake.Max)
			}
			next := AdvanceGraph(graph, resumed.Stage, resumed.State, completeGraphNode(resumed))
			require.Equal(t, "other", next.Stage)
			require.NotNil(t, next.Next)
			require.Equal(t, start.State.Visit+1, next.State.Visit)
			require.Nil(t, next.State.Wake)
			require.Zero(t, next.State.WakeCount)
			require.False(t, next.State.Continuation)
			require.Equal(t, start.State.WaitHistory, next.State.WaitHistory)
		})
	}
}

func TestAdvanceGraphStateVersionCompatibility(t *testing.T) {
	for _, version := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			graph, state := executableGraph("agent"), freshGraphState()
			state.Version = version
			start := AdvanceGraph(graph, "", state, nil)
			want := max(version, 1)
			require.Equal(t, want, start.State.Version)
			require.Equal(t, ticket.StatusTodo, start.Status)
			result := AdvanceGraph(graph, start.Stage, start.State, completeGraphNode(start))
			require.Equal(t, want, result.State.Version)
			require.Equal(t, ticket.StatusDone, result.Status)
			require.Nil(t, result.State.Wait)
			require.Nil(t, result.State.Wake)
			require.Zero(t, result.State.WakeCount)
			require.False(t, result.State.Continuation)
			require.Empty(t, result.State.WaitHistory)
		})
	}
}

func TestAdvanceGraphRuntimeControlCycle(t *testing.T) {
	graph := &config.WorkflowGraph{Version: 2, Entry: "loop", Nodes: []config.WorkflowNode{{ID: "loop", Type: "loop", Max: 100}}, Edges: []config.WorkflowEdge{graphEdge("loop", "repeat", "loop"), graphEdge("loop", "exhausted", "loop")}}
	result := AdvanceGraph(graph, "", freshGraphState(), nil)
	require.Equal(t, ticket.StatusPaused, result.Status)
	require.Contains(t, result.Reason, "traversal limit")
	require.LessOrEqual(t, len(result.Edges), len(graph.Nodes)+1)
}

// reviewFixGraph has one fix pass between two reviews that request changes.
func reviewFixGraph() *config.WorkflowGraph {
	return &config.WorkflowGraph{Version: 2, Entry: "implement", Nodes: []config.WorkflowNode{
		{ID: "implement", Type: "agent", Stage: "code"},
		{ID: "test", Type: "check", Command: "true"},
		{ID: "review", Type: "agent", Stage: "review", Verdicts: []string{"approve", "changes"}},
		{ID: "approved", Type: "condition", When: &config.WorkflowCondition{Field: "verdict", Equals: "approve"}},
		{ID: "fix-budget", Type: "loop", Max: 1},
		{ID: "fix-review", Type: "agent", Stage: "fix"},
		{ID: "publish", Type: "action", Command: "true"},
		{ID: "gate", Type: "wait", Mode: "human"},
		{ID: "done", Type: "end", Status: "done"},
		{ID: "stop", Type: "end", Status: "paused"},
	}, Edges: []config.WorkflowEdge{
		graphEdge("implement", "complete", "test"), graphEdge("implement", "failed", "stop"),
		graphEdge("test", "pass", "review"), graphEdge("test", "fail", "stop"),
		graphEdge("review", "complete", "approved"), graphEdge("review", "failed", "stop"),
		graphEdge("approved", "true", "gate"), graphEdge("approved", "false", "fix-budget"),
		graphEdge("fix-budget", "repeat", "fix-review"), graphEdge("fix-budget", "exhausted", "stop"),
		graphEdge("fix-review", "complete", "review"), graphEdge("fix-review", "failed", "stop"),
		graphEdge("gate", "released", "publish"), graphEdge("publish", "published", "done"),
	}}
}

func TestStartGraphAt(t *testing.T) {
	for _, tc := range []struct {
		name, start, want string
		state             func(*ticket.GraphState)
		kind              string
		loops             map[string]int
	}{
		{name: "agent", start: "fix-review", want: "fix-review", kind: "next"},
		{name: "check", start: "test", want: "test", kind: "next"},
		{name: "action", start: "publish", want: "publish", kind: "next"},
		{name: "loop spends one repeat", start: "fix-budget", want: "fix-review", kind: "next", loops: map[string]int{"fix-budget": 1}},
		{name: "wait", start: "gate", want: "gate", kind: "wait"},
		{name: "end", start: "done", want: "end node done cannot start an execution"},
		{name: "condition", start: "approved", want: "condition node approved cannot start an execution"},
		{name: "unknown", start: "missing", want: "unknown graph start node"},
		{name: "visited state", start: "review", state: func(s *ticket.GraphState) { s.Visit, s.VisitID = 1, "execution.1" }, want: "existing execution evidence"},
		{name: "loop counts", start: "review", state: func(s *ticket.GraphState) { s.LoopCounts = map[string]int{"fix-budget": 1} }, want: "existing execution evidence"},
		{name: "live wait", start: "review", state: func(s *ticket.GraphState) { s.Wait = &ticket.WorkflowWait{ID: "w"} }, want: "existing execution evidence"},
		{name: "continuation", start: "review", state: func(s *ticket.GraphState) { s.Continuation = true }, want: "existing execution evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph, state := reviewFixGraph(), freshGraphState()
			state.Version = 2
			if tc.state != nil {
				tc.state(state)
			}
			before := state.Clone()
			got := StartGraphAt(graph, tc.start, state)
			require.Equal(t, before, state)
			require.Equal(t, "implement", graph.Entry)
			switch tc.kind {
			case "next":
				require.False(t, got.Rejected, got.Reason)
				require.Equal(t, tc.want, got.Stage)
				require.Equal(t, tc.want, got.Next.ID)
				require.Equal(t, uint64(1), got.State.Visit)
				require.Equal(t, "execution.1", got.State.VisitID)
				require.Equal(t, tc.loops, got.State.LoopCounts)
				require.Len(t, got.State.Transitions, len(tc.loops))
			case "wait":
				require.False(t, got.Rejected, got.Reason)
				require.Equal(t, tc.want, got.Wait.ID)
				require.Zero(t, got.State.Visit)
				require.Empty(t, got.State.Transitions)
			default:
				require.True(t, got.Rejected)
				require.Equal(t, ticket.StatusPaused, got.Status)
				require.Contains(t, got.Reason, tc.want)
				require.Nil(t, got.Next)
				require.Nil(t, got.Wait)
				require.Nil(t, got.Condition)
			}
		})
	}
}

func TestStartGraphAtAfterExhaustion(t *testing.T) {
	graph := reviewFixGraph()
	changes := func(a GraphAdvance) *GraphCompletion {
		c := completeGraphNode(a)
		if a.Stage == "review" {
			c.Verdict = "changes"
		}
		return c
	}
	current := AdvanceGraph(graph, "", freshGraphState(), nil)
	for _, stage := range []string{"implement", "test", "review", "fix-review", "review"} {
		require.Equal(t, stage, current.Stage)
		current = AdvanceGraph(graph, current.Stage, current.State, changes(current))
	}
	require.Equal(t, "stop", current.Stage)
	require.Equal(t, ticket.StatusPaused, current.Status)
	require.Contains(t, current.Reason, "fix-budget exhausted")

	state := &ticket.GraphState{Version: 1, ExecutionID: "second", DefinitionFingerprint: "definition"}
	state.RetainExecution(current.State)
	started := StartGraphAt(graph, "fix-review", state)
	require.False(t, started.Rejected, started.Reason)
	require.Equal(t, "fix-review", started.Stage)
	require.Equal(t, "second.1", started.State.VisitID)
	require.Empty(t, started.State.LoopCounts)
	require.Empty(t, started.State.Transitions)
	require.Nil(t, started.State.Handoff)
	require.Equal(t, current.State.Transitions, started.State.PreviousExecutions[0].Transitions)

	next := AdvanceGraph(graph, started.Stage, started.State, completeGraphNode(started))
	require.Equal(t, "review", next.Stage)
	require.Equal(t, []ticket.GraphTransition{{From: "fix-review", Port: "complete", To: "review", Revision: 2}}, next.State.Transitions)
	next = AdvanceGraph(graph, next.Stage, next.State, changes(next))
	require.Equal(t, "fix-review", next.Stage, "a fresh execution starts with the fix budget unused")
	require.Equal(t, map[string]int{"fix-budget": 1}, next.State.LoopCounts)
}
