package configload

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginStateVersionReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	source := filepath.Join(dir, "probe.lua")
	stateDir := pluginStateDir(dir, "CI")
	state := filepath.Join(stateDir, "state.json")
	writePackage := func(version int) {
		t.Helper()
		script := fmt.Sprintf(`local k = require('kontora')
return k.plugin{name='probe', api_version=2, required_features={'state_store'}, state_version=%d,
  permissions={'state.read'}, waits={{mode='test', default_poll='1m', ports={'pass'},
    probe=function() return {summary=k.state.get('value')} end}}}`, version)
		require.NoError(t, os.WriteFile(source, []byte(script), 0o600))
	}
	const input = "agents: {claude: {binary: claude}}\nplugins_dir: %q\nplugins: {CI: {package: probe.lua, grants: [state.read]}}\n"
	require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, input, dir), 0o600))
	writePackage(1)
	cfg, err := Load(path)
	require.NoError(t, err)
	require.NoDirExists(t, stateDir)

	require.NoError(t, os.MkdirAll(stateDir, 0o700))
	legacy := []byte(`{"value": "accepted"}`)
	require.NoError(t, os.WriteFile(state, legacy, 0o600))
	loader := Loader{PluginsDir: cfg.PluginsDir}
	assertRejected := func(version int, original []byte) {
		t.Helper()
		want := fmt.Sprintf("required state version %d", version)
		require.ErrorContains(t, loader.Validate(cfg), want)
		_, rejected, err := loader.LoadPlugins(t.Context(), path)
		require.ErrorContains(t, err, want)
		require.ErrorContains(t, err, stateDir)
		var failure *catalog.ScriptError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, "CI", failure.Name)
		require.Nil(t, rejected)
		after, err := os.ReadFile(state)
		require.NoError(t, err)
		require.Equal(t, original, after)
	}
	assertRejected(1, legacy)
	files, err := os.ReadDir(stateDir)
	require.NoError(t, err)
	require.Len(t, files, 1)

	_, err = lua.MigrateState(t.Context(), stateDir, 0, 1, []byte(`[]`))
	require.NoError(t, err)
	_, active, err := loader.LoadPlugins(t.Context(), path)
	require.NoError(t, err)
	defer active.Close()
	require.Equal(t, 1, active["CI"].Descriptor.StateVersion)
	migrated, err := os.ReadFile(state)
	require.NoError(t, err)

	// A reload still uses the running daemon's state directory after an edit to plugins_dir.
	require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, input, t.TempDir()), 0o600))
	for _, version := range []int{2, 0} {
		writePackage(version)
		assertRejected(version, migrated)
	}
	result, err := active["CI"].Runtime.Probe(t.Context(), lua.ProbeInput{Mode: "test"})
	require.NoError(t, err)
	require.Equal(t, "accepted", result.Summary)

	require.NoError(t, os.WriteFile(source, []byte(validScript), 0o600))
	_, err = LoadConfigured(t.Context(), "CI", source, config.Plugin{Path: source}, lua.Options{StateDir: stateDir})
	require.ErrorContains(t, err, "required state version 0")
}

func TestLegacyScriptFilenameAsPluginKey(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "ci.lua")
	require.NoError(t, os.WriteFile(script, []byte(validScript), 0o600))
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, "agents: {claude: {binary: claude}}\nplugins_dir: %q\nplugins: {ci.lua: {path: ci.lua}}\n", dir), 0o600))
	cfg, plugins, err := (Loader{}).LoadPlugins(t.Context(), path)
	require.NoError(t, err)
	defer plugins.Close()
	plugin := plugins["ci.lua"]
	loader := Loader{Describe: func(context.Context, string, string) (pluginwire.Descriptor, error) {
		return plugin.Descriptor, nil
	}}
	require.NoError(t, loader.Validate(cfg))
	specs := map[string]registry.Spec{"ci.lua": plugin.Spec(cfg.Plugins["ci.lua"])}
	require.NoError(t, CheckPluginStates(t.Context(), dir, specs))

	// Do not swallow ENOTDIR for an unrelated file at the state directory.
	other := filepath.Join(dir, "other.lua")
	require.NoError(t, os.WriteFile(other, []byte(validScript), 0o600))
	_, err = LoadScript(t.Context(), "ci.lua", other, script)
	require.ErrorContains(t, err, "plugin state")
	data, err := os.ReadFile(script)
	require.NoError(t, err)
	require.Equal(t, validScript, string(data))
}

func TestPluginStateCheckDoesNotRepair(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "probe.lua")
	require.NoError(t, os.WriteFile(path, []byte(validScript), 0o600))
	state := filepath.Join(dir, "state.json")
	broken := []byte(`{"value":`)
	require.NoError(t, os.WriteFile(state, broken, 0o600))
	entry := config.Plugin{Path: path}
	opts := lua.Options{StateDir: dir}
	_, err := LoadConfigured(t.Context(), "ci", path, entry, opts)
	require.ErrorContains(t, err, "corrupt plugin state")

	opts.MemoryState, err = lua.NewMemoryState(nil)
	require.NoError(t, err)
	plugin, err := LoadConfigured(t.Context(), "ci", path, entry, opts)
	require.NoError(t, err)
	require.NoError(t, plugin.Runtime.Close(t.Context()))
	after, err := os.ReadFile(state)
	require.NoError(t, err)
	require.Equal(t, broken, after)
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, files, 1)
}

func TestPluginStateVersionValidation(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "ci")
	require.NoError(t, os.Mkdir(stateDir, 0o700))
	state := filepath.Join(stateDir, "state.json")
	require.NoError(t, os.WriteFile(state, []byte(`{}`), 0o600))
	input := fmt.Sprintf("agents: {claude: {binary: claude}}\nplugins_dir: %q\nplugins: {ci: {package: ci.lua}}\n", dir)
	desc := pluginwire.Descriptor{APIVersion: 2, StateVersion: 1}
	loader := Loader{Describe: func(context.Context, string, string) (pluginwire.Descriptor, error) { return desc, nil }}
	_, err := loader.LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "requires state_store")
	desc.RequiredFeatures = []string{"state_store"}
	_, err = loader.LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "stored state version 0")
	desc.APIVersion = 1
	_, err = loader.LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "requires API 2")
}
