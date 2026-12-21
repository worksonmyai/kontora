package catalog

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const resultWorkflow = `
agents: {test: {binary: test}}
plugins: {release: {package: /test/release}}
pipelines:
  release:
    version: 2
    entry: ci
    nodes:
      - {id: ci, type: action, mode: release/check}
      - {id: review, type: wait, mode: release/review, timeout: 1h, bindings: {checks: {node: ci, port: pass}}}
      - {id: log, type: action, mode: release/log}
      - id: deploy
        type: action
        mode: release/deploy
        inputs: [previous.outputs]
        bindings:
          checks: {node: ci, port: pass}
          approval: {node: review, port: approved}
      - {id: done, type: end, status: done}
    edges:
      - {from: {node: ci, port: pass}, to: review}
      - {from: {node: ci, port: fail}, to: done}
      - {from: {node: review, port: approved}, to: log}
      - {from: {node: review, port: timeout}, to: done}
      - {from: {node: log, port: ok}, to: deploy}
      - {from: {node: deploy, port: ok}, to: done}
`

func resultDescriptor() pluginwire.Descriptor {
	checks := pluginwire.Contract{Version: 1, Fields: []pluginwire.Field{{Name: "build", Type: "int", Required: true}}}
	approval := pluginwire.Contract{Version: 2, Fields: []pluginwire.Field{{Name: "approved_by", Type: "string", Required: true}}}
	return pluginwire.Descriptor{APIVersion: 2, PackageIdentity: "stable-id",
		Actions: []pluginwire.ActionDescriptor{
			{Name: "check", Ports: []string{"pass", "fail"}, Produces: map[string]pluginwire.Contract{"pass": checks}},
			{Name: "log", Ports: []string{"ok"}},
			{Name: "deploy", Ports: []string{"ok"}, Inputs: []string{"previous.outputs"},
				Accepts: map[string]pluginwire.Contract{"checks": checks, "approval": approval}},
		},
		WaitModes: []pluginwire.WaitModeDescriptor{
			{Mode: "review", Ports: []string{"approved"}, DefaultPoll: "1m", MinPoll: "0s",
				Produces: map[string]pluginwire.Contract{"approved": approval}, Accepts: map[string]pluginwire.Contract{"checks": checks}},
		},
	}
}

func TestWorkflowBindingCatalog(t *testing.T) {
	d := resultDescriptor()
	cfg, err := loadBoundWorkflow(t.Context(), d, resultWorkflow)
	require.NoError(t, err)
	graph := cfg.Pipelines["release"].Graph
	ci, review, log, deploy := graph.Nodes[0], graph.Nodes[1], graph.Nodes[2], graph.Nodes[3]
	require.Equal(t, config.WorkflowBinding{Node: "review", Port: "approved"}, deploy.Bindings["approval"])
	require.Equal(t, d.Actions[0].Produces, ci.Produces)
	require.Equal(t, d.WaitModes[0].Produces, review.Produces)
	require.Equal(t, d.WaitModes[0].Accepts, review.Accepts)
	require.Equal(t, d.Actions[2].Accepts, deploy.Accepts)
	for _, node := range []config.WorkflowNode{ci, review, deploy} {
		require.Equal(t, d.PackageIdentity, node.PackageIdentity)
	}
	require.Empty(t, log.PackageIdentity)
	require.Nil(t, log.Produces)
	require.Nil(t, log.Accepts)

	catalog := cfg.PluginCatalog()
	actions, waits := catalog.ActionModes(), catalog.WaitModes()
	require.Equal(t, ci.Produces, actions[0].Produces)
	require.Equal(t, deploy.Accepts, actions[1].Accepts)
	require.Equal(t, review.Produces, waits[0].Produces)
	require.Equal(t, review.Accepts, waits[0].Accepts)
	d.Actions[0].Produces["pass"].Fields[0].Type = "bool"
	delete(actions[0].Produces, "pass")
	waits[0].Produces["approved"].Fields[0].Type = "bool"
	require.NoError(t, cfg.Validate())
	require.Equal(t, "int", graph.Nodes[0].Produces["pass"].Fields[0].Type)
	require.Equal(t, "string", graph.Nodes[1].Produces["approved"].Fields[0].Type)

	data, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	reloaded, err := loadBoundWorkflow(t.Context(), resultDescriptor(), string(data))
	require.NoError(t, err)
	require.Equal(t, graph, reloaded.Pipelines["release"].Graph)
	raw, err := json.Marshal(graph)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"approval":{"node":"review","port":"approved"}`)
	for _, key := range []string{"stable-id", "produces", "accepts"} {
		require.NotContains(t, strings.ToLower(string(data)), key)
		require.NotContains(t, strings.ToLower(string(raw)), key)
	}

	require.NoError(t, graph.ValidateStart("ci"))
	for _, start := range []string{"review", "log", "deploy"} {
		require.ErrorContains(t, graph.ValidateStart(start), "on every path")
	}
}

func TestInvalidWorkflowBindings(t *testing.T) {
	const binding = "{checks: {node: ci, port: pass}}"
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"null", binding, "null", "nonempty mapping"},
		{"empty", binding, "{}", "nonempty mapping"},
		{"null source", binding, "{checks: null}", "both node and port are required"},
		{"missing port", binding, "{checks: {node: ci}}", "both node and port are required"},
		{"unknown field", binding, "{checks: {node: ci, port: pass, latest: true}}", `field "latest" not found`},
		{"not a string", binding, "{checks: {node: ci, port: true}}", "must be strings"},
		{"bad name", binding, "{Checks: {node: ci, port: pass}}", "invalid binding name"},
		{"extra", binding, "{build: {node: ci, port: pass}}", "does not declare"},
		{"missing", ", bindings: " + binding, "", `requires binding "checks"`},
		{"absent producer", binding, "{checks: {node: missing, port: pass}}", `unknown producer node "missing"`},
		{"self", binding, "{checks: {node: review, port: approved}}", "another plugin action or wait"},
		{"not a plugin", binding, "{checks: {node: done, port: pass}}", "another plugin action or wait"},
		{"unknown port", binding, "{checks: {node: ci, port: skip}}", `no result port "skip"`},
		{"no data", binding, "{checks: {node: ci, port: fail}}", "does not declare data"},
		{"reserved port", "approval: {node: review, port: approved}", "approval: {node: review, port: timeout}", `no result port "timeout"`},
		{"contract mismatch", "approval: {node: review, port: approved}", "approval: {node: ci, port: pass}", "contract mismatch"},
		{"skip producer", "port: fail}, to: done", "port: fail}, to: log", `binding "approval" requires producer "review"`},
		{"wrong action port", "port: fail}, to: done", "port: fail}, to: review", `binding "checks" requires producer "ci" port "pass"`},
		{"wait timeout", "port: timeout}, to: done", "port: timeout}, to: log", `binding "approval" requires producer "review"`},
		{"human", "mode: release/review", "mode: human", `field "bindings" is not supported`},
		{"end", "status: done", "status: done, bindings: " + binding, `field "bindings" is not supported`},
		{"injected contract", "mode: release/check", "mode: release/check, produces: {}", `field "produces" is not supported`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Contains(t, resultWorkflow, tc.old)
			_, err := loadBoundWorkflow(t.Context(), resultDescriptor(), strings.Replace(resultWorkflow, tc.old, tc.replacement, 1))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestWorkflowBindingContractChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*pluginwire.Contract)
	}{
		{"version", func(c *pluginwire.Contract) { c.Version++ }},
		{"type", func(c *pluginwire.Contract) { c.Fields[0].Type = "string" }},
		{"optional", func(c *pluginwire.Contract) { c.Fields[0].Required = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := resultDescriptor()
			checks := resultDescriptor().WaitModes[0].Accepts["checks"]
			tc.edit(&checks)
			d.WaitModes[0].Accepts["checks"] = checks
			_, err := loadBoundWorkflow(t.Context(), d, resultWorkflow)
			require.ErrorContains(t, err, `node "review" binding "checks": contract mismatch`)
		})
	}
}

func TestWorkflowBindingLoops(t *testing.T) {
	text := strings.NewReplacer(
		"entry: ci", "entry: retry",
		"nodes:", "nodes:\n      - {id: retry, type: loop, max: 1000000000}",
		"port: pass}, to: review", "port: pass}, to: retry",
	).Replace(resultWorkflow) + `      - {from: {node: retry, port: repeat}, to: ci}
      - {from: {node: retry, port: exhausted}, to: review}
`
	cfg, err := loadBoundWorkflow(t.Context(), resultDescriptor(), text)
	require.NoError(t, err)
	graph := cfg.Pipelines["release"].Graph
	require.NoError(t, graph.ValidateStart("retry"))
	require.NoError(t, graph.ValidateStart("ci"))
	require.ErrorContains(t, graph.ValidateStart("review"), `binding "checks"`)

	// A failed check on the last repeat replaces a pass from an earlier repeat.
	text = strings.Replace(text, "port: fail}, to: done", "port: fail}, to: retry", 1)
	_, err = loadBoundWorkflow(t.Context(), resultDescriptor(), text)
	require.ErrorContains(t, err, `binding "checks" requires producer "ci" port "pass"`)
}
