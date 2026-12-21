package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginExplainWaitEvidence(t *testing.T) {
	const saved = `{
		"id":"t-1", "status":"paused", "stage":"https://example.invalid/?token=SECRET_STAGE", "pipeline":"verify",
		"title":"SECRET_TITLE", "body":"SECRET_BODY", "last_error":"SECRET_ERROR",
		"inputs":{"token":"SECRET_INPUT"}, "history":[{"summary":"SECRET_HISTORY"}],
		"graph_execution":{"execution_id":"exec-2", "revision":7, "current_node":"checks",
			"wait_history":[{"output":"SECRET_PREVIOUS"}], "wake":{"output":"SECRET_WAKE"},
			"wait":{"id":"wait-2", "execution_id":"exec-2", "node_id":"checks", "kind":"forge/checks",
				"phase":"pending", "poll_count":4, "next_poll":"2026-12-01T10:01:00Z", "deadline":"2026-12-01T11:00:00Z",
				"command":"SECRET_COMMAND", "probe_summary":"SECRET_SUMMARY", "probe_error":"SECRET_PROBE",
				"output":"SECRET_OUTPUT", "log_path":"SECRET_PATH", "worktree":"SECRET_WORKTREE", "next":"SECRET_NEXT",
				"receipt":{"reason":"SECRET_REASON"}, "inputs":{"outputs":{"value":"SECRET_VALUE"}}}}}`
	const cursor = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const previous = `[
		{"ticket_id":"t-1","kind":"probe","execution_id":"exec-1","wait_id":"wait-2","decision":"released"},
		{"ticket_id":"t-1","kind":"probe","execution_id":"exec-2","wait_id":"wait-1","decision":"disarmed"},
		{"ticket_id":"t-1","kind":"subscription","execution_id":"exec-2","wait_id":"wait-2","trace_id":"` + cursor + `"}]`
	const matching = `{"attempts":[{"ticket_id":"t-1","kind":"probe","execution_id":"exec-2","wait_id":"wait-2",
		"outcome":"ok","decision":"discarded","error":"SECRET_LUA"}]}`
	for _, tc := range []struct {
		name, first, next, status string
		current, historical       int
	}{
		{"revisited wait", `{"attempts":` + previous + `}`, "", "missing", 0, 3},
		{"empty history", `{"attempts":[],"evicted":5,"omitted":1}`, "", "missing", 0, 0},
		{"match on next page", `{"attempts":` + previous + `,"next_cursor":"` + cursor + `"}`, matching, "matched", 1, 3},
		{"expired while paging", `{"attempts":` + previous + `,"next_cursor":"` + cursor + `"}`, "expired", "missing", 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "Bearer credential", r.Header.Get("Authorization"))
				switch r.Method + " " + r.URL.RequestURI() {
				case "GET /api/ticket/t-1":
					_, _ = io.WriteString(w, saved)
				case "GET /api/plugins/history?limit=100&ticket=t-1":
					_, _ = io.WriteString(w, tc.first)
				case "GET /api/plugins/history?cursor=" + cursor + "&limit=100&ticket=t-1":
					if tc.next == "expired" {
						w.WriteHeader(http.StatusGone)
					}
					_, _ = io.WriteString(w, tc.next)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			var buf bytes.Buffer
			require.NoError(t, PluginExplain(remote.New(srv.URL, "credential"), "t-1", &buf))
			require.NotContains(t, buf.String(), "SECRET_")
			var got pluginExplanation
			require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
			require.Equal(t, "paused", got.Saved.Status)
			require.Empty(t, got.Saved.Stage)
			require.Equal(t, "verify", got.Saved.Pipeline)
			require.NotNil(t, got.Saved.GraphExecution)
			require.EqualValues(t, 7, got.Saved.GraphExecution.Revision)
			wait := got.Saved.GraphExecution.Wait
			require.NotNil(t, wait)
			require.Equal(t, "wait-2", wait.ID)
			require.Equal(t, 4, wait.PollCount)
			require.Equal(t, 1, wait.NextPoll.Minute())
			require.Equal(t, 11, wait.Deadline.Hour())
			require.Equal(t, tc.status, got.CurrentWaitHistory)
			require.Equal(t, tc.next == "expired", got.HistoryExpired)
			require.Len(t, got.HistoricalAttempts, tc.historical)
			require.Len(t, got.CurrentWaitAttempts, tc.current)
			if tc.current != 0 {
				require.Equal(t, pluginwire.Discarded, got.CurrentWaitAttempts[0].Decision)
			}
		})
	}
}

func TestPluginExplainRechecksWaitAfterPaging(t *testing.T) {
	const cursor = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const released = `{"ticket_id":"t-1","kind":"probe","execution_id":"exec","wait_id":"wait-1","decision":"released"}`
	const pending = `{"ticket_id":"t-1","kind":"probe","execution_id":"exec","wait_id":"wait-2","decision":"pending"}`
	var advanced atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/api/ticket/t-1":
			wait := "wait-1"
			if advanced.Load() {
				wait = "wait-2"
			}
			fmt.Fprintf(w, `{"id":"t-1","graph_execution":{"execution_id":"exec","wait":{"id":%q,"execution_id":"exec","kind":"forge/checks"}}}`, wait)
		case "/api/plugins/history?limit=100&ticket=t-1":
			if advanced.Load() {
				fmt.Fprintf(w, `{"attempts":[%s,%s],"evicted":2}`, pending, released)
				return
			}
			fmt.Fprintf(w, `{"attempts":[%s],"next_cursor":%q}`, pending, cursor)
		case "/api/plugins/history?cursor=" + cursor + "&limit=100&ticket=t-1":
			advanced.Store(true)
			fmt.Fprintf(w, `{"attempts":[%s]}`, released)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var buf bytes.Buffer
	require.NoError(t, PluginExplain(remote.New(srv.URL, ""), "t-1", &buf))
	var got pluginExplanation
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	require.Equal(t, "wait-2", got.Saved.GraphExecution.Wait.ID)
	require.EqualValues(t, 2, got.Evicted)
	require.Equal(t, "matched", got.CurrentWaitHistory)
	require.Len(t, got.CurrentWaitAttempts, 1)
	require.Equal(t, "wait-2", got.CurrentWaitAttempts[0].WaitID)
	require.Len(t, got.HistoricalAttempts, 1)
	require.Equal(t, "wait-1", got.HistoricalAttempts[0].WaitID)
}

func TestPluginExplainUnstableTicket(t *testing.T) {
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ticket/t-1":
			n := reads.Add(1)
			if n > 3 {
				t.Error("kept retrying a changing ticket")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintf(w, `{"id":"t-1","graph_execution":{"execution_id":"exec","wait":{"id":"wait-1","execution_id":"exec","kind":"forge/checks","poll_count":%d}}}`, n)
		case "/api/plugins/history":
			w.WriteHeader(http.StatusGone)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var buf bytes.Buffer
	err := PluginExplain(remote.New(srv.URL, ""), "t-1", &buf)
	require.ErrorContains(t, err, "ticket changed")
	require.Empty(t, buf.String())
}

func TestPluginExplainBoundsHistoryPages(t *testing.T) {
	var pages atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ticket/t-1":
			_, _ = io.WriteString(w, `{"id":"t-1"}`)
		case "/api/plugins/history":
			n := pages.Add(1)
			if n > 10 {
				t.Error("requested more pages than the daemon retains")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintf(w, `{"next_cursor":"ABCDEFGHIJKLMNOPQRSTUVWXY%c"}`, 'A'+n)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var buf bytes.Buffer
	err := PluginExplain(remote.New(srv.URL, ""), "t-1", &buf)
	require.ErrorContains(t, err, "history")
	require.Empty(t, buf.String())
}

func TestPluginExplainRefusedHistoryIsNotMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/ticket/t-1":
			_, _ = io.WriteString(w, `{"id":"t-1","status":"paused"}`)
		case "GET /api/plugins/history":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
	}))
	defer srv.Close()
	var buf bytes.Buffer
	err := PluginExplain(remote.New(srv.URL, ""), "t-1", &buf)
	require.True(t, remote.IsUnauthorized(err))
	require.Empty(t, buf.String())
}

func TestPluginExplainRequiresExactPrimaryTicket(t *testing.T) {
	for _, body := range []string{`{"id":"t-10"}`, `{"id":"t-1","source":"secondary"}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "GET /api/ticket/t-1", r.Method+" "+r.URL.RequestURI())
			_, _ = io.WriteString(w, body)
		}))
		var buf bytes.Buffer
		err := PluginExplain(remote.New(srv.URL, ""), "t-1", &buf)
		srv.Close()
		require.ErrorContains(t, err, "primary")
		require.Empty(t, buf.String())
	}
}
