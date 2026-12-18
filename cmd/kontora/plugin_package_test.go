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
	require.NoError(t, os.Remove(installed))
	require.NoError(t, os.WriteFile(installed, []byte("return {}"), 0o600))
	require.Contains(t, run(false, "rollback", "--plugins-dir", plugins, digest), "mismatch")
}
