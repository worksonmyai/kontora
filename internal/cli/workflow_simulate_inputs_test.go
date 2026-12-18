package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkflowSimulatePackageBindings(t *testing.T) {
	dir := t.TempDir()
	plugin := filepath.Join(dir, "ci.lua")
	require.NoError(t, os.WriteFile(plugin, []byte(`local k = require('kontora')
return k.plugin {
  api_version = 2, name = 'ci',
  actions = {{name = 'publish', ports = {'ok'}, inputs = {'worktree'}, run = function() error('offline') end}},
  waits = {{mode = 'checks', ports = {'pass'}, inputs = {'delivery.commit'}, default_poll = '1m', probe = function() error('offline') end}},
}`), 0o600))
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte(fmt.Sprintf(`
agents: {test: {binary: test}}
plugins: {ci: {package: %q}}
pipelines:
  release:
    version: 2
    entry: publish
    nodes:
      - {id: publish, type: action, mode: ci/publish, inputs: [worktree]}
      - {id: checks, type: wait, mode: ci/checks, inputs: [delivery.commit], timeout: 1h}
      - {id: done, type: end, status: done}
    edges:
      - {from: {node: publish, port: ok}, to: checks}
      - {from: {node: checks, port: pass}, to: done}
      - {from: {node: checks, port: timeout}, to: done}
`, plugin)), 0o600))
	var output bytes.Buffer
	opts := WorkflowSimulationOptions{Config: cfg, Pipeline: "release", Preflight: true}
	require.NoError(t, WorkflowSimulate(&output, opts))
	require.Contains(t, output.String(), `Inputs at "checks": delivery.commit`)
	output.Reset()
	sha := strings.Repeat("a", 40)
	opts.Preflight, opts.Scenario = false, filepath.Join(dir, "scenario.json")
	require.NoError(t, os.WriteFile(opts.Scenario, []byte(`[{"node":"publish","port":"ok","outputs":{"commit":{"sha":"`+sha+`","subject":"Build"}}}]`), 0o600))
	require.NoError(t, WorkflowSimulate(&output, opts))
	require.Contains(t, output.String(), `Inputs at "publish": worktree`)
	require.Contains(t, output.String(), `Inputs at "checks": delivery.commit (producer "publish", visit offline.1) commit=`+sha)
	require.Contains(t, output.String(), "Final: checks (waiting, status=paused)")
}
