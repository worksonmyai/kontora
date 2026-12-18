package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCallPluginWorkflowOutputs(t *testing.T) {
	dir := t.TempDir()
	const script = `local k = require('kontora')
local function report(i)
  assert(i.previous_outputs.commit.sha == i.commit and i.repository == '/repo')
  return {port='done', output='build log', outputs={ci={{name='compile', sha=i.commit, url='https://ci.example/1', status='passed'}}}}
end
return k.plugin{name='ci', api_version=2,
  actions={{name='report', ports={'done'}, inputs={'delivery.commit','previous.outputs'}, run=report}},
  waits={{mode='checks', ports={'done'}, inputs={'delivery.commit','previous.outputs'}, default_poll='30s', probe=report}},
}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.lua"), []byte(script), 0o600))
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, method := range []string{"action", "probe"} {
		t.Run(method, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			failed, err := CallPlugin(t.Context(), &stdout, &stderr, "", dir, method, PluginCallOptions{
				Input: `{"commit":"` + sha + `","repository":"/repo","previous_outputs":{"commit":{"sha":"` + sha + `","subject":"Compile"}}}`,
			})
			require.NoError(t, err)
			require.False(t, failed, "%s %s", stdout.String(), stderr.String())
			require.JSONEq(t, `{"port":"done","output":"build log","outputs":{"ci":[{"name":"compile","sha":"`+sha+`","url":"https://ci.example/1","status":"passed"}]}}`, stdout.String())
		})
	}
}
