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

func TestPluginPinnedDependencies(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		path := filepath.Join(dir, "demo", name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
	}
	const dep = `return "demo"`
	write("deps/shared.lua", dep)
	write("dependencies.json", fmt.Sprintf(`{"libraries":{"lib/name.lua":{"path":"deps/shared.lua","sha256":"%x"}}}`, sha256.Sum256([]byte(dep))))
	write("plugin.lua", `return require("kontora").plugin{api_version=2, name=require("name")}`)
	run := func(args ...string) string {
		t.Helper()
		out, err := runCLIInDir(t, dir, nil, nil, append([]string{"plugin"}, args...)...)
		require.NoError(t, err, out)
		return strings.TrimSpace(out)
	}
	require.Contains(t, run("check", "demo"), "OK:")
	digest := run("pack", "demo", "--output", "demo.tar")
	require.Equal(t, digest, run("verify", "demo.tar"))
	require.Contains(t, run("install", "demo.tar", "--plugins-dir", dir, "--sha256", digest), "package: packages/"+digest)
	write("deps/shared.lua", `return "changed"`)
	for _, args := range [][]string{{"plugin", "check", "demo"}, {"plugin", "pack", "demo", "--output", "changed.tar"}} {
		out, err := runCLIInDir(t, dir, nil, nil, args...)
		requirePluginExit1(t, err, out)
		require.Contains(t, out, "deps/shared.lua")
		require.Contains(t, out, "SHA-256 mismatch")
	}
	require.NoFileExists(t, filepath.Join(dir, "changed.tar"))
	require.Contains(t, run("check", "packages/"+digest), "OK:")
}
