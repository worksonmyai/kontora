package configload

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const draft = `
agents: {claude: {binary: claude}}
plugins_dir: /edited
plugins: {ci: {path: probe.lua, with: {token: placeholder}}}
notifications:
  channels:
    build: {type: ci/notify, with: {unrecognized: true}}
pipelines:
  work:
    version: 2
    entry: wait
    nodes:
      - {id: wait, type: wait, mode: ci/checks, timeout: 1h, with: {unrecognized: true}}
      - {id: finish, type: end, status: done}
    edges:
      - {from: {node: wait, port: pass}, to: finish}
      - {from: {node: wait, port: timeout}, to: finish}
`

func TestLoadRemoteDraft(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"accepts descriptor-dependent settings and port", "", "", ""},
		{"rejects unknown YAML field", "with: {token: placeholder}", "environment: {}", "field environment not found"},
		{"rejects unknown alias", "mode: ci/checks", "mode: missing/checks", `plugin "missing" is not configured`},
		{"requires timeout", ", timeout: 1h", "", "timeout is required for plugin wait modes"},
		{"rejects explicit zero timeout", "timeout: 1h", "timeout: 0s", "timeout must be positive for plugin wait modes"},
		{"requires nonnegative poll", "timeout: 1h", "timeout: 1h, poll: -1s", "poll must be nonnegative"},
		{"requires timeout edge", "      - {from: {node: wait, port: timeout}, to: finish}\n", "", `port "timeout": missing destination`},
		{"rejects reserved port", "port: pass", "port: released", `unknown port "released"`},
		{"rejects duplicate port", "port: pass", "port: timeout", "duplicate edge"},
		{"rejects unknown target", "port: pass}, to: finish", "port: pass}, to: missing", `edge target "missing": unknown node`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadRemoteDraft(strings.NewReader(strings.Replace(draft, tc.old, tc.replacement, 1)))
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestLoadWithDescribe(t *testing.T) {
	const input = `agents: {claude: {binary: claude}}
plugins_dir: /edited
plugins: {ci: {path: probe.lua}}
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
	_, err := Load(path)
	require.ErrorContains(t, err, `plugin "ci" (/edited/probe.lua): plugin runtime not available`)
	_, err = config.LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "plugin configuration requires a catalog resolver")

	var describedPath string
	loader := Loader{
		PluginsDir: "/running",
		Describe: func(_ context.Context, _, path string) (pluginwire.Descriptor, error) {
			describedPath = path
			return pluginwire.Descriptor{}, nil
		},
	}
	cfg, err := loader.Load(path)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(filepath.Dir(path), "lock"), cfg.DaemonLockPath())
	require.Equal(t, "/running/probe.lua", describedPath)
	require.Equal(t, "/edited", cfg.PluginsDir)

	describedPath = ""
	require.NoError(t, loader.Validate(cfg))
	require.Equal(t, "/running/probe.lua", describedPath)

	describedPath = ""
	_, err = loader.LoadReader(strings.NewReader(strings.Replace(input, "/edited", "relative", 1)))
	require.ErrorContains(t, err, "plugins_dir must be absolute")
	require.Empty(t, describedPath)
}
