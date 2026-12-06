package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

func bugHuntCLIConfig(t *testing.T, board string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	data := fmt.Appendf(nil, "tickets_dir: %q\nlogs_dir: %q\nprojects:\n  demo: {path: %q}\nagents:\n  fake: {binary: unused}\n", board, t.TempDir(), t.TempDir())
	require.NoError(t, os.WriteFile(p, data, 0o600))
	return p
}

func TestBugHuntC1EditTrailingStoreFlags(t *testing.T) {
	for _, flag := range []string{"--tickets-dir", "--config"} {
		t.Run(flag, func(t *testing.T) {
			orig, target := t.TempDir(), t.TempDir()
			configPath := bugHuntCLIConfig(t, orig)
			value := target
			if flag == "--config" {
				value = bugHuntCLIConfig(t, target)
			}
			const name = "edit-001.md"
			content := []byte("---\nid: edit-001\nstatus: open\n---\n# Original\n")
			for _, board := range []string{orig, target} {
				require.NoError(t, os.WriteFile(filepath.Join(board, name), content, 0o600))
			}
			editor := filepath.Join(t.TempDir(), "editor")
			require.NoError(t, os.WriteFile(editor, []byte("#!/bin/sh\nprintf '\\nEdited ticket.\\n' >> \"$1\"\n"), 0o700))
			out, err := runCLI(t, []string{config.PathEnvVar + "=" + configPath, "EDITOR=" + editor}, "edit", "edit-001", flag, value)
			require.NoError(t, err, out)
			old, err := os.ReadFile(filepath.Join(orig, name))
			require.NoError(t, err)
			assert.Equal(t, content, old)
			updated, err := os.ReadFile(filepath.Join(target, name))
			require.NoError(t, err)
			assert.Contains(t, string(updated), "Edited ticket.")
		})
	}
}

func TestBugHuntC2FlagOnlyVerbsRejectPositionals(t *testing.T) {
	for _, tc := range []struct{ verb, flag string }{
		{"ls", "--json"}, {"archive", "--dry-run"}, {"stats", "--range=all"},
		{"estimate-compaction", "--top=1"}, {"start", "--port=9090"},
		{"config edit", "--help"},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			missing := filepath.Join(t.TempDir(), "missing.yaml")
			args := append(strings.Fields(tc.verb), "--config", missing, "open", tc.flag)
			out, diagnostics, err := runCLISeparated(t, []string{"EDITOR=false"}, nil, args...)
			require.Error(t, err)
			assert.Empty(t, out)
			assert.Contains(t, diagnostics, `unexpected argument "open"`)
		})
	}
}

func TestBugHuntC3ListValidatesConfiguredProject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/config":
			_ = json.NewEncoder(w).Encode(web.ConfigInfo{Projects: []web.ProjectInfo{{Name: "demo"}}})
		case "/api/tickets":
			_, _ = w.Write([]byte(`{"tickets":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	for _, mode := range []struct{ name, flag, value string }{
		{"local", "--config", bugHuntCLIConfig(t, t.TempDir())}, {"remote", "--url", srv.URL},
	} {
		t.Run(mode.name, func(t *testing.T) {
			args := []string{"ls", mode.flag, mode.value, "--json", "--project"}
			out, diagnostics, err := runCLISeparated(t, nil, nil, append(args, "demoo")...)
			require.Error(t, err)
			assert.Empty(t, out)
			assert.Contains(t, diagnostics, `unknown project "demoo"`)
			out, diagnostics, err = runCLISeparated(t, nil, nil, append(args, "demo")...)
			require.NoError(t, err, diagnostics)
			assert.JSONEq(t, `[]`, out)
		})
	}
}

func TestBugHuntV7SessionsRejectExplicitNegativeRun(t *testing.T) {
	for _, value := range []string{"-1", "-5"} {
		out, diagnostics, err := runCLISeparated(t, nil, nil, "sessions", "test-001", "--run="+value)
		require.Error(t, err)
		assert.Empty(t, out)
		assert.Contains(t, diagnostics, "must be a non-negative integer")
	}
}

func TestBugHuntV7SessionsRunZeroIsAFilter(t *testing.T) {
	board := t.TempDir()
	cfg := bugHuntCLIConfig(t, board)
	const body = `---
id: test-001
status: done
kontora: true
history:
  - {stage: build, agent: fake, run: 0}
  - {stage: build, agent: fake, run: 1}
---
# Test session selection
`
	require.NoError(t, os.WriteFile(filepath.Join(board, "test-001.md"), []byte(body), 0o600))
	args := []string{"sessions", "test-001", "--config", cfg}
	out, err := runCLI(t, nil, args...)
	require.NoError(t, err, out)
	assert.Len(t, strings.Split(strings.TrimSpace(out), "\n"), 2)
	out, err = runCLI(t, nil, append(args, "--run=0")...)
	require.NoError(t, err, out)
	require.Len(t, strings.Split(strings.TrimSpace(out), "\n"), 1)
	require.GreaterOrEqual(t, len(strings.Fields(out)), 2)
	assert.Equal(t, []string{"build", "0"}, strings.Fields(out)[:2])
}

func TestBugHuntV8RemoteNamedLogsRequireExactStage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tickets":
			_, _ = w.Write([]byte(`{"tickets":[{"id":"log-001"}]}`))
		case "/api/tickets/log-001/logs":
			assert.Equal(t, "missing-stage", r.URL.Query().Get("stage"))
			assert.Equal(t, "true", r.URL.Query().Get("stage_only"))
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"log not found"}`))
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	out, diagnostics, err := runCLISeparated(t, nil, nil, "logs", "log-001", "--url", srv.URL, "--stage", "missing-stage")
	require.Error(t, err)
	assert.Empty(t, out)
	assert.Contains(t, diagnostics, `logs for stage "missing-stage": log not found`)
}

func TestBugHuntB2LifecycleHelp(t *testing.T) {
	for _, tc := range []struct{ verb, want string }{
		{"workflow-restart", "cannot use this command on its own ticket"},
		{"workflow-recover", "cannot use this command on its own ticket"},
		{"release", "cannot release its own wait or publish deployment receipts"},
	} {
		out, err := runCLI(t, nil, tc.verb, "--help")
		require.NoError(t, err, out)
		assert.Contains(t, out, tc.want)
	}
}
