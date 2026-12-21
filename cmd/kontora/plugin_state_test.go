package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
)

func TestPluginStateOfflineMigration(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	legacy := []byte("{ \"old\": \"private value\" }\n")
	require.NoError(t, os.WriteFile(state, legacy, 0o600))
	config := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(config, []byte("plugins: ["), 0o600))
	run := func(args ...string) string {
		t.Helper()
		out, err := runCLI(t, []string{"KONTORA_CONFIG=" + config}, append([]string{"plugin", "state"}, args...)...)
		require.NoError(t, err, out)
		require.NotContains(t, out, "private value")
		return out
	}
	var info lua.StateInfo
	require.NoError(t, json.Unmarshal([]byte(run("inspect", dir)), &info))
	require.Equal(t, lua.StateInfo{Exists: true, Keys: 1, Bytes: int64(len(legacy))}, info)

	changes := filepath.Join(t.TempDir(), "changes.json")
	require.NoError(t, os.WriteFile(changes, []byte(`[{"op":"delete","key":"old"},{"op":"set","key":"new","value":{"status":"ready"}}]`), 0o600))
	var result struct {
		From, To int
		Backup   string
	}
	out := run("migrate", dir, "--from", "0", "--to", "1", "--changes", changes)
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	require.Equal(t, 0, result.From)
	require.Equal(t, 1, result.To)
	backup, err := os.ReadFile(result.Backup)
	require.NoError(t, err)
	require.Equal(t, legacy, backup)
	firstBackup := result.Backup
	out = run("migrate", dir, "--from", "1", "--to", "2")
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	require.NotEqual(t, firstBackup, result.Backup)
	require.FileExists(t, result.Backup)
	require.NoError(t, json.Unmarshal([]byte(run("inspect", dir)), &info))
	require.Equal(t, 2, info.Version)
	require.Equal(t, 1, info.Keys)
	opts := lua.Options{StateDir: dir, StateVersion: 2}
	value, err := opts.AccessState(t.Context(), "get", "new", nil, nil)
	require.NoError(t, err)
	require.JSONEq(t, `{"status":"ready"}`, string(value))

	require.NoError(t, os.Rename(firstBackup, state))
	require.NoError(t, json.Unmarshal([]byte(run("inspect", dir)), &info))
	require.Equal(t, 0, info.Version)
	opts.StateVersion = 0
	value, err = opts.AccessState(t.Context(), "get", "old", nil, nil)
	require.NoError(t, err)
	require.JSONEq(t, `"private value"`, string(value))
}

func TestPluginStateRejectsInvalidMigration(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	original := []byte(`{"original":1}`)
	require.NoError(t, os.WriteFile(state, original, 0o600))
	changes := filepath.Join(t.TempDir(), "changes.json")
	require.NoError(t, os.WriteFile(changes, []byte(`{"op":"delete","key":"original"}`), 0o600))
	large := filepath.Join(t.TempDir(), "large.json")
	require.NoError(t, os.WriteFile(large, append([]byte(`[]`), bytes.Repeat([]byte(" "), 1<<20)...), 0o600))
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing directory", []string{"migrate", "--from", "0", "--to", "1"}},
		{"missing source version", []string{"migrate", dir, "--to", "1"}},
		{"missing target version", []string{"migrate", dir, "--from", "0"}},
		{"negative version", []string{"migrate", dir, "--from", "-1", "--to", "1"}},
		{"wrong source version", []string{"migrate", dir, "--from", "1", "--to", "2"}},
		{"not an array", []string{"migrate", dir, "--from", "0", "--to", "1", "--changes", changes}},
		{"not a file", []string{"migrate", dir, "--from", "0", "--to", "1", "--changes", dir}},
		{"too large", []string{"migrate", dir, "--from", "0", "--to", "1", "--changes", large}},
		{"inspect with migration flags", []string{"inspect", dir, "--from", "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runCLI(t, nil, append([]string{"plugin", "state"}, tc.args...)...)
			requirePluginExit1(t, err, out)
			after, err := os.ReadFile(state)
			require.NoError(t, err)
			require.Equal(t, original, after)
			files, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, files, 1)
		})
	}
	out, err := runCLI(t, []string{"KONTORA_URL=http://127.0.0.1:1"}, "plugin", "state", "migrate", dir, "--from", "0", "--to", "1")
	requirePluginExit1(t, err, out)
	require.Contains(t, out, "not available in remote mode")
}
