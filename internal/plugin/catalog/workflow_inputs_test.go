package catalog

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const boundWorkflow = `
agents: {test: {binary: test}}
plugins: {ci: {package: /test/ci}}
pipelines:
  release:
    version: 2
    entry: publish
    nodes:
      - {id: publish, type: action, mode: ci/publish, inputs: [worktree, commit]}
      - {id: approval, type: wait, mode: human}
      - {id: checks, type: wait, mode: ci/checks, inputs: [delivery.commit, previous.outputs], timeout: 1h}
      - {id: report, type: action, mode: ci/report, inputs: [previous.outputs]}
      - {id: done, type: end, status: done}
    edges:
      - {from: {node: publish, port: ok}, to: approval}
      - {from: {node: approval, port: released}, to: checks}
      - {from: {node: checks, port: ok}, to: report}
      - {from: {node: checks, port: timeout}, to: done}
      - {from: {node: report, port: ok}, to: done}
`

func inputDescriptor() pluginwire.Descriptor {
	return pluginwire.Descriptor{APIVersion: 2,
		Actions: []pluginwire.ActionDescriptor{
			{Name: "publish", Ports: []string{"ok"}, Inputs: []string{"worktree", "commit"}},
			{Name: "report", Ports: []string{"ok"}, Inputs: []string{"previous.outputs"}},
		},
		WaitModes: []pluginwire.WaitModeDescriptor{{Mode: "checks", DefaultPoll: "1m", MinPoll: "0s", Ports: []string{"ok"},
			Inputs: []string{"commit", "delivery.commit", "previous.outputs"}}},
	}
}

func loadBoundWorkflow(ctx context.Context, d pluginwire.Descriptor, text string) (*config.Config, error) {
	return config.LoadReader(strings.NewReader(text), config.WithCatalogResolver(Resolver(ctx, func(context.Context, string, string) (pluginwire.Descriptor, error) {
		return d, nil
	})))
}

func TestWorkflowInputs(t *testing.T) {
	d := inputDescriptor()
	cfg, err := loadBoundWorkflow(t.Context(), d, boundWorkflow)
	require.NoError(t, err)
	catalog := cfg.PluginCatalog()
	wantWait := slices.Clone(d.WaitModes[0].Inputs)
	wantAction := slices.Clone(d.Actions[0].Inputs)
	d.WaitModes[0].Inputs[0], d.Actions[0].Inputs[0] = "unknown", "unknown"
	require.Equal(t, wantWait, catalog.WaitModes()[0].Inputs)
	require.Equal(t, wantAction, catalog.ActionModes()[0].Inputs)
	catalog.WaitModes()[0].Inputs[0], catalog.ActionModes()[0].Inputs[0] = "unknown", "unknown"
	wait, err := catalog.WaitMode("ci/checks")
	require.NoError(t, err)
	require.Equal(t, wantWait, wait.Inputs)
	action, err := catalog.ActionMode("ci/publish")
	require.NoError(t, err)
	require.Equal(t, wantAction, action.Inputs)

	graph := cfg.Pipelines["release"].Graph
	require.NoError(t, graph.ValidateStart("publish"))
	for _, start := range []string{"approval", "checks", "report"} {
		require.ErrorContains(t, graph.ValidateStart(start), "requires a preceding executable")
	}
	require.Equal(t, []string{"delivery.commit", "previous.outputs"}, graph.Nodes[2].Inputs)
	data, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	reloaded, err := loadBoundWorkflow(t.Context(), inputDescriptor(), string(data))
	require.NoError(t, err)
	require.Equal(t, graph, reloaded.Pipelines["release"].Graph)
	raw, err := json.Marshal(graph)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"inputs":["commit","worktree"]`)
	require.Equal(t, 3, strings.Count(string(raw), `"inputs"`))

	graph.Nodes[1].Inputs = []string{"commit"}
	require.ErrorContains(t, cfg.Validate(), "inputs require a plugin action or wait")
}

func TestInvalidWorkflowInputs(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"unknown", "worktree, commit", "branch", `unsupported value "branch"`},
		{"duplicate", "worktree, commit", "commit, commit", `duplicate value "commit"`},
		{"two commit sources", "delivery.commit, previous.outputs", "commit, delivery.commit", "cannot bind both"},
		{"unsupported action input", "worktree, commit", "previous.outputs", `mode "ci/publish" does not declare input "previous.outputs"`},
		{"unsupported wait input", "delivery.commit, previous.outputs", "worktree", `mode "ci/checks" does not declare input "worktree"`},
		{"bind supported subset", "worktree, commit", "commit", ""},
		{"null", "[worktree, commit]", "null", "nonempty list"},
		{"null item", "[worktree, commit]", "[null, commit]", "only strings"},
		{"empty", "[worktree, commit]", "[]", "nonempty list"},
		{"human", "mode: human", "mode: human, inputs: [commit]", `field "inputs" is not supported`},
		{"end", "status: done", "status: done, inputs: [commit]", `field "inputs" is not supported`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadBoundWorkflow(t.Context(), inputDescriptor(), strings.Replace(boundWorkflow, tc.old, tc.replacement, 1))
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestWorkflowInputDeclarations(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*pluginwire.Descriptor)
	}{
		{"legacy", "inputs require API 2", func(d *pluginwire.Descriptor) { d.APIVersion = 1 }},
		{"legacy needs", "declare inputs and bind them on the node", func(d *pluginwire.Descriptor) { d.WaitModes[0].Needs = []string{"commit"} }},
		{"unknown legacy need", `unknown need "branch"`, func(d *pluginwire.Descriptor) {
			d.APIVersion = 1
			d.Actions = nil
			d.WaitModes[0].Inputs = nil
			d.WaitModes[0].Needs = []string{"branch"}
		}},
		{"duplicate", "duplicate value", func(d *pluginwire.Descriptor) { d.WaitModes[0].Inputs = []string{"commit", "commit"} }},
		{"unknown", "unsupported value", func(d *pluginwire.Descriptor) { d.Actions[0].Inputs = []string{"latest"} }},
		{"removed binding", "does not declare input", func(d *pluginwire.Descriptor) { d.WaitModes[0].Inputs = []string{"previous.outputs"} }},
		{"entry needs report", "requires a preceding executable", func(d *pluginwire.Descriptor) { d.Actions[0].Inputs = []string{"previous.outputs"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := inputDescriptor()
			tc.change(&d)
			text := boundWorkflow
			if tc.name == "entry needs report" {
				text = strings.Replace(text, "worktree, commit", "previous.outputs", 1)
			}
			_, err := loadBoundWorkflow(t.Context(), d, text)
			require.ErrorContains(t, err, tc.want)
		})
	}
}
