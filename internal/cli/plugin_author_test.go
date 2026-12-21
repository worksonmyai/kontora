package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPluginDirectoryFixtures(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
	}
	write("plugin.lua", `local k = require('kontora')
return k.plugin{name='suite', api_version=2, permissions={'state.read','state.write'},
  schedules={{id='run', schedule='5m', run=function()
    assert(os.time() == 300 and not k.state.get('ran'))
    k.state.set('ran',true)
  end}}
}`)
	write("tests/data.txt", "not JSON")
	require.ErrorContains(t, TestPluginDir(t.Context(), io.Discard, dir), "no tests found")
	const data = `{"version":2,"grants":["state.read","state.write"],"steps":[
  {"method":"schedule","advance":"5m","state":{"ran":true}}]}`
	write("tests/z.json", data)
	write("tests/a/one/two.json", data)
	write("tests/a.json", data)
	var out bytes.Buffer
	require.NoError(t, TestPluginDir(t.Context(), &out, dir))
	require.Equal(t, "tests/a.json: OK: suite (1 steps)\ntests/a/one/two.json: OK: suite (1 steps)\ntests/z.json: OK: suite (1 steps)\n", out.String())

	write("tests/a/one/two.json", strings.Replace(data, `"ran":true`, `"ran":false`, 1))
	out.Reset()
	err := TestPluginDir(t.Context(), &out, dir)
	require.ErrorContains(t, err, "tests/a/one/two.json: fixture step 1 (schedule)")
	require.Contains(t, out.String(), "tests/z.json: OK")
	out.Reset()
	require.NoError(t, TestPlugin(t.Context(), &out, dir, filepath.Join(dir, "tests/z.json")))
	require.Equal(t, "OK: suite (1 steps)\n", out.String())

	require.NoError(t, os.Symlink(filepath.Join(dir, "tests/z.json"), filepath.Join(dir, "tests/link.json")))
	require.ErrorContains(t, TestPluginDir(t.Context(), io.Discard, dir), "symlink")
}

func TestPluginDiffStateAndWorkflowContracts(t *testing.T) {
	descriptor := func(version string) map[string]any {
		return map[string]any{
			"state_version": version,
			"actions":       []any{map[string]any{"name": "ship", "accepts": map[string]any{"approval": version}}},
			"wait_modes":    []any{map[string]any{"mode": "approve", "produces": map[string]any{"approved": version}}},
		}
	}
	var changes pluginChanges
	changes.compare("", descriptor("1"), descriptor("2"))
	for _, key := range []string{`state_version`, `actions["ship"].accepts`, `wait_modes["approve"].produces`} {
		require.Contains(t, changes.String(), "incompatible: changed "+key)
	}
}

func TestPluginDiffDeclarations(t *testing.T) {
	write := func(body string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "plugin.lua")
		script := `return require('kontora').plugin{name='demo',api_version=2,` + body + `}`
		require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
		return path
	}
	const old = `permissions={'state.read','state.write'},
settings={{name='token',type='string',sensitive=true,default='private-old'}},
commands={{id='test',scope='board',label='Test',fields={{name='a',type='int'}},
  result={{name='info',type='object',fields={{name='summary',type='string'}}}},run=function() end}}`
	for _, tc := range []struct {
		name, body, want string
		incompatible     bool
	}{
		{"reorder", strings.Replace(old, "'state.read','state.write'", "'state.write','state.read'", 1), "No declaration changes", false},
		{"optional", strings.Replace(old, "fields={{", "fields={{name='b',type='int'},{", 1), `added commands["test"].fields["b"]`, false},
		{"required", strings.Replace(old, "fields={{", "fields={{name='b',type='int',required=true},{", 1), `added commands["test"].fields["b"]`, true},
		{"type", strings.Replace(old, "type='int'", "type='string'", 1), `changed commands["test"].fields["a"].type`, true},
		{"hidden result", strings.Replace(old, "name='summary'", "name='key',type='credential'},{name='summary'", 1), `changed commands["test"].result["info"].sensitive`, true},
		{"changed secret", strings.Replace(old, "private-old", "private-new", 1), `changed settings["token"].default`, true},
		{"removal", "", `removed commands["test"]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := DiffPlugins(t.Context(), &out, write(old), write(tc.body))
			if tc.incompatible {
				require.ErrorContains(t, err, "incompatible")
			} else {
				require.NoError(t, err)
			}
			require.Contains(t, out.String(), tc.want)
			require.NotContains(t, out.String(), "private-")
		})
	}
}
