package configload

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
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

const validScript = `return require("kontora").plugin {name = "ci", version = "1"}`

func TestLoadScripts(t *testing.T) {
	for _, tc := range []struct{ name, entry, script, wantErr string }{
		{"script", "{path: my-ci.lua}", validScript, ""},
		{"missing", "{path: my-ci.lua}", "", "no such file"},
		{"syntax", "{path: my-ci.lua}", "\nlocal =", "my-ci.lua:2"},
		{"bundled", "{}", "", `unknown bundled plugin "ci"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := filepath.Join(dir, "my-ci.lua")
			if tc.script != "" {
				require.NoError(t, os.WriteFile(script, []byte(tc.script), 0o600))
			}
			path := filepath.Join(dir, "config.yaml")
			input := "agents: {claude: {binary: claude}}\nplugins_dir: " + dir + "\nplugins: {ci: " + tc.entry + "}\n"
			require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
			cfg, plugins, err := (Loader{}).LoadPlugins(t.Context(), path)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, plugins)
				if tc.name == "syntax" {
					require.ErrorContains(t, err, fmt.Sprintf(`loading plugin "ci": %s:2:`, script))
					require.Equal(t, 1, strings.Count(err.Error(), script))
					require.Equal(t, 1, strings.Count(err.Error(), `"ci"`))
					var failure *catalog.ScriptError
					require.ErrorAs(t, err, &failure)
					require.Equal(t, "ci", failure.Name)
					require.Equal(t, script, failure.Path)
				}
				return
			}
			require.NoError(t, err)
			defer plugins.Close()
			_, err = cfg.PluginCatalog().PluginSettings("ci")
			require.NoError(t, err)
			require.Equal(t, script, plugins["ci"].Path)
			require.Equal(t, "ci", plugins["ci"].Descriptor.Name)
			require.NotNil(t, plugins["ci"].Runtime)
		})
	}
}

func TestWatchScriptPaths(t *testing.T) {
	for _, tc := range []struct{ name, script, wantErr string }{
		{"before any script access", validScript, ""},
		{"script fails to load", "local =", "syntax error"},
		{"descriptor fails config validation", `return require('kontora').plugin {
			name = 'ci', version = '1', settings = {{name = 'token', type = 'string', required = true}}
		}`, `plugin "first": with.token is required`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			first, later := filepath.Join(dir, "first.lua"), filepath.Join(dir, "later.lua")
			path := filepath.Join(dir, "config.yaml")
			input := fmt.Sprintf("agents: {claude: {binary: claude}}\nplugins_dir: %q\nplugins: {first: {path: first.lua}, later: {path: later.lua}}\n", dir)
			require.NoError(t, os.WriteFile(path, []byte(input), 0o600))

			var watched []string
			loader := Loader{WatchScripts: func(paths []string) {
				watched = append(watched, paths...)
				require.NoError(t, os.WriteFile(first, []byte(tc.script), 0o600))
				require.NoError(t, os.WriteFile(later, []byte(validScript), 0o600))
			}}
			_, plugins, err := loader.LoadPlugins(t.Context(), path)
			defer plugins.Close()
			require.Equal(t, []string{first, later}, watched)
			if tc.wantErr == "" {
				require.NoError(t, err)
				require.Len(t, plugins, 2)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, plugins)
			}
		})
	}
}

func TestWatchScriptPathWithUnresolvableSibling(t *testing.T) {
	path := filepath.Join(t.TempDir(), "later.lua")
	input := fmt.Sprintf("agents: {claude: {binary: claude}}\nplugins_dir: relative\nplugins: {first: {path: first.lua}, later: {path: %q}}\n", path)
	var watched []string
	loader := Loader{WatchScripts: func(paths []string) { watched = append(watched, paths...) }}
	_, err := loader.LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "plugins_dir must be absolute")
	require.Equal(t, []string{path}, watched)
}

func TestLoadDiskScriptFileTypes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create func(*testing.T, string)
		valid  bool
	}{
		{"directory", func(t *testing.T, path string) { require.NoError(t, os.Mkdir(path, 0o700)) }, false},
		{"fifo", func(t *testing.T, path string) { require.NoError(t, syscall.Mkfifo(path, 0o600)) }, false},
		{"symlink to fifo", func(t *testing.T, path string) {
			target := filepath.Join(filepath.Dir(path), "pipe")
			require.NoError(t, syscall.Mkfifo(target, 0o600))
			require.NoError(t, os.Symlink(target, path))
		}, false},
		{"symlink to regular file", func(t *testing.T, path string) {
			target := filepath.Join(filepath.Dir(path), "target.lua")
			require.NoError(t, os.WriteFile(target, []byte(validScript), 0o600))
			require.NoError(t, os.Symlink(target, path))
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ci.lua")
			tc.create(t, path)
			input := fmt.Sprintf("agents: {claude: {binary: claude}}\nplugins: {ci: {path: %q}}\n", path)
			_, err := LoadReader(strings.NewReader(input))
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "plugin script must be a regular file")
			var failure *catalog.ScriptError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, path, failure.Path)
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
	_, err := config.LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "plugin configuration requires a catalog resolver")

	var describedPath string
	var watched []string
	loader := Loader{
		WatchScripts: func(paths []string) { watched = paths },
		PluginsDir:   "/running",
		Describe: func(_ context.Context, _, path string) (pluginwire.Descriptor, error) {
			require.Equal(t, []string{path}, watched)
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

	describedPath, watched = "", nil
	_, err = loader.LoadReader(strings.NewReader(strings.Replace(input, "/edited", "relative", 1)))
	require.ErrorContains(t, err, "plugins_dir must be absolute")
	require.Empty(t, describedPath)
	require.Equal(t, []string{"/running/probe.lua"}, watched)
}
