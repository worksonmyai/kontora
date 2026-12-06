package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCallPluginActionByConfiguredName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.lua")
	const script = `local k = require('kontora')
return k.plugin {name='script', actions={{name='report', ports={'done'},
  settings={{name='label', type='string', default='report'}},
  run=function(i)
    k.log.info(i.mode)
    return {port='done', summary=i.plugin.settings.prefix .. i.settings.label, output=i.invocation_id}
  end,
}}}`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
	cfgPath := filepath.Join(dir, "kontora.yaml")
	cfg := fmt.Appendf(nil, "agents: {claude: {binary: 'true'}}\nplugins_dir: %q\nplugins: {ci: {path: report.lua, with: {prefix: 'test '}}}\n", dir)
	require.NoError(t, os.WriteFile(cfgPath, cfg, 0o600))

	var stdout, stderr bytes.Buffer
	failed, err := CallPlugin(t.Context(), &stdout, &stderr, cfgPath, "ci", "action", PluginCallOptions{
		Input: `{"invocation_id":"local-run"}`,
	})
	require.NoError(t, err)
	require.False(t, failed)
	require.JSONEq(t, `{"port":"done","summary":"test report","output":"local-run"}`, stdout.String())
	require.Contains(t, stderr.String(), "ci/report")
}
