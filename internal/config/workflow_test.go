package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const workflowConfig = `
agents:
  claude: {binary: claude}
stages:
  code: {prompt: implement}
  review: {prompt: review}
statuses: [waiting_external, researching]
pipelines:
  work:
    version: 2
    entry: implement
    nodes:
      - {id: implement, type: agent, stage: code, agent: claude}
      - {id: test, type: check, command: go test ./..., timeout: 1m}
      - {id: review, type: agent, stage: review, agent: claude, verdicts: [approve, changes]}
      - {id: approved, type: condition, when: {field: verdict, equals: approve}}
      - {id: revise, type: loop, max: 3}
      - {id: accept, type: end, status: human_review}
      - {id: stop, type: end, status: paused}
    edges:
      - {from: {node: implement, port: complete}, to: test}
      - {from: {node: implement, port: failed}, to: stop}
      - {from: {node: test, port: pass}, to: review}
      - {from: {node: test, port: fail}, to: revise}
      - {from: {node: review, port: complete}, to: approved}
      - {from: {node: review, port: failed}, to: stop}
      - {from: {node: approved, port: "true"}, to: accept}
      - {from: {node: approved, port: "false"}, to: revise}
      - {from: {node: revise, port: repeat}, to: implement}
      - {from: {node: revise, port: exhausted}, to: stop}
`

func TestWorkflowConfig(t *testing.T) {
	cfg, err := LoadReader(strings.NewReader(workflowConfig))
	require.NoError(t, err)
	definition := cfg.Pipelines["work"]
	require.True(t, definition.IsGraph())
	assert.Nil(t, definition.Legacy)
	graph := definition.Graph
	assert.Equal(t, 2, graph.Version)
	assert.Equal(t, "implement", graph.Entry)
	node, ok := graph.Node("test")
	require.True(t, ok)
	assert.Equal(t, time.Minute, node.Timeout.Duration)
	_, ok = graph.Node("missing")
	assert.False(t, ok)
	target, ok := graph.Target("revise", "repeat")
	require.True(t, ok)
	assert.Equal(t, "implement", target)
	_, ok = graph.Target("revise", "missing")
	assert.False(t, ok)
	_, ok = graph.Target("missing", "repeat")
	assert.False(t, ok)

	data, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	reloaded, err := LoadReader(strings.NewReader(string(data)))
	require.NoError(t, err)
	assert.Equal(t, definition, reloaded.Pipelines["work"])
	assert.NotContains(t, string(data), "legacy:")
	assert.NotContains(t, string(data), "graph:")
}

func TestWorkflowHandoffFingerprintEncoding(t *testing.T) {
	// Exact pre-handoff encoding for an agent (including other optional fields).
	const before = `{"ID":"repair","Type":"agent","Stage":"code","Agent":"claude","Verdicts":null,"Command":"","Timeout":{"Duration":0},"When":null,"Max":0,"Status":"","wake":{"max":1}}`
	node := WorkflowNode{ID: "repair", Type: "agent", Stage: "code", Agent: "claude", Wake: &WorkflowWake{Max: 1}}
	data, err := json.Marshal(node)
	require.NoError(t, err)
	require.Equal(t, before, string(data))
	node.Handoff = WorkflowHandoffPrevious
	data, err = json.Marshal(node)
	require.NoError(t, err)
	require.Contains(t, string(data), `"handoff":"previous"`)
	node.FinalOutcome = true
	data, err = json.Marshal(node)
	require.NoError(t, err)
	require.Contains(t, string(data), `"FinalOutcome":true`)
	require.ErrorContains(t, (&Config{}).validateWorkflowNode(nil, WorkflowNode{Type: "check", Handoff: WorkflowHandoffPrevious}), "not supported")
	require.ErrorContains(t, (&Config{}).validateWorkflowNode(nil, WorkflowNode{Type: "agent", Handoff: "all"}), "handoff must be previous")
}

func TestWorkflowGraphFingerprintEncoding(t *testing.T) {
	graph := WorkflowGraph{Version: 2, Entry: "end"}
	data, err := json.Marshal(graph)
	require.NoError(t, err)
	const original = `{"Version":2,"Entry":"end","Nodes":null,"Edges":null}`
	require.Equal(t, original, string(data))
	graph.TicketFields = map[string]string{}
	data, err = json.Marshal(graph)
	require.NoError(t, err)
	require.Equal(t, original, string(data))
	graph.SummaryPrompt = "List the changes."
	data, err = json.Marshal(graph)
	require.NoError(t, err)
	require.Contains(t, string(data), `"SummaryPrompt":"List the changes."`)
}

func TestWorkflowCompletionFingerprintEncoding(t *testing.T) {
	// The exact JSON fed into the fingerprint for an existing report-based node.
	const before = `{"ID":"work","Type":"agent","Stage":"code","Agent":"claude","Verdicts":null,"Command":"","Timeout":{"Duration":0},"When":null,"Max":0,"Status":""}`
	node := WorkflowNode{ID: "work", Type: "agent", Stage: "code", Agent: "claude"}
	data, err := json.Marshal(node)
	require.NoError(t, err)
	require.Equal(t, before, string(data))

	node.Completion = WorkflowCompletionExitCode
	data, err = json.Marshal(node)
	require.NoError(t, err)
	require.Equal(t, strings.TrimSuffix(before, "}")+`,"completion":"exit_code"}`, string(data))
}

func TestWorkflowCompletionRoundTrip(t *testing.T) {
	input := strings.NewReplacer(
		"id: implement, type: agent,", "id: implement, type: agent, completion: exit_code,",
		"      - {from: {node: implement, port: failed}, to: stop}\n", "",
		"      - {from: {node: test, port: fail}, to: revise}\n", "",
	).Replace(workflowConfig)
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	graph := cfg.Pipelines["work"].Graph
	implement, _ := graph.Node("implement")
	require.Equal(t, WorkflowCompletionExitCode, implement.Completion)
	review, _ := graph.Node("review")
	require.Empty(t, review.Completion)
	_, ok := graph.Target("implement", "failed")
	require.False(t, ok)
	_, ok = graph.Target("test", "fail")
	require.False(t, ok)
	data, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	reloaded, err := LoadReader(strings.NewReader(string(data)))
	require.NoError(t, err)
	require.Equal(t, graph, reloaded.Pipelines["work"].Graph)
}

func TestWorkflowCompletionInMemoryValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		node WorkflowNode
		want string
	}{
		{"non-agent", WorkflowNode{Type: "check", Completion: WorkflowCompletionExitCode}, "field completion is not supported"},
		{"unknown mode", WorkflowNode{Type: "agent", Completion: "report"}, "completion must be exit_code"},
		{"verdicts", WorkflowNode{Type: "agent", Completion: WorkflowCompletionExitCode, Verdicts: []string{"approve"}}, "cannot be combined with verdicts or wake"},
		{"wake", WorkflowNode{Type: "agent", Completion: WorkflowCompletionExitCode, Wake: &WorkflowWake{Max: 1}}, "cannot be combined with verdicts or wake"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorContains(t, (&Config{}).validateWorkflowNode(nil, tc.node), tc.want)
		})
	}
}

func TestWorkflowConditionFingerprintEncoding(t *testing.T) {
	const before = `{"ID":"check-code","Type":"condition","Stage":"","Agent":"","Verdicts":null,"Command":"","Timeout":{"Duration":0},"When":{"Field":"exit_code","Equals":0},"Max":0,"Status":""}`
	node := WorkflowNode{ID: "check-code", Type: "condition", When: &WorkflowCondition{Field: "exit_code", Equals: 0}}
	data, err := json.Marshal(node)
	require.NoError(t, err)
	require.Equal(t, before, string(data))
}

func TestWorkflowValidation(t *testing.T) {
	for _, tc := range []struct {
		name, old, replacement, want string
	}{
		{"version", "version: 2", "version: 1", "unsupported workflow version"},
		{"missing version", "version: 2", "", "unsupported workflow version"},
		{"entry", "entry: implement", "entry: missing", "unknown node"},
		{"duplicate nodes list", "entry: implement", "entry: implement\n    nodes: []", "duplicate field"},
		{"graph summary prompt", "version: 2", "version: 2\n    summary_prompt: Write three bullets.", ""},
		{"graph summary prompt template", "version: 2", "version: 2\n    summary_prompt: '{{ .Ticket.Title }}'", "summary_prompt is plain text"},
		{"oversized graph summary prompt", "version: 2", "version: 2\n    summary_prompt: " + strings.Repeat("é", 2049), "summary_prompt must not exceed 4 KiB"},
		{"unknown graph field", "version: 2", "version: 2\n    surprise: true", `line 11, column 5: field "surprise"`},
		{"unknown node field", "id: implement, type: agent", "id: implement, type: agent, surprise: true", `line 13, column 38: field "surprise"`},
		{"typo in node type key", "id: implement, type: agent", "id: implement, tpye: agent", `line 13, column 25: field "tpye"`},
		{"unknown condition field", "field: verdict, equals: approve", "field: verdict, equals: approve, surprise: true", `line 16, column 81: field "surprise"`},
		{"unknown wake field", "type: agent, stage: code", "type: agent, wake: {max: 2, surprise: true}, stage: code", `line 13, column 53: field "surprise"`},
		{"unknown edge field", "to: test}", "to: test, surprise: true}", `line 21, column 61: field "surprise"`},
		{"empty edge field", "to: test}", "to: test, '': true}", `line 21, column 61: field ""`},
		{"unknown port field", "node: implement, port: complete", "node: implement, port: complete, surprise: true", `line 21, column 50: field "surprise"`},
		{"null-tagged graph", "  work:\n    version", "  work: !!null\n    version", `line 9, column 9: a mapping cannot use the null tag`},
		{"null-tagged node", "{id: stop, type: end, status: paused}", "!!null {id: stop, type: end, status: paused, stauts: done}", `line 19, column 9: a mapping cannot use the null tag`},
		{"null-tagged edge", "{from: {node: implement, port: complete}, to: test}", "!!null {from: {node: implement, port: complete}, to: test, too: review}", `line 21, column 9: a mapping cannot use the null tag`},
		{"null-tagged port", "{node: implement, port: complete}", "!!null {node: implement, port: complete, prot: failed}", `line 21, column 16: a mapping cannot use the null tag`},
		{"agent command even empty", "type: agent, stage: code", "type: agent, command: '', stage: code", "not supported"},
		{"review final outcome", "stage: review, agent:", "stage: review, final_outcome: true, agent:", ""},
		{"nonterminal agent final outcome", "stage: code, agent:", "stage: code, final_outcome: true, agent:", "final_outcome requires a path"},
		{"check final outcome", "type: check, command:", "type: check, final_outcome: false, command:", `field "final_outcome" is not supported`},
		{"agent previous handoff", "type: agent, stage: code", "type: agent, handoff: previous, stage: code", ""},
		{"agent unknown handoff", "type: agent, stage: code", "type: agent, handoff: all, stage: code", "handoff must be previous"},
		{"agent empty handoff", "type: agent, stage: code", "type: agent, handoff: '', stage: code", "handoff must be previous"},
		{"agent null handoff", "type: agent, stage: code", "type: agent, handoff: null, stage: code", "handoff must be previous"},
		{"check handoff", "type: check, command:", "type: check, handoff: previous, command:", "not supported"},
		{"check completion", "type: check, command:", "type: check, completion: exit_code, command:", `field "completion" is not supported`},
		{"agent unknown completion", "type: agent, stage: code", "type: agent, completion: report, stage: code", "completion must be exit_code"},
		{"agent empty completion", "type: agent, stage: code", "type: agent, completion: '', stage: code", "completion must be exit_code"},
		{"agent null completion", "type: agent, stage: code", "type: agent, completion: null, stage: code", "completion must be exit_code"},
		{"exit code and verdicts", "type: agent, stage: review", "type: agent, completion: exit_code, stage: review", "cannot be combined with verdicts or wake"},
		{"exit code and empty verdicts", "type: agent, stage: code", "type: agent, completion: exit_code, verdicts: [], stage: code", "cannot be combined with verdicts or wake"},
		{"exit code and wake", "type: agent, stage: code", "type: agent, completion: exit_code, wake: {max: 1}, stage: code", "cannot be combined with verdicts or wake"},
		{"exit code and null wake", "type: agent, stage: code", "type: agent, completion: exit_code, wake: null, stage: code", "cannot be combined with verdicts or wake"},
		{"check agent even empty", "type: check, command:", "type: check, agent: '', command:", "not supported"},
		{"condition max even zero", "type: condition, when:", "type: condition, max: 0, when:", "not supported"},
		{"loop verdicts even empty", "type: loop, max: 3", "type: loop, verdicts: [], max: 3", "not supported"},
		{"end timeout even zero", "type: end, status: paused", "type: end, timeout: 0s, status: paused", "not supported"},
		{"duplicate graph field", "version: 2", "version: 2\n    version: 2", "duplicate field"},
		{"duplicate node field", "id: implement, type:", "id: implement, id: implement, type:", "duplicate field"},
		{"duplicate condition field", "field: verdict, equals: approve", "field: verdict, equals: approve, equals: changes", "duplicate field"},
		{"duplicate edge field", "to: test}", "to: test, to: review}", "duplicate field"},
		{"duplicate port field", "node: implement, port: complete", "node: implement, port: complete, port: failed", "duplicate field"},
		{"unknown kind", "type: loop", "type: fork", "unknown type"},
		{"unknown stage", "stage: code", "stage: unknown", "unknown stage"},
		{"unknown agent", "agent: claude", "agent: unknown", "unknown agent"},
		{"duplicate verdict", "[approve, changes]", "[approve, approve]", "duplicate verdict"},
		{"empty verdict", "[approve, changes]", "[approve, '']", "empty or duplicate verdict"},
		{"NUL verdict", "[approve, changes]", `["approve\0", changes]`, "contains NUL"},
		{"NUL in later verdict", "[approve, changes]", `[approve, "changes\0"]`, "contains NUL"},
		{"verdict with spaces", "[approve, changes]", "[approve, 'needs changes']", ""},
		{"unicode verdict", "[approve, changes]", "[approve, '変更が必要']", ""},
		{"empty command", "command: go test ./...", "command: ' '", "command is required"},
		{"missing timeout", ", timeout: 1m", "", "timeout must be positive"},
		{"negative timeout", "timeout: 1m", "timeout: -1s", "timeout must be positive"},
		{"bad timeout", "timeout: 1m", "timeout: tomorrow", "invalid duration"},
		{"unknown condition", "field: verdict", "field: summary", "unknown condition field"},
		{"missing operator", ", equals: approve", "", `node "approved": when must set exactly one`},
		{"null equals", "equals: approve", "equals: null", "when must set exactly one"},
		{"null in", "equals: approve", "in: null", "when must set exactly one"},
		{"null in with equals", "equals: approve", "equals: approve, in: null", ""},
		{"NUL in equals", "equals: approve", `equals: "approve\0"`, "contains NUL"},
		{"undeclared equals", "equals: approve", "equals: aprove", `node "approved": no reaching agent declares verdict "aprove"`},
		{"undeclared not_equals", "equals: approve", "not_equals: aprove", `node "approved": no reaching agent declares verdict "aprove"`},
		{"undeclared in member", "equals: approve", "in: [approve, aprove]", `node "approved": no reaching agent declares verdict "aprove"`},
		{"agent without verdicts", ", verdicts: [approve, changes]", "", `node "approved": verdict requires a successful agent with declared verdicts`},
		{"verdict after failed agent", "node: review, port: failed}, to: stop", "node: review, port: failed}, to: approved", `port "failed"`},
		{"mixed check and agent", "node: test, port: fail}, to: revise", "node: test, port: fail}, to: approved", `reached from check "test"`},
		{"equals with in", "field: verdict, equals: approve", "field: exit_code, equals: 0, in: [1]", `node "approved": when must set exactly one`},
		{"equals with not_equals", "equals: approve", "equals: approve, not_equals: changes", "when must set exactly one"},
		{"not_equals with in", "equals: approve", "not_equals: approve, in: [changes]", "when must set exactly one"},
		{"empty in", "equals: approve", "in: []", "in must not be empty"},
		{"duplicate in", "equals: approve", `in: ["ready\nretry", "ready\nretry"]`, `verdict in contains duplicate value "ready\nretry"`},
		{"duplicate exit code in", "field: verdict, equals: approve", `field: exit_code, in: [8, 010]`, "exit_code in contains duplicate value 8"},
		{"typed exit code in", "field: verdict, equals: approve", `field: exit_code, in: [1, "2"]`, "exit_code in must contain integers"},
		{"null in member", "equals: approve", "in: [approve, null]", "verdict in must contain nonblank strings"},
		{"blank verdict in", "equals: approve", "in: [approve, ' ']", "verdict in must contain nonblank strings"},
		{"NUL verdict in", "equals: approve", `in: ["approve\0"]`, "contains NUL"},
		{"NUL verdict not_equals", "equals: approve", `not_equals: "approve\0"`, "contains NUL"},
		{"typed verdict not_equals", "equals: approve", "not_equals: 0", "verdict not_equals must be a nonblank string"},
		{"valid verdict not_equals", "equals: approve", "not_equals: approve", ""},
		{"exit code after agent", "field: verdict, equals: approve", "field: exit_code, in: [0, 2]", `exit_code requires a check, reached from agent "review"`},
		{"out-of-range equals", "field: verdict, equals: approve", "field: exit_code, equals: 300", "outside 0..255"},
		{"out-of-range not_equals", "field: verdict, equals: approve", "field: exit_code, not_equals: -1", "outside 0..255"},
		{"out-of-range in member", "field: verdict, equals: approve", "field: exit_code, in: [0, 256]", "outside 0..255"},
		{"typed verdict", "equals: approve", "equals: true", "verdict equals"},
		{"typed exit code", "field: verdict, equals: approve", "field: exit_code, equals: '0'", "exit_code equals"},
		{"float exit code", "field: verdict, equals: approve", "field: exit_code, equals: 0.0", "exit_code equals"},
		{"missing max", ", max: 3", "", "max must be positive"},
		{"negative max", "max: 3", "max: -1", "max must be positive"},
		{"zero max", "max: 3", "max: 0", "max must be positive"},
		{"unsafe ID", "implement", "UpperCase", "invalid or reserved"},
		{"path ID", "implement", "../code", "invalid or reserved"},
		{"unicode ID", "implement", "café", "invalid or reserved"},
		{"reserved default", "implement", "default", "invalid or reserved"},
		{"reserved annotation", "implement", "annotation", "invalid or reserved"},
		{"reserved rework", "implement", "rework", "invalid or reserved"},
		{"reserved suffix", "implement", "code-annotation", "invalid or reserved"},
		{"duplicate ID", "id: test", "id: implement", "duplicate workflow node ID"},
		{"missing source", "node: test, port: pass", "node: missing, port: pass", "edge source"},
		{"missing target", "to: test}", "to: missing}", "edge target"},
		{"unknown port", "port: complete", "port: success", "unknown port"},
		{"agent blocked port", "    edges:", "    edges:\n      - {from: {node: implement, port: blocked}, to: review}", ""},
		{"agent complete required", "node: implement, port: complete", "node: implement, port: blocked", `port "complete": missing destination`},
		{"agent failed optional even with blocked edge", "node: implement, port: failed", "node: implement, port: blocked", ""},
		{"condition false required", `      - {from: {node: approved, port: "false"}, to: revise}`, "", `port "false": missing destination`},
		{"loop exhausted required", "      - {from: {node: revise, port: exhausted}, to: stop}", "", `port "exhausted": missing destination`},
		{"agent blocked edge is unique", "node: implement, port: failed}, to: stop}", "node: implement, port: blocked}, to: stop}\n      - {from: {node: implement, port: blocked}, to: review}", `port "blocked": duplicate edge`},
		{"blocked on check", "node: test, port: pass", "node: test, port: blocked", `unknown port "blocked"`},
		{"blocked on condition", `node: approved, port: "true"`, "node: approved, port: blocked", `unknown port "blocked"`},
		{"blocked on loop", "node: revise, port: repeat", "node: revise, port: blocked", `unknown port "blocked"`},
		{"end port", "node: test, port: pass", "node: accept, port: pass", "unknown port"},
		{"missing port", "      - {from: {node: test, port: pass}, to: review}\n", "", "missing destination"},
		{"duplicate edge", "      - {from: {node: test, port: pass}, to: review}", "      - {from: {node: test, port: pass}, to: review}\n      - {from: {node: test, port: pass}, to: review}", "duplicate edge"},
		{"conflicting edge", "      - {from: {node: test, port: pass}, to: review}", "      - {from: {node: test, port: pass}, to: review}\n      - {from: {node: test, port: pass}, to: stop}", "duplicate edge"},
		{"unreachable", "    edges:", "      - {id: unused, type: end, status: done}\n    edges:", "unreachable node"},
		{"disconnected executable nodes", "port: complete}, to: test", "port: complete}, to: implement", "unreachable node"},
		{"cycle bypassing loop", "port: failed}, to: stop", "port: failed}, to: implement", "cycle bypasses loop.repeat"},
		{"control cycle", "port: repeat}, to: implement", "port: repeat}, to: approved", "control-only workflow cycle"},
		{"unknown end status", "status: paused", "status: missing", "invalid end status"},
		{"todo end status", "status: paused", "status: todo", "invalid end status"},
		{"open end status", "status: paused", "status: open", "invalid end status"},
		{"running end status", "status: paused", "status: in_progress", "invalid end status"},
		{"closed end status", "status: paused", "status: closed", "invalid end status"},
		{"archived end status", "status: paused", "status: archived", "invalid end status"},
		{"graph merge", "version: 2", "version: 2\n    <<: {entry: implement}", "merge keys"},
		{"node merge", "id: implement, type: agent", "id: implement, <<: {type: agent}", "merge keys"},
		{"unused anchor", "entry: implement", "entry: &start implement", ""},
		{"numeric exit code after agent", "field: verdict, equals: approve", "field: exit_code, equals: 0", "exit_code requires a check"},
		{"custom parked status", "status: paused", "status: waiting_external", ""},
		{"done status", "status: paused", "status: done", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Contains(t, workflowConfig, tc.old)
			input := strings.ReplaceAll(workflowConfig, tc.old, tc.replacement)
			_, err := LoadReader(strings.NewReader(input))
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestWorkflowYAMLCollectsFieldErrors(t *testing.T) {
	input := strings.Replace(workflowConfig, "to: test}", "to: test, extra: true, another: 3}", 1)
	input += "top_level_extra: true\nanother_top_level_extra: true\n"
	_, err := LoadReader(strings.NewReader(input))
	var typeErr *yaml.TypeError
	require.ErrorAs(t, err, &typeErr)
	require.Len(t, typeErr.Errors, 4)
	for _, field := range []string{`field "extra"`, `field "another"`, "field top_level_extra", "field another_top_level_extra"} {
		assert.ErrorContains(t, err, field)
	}
}

func TestWorkflowConditionPaths(t *testing.T) {
	afterLoop := func(g *WorkflowGraph, reviewFalse string, allowance int) {
		g.Edges[0].To = "revise"
		g.Edges[7].To = reviewFalse
		g.Edges[8].To = "test"
		g.Edges[9].To = "after-revise"
		g.Nodes[4].Max = allowance
		g.Nodes = append(g.Nodes, WorkflowNode{ID: "after-revise", Type: "condition", When: &WorkflowCondition{Field: "exit_code", Equals: 1}})
		g.Edges = append(g.Edges,
			WorkflowEdge{From: WorkflowPort{Node: "after-revise", Port: "true"}, To: "accept"},
			WorkflowEdge{From: WorkflowPort{Node: "after-revise", Port: "false"}, To: "stop"},
		)
	}
	for _, tc := range []struct {
		name   string
		change func(*WorkflowGraph)
		want   string
	}{
		{"when at entry", func(g *WorkflowGraph) { g.Entry = "approved" }, `node "approved": condition requires an executable node before it`},
		{"when after entry wait", func(g *WorkflowGraph) {
			g.Entry = "pause"
			g.Nodes = append(g.Nodes, WorkflowNode{ID: "pause", Type: "wait", Mode: "human"})
			g.Edges = append(g.Edges, WorkflowEdge{From: WorkflowPort{Node: "pause", Port: "released"}, To: "approved"})
		}, `node "approved": condition requires an executable node before it`},
		{"valid check codes", func(g *WorkflowGraph) {
			g.Edges[2].To = "approved" // test.pass
			g.Edges[4].To = "accept"   // review.complete
			g.Edges[6].To = "review"   // approved.true
			g.Nodes[3].When = &WorkflowCondition{Field: "exit_code", In: []any{0, 255}}
		}, ""},
		{"valid verdicts from two agents", func(g *WorkflowGraph) {
			g.Nodes = append(g.Nodes, WorkflowNode{ID: "other-review", Type: "agent", Stage: "review", Agent: "claude", Verdicts: []string{"skip"}})
			g.Edges[5].To = "other-review" // review.failed
			g.Edges = append(g.Edges,
				WorkflowEdge{From: WorkflowPort{Node: "other-review", Port: "complete"}, To: "approved"},
				WorkflowEdge{From: WorkflowPort{Node: "other-review", Port: "failed"}, To: "stop"},
			)
			g.Nodes[3].When = &WorkflowCondition{Field: "verdict", In: []any{"approve", "skip"}}
		}, ""},
		{"first loop visit does not exhaust", func(g *WorkflowGraph) { afterLoop(g, "stop", 1) }, ""},
		{"large loop allowance", func(g *WorkflowGraph) { afterLoop(g, "stop", 1_000_000_000) }, ""},
		{"agent can reach an exhausted loop", func(g *WorkflowGraph) { afterLoop(g, "revise", 1) }, `node "after-revise": exit_code requires a check, reached from agent "review"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(workflowConfig))
			require.NoError(t, err)
			tc.change(cfg.Pipelines["work"].Graph)
			data, err := yaml.Marshal(cfg)
			require.NoError(t, err)
			_, err = LoadReader(strings.NewReader(string(data)))
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestWorkflowAliases(t *testing.T) {
	for _, input := range []string{
		strings.ReplaceAll(strings.Replace(workflowConfig, "entry: implement", "entry: &start implement", 1), "node: implement", "node: *start"),
		strings.Replace(workflowConfig, "  work:", "  work: &work", 1) + "  alias: *work\n",
		strings.Replace(workflowConfig, "    version: 2", "    version: &version 2", 1) + "  alias: {version: *version, entry: stop, nodes: [], edges: []}\n",
	} {
		_, err := LoadReader(strings.NewReader(input))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "alias")
	}
}

func TestWorkflowCustomActiveEndStatus(t *testing.T) {
	input := strings.ReplaceAll(workflowConfig, "status: paused", "status: researching") + `
  legacy:
    - {stage: code, agent: claude, running_status: researching, on_success: done, on_failure: pause}
`
	_, err := LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "not a parked status")
}

func TestWorkflowEndOnly(t *testing.T) {
	cfg, err := LoadReader(strings.NewReader("agents: {claude: {binary: claude}}\npipelines: {work: {version: 2, entry: stop, nodes: [{id: stop, type: end, status: done}], edges: []}}"))
	require.NoError(t, err)
	assert.True(t, cfg.Pipelines["work"].IsGraph())
}

func TestPipelineResolve(t *testing.T) {
	input := strings.Replace(workflowConfig, "stage: review, agent:", "stage: review, final_outcome: true, agent:", 1)
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	legacy := PipelineDefinition{Legacy: Pipeline{{Stage: "code", Agent: "claude", FinalOutcome: true}}}
	for _, tc := range []struct {
		name       string
		definition PipelineDefinition
		id         string
		override   string
		want       ResolvedNode
	}{
		{"legacy", legacy, "code", "", ResolvedNode{ID: "code", Kind: "agent", Template: "code", Agent: "claude", FinalOutcome: true}},
		{"legacy override", legacy, "code", "pi", ResolvedNode{ID: "code", Kind: "agent", Template: "code", Agent: "pi", FinalOutcome: true}},
		{"graph agent", cfg.Pipelines["work"], "implement", "", ResolvedNode{ID: "implement", Kind: "agent", Template: "code", Agent: "claude"}},
		{"graph agent override", cfg.Pipelines["work"], "review", "pi", ResolvedNode{ID: "review", Kind: "agent", Template: "review", Agent: "pi", FinalOutcome: true}},
		{"check ignores override", cfg.Pipelines["work"], "test", "pi", ResolvedNode{ID: "test", Kind: "check"}},
		{"condition ignores override", cfg.Pipelines["work"], "approved", "pi", ResolvedNode{ID: "approved", Kind: "condition"}},
		{"loop ignores override", cfg.Pipelines["work"], "revise", "pi", ResolvedNode{ID: "revise", Kind: "loop"}},
		{"end ignores override", cfg.Pipelines["work"], "accept", "pi", ResolvedNode{ID: "accept", Kind: "end"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolved, err := tc.definition.Resolve(tc.id, tc.override)
			require.NoError(t, err)
			assert.Equal(t, tc.want, resolved)
		})
	}
	for _, definition := range []PipelineDefinition{legacy, cfg.Pipelines["work"]} {
		_, err := definition.Resolve("missing", "pi")
		require.Error(t, err)
	}
}

func TestLegacyPipelineUnionRoundTrip(t *testing.T) {
	for _, fixture := range []string{"testdata/valid.yaml", "testdata/minimal.yaml"} {
		t.Run(fixture, func(t *testing.T) {
			cfg, err := Load(fixture)
			require.NoError(t, err)
			for _, definition := range cfg.Pipelines {
				assert.False(t, definition.IsGraph())
				list, err := yaml.Marshal(definition.Legacy)
				require.NoError(t, err)
				union, err := yaml.Marshal(definition)
				require.NoError(t, err)
				assert.Equal(t, string(list), string(union))
			}
			data, err := yaml.Marshal(cfg)
			require.NoError(t, err)
			reloaded, err := LoadReader(strings.NewReader(string(data)))
			require.NoError(t, err)
			assert.Equal(t, cfg.Pipelines, reloaded.Pipelines)
		})
	}
}

func TestWorkflowDefinitionValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{"empty graph", func(c *Config) { c.Pipelines["work"].Graph.Nodes = nil }, "at least one node"},
		{"empty ID", func(c *Config) { c.Pipelines["work"].Graph.Nodes[0].ID = "" }, "invalid or reserved"},
		{"missing entry", func(c *Config) { c.Pipelines["work"].Graph.Entry = "" }, "unknown node"},
		{"in-memory wrong kind field", func(c *Config) { c.Pipelines["work"].Graph.Nodes[1].Agent = "claude" }, "not supported"},
		{"mixed representations", func(c *Config) {
			p := c.Pipelines["work"]
			p.Legacy = Pipeline{}
			c.Pipelines["work"] = p
		}, "both legacy stages and a graph"},
		{"repeated template", func(c *Config) { c.Pipelines["work"].Graph.Nodes[2].Stage = "code" }, ""},
		{"final outcome can end directly without a verdict", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[0].FinalOutcome = true
			g.Edges[0].To, g.Edges[1].To = "accept", "test"
		}, ""},
		{"final outcome is reachable through a predecessor's blocked edge", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome = true
			g.Edges[2].To = "accept"
			g.Edges = append(g.Edges, WorkflowEdge{From: WorkflowPort{Node: "implement", Port: "blocked"}, To: "review"})
		}, ""},
		{"final outcome cannot use its own blocked edge", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[0].FinalOutcome = true
			g.Edges = append(g.Edges, WorkflowEdge{From: WorkflowPort{Node: "implement", Port: "blocked"}, To: "accept"})
		}, "final_outcome requires a path"},
		{"final outcome cannot take the false branch with the only declared verdict", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome, g.Nodes[2].Verdicts = true, []string{"approve"}
			g.Edges[6].To, g.Edges[7].To = g.Edges[7].To, g.Edges[6].To
		}, "final_outcome requires a path"},
		{"final outcome can take the false branch with another declared verdict", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome = true
			g.Edges[6].To, g.Edges[7].To = g.Edges[7].To, g.Edges[6].To
		}, ""},
		{"final outcome honors not_equals", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome, g.Nodes[2].Verdicts = true, []string{"approve"}
			g.Nodes[3].When = &WorkflowCondition{Field: "verdict", NotEquals: "approve"}
		}, "final_outcome requires a path"},
		{"final outcome honors in", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome = true
			g.Nodes[3].When = &WorkflowCondition{Field: "verdict", In: []any{"changes"}}
		}, ""},
		{"final outcome uses the same verdict for successive conditions", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome = true
			g.Nodes = append(g.Nodes, WorkflowNode{ID: "changed", Type: "condition", When: &WorkflowCondition{Field: "verdict", In: []any{"changes"}}})
			g.Edges[6].To = "changed"
			g.Edges = append(g.Edges,
				WorkflowEdge{From: WorkflowPort{Node: "changed", Port: "true"}, To: "accept"},
				WorkflowEdge{From: WorkflowPort{Node: "changed", Port: "false"}, To: "stop"})
		}, "final_outcome requires a path"},
		{"final outcome cannot use an agent exit code", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome = true
			g.Nodes[3].When = &WorkflowCondition{Field: "exit_code", Equals: 0}
		}, "final_outcome requires a path"},
		{"final outcome cannot compare an absent verdict", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome, g.Nodes[2].Verdicts = true, nil
		}, "final_outcome requires a path"},
		{"final outcome cannot use a verdict that exceeds the result limit", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome = true
			g.Nodes[2].Verdicts[0] = strings.Repeat("a", 32*1024)
			g.Nodes[3].When.Equals = g.Nodes[2].Verdicts[0]
		}, "final_outcome requires a path"},
		{"final outcome can take a loop repeat edge", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome, g.Nodes[2].Verdicts = true, []string{"approve"}
			g.Nodes[3].When = &WorkflowCondition{Field: "verdict", NotEquals: "approve"}
			g.Edges[8].To = "accept"
		}, ""},
		{"final outcome can take a loop exhausted edge after repeats", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome, g.Nodes[2].Verdicts = true, []string{"approve"}
			g.Nodes[3].When = &WorkflowCondition{Field: "verdict", NotEquals: "approve"}
			g.Edges[9].To = "accept"
		}, ""},
		{"final outcome cannot take an exhausted edge on a one-way loop", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes[2].FinalOutcome, g.Nodes[2].Verdicts = true, []string{"approve"}
			g.Nodes[3].When = &WorkflowCondition{Field: "verdict", NotEquals: "approve"}
			g.Edges[8].To, g.Edges[9].To = "stop", "accept"
		}, "final_outcome requires a path"},
		{"multiple finite loops", func(c *Config) {
			g := c.Pipelines["work"].Graph
			g.Nodes = append(g.Nodes, WorkflowNode{ID: "retry-test", Type: "loop", Max: 2})
			g.Edges[3].To = "retry-test"
			g.Edges = append(g.Edges,
				WorkflowEdge{From: WorkflowPort{Node: "retry-test", Port: "repeat"}, To: "test"},
				WorkflowEdge{From: WorkflowPort{Node: "retry-test", Port: "exhausted"}, To: "stop"})
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(workflowConfig))
			require.NoError(t, err)
			tc.change(cfg)
			err = cfg.Validate()
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestWorkflowFinalOutcomeLoopBudgets(t *testing.T) {
	const prefix = `
agents: {claude: {binary: claude}}
stages: {code: {prompt: code}}
pipelines:
  work:
    version: 2
`
	const nestedLoops = `
    entry: outer
    nodes:
      - {id: outer, type: loop, max: 2}
      - {id: inner, type: loop, max: %d}
      - {id: work, type: agent, stage: code, agent: claude, final_outcome: true}
      - {id: accept, type: end, status: done}
      - {id: stop, type: end, status: paused}
    edges:
      - {from: {node: outer, port: repeat}, to: inner}
      - {from: {node: outer, port: exhausted}, to: accept}
      - {from: {node: inner, port: repeat}, to: work}
      - {from: {node: inner, port: exhausted}, to: stop}
      - {from: {node: work, port: complete}, to: outer}
      - {from: {node: work, port: failed}, to: stop}
`
	const sharedLoop = `
    entry: first
    nodes:
      - {id: first, type: agent, stage: code, agent: claude, verdicts: [first]}
      - {id: second, type: agent, stage: code, agent: claude, verdicts: [second]}
      - {id: work, type: agent, stage: code, agent: claude, verdicts: [finish], final_outcome: true}
      - {id: budget, type: loop, max: %d}
      - {id: finished, type: condition, when: {field: verdict, equals: finish}}
      - {id: ready, type: condition, when: {field: verdict, equals: second}}
      - {id: accept, type: end, status: done}
      - {id: stop, type: end, status: paused}
    edges:
      - {from: {node: first, port: complete}, to: budget}
      - {from: {node: first, port: failed}, to: stop}
      - {from: {node: second, port: complete}, to: budget}
      - {from: {node: second, port: failed}, to: stop}
      - {from: {node: work, port: complete}, to: budget}
      - {from: {node: work, port: failed}, to: stop}
      - {from: {node: budget, port: repeat}, to: finished}
      - {from: {node: budget, port: exhausted}, to: stop}
      - {from: {node: finished, port: "true"}, to: accept}
      - {from: {node: finished, port: "false"}, to: ready}
      - {from: {node: ready, port: "true"}, to: work}
      - {from: {node: ready, port: "false"}, to: second}
`
	const noPath = `node "work": final_outcome requires a path`
	for _, tc := range []struct {
		name, graph string
		max         int
		wantErr     string
	}{
		{"inner loop runs out before the outer loop", nestedLoops, 1, noPath},
		{"both loops can repeat twice", nestedLoops, 2, ""},
		{"prefix consumes the last repeat", sharedLoop, 2, noPath},
		{"last repeat is available to the terminal run", sharedLoop, 3, ""},
		{"large allowance with an early end", nestedLoops, 1_000_000_000, ""},
		{"search limit", strings.Replace(nestedLoops, "max: 2", "max: 1000000000", 1), 1_000_000_000, `node "work": cannot verify final_outcome within`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadReader(strings.NewReader(prefix + fmt.Sprintf(tc.graph, tc.max)))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestWorkflowAndLegacyCoexist(t *testing.T) {
	input := workflowConfig + `
  legacy: &legacy
    - &step {stage: code, agent: claude, on_success: done, on_failure: pause}
  legacy-alias: *legacy
  legacy-merged: [{<<: *step}]
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.True(t, cfg.Pipelines["work"].IsGraph())
	assert.Equal(t, cfg.Pipelines["legacy"], cfg.Pipelines["legacy-alias"])
	assert.Equal(t, cfg.Pipelines["legacy"], cfg.Pipelines["legacy-merged"])
	data, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	reloaded, err := LoadReader(strings.NewReader(string(data)))
	require.NoError(t, err)
	assert.Equal(t, cfg.Pipelines, reloaded.Pipelines)
}

func TestLegacyPipelineUnionStrictness(t *testing.T) {
	const prefix = "agents: {claude: {binary: claude}}\nstages: {code: {prompt: code}}\npipelines:\n"
	for _, tc := range []struct{ name, pipelines, want string }{
		{"final outcome", "  work: [{stage: code, agent: claude, on_success: done, on_failure: pause, final_outcome: true}]", ""},
		{"final outcome with next", "  work: [{stage: code, agent: claude, on_success: next, on_failure: pause, final_outcome: true}]", "final_outcome"},
		{"unknown field", "  work: [{stage: code, agent: claude, on_success: done, on_failure: pause, surprise: true}]", "field surprise"},
		{"duplicate field", "  work: [{stage: code, stage: code, agent: claude, on_success: done, on_failure: pause}]", "already defined"},
		{"duplicate pipeline", "  work: []\n  work: []", "already defined"},
		{"aliases and merges", "  work: &work\n    - &step {stage: code, agent: claude, on_success: done, on_failure: pause}\n  alias: *work\n  merged: [{<<: *step}]", ""},
		{"unknown merged field", "  work: [{<<: {stage: code, agent: claude, on_success: done, on_failure: pause, surprise: true}}]", "field surprise"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadReader(strings.NewReader(prefix + tc.pipelines))
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}
