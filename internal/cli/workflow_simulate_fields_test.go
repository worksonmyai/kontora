package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkflowSimulateTicketFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, contents string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
		return path
	}
	plugin := write("sample.lua", `return require('kontora').plugin{
  name='sample', api_version=2, required_features={'ticket_fields'},
  ticket_fields={{name='ready', type='bool'}}
}`)
	cfg := write("config.yaml", fmt.Sprintf(`agents: {test: {binary: test}}
plugins: {sample: {package: %q}}
pipelines:
  work:
    version: 2
    ticket_fields: {ready: sample/ready}
    entry: wait
    nodes:
      - {id: wait, type: wait, mode: human}
      - {id: route, type: condition, when: {field: ticket_fields.ready, equals: false}}
      - {id: done, type: end, status: done}
      - {id: stop, type: end, status: paused}
    edges:
      - {from: {node: wait, port: released}, to: route}
      - {from: {node: route, port: "true"}, to: done}
      - {from: {node: route, port: "false"}, to: stop}
`, plugin))
	var out bytes.Buffer
	opts := WorkflowSimulationOptions{Config: cfg, Pipeline: "work", Scenario: write("scenario.json", `[{"node":"wait","wait":"released"}]`)}
	require.ErrorContains(t, WorkflowSimulate(&out, opts), "--ticket")
	opts.Ticket = write("ticket.md", `---
id: test-1234
plugin_fields:
  format: kontora/v1
  instances:
    sample: {identity: sample, version: 1, values: {ready: false, other: unrelated}}
---
`)
	require.NoError(t, WorkflowSimulate(&out, opts))
	require.Contains(t, out.String(), "route --true--> done")
	require.NotContains(t, out.String(), "unrelated")
	opts.Preflight, opts.Scenario = true, ""
	require.ErrorContains(t, WorkflowSimulate(&out, opts), "requires --scenario")
}
