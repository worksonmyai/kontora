package catalog

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestAgentToolIdentity(t *testing.T) {
	const input = `agents: {reviewer: {binary: pi}}
plugins: {ci: {package: /ci}, a: {package: /reader}, b: {package: /reader}, other: {package: /reader}}
stages:
  inspect: {plugin_tools: {summary: a/summary, ci__details_: b/inspect}}
pipelines:
  release:
    version: 2
    entry: check
    nodes:
      - {id: check, type: action, mode: ci/check}
      - id: review
        type: agent
        stage: inspect
        agent: reviewer
        bindings:
          summary: {node: check, port: pass}
          ci__details_: {node: check, port: pass}
      - {id: done, type: end, status: done}
    edges:
      - {from: {node: check, port: pass}, to: review}
      - {from: {node: check, port: fail}, to: done}
      - {from: {node: review, port: complete}, to: done}
`
	build := resultDescriptor().Actions[0].Produces["pass"]
	reader := pluginwire.Descriptor{APIVersion: 2, RequiredFeatures: []string{"plugin_tools"}, Tools: []pluginwire.ToolDescriptor{
		{ID: "summary", Label: "Summary", Description: "Summarize the result", Snapshot: build},
		{ID: "inspect", Label: "Inspect", Description: "Inspect the build", Snapshot: build},
	}}
	load := func(text, replaced string) (*config.Config, error) {
		return config.LoadReader(strings.NewReader(text), config.WithCatalogResolver(Resolver(t.Context(), func(_ context.Context, name, _ string) (pluginwire.Descriptor, error) {
			if name == "ci" {
				return resultDescriptor(), nil
			}
			d := reader
			d.PackageIdentity = "same-package"
			if replaced == name {
				d.PackageIdentity = "replacement"
			}
			return d, nil
		})))
	}
	identity := func(text, replaced string) string {
		t.Helper()
		cfg, err := load(text, replaced)
		require.NoError(t, err)
		node := cfg.Pipelines["release"].Graph.Nodes[1]
		require.Len(t, node.Accepts, 2)
		require.NotEmpty(t, node.PackageIdentity)
		return node.PackageIdentity
	}
	initial := identity(input, "")
	require.Equal(t, initial, identity(input, "other"))
	require.Equal(t, initial, identity(strings.Replace(input, "summary: a/summary, ci__details_: b/inspect", "ci__details_: b/inspect, summary: a/summary", 1), ""))
	for _, plugin := range []string{"a", "b"} {
		require.NotEqual(t, initial, identity(input, plugin))
	}
	for _, edit := range []struct{ old, replacement string }{
		{"a/summary", "a/inspect"}, {"a/summary", "b/summary"}, {"summary:", "overview:"},
	} {
		require.NotEqual(t, initial, identity(strings.ReplaceAll(input, edit.old, edit.replacement), ""))
	}

	reader.Tools[1].Snapshot.Fields[0].Required = false
	_, err := load(input, "")
	require.ErrorContains(t, err, "contract mismatch")
	reader.Tools[0].Snapshot.Fields[0].Sensitive = true
	_, err = load(input, "")
	require.ErrorContains(t, err, "sensitive")
}
