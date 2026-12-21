package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"gopkg.in/yaml.v3"
)

const actionWorkflowConfig = `
agents: {claude: {binary: claude}}
plugins: {ci: {}}
pipelines:
  work:
    version: 2
    entry: package
    nodes:
      - {id: package, type: action, mode: ci/package, with: {job: release}}
      - {id: finish, type: end, status: done}
      - {id: inspect, type: end, status: paused}
    edges:
      - {from: {node: package, port: uploaded}, to: finish}
      - {from: {node: package, port: review}, to: inspect}
`

func (workflowActionCatalog) TicketFields() pluginwire.TicketFieldCatalog { return nil }

type workflowActionCatalog struct {
	Catalog
	deferred bool
}

func (workflowActionCatalog) PluginSettings(string) (*PluginSettings, error) { return nil, nil }

func (c workflowActionCatalog) ActionMode(name string) (*PluginActionMode, error) {
	if c.deferred {
		return nil, nil
	}
	if name != "ci/package" {
		return nil, fmt.Errorf("unknown action mode %q", name)
	}
	return &PluginActionMode{
		Ports:  []string{"uploaded", "review"},
		Fields: []PluginField{{Name: "job", Type: "string", Required: true}},
	}, nil
}

func loadActionWorkflow(input string, deferred bool) (*Config, error) {
	return LoadReader(strings.NewReader(input), WithCatalogResolver(func(*Config) (Catalog, error) {
		return workflowActionCatalog{deferred: deferred}, nil
	}))
}

func TestWorkflowActionConfiguration(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"default timeout", "", "", ""},
		{"explicit timeout", "type: action,", "type: action, timeout: 15s,", ""},
		{"zero timeout", "type: action,", "type: action, timeout: 0s,", "timeout must be positive"},
		{"null timeout", "type: action,", "type: action, timeout: null,", "timeout must be positive"},
		{"negative timeout", "type: action,", "type: action, timeout: -1s,", "timeout must be positive"},
		{"missing mode", "mode: ci/package, ", "", "action mode must be"},
		{"unqualified mode", "ci/package", "human", "action mode must be"},
		{"malformed mode", "ci/package", "ci/package/extra", "invalid plugin type"},
		{"unknown plugin", "ci/package", "other/package", `plugin "other" is not configured`},
		{"unknown mode", "ci/package", "ci/missing", `unknown action mode "ci/missing"`},
		{"absent setting", ", with: {job: release}", "", "with.job is required"},
		{"wrong setting type", "job: release", "job: 12", "with.job must have type string"},
		{"unknown setting", "job: release", "job: release, extra: true", `unknown with field "extra"`},
		{"non-map settings", "{job: release}", "[release]", "with must be a mapping"},
		{"agent field", "type: action,", "type: action, stage: release,", `field "stage" is not supported`},
		{"wait field", "type: action,", "type: action, poll: 5s,", `field "poll" is not supported`},
		{"missing edge", "      - {from: {node: package, port: review}, to: inspect}\n", "", `port "review": missing destination`},
		{"duplicate edge", "port: review", "port: uploaded", "duplicate edge"},
		{"undeclared timeout edge", "port: review", "port: timeout", `unknown port "timeout"`},
		{"undeclared blocked edge", "port: review", "port: blocked", `unknown port "blocked"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := loadActionWorkflow(strings.Replace(actionWorkflowConfig, tc.old, tc.replacement, 1), false)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			definition := cfg.Pipelines["work"]
			node, ok := definition.Graph.Node("package")
			require.True(t, ok)
			require.True(t, node.Executable())
			if tc.name == "explicit timeout" {
				require.Equal(t, 15*time.Second, node.Timeout.Duration)
			} else {
				require.Equal(t, time.Minute, node.Timeout.Duration)
			}
			require.JSONEq(t, `{"job":"release"}`, string(node.With))
			resolved, err := definition.Resolve("package", "agent-override")
			require.NoError(t, err)
			require.Equal(t, ResolvedNode{ID: "package", Kind: "action"}, resolved)
			data, err := yaml.Marshal(cfg)
			require.NoError(t, err)
			reloaded, err := loadActionWorkflow(string(data), false)
			require.NoError(t, err)
			require.Equal(t, cfg.Pipelines, reloaded.Pipelines)
		})
	}
}

func TestWorkflowActionFinalOutcome(t *testing.T) {
	const input = `
agents: {claude: {binary: claude}}
stages: {report: {prompt: report}}
plugins: {ci: {}}
pipelines:
  work:
    version: 2
    entry: package
    nodes:
      - {id: package, type: action, mode: ci/package, with: {job: release}}
      - {id: report, type: agent, stage: report, agent: claude, final_outcome: true}
      - {id: finish, type: end, status: done}
      - {id: inspect, type: end, status: paused}
    edges:
      - {from: {node: package, port: uploaded}, to: report}
      - {from: {node: package, port: review}, to: inspect}
      - {from: {node: report, port: complete}, to: finish}
      - {from: {node: report, port: failed}, to: inspect}
`
	for _, tc := range []struct {
		name, entry, uploaded, complete, want string
	}{
		{"action before final agent", "package", "report", "finish", ""},
		{"action after final agent", "report", "finish", "package", "final_outcome requires a path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.NewReplacer(
				"entry: package", "entry: "+tc.entry,
				"port: uploaded}, to: report", "port: uploaded}, to: "+tc.uploaded,
				"port: complete}, to: finish", "port: complete}, to: "+tc.complete,
			).Replace(input)
			_, err := loadActionWorkflow(text, false)
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestWorkflowActionDeferredCatalogValidation(t *testing.T) {
	input := strings.NewReplacer("ci/package", "ci/other", "port: review", "port: other", "job: release", "other: 3").Replace(actionWorkflowConfig)
	cfg, err := loadActionWorkflow(input, true)
	require.NoError(t, err)
	require.ErrorContains(t, cfg.ValidateWithResolver(func(*Config) (Catalog, error) {
		return workflowActionCatalog{}, nil
	}), `unknown action mode "ci/other"`)
	for _, port := range []string{"", "timeout", "released"} {
		_, err = loadActionWorkflow(strings.Replace(input, "port: other", fmt.Sprintf("port: %q", port), 1), true)
		require.ErrorContains(t, err, fmt.Sprintf("unknown port %q", port))
	}
	cfg, err = loadActionWorkflow(input, true)
	require.NoError(t, err)
	graph := cfg.Pipelines["work"].Graph
	graph.Nodes[0].With = json.RawMessage(`[]`)
	require.ErrorContains(t, cfg.Validate(), "with must be a mapping")
}

func TestWorkflowBindingsDeferredCatalogValidation(t *testing.T) {
	cfg, err := loadActionWorkflow(actionWorkflowConfig, true)
	require.NoError(t, err)
	graph := cfg.Pipelines["work"].Graph
	bindings := map[string]WorkflowBinding{"package": {Node: "package", Port: "uploaded"}}
	graph.Nodes = append(graph.Nodes, WorkflowNode{ID: "deploy", Type: "action", Mode: "ci/deploy", Bindings: bindings})
	graph.Edges[0].To = "deploy"
	graph.Edges = append(graph.Edges,
		WorkflowEdge{From: WorkflowPort{Node: "deploy", Port: "ok"}, To: "finish"},
		WorkflowEdge{From: WorkflowPort{Node: "deploy", Port: "failed"}, To: "inspect"},
	)
	require.NoError(t, cfg.Validate())
	require.Empty(t, graph.Nodes[0].PackageIdentity)
	require.Nil(t, graph.Nodes[0].Produces)
	require.Nil(t, graph.Nodes[3].Accepts)
	require.ErrorContains(t, graph.ValidateStart("deploy"), `binding "package"`)

	for _, tc := range []struct{ node, port, want string }{
		{"missing", "uploaded", "unknown producer"},
		{"package", "missing", "no result port"},
		{"package", "review", "on every path"},
	} {
		bindings["package"] = WorkflowBinding{Node: tc.node, Port: tc.port}
		require.ErrorContains(t, cfg.Validate(), tc.want)
	}
}

func TestWorkflowActionAsConditionProducer(t *testing.T) {
	cfg, err := loadActionWorkflow(actionWorkflowConfig, false)
	require.NoError(t, err)
	graph := cfg.Pipelines["work"].Graph
	graph.Nodes = append(graph.Nodes, WorkflowNode{ID: "choose", Type: "condition", Command: "true"}, WorkflowNode{ID: "retry", Type: "loop", Max: 1})
	graph.Edges[0].To = "choose"
	graph.Edges = append(graph.Edges,
		WorkflowEdge{From: WorkflowPort{Node: "choose", Port: "true"}, To: "finish"},
		WorkflowEdge{From: WorkflowPort{Node: "choose", Port: "false"}, To: "retry"},
		WorkflowEdge{From: WorkflowPort{Node: "retry", Port: "repeat"}, To: "package"},
		WorkflowEdge{From: WorkflowPort{Node: "retry", Port: "exhausted"}, To: "inspect"},
	)
	require.NoError(t, cfg.validateWorkflow(graph), "an action satisfies both the cycle and command condition executable requirements")

	choose := &graph.Nodes[3]
	choose.Command, choose.Timeout = "", Duration{}
	choose.When = &WorkflowCondition{Field: "exit_code", Equals: 0}
	require.ErrorContains(t, cfg.validateWorkflow(graph), `exit_code requires a check, reached from action "package"`)
	choose.When = &WorkflowCondition{Field: "verdict", Equals: "approved"}
	require.ErrorContains(t, cfg.validateWorkflow(graph), `verdict requires a successful agent with declared verdicts, reached from action "package" port "uploaded"`)
}
