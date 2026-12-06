package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestGraphActionSettingsAreRedactedInView(t *testing.T) {
	const input = `
agents: {claude: {binary: claude}}
plugins: {ci: {}}
pipelines:
  work:
    version: 2
    entry: package
    nodes:
      - {id: package, type: action, mode: ci/package, with: {token: private-value, job: lint}}
      - {id: finish, type: end, status: done}
    edges:
      - {from: {node: package, port: uploaded}, to: finish}
`
	describe := func(context.Context, string, string) (pluginwire.Descriptor, error) {
		return pluginwire.Descriptor{Actions: []pluginwire.ActionDescriptor{{
			Name: "package", Ports: []string{"uploaded"}, Fields: []pluginwire.Field{
				{Name: "token", Type: "string", Sensitive: true}, {Name: "job", Type: "string"},
			},
		}}}, nil
	}
	cfg, err := config.LoadReader(strings.NewReader(input), config.WithCatalogResolver(catalog.Resolver(t.Context(), describe)))
	require.NoError(t, err)
	graph := cfg.Pipelines["work"].Graph
	v := BuildView(cfg, &ticket.Ticket{Pipeline: "work"}, true)
	node := v.GraphDefinition.Nodes[0]
	require.True(t, node.Executable())
	require.Equal(t, "action", node.Type)
	require.Equal(t, "ci/package", node.Mode)
	require.Equal(t, "1m0s", node.Timeout)
	require.JSONEq(t, `{"token":"<redacted>","job":"lint"}`, string(node.With))
	data, err := json.Marshal(v)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-value")
	require.JSONEq(t, `{"token":"<redacted>","job":"<redacted>"}`, string(BuildGraphDefinition(graph).Nodes[0].With))
	require.JSONEq(t, `{"token":"private-value","job":"lint"}`, string(graph.Nodes[0].With))
}
