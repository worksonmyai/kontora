package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/creack/pty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/web"
)

type exactRunLogService struct {
	evidenceService
	getLogs func(web.LogQuery) (string, error)
}

func (s exactRunLogService) GetLogs(q web.LogQuery) (string, error) { return s.getLogs(q) }

func TestCLILogsExactRunZero(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		logError      error
	}{
		{name: "first capture", content: "first occurrence\n  indented line\n"},
		{name: "unretained run", logError: web.ErrLogNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := startCLIHTTPServer(t, exactRunLogService{getLogs: func(q web.LogQuery) (string, error) {
				assert.Equal(t, web.LogQuery{ID: evidenceTicketID, Stage: "review", Run: new(0)}, q)
				return tc.content, tc.logError
			}})
			out, stderr, err := runCLISeparated(t, env, nil, "logs", "tst-evid", "--stage", "review", "--run", "0")
			if tc.logError != nil {
				require.Error(t, err)
				assert.Empty(t, out)
				assert.Contains(t, stderr, tc.logError.Error())
				return
			}
			require.NoError(t, err, stderr)
			assert.Equal(t, tc.content, out)
		})
	}
}

func TestCLILogsExactRunRejectsOlderDaemon(t *testing.T) {
	var logRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		switch r.URL.Path {
		case "/api/tickets":
			_, _ = fmt.Fprint(w, `{"tickets":[{"id":"tst-log"}]}`)
		case "/api/tickets/tst-log/logs":
			logRequests.Add(1)
			assert.Equal(t, "run=0&stage=review", r.URL.RawQuery)
			_, _ = fmt.Fprint(w, `{"content":"latest log"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	out, stderr, err := runCLISeparated(t, []string{"KONTORA_URL=" + srv.URL}, nil, "logs", "tst-log", "--stage", "review", "--run=0")
	require.Error(t, err)
	assert.Empty(t, out)
	assert.Contains(t, stderr, "did not confirm the requested log occurrence")
	assert.EqualValues(t, 1, logRequests.Load(), "do not retry without exact selection")
}

func TestCLILocalLogsExactRunVerifiesBoard(t *testing.T) {
	for _, sameBoard := range []bool{true, false} {
		name := "different board"
		if sameBoard {
			name = "matching board"
		}
		t.Run(name, func(t *testing.T) {
			store, dir := t.TempDir(), t.TempDir()
			served := store
			if !sameBoard {
				served = t.TempDir()
			}
			require.NoError(t, os.WriteFile(filepath.Join(store, "tst-log.md"),
				[]byte("---\nid: tst-log\nstatus: done\n---\n# Log fixture\n"), 0o600))
			logDir := filepath.Join(dir, "logs", "tst-log")
			require.NoError(t, os.MkdirAll(logDir, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(logDir, "review.log"), []byte("latest disk log\n"), 0o600))
			var verified atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				switch r.URL.Path {
				case "/api/config":
					verified.Store(true)
					_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: served})
				case "/api/tickets/tst-log/logs":
					assert.True(t, sameBoard, "never fetch logs from a different board")
					assert.True(t, verified.Load())
					assert.Equal(t, "run=0&stage=review", r.URL.RawQuery)
					_, _ = fmt.Fprint(w, `{"content":"first occurrence\n","stage":"review","run":0}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			cfg := writeRunInspectionConfig(t, dir, store, srv)

			out, stderr, err := runCLISeparated(t, nil, nil, "logs", "tst-lo", "--config", cfg, "--stage", "review")
			require.NoError(t, err, stderr)
			assert.Equal(t, "latest disk log\n", out)
			assert.False(t, verified.Load(), "logs without --run read from disk")

			out, stderr, err = runCLISeparated(t, nil, nil, "logs", "tst-lo", "--config", cfg, "--stage", "review", "--run", "0")
			assert.True(t, verified.Load())
			if !sameBoard {
				require.Error(t, err)
				assert.Empty(t, out)
				assert.Contains(t, stderr, "does not match requested board")
				return
			}
			require.NoError(t, err, stderr)
			assert.Equal(t, "first occurrence\n", out)
		})
	}
}

func TestCLIRunInspectionRejectsIncompleteSelectionBeforeRequests(t *testing.T) {
	srv := noRequestFixture(t)
	env := []string{"KONTORA_URL=" + srv.URL}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "logs with no stage", args: []string{"logs", "tst", "--run=0"}, want: "--run requires a valid --stage"},
		{name: "logs with invalid stage", args: []string{"logs", "tst", "--stage=../review", "--run=0"}, want: "--run requires a valid --stage"},
		{name: "logs with negative run", args: []string{"logs", "tst", "--stage=review", "--run=-1"}, want: "non-negative integer"},
		{name: "activity with no stage", args: []string{"activity", "tst", "--run=0"}, want: "--run requires --stage"},
		{name: "activity with empty stage", args: []string{"activity", "tst", "--stage=", "--run=1"}, want: "--run requires --stage"},
		{name: "activity with negative run", args: []string{"activity", "tst", "--stage=review", "--run=-1"}, want: "non-negative integer"},
		{name: "preview with no node", args: []string{"workflow-restart", "tst", "--preview"}, want: "--preview requires --from NODE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, stderr, err := runCLISeparated(t, env, nil, tc.args...)
			require.Error(t, err)
			assert.Empty(t, out)
			assert.Contains(t, stderr, tc.want)
		})
	}
}

func TestCLIRunInspectionJSONReturnsDaemonPayload(t *testing.T) {
	for _, tc := range []struct {
		name              string
		args              []string
		path, query, body string
	}{
		{
			name: "structured events with named stage defaulting to run zero",
			args: []string{"activity", "tst-log", "--stage=review", "--json"},
			path: "/api/tickets/tst-log/activity", query: "stage=review",
			body: `{"source":"events","stage":"review","run":0,"live":true,"offset":2,"tape":{"events":[{"kind":"text","text":"check ready"}]},"extra_field":123}`,
		},
		{
			name: "stale plaintext with explicit occurrence",
			args: []string{"activity", "tst-log", "--stage=review & test", "--run=2", "--json"},
			path: "/api/tickets/tst-log/activity", query: "run=2&stage=review+%26+test",
			body: `{"source":"log","stage":"review & test","run":2,"stale":true,"content":"shared log\n","content_size":11}`,
		},
		{
			name: "stats with filters",
			args: []string{"stats", "--range=1w", "--project=Research & Design", "--pipeline=review+ship", "--json"},
			path: "/api/stats", query: "pipeline=review%2Bship&project=Research+%26+Design&range=1w",
			body: `{"window":{"days":7},"totals":{"shipped":2,"runs":5},"live":{"running":1},"extra_field":null}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				if r.URL.Path == "/api/tickets" {
					_, _ = fmt.Fprint(w, `{"tickets":[{"id":"tst-log"}]}`)
					return
				}
				assert.Equal(t, tc.path, r.URL.Path)
				assert.Equal(t, tc.query, r.URL.RawQuery)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)

			pager := filepath.Join(t.TempDir(), "pager")
			require.NoError(t, os.WriteFile(pager, []byte("#!/bin/sh\necho 'pager ran' >&2\n"), 0o700))
			env := []string{"KONTORA_URL=" + srv.URL, "KONTORA_PAGER=" + pager, "TERM=dumb"}
			out, stderr, err := runCLISeparated(t, env, nil, tc.args...)
			require.NoError(t, err, stderr)
			assert.JSONEq(t, tc.body, out)
			assert.Empty(t, stderr)

			// A pager writes a marker to stderr if the terminal path starts it.
			ptmx, tty, err := pty.Open()
			require.NoError(t, err)
			defer ptmx.Close()
			defer tty.Close()
			require.NoError(t, pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80}))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, buildKontora(t), tc.args...)
			cmd.Env = cliTestEnv(t, env)
			var diagnostics bytes.Buffer
			cmd.Stdout, cmd.Stderr = tty, &diagnostics
			require.NoError(t, cmd.Run(), diagnostics.String())
			assert.Empty(t, diagnostics.String())
		})
	}
}

func TestCLIWorkflowRestartPreviewMakesNoApplyRequest(t *testing.T) {
	var previews atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		switch r.URL.Path {
		case "/api/tickets":
			_, _ = fmt.Fprint(w, `{"tickets":[{"id":"graph-123"}]}`)
		case "/api/tickets/graph-123/workflow-restart-preview":
			previews.Add(1)
			assert.Equal(t, "node=route", r.URL.RawQuery)
			_, _ = fmt.Fprint(w, `{"node":"route","node_type":"router","exits":[{"port":"complete","to":"review"}],"first":"review","first_type":"agent","preview_token":"not-for-printing","warnings":["Previous outputs are not copied."]}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	out, stderr, err := runCLISeparated(t, []string{"KONTORA_URL=" + srv.URL}, nil, "workflow-restart", "graph-123", "--from", "route", "--preview")
	require.NoError(t, err, stderr)
	assert.EqualValues(t, 1, previews.Load())
	assert.Equal(t, "start:  route (router)\nexits:  complete -> review\nfirst:  review (agent)\nwarning: Previous outputs are not copied.\n", out)
}
