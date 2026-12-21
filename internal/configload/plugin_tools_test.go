package configload

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pipeline"
)

const toolWorkflow = `agents: {reviewer: {binary: pi}}
plugins: {ci: {package: ci.lua}, reader: {package: reader.lua}}
stages:
  inspect: {prompt: Review CI, plugin_tools: {explain_ci: reader/explain}}
pipelines:
  review:
    version: 2
    entry: checks
    nodes:
      - {id: checks, type: wait, mode: ci/checks, timeout: 1h}
      - {id: review, type: agent, stage: inspect, agent: reviewer, bindings: {explain_ci: {node: checks, port: pass}}}
      - {id: done, type: end, status: done}
    edges:
      - {from: {node: checks, port: pass}, to: review}
      - {from: {node: checks, port: timeout}, to: done}
      - {from: {node: review, port: complete}, to: done}
      - {from: {node: review, port: failed}, to: done}
`

func TestLoadPluginTools(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
	}
	const contract = `{version=1,fields={{name='commit',type='string',required=true}}}`
	write("ci.lua", `return require('kontora').plugin{name='ci', api_version=2, required_features={'workflow_bindings'},
		actions={{name='report',ports={'complete','failed'},accepts={explain_ci=`+contract+`},run=function() end}},
		waits={{mode='checks',ports={'pass'},default_poll='1m',produces={pass=`+contract+`},probe=function() end}}}`)
	const reader = `return require('kontora').plugin{name='reader',api_version=2,required_features={'plugin_tools'},
		tools={{id='explain',label='Explain CI',description='Read the accepted commit',
		fields={{name='short',type='bool'}},snapshot=` + contract + `,run=function(input) return input.snapshot.commit end}}}`
	write("reader.lua", reader)
	input := fmt.Sprintf("plugins_dir: %q\n", dir) + toolWorkflow
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	stage := cfg.Stages["inspect"]
	require.Equal(t, map[string]string{"explain_ci": "reader/explain"}, stage.PluginTools)
	require.ErrorContains(t, cfg.ValidateStageTools(stage, config.Agent{Binary: "claude"}), "Pi agent")
	require.NoError(t, cfg.ValidateStageTools(stage, config.Agent{Binary: "op", Args: []string{"run", "--", "/opt/bin/pi"}}))
	graph := cfg.Pipelines["review"].Graph
	checks, review := graph.Nodes[0], graph.Nodes[1]
	require.Equal(t, checks.Produces["pass"], review.Accepts["explain_ci"])
	require.NotEmpty(t, review.PackageIdentity)
	require.ErrorContains(t, graph.ValidateStart("review"), `binding "explain_ci"`)
	tool, err := cfg.PluginCatalog().Tool("reader/explain")
	require.NoError(t, err)
	require.Equal(t, "short", tool.Fields[0].Name)
	require.Equal(t, "commit", tool.Snapshot.Fields[0].Name)
	require.NotEmpty(t, tool.PackageIdentity)
	tool.Snapshot.Fields[0].Type = "bool"
	require.NoError(t, cfg.Validate())
	require.Equal(t, review, graph.Nodes[1])

	t.Run("doctor preflight", func(t *testing.T) {
		path := filepath.Join(dir, "config.yaml")
		load := func(text string) (*config.Config, error) {
			t.Helper()
			require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
			return LoadForDoctor(path, func(*config.Config) (config.Catalog, error) {
				return cfg.PluginCatalog(), nil
			})
		}
		action := strings.Replace(input, "type: agent, stage: inspect, agent: reviewer", "type: action, mode: ci/report", 1)
		for _, text := range []string{input, action} {
			doctor, err := load(text)
			require.NoError(t, err)
			g := doctor.Pipelines["review"].Graph
			require.Empty(t, pipeline.PreflightGraph(g, cfg.PluginCatalog(), pipeline.GraphPreflightLimit).Diagnostics)
			require.Equal(t, checks, g.Nodes[0])
			require.Equal(t, review.Accepts, g.Nodes[1].Accepts)
			require.NotEmpty(t, g.Nodes[1].PackageIdentity)
		}
		// A descriptor error must still allow doctor's other checks to run.
		draft, err := load(strings.Replace(action, ", bindings: {explain_ci: {node: checks, port: pass}}", "", 1))
		require.ErrorContains(t, err, `requires binding "explain_ci"`)
		require.NotNil(t, draft)
	})

	raw, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(raw), review.PackageIdentity)
	reloaded, err := LoadReader(strings.NewReader(string(raw)))
	require.NoError(t, err)
	require.Equal(t, review, reloaded.Pipelines["review"].Graph.Nodes[1])
	write("reader.lua", strings.Replace(reader, "Explain CI", "Check CI", 1))
	reloaded, err = LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	require.NotEqual(t, review.PackageIdentity, reloaded.Pipelines["review"].Graph.Nodes[1].PackageIdentity)
	write("reader.lua", strings.Replace(reader, "version=1", "version=2", 1))
	_, err = LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, `binding "explain_ci": contract mismatch`)
	_, err = LoadReader(strings.NewReader(strings.Replace(input, "reader/explain", "reader/missing", 1)))
	require.ErrorContains(t, err, `unknown tool "reader/missing"`)
}

func TestPluginToolDraft(t *testing.T) {
	cfg, err := LoadRemoteDraft(strings.NewReader(toolWorkflow))
	require.NoError(t, err)
	graph := cfg.Pipelines["review"].Graph
	require.Empty(t, graph.Nodes[1].PackageIdentity)
	require.Empty(t, graph.Nodes[1].Accepts)
	require.ErrorContains(t, graph.ValidateStart("review"), "on every path")
	stage := cfg.Stages["inspect"]
	raw, err := json.Marshal(stage)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"plugin_tools":{"explain_ci":"reader/explain"}`)
	stage.PluginTools = nil
	raw, err = json.Marshal(stage)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "plugin_tools")

	for _, tc := range []struct{ name, old, replacement, want string }{
		{"non Pi", "binary: pi", "binary: claude", "Pi agent"},
		{"web disabled", "agents:", "web: {enabled: false}\nagents:", "web.enabled"},
		{"remote only", "agents:", "web: {listen_hosts: [192.0.2.1]}\nagents:", "loopback"},
		{"hostname", "agents:", "web: {host: example.org}\nagents:", "loopback"},
		{"legacy", "pipelines:", "pipelines:\n  old: [{stage: inspect, agent: reviewer, on_success: done, on_failure: pause}]", "require a graph"},
		{"rework", "inspect: {prompt:", "rework: {prompt:", "not available for rework"},
		{"automation", "agents:", "automations: {inspect: {plugin_tools: {explain_ci: reader/explain}}}\nagents:", "field plugin_tools not found"},
		{"assistant", "agents:", "assistant: {plugin_tools: {explain_ci: reader/explain}}\nagents:", "field plugin_tools not found"},
		{"direct selection", "type: agent,", "type: agent, plugin_tools: {explain_ci: reader/explain},", `field "plugin_tools" is not supported`},
		{"non-agent", "type: end,", "type: end, bindings: {explain_ci: {node: checks, port: pass}},", `field "bindings" is not supported`},
		{"wrong source", "package: reader.lua", "path: reader.lua", "API 2 package"},
		{"missing plugin", "reader/explain", "other/explain", `plugin "other" is not configured`},
		{"malformed selection", "reader/explain", "reader/explain/more", "expected plugin/tool"},
		{"invalid id", "reader/explain", "reader/Explain", "expected plugin/tool"},
		{"null target", "reader/explain", "null", "must map string aliases"},
		{"null map", "{explain_ci: reader/explain}", "null", "must map string aliases"},
		{"hyphen", "explain_ci:", "explain-ci:", "invalid alias"},
		{"uppercase", "explain_ci:", "Explain:", "invalid alias"},
		{"initial digit", "explain_ci:", "1explain:", "invalid alias"},
		{"too long", "explain_ci:", strings.Repeat("a", 41) + ":", "invalid alias"},
		{"too many", "explain_ci: reader/explain", "a: reader/a, b: reader/b, c: reader/c, d: reader/d, e: reader/e, f: reader/f, g: reader/g, h: reader/h, i: reader/i", "at most 8"},
		{"unselected", ", plugin_tools: {explain_ci: reader/explain}", "", "no matching plugin_tools"},
		{"extra", "bindings: {", "bindings: {other: {node: checks, port: pass}, ", "no matching plugin_tools"},
		{"missing", ", bindings: {explain_ci: {node: checks, port: pass}}", "", `requires binding "explain_ci"`},
		{"wrong path", "port: timeout}, to: done", "port: timeout}, to: review", "on every path"},
		{"wrong port", "port: complete", "port: unknown", `unknown port "unknown"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Contains(t, toolWorkflow, tc.old)
			_, err := LoadRemoteDraft(strings.NewReader(strings.Replace(toolWorkflow, tc.old, tc.replacement, 1)))
			require.ErrorContains(t, err, tc.want)
		})
	}
	for _, web := range []string{"host: localhost", "host: 0.0.0.0", `host: "[::1]"`, `listen_hosts: [192.0.2.1, "::1"]`} {
		_, err := LoadRemoteDraft(strings.NewReader("web: {" + web + "}\n" + toolWorkflow))
		require.NoError(t, err, web)
	}
}
