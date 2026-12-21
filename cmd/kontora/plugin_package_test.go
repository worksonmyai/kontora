package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPluginPackageCommands(t *testing.T) {
	dir := t.TempDir()
	plugins := filepath.Join(dir, "plugins")
	config := filepath.Join(dir, "config.yaml")
	const broken = "plugins: ["
	require.NoError(t, os.WriteFile(config, []byte(broken), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ci.lua"), []byte(`error("do not evaluate")`), 0o600))
	run := func(ok bool, args ...string) string {
		t.Helper()
		out, err := runCLIInDir(t, dir, []string{"KONTORA_CONFIG=" + config}, nil, append([]string{"plugin"}, args...)...)
		if ok {
			require.NoError(t, err, out)
		} else {
			requirePluginExit1(t, err, out)
		}
		return strings.TrimSpace(out)
	}
	digest := run(true, "pack", "ci.lua", "--output", "ci.tar")
	data, err := os.ReadFile(filepath.Join(dir, "ci.tar"))
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(data)), digest)
	require.Equal(t, digest, run(true, "verify", "ci.tar"))
	require.Equal(t, digest, run(true, "verify", "--sha256", digest, "ci.tar"))
	require.Contains(t, run(false, "install", "ci.tar", "--plugins-dir", plugins), "requires --sha256")
	require.Contains(t, run(false, "install", "ci.tar", "--sha256", strings.Repeat("0", 64), "--plugins-dir", plugins), "mismatch")
	require.NoDirExists(t, plugins)
	want := "package: packages/" + digest
	require.Contains(t, run(true, "install", "ci.tar", "--sha256", digest, "--plugins-dir", plugins), want)
	require.Contains(t, run(true, "rollback", "--plugins-dir", plugins, digest), want)
	cfg, err := os.ReadFile(config)
	require.NoError(t, err)
	require.Equal(t, broken, string(cfg))
	installed := filepath.Join(plugins, "packages", digest)
	board := filepath.Join(dir, "board")
	require.NoError(t, os.Mkdir(board, 0700))
	require.NoError(t, os.WriteFile(config, fmt.Appendf(nil, "agents: {claude: {binary: claude}}\ntickets_dir: %s\nlogs_dir: %s/logs\nplugins_dir: %s\nplugins: {ci: {%s}}\n", board, dir, plugins, want), 0600))
	require.Contains(t, run(true, "installed", "--plugins-dir", plugins), "version unavailable")
	require.Contains(t, run(true, "dependencies", "ci", "--config", config, "--json"), `"name":"ci"`)
	for _, tc := range []struct {
		env, want string
		args      []string
	}{
		{"KONTORA_URL=https://example.com", "remote mode", []string{"installed", "--plugins-dir", plugins}},
		{"KONTORA_URL=https://example.com", "remote mode", []string{"uninstall", digest, "--apply", "--exclusive", "--backup", "copy.tar", "--plugins-dir", plugins, "--config", config}},
		{"KONTORA_TICKET_ID=tst-running", "stage agent", []string{"install", "ci.tar", "--sha256", digest, "--plugins-dir", plugins}},
		{"KONTORA_TICKET_ID=tst-running", "stage agent", []string{"disable", "ci", "--apply", "--config", config}},
		{"KONTORA_TICKET_ID=tst-running", "stage agent", []string{"uninstall", digest, "--apply", "--exclusive", "--backup", "copy.tar", "--plugins-dir", plugins, "--config", config}},
		{"KONTORA_TICKET_ID=tst-running", "stage agent", []string{"import", "selection.json"}},
		{"KONTORA_TICKET_ID=tst-running", "stage agent", []string{"export", "--output", "selection.json", "--config", config}},
	} {
		out, err := runCLIInDir(t, dir, []string{tc.env}, nil, append([]string{"plugin"}, tc.args...)...)
		requirePluginExit1(t, err, out)
		require.Contains(t, out, tc.want)
	}
	hash := run(true, "export", "--config", config, "--output", "selection.json")
	require.Contains(t, run(true, "import", "selection.json", "--sha256", hash, "--archives-dir", filepath.Join(plugins, "packages"), "--plugins-dir", filepath.Join(dir, "new")), "Config unchanged")
	require.Contains(t, run(true, "disable", "ci", "--config", config), "preview")
	require.Contains(t, run(false, "uninstall", digest, "--config", config, "--plugins-dir", plugins), "referenced")
	require.Contains(t, run(true, "disable", "ci", "--config", config, "--apply"), "config backup")
	require.Contains(t, run(true, "installed", "--config", config), "unused by the supplied configs")
	require.Contains(t, run(false, "uninstall", digest, "--config", config, "--plugins-dir", plugins, "--apply"), "--exclusive")
	require.Contains(t, run(true, "uninstall", digest, "--config", config, "--plugins-dir", plugins, "--apply", "--exclusive", "--backup", "copy.tar"), "applied")
	require.NoFileExists(t, installed)
	require.Contains(t, run(true, "install", "copy.tar", "--plugins-dir", plugins, "--sha256", digest), want)
	require.NoError(t, os.Remove(installed))
	require.NoError(t, os.WriteFile(installed, []byte("return {}"), 0o600))
	require.Contains(t, run(false, "rollback", "--plugins-dir", plugins, digest), "mismatch")
}
