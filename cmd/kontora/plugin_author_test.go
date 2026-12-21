package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
)

func TestPluginPackageStarters(t *testing.T) {
	for _, kind := range cli.PluginTemplates {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "starter")
			out, err := runCLI(t, nil, "plugin", "new", "--package", dir, "--template", kind)
			require.NoError(t, err, out)
			out, err = runCLI(t, nil, "plugin", "test", dir)
			require.NoError(t, err, out)
			require.Contains(t, out, "tests/"+kind+".json: OK: example-"+kind)
		})
	}
}

func TestPluginNewPackageErrors(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "demo")
	for _, args := range [][]string{
		{"--package", dir}, {"--template", "wait", dir},
		{"--package", dir, "--template", "../action"},
		{"--package", dir, "--template", "wait", "--action"},
		{"--package", dir, "--template", "wait", "extra.lua"},
	} {
		out, err := runCLI(t, nil, append([]string{"plugin", "new"}, args...)...)
		requirePluginExit1(t, err, out)
		require.NoDirExists(t, dir)
	}
	require.NoError(t, os.Mkdir(dir, 0o700))
	out, err := runCLI(t, nil, "plugin", "new", "--package", dir, "--template", "action")
	requirePluginExit1(t, err, out)
	require.Contains(t, out, "file exists")
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, files)
}

func TestPluginOfflineChecks(t *testing.T) {
	root := t.TempDir()
	write := func(name, script string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(script), 0o600))
	}
	write("config.yaml", "invalid: [")
	env := []string{"KONTORA_CONFIG=" + filepath.Join(root, "config.yaml"), "KONTORA_URL=http://127.0.0.1:1"}
	const start = `local k = require('kontora')
return k.plugin{name='demo',api_version=2,doctor=function() error('must not run') end,`
	write("old", start+`permissions={'state.read'},actions={{name='ship',inputs={'commit'},ports={'done'},run=function() end}}}`)
	write("new", start+`permissions={'exec:*'},actions={{name='ship',ports={'ok'},run=function() end}}}`)
	write("invalid", start+`permissions={'missing'}}`)
	for _, tc := range []struct {
		args []string
		fail bool
		want []string
	}{
		{[]string{"lint", "new"}, false, []string{"OK: new", "exec:*", "without configuration"}},
		{[]string{"lint", "invalid"}, true, []string{"permissions", "missing"}},
		{[]string{"diff", "old", "old"}, false, []string{"No declaration changes", "without configuration"}},
		{[]string{"diff", "old", "new"}, true, []string{`added permissions["exec:*"]`, `removed permissions["state.read"]`, `removed actions["ship"].inputs["commit"]`, `added actions["ship"].ports["ok"]`, "incompatible", "without configuration"}},
		{[]string{"diff", "old", "invalid"}, true, []string{"permissions", "missing"}},
	} {
		out, err := runCLIInDir(t, root, env, nil, append([]string{"plugin"}, tc.args...)...)
		if tc.fail {
			requirePluginExit1(t, err, out)
		} else {
			require.NoError(t, err, out)
		}
		for _, want := range tc.want {
			require.Contains(t, out, want)
		}
	}
}
