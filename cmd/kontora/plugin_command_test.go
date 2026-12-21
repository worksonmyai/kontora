package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

const pluginTestCatalog = `{"board":"board-1","revision":"generation-2","target_revision":"ticket-3","commands":[
	{"id":"ci/refresh","label":"Refresh","scope":"ticket","confirmation":"Refresh checks?","effects":["contact provider"],
	 "fields":[{"name":"runs","type":"int","min":1,"default":3,"doc":"Recent runs"}],"result":[]},
	{"id":"ci/sync","label":"Sync","scope":"board","fields":[],"result":[]}
],"views":[],"forms":[]}`

func TestPluginCommandDiscoveryAndDispatch(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer credential", r.Header.Get("Authorization"))
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/plugins/catalog?ticket=tst-1":
			switch posts.Load() {
			case 0:
				fmt.Fprint(w, pluginTestCatalog)
			case 1:
				fmt.Fprint(w, strings.Replace(pluginTestCatalog, "ticket-3", "ticket-4", 1))
			default:
				fmt.Fprint(w, `{"board":"board-1","revision":"generation-3","target_revision":"ticket-4","commands":[]}`)
			}
		case "POST /api/plugins/run":
			posts.Add(1)
			var req pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, pluginwire.CommandRequest{
				Board: "board-1", Revision: "generation-2", Source: "primary", Ticket: "tst-1", TargetRevision: "ticket-3",
				Command: "ci/refresh", RequestID: "req-123", Confirmed: true, Args: json.RawMessage(`{"runs":2}`),
			}, req)
			fmt.Fprint(w, `{"request_id":"req-123","status":"complete","result":{"state":"passing"}}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := []string{"KONTORA_URL=" + srv.URL, "KONTORA_TOKEN=credential", "KONTORA_ASSISTANT_THREAD=thread"}
	out, err := runCLI(t, env, "plugin", "catalog", "--ticket", "tst-1")
	require.NoError(t, err, out)
	require.JSONEq(t, pluginTestCatalog, out)
	args := []string{"plugin", "run", "--ticket", "tst-1", "ci/refresh", "--args", `{"runs":2}`, "--confirm", "--request-id", "req-123"}
	stdout, stderr, err := runCLISeparated(t, env, nil, args...)
	require.NoError(t, err, stderr)
	assert.Equal(t, "request_id: req-123\nrevision: generation-2\ntarget_revision: ticket-3\n", stderr)
	assert.JSONEq(t, `{"request_id":"req-123","status":"complete","result":{"state":"passing"}}`, stdout)
	args = append(args, "--revision", "generation-2", "--target-revision", "ticket-3")
	for _, change := range []string{"ticket edit", "plugin removal"} {
		got, stderr, err := runCLISeparated(t, env, nil, args...)
		require.NoError(t, err, "retry after %s: %s", change, stderr)
		assert.Equal(t, "request_id: req-123\n", stderr)
		assert.JSONEq(t, stdout, got)
	}
	assert.EqualValues(t, 3, posts.Load())
}

func TestPluginInspectionCLI(t *testing.T) {
	const traceID = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const page = `{"started_at":"2026-12-01T10:00:00Z","omitted":1,"evicted":2,"attempts":[],"next_cursor":"` + traceID + `"}`
	const trace = `{"plugin":"my ci","kind":"probe","trace_id":"` + traceID + `","decision":"retry","outcome":"timeout","failed":true,"started_at":"2026-12-01T10:01:00Z","elapsed_ms":5,"phases_ms":{"handler":4},"host":[{"operation":"http","duration_ms":3,"status":"ok","http_status":503}],"host_omitted":0}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer credential", r.Header.Get("Authorization"))
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/plugins/history?plugin=my+ci", "GET /api/plugins/history?failures=true":
			fmt.Fprint(w, page)
		case "GET /api/plugins/history?cursor=" + traceID + "&limit=1&plugin=my+ci", "GET /api/plugins/history?cursor=" + traceID + "&failures=true&limit=100":
			w.WriteHeader(http.StatusGone)
			fmt.Fprint(w, `{"error":"plugin history expired or unavailable"}`)
		case "GET /api/plugins/traces/" + traceID:
			fmt.Fprint(w, strings.TrimSuffix(trace, "}")+`,"error":"SECRET_ERROR","args":"SECRET_ARGS","payload":"SECRET_PAYLOAD"}`)
		case "GET /api/ticket/t-1":
			fmt.Fprint(w, `{"id":"t-1","status":"done","body":"SECRET_BODY"}`)
		case "GET /api/plugins/history?limit=100&ticket=t-1":
			fmt.Fprint(w, `{"started_at":"2026-12-01T10:00:00Z","attempts":[]}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := []string{"KONTORA_URL=" + srv.URL, "KONTORA_TOKEN=credential", "KONTORA_ASSISTANT_THREAD=thread"}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"history", "my ci"}, page},
		{[]string{"failures"}, page},
		{[]string{"trace", traceID}, trace},
		{[]string{"explain", "--ticket=t-1"}, `{"saved":{"id":"t-1","status":"done"},"history_started_at":"2026-12-01T10:00:00Z","omitted":0,"evicted":0,"current_wait_history":"no_plugin_wait","current_wait_attempts":[],"historical_attempts":[]}`},
	} {
		out, err := runCLI(t, env, append([]string{"plugin"}, tc.args...)...)
		require.NoError(t, err, out)
		assert.JSONEq(t, tc.want, out)
	}
	for _, args := range [][]string{
		{"plugin", "history", "--limit=1", "my ci", "--cursor", traceID},
		{"plugin", "failures", "--cursor=" + traceID, "--limit", "100"},
	} {
		stdout, stderr, err := runCLISeparated(t, env, nil, args...)
		require.Error(t, err)
		assert.Empty(t, stdout)
		assert.Contains(t, stderr, "history expired")
	}
}

func TestPluginInspectionArgs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid command sent %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	const cursor = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	for _, args := range [][]string{
		{"history"}, {"history", ""}, {"history", " ci"}, {"history", "ci/probe"}, {"history", "ci", "extra"},
		{"history", "ci", "--limit", "0"}, {"history", "ci", "--limit=101"}, {"history", "ci", "--limit=1", "--limit=2"},
		{"history", "ci", "--cursor="}, {"history", "ci", "--cursor=bad"}, {"history", "ci", "--ticket=t-1"},
		{"failures", "ci"}, {"failures", "--limit=0x10"}, {"failures", "--cursor", cursor, "--cursor", cursor},
		{"trace"}, {"trace", "../id"}, {"trace", cursor, "extra"}, {"trace", cursor, "--limit=1"},
		{"explain"}, {"explain", "t-1"}, {"explain", "--ticket="}, {"explain", "--ticket=../id"},
		{"explain", "--ticket=t-1", "--ticket=t-2"}, {"explain", "--ticket=t-1", "--source=primary"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			out, err := runCLI(t, []string{"KONTORA_URL=" + srv.URL}, append([]string{"plugin"}, args...)...)
			require.Error(t, err, out)
		})
	}
}

func TestPluginCommandValidation(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/plugins/catalog" {
			posts.Add(1)
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("ticket") == "unversioned" {
			fmt.Fprint(w, `{"board":"board-1","revision":"generation-2"}`)
			return
		}
		fmt.Fprint(w, pluginTestCatalog)
	}))
	defer srv.Close()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"refresh"}, "PLUGIN/COMMAND"},
		{[]string{"ci/missing"}, "unknown plugin command"},
		{[]string{"ci/refresh"}, "requires --ticket"},
		{[]string{"ci/refresh", "--ticket", "unversioned", "--confirm"}, "ticket revision"},
		{[]string{"ci/refresh", "--ticket", "tst-1"}, `Refresh checks?`},
		{[]string{"ci/refresh", "--ticket", "tst-1", "--target-revision", "old", "--confirm"}, "ticket changed"},
		{[]string{"ci/refresh", "--ticket", "tst-1", "--args", `{"runs":0}`, "--confirm"}, "--args"},
		{[]string{"ci/sync", "--revision", "old"}, "catalog changed"},
		{[]string{"ci/sync", "--ticket", "tst-1"}, "board command"},
		{[]string{"ci/sync", "--target-revision", "old"}, "board command"},
		{[]string{"ci/sync", "--args", `null`}, "JSON object"},
		{[]string{"ci/sync", "--args", `{"x":1,"x":2}`}, "unique keys"},
		{[]string{"ci/sync", "--args", `{"unexpected":1}`}, "unexpected"},
		{[]string{"ci/sync", "--request-id", "../id"}, "invalid plugin request ID"},
		{[]string{"ci/sync", "--request-id="}, "--request-id"},
		{[]string{"ci/sync", "--request-id", "req-1", "--request-id", "req-2"}, "--request-id"},
		{[]string{"ci/sync", "--source", "other"}, "source"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			args := append([]string{"plugin", "run"}, tc.args...)
			out, err := runCLI(t, []string{"KONTORA_URL=" + srv.URL}, args...)
			require.Error(t, err, out)
			assert.Contains(t, out, tc.want)
		})
	}
	assert.Zero(t, posts.Load())
}

func TestPluginCommandRecovery(t *testing.T) {
	var posts, catalogs atomic.Int32
	requests := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/plugins/catalog":
			catalogs.Add(1)
			fmt.Fprint(w, pluginTestCatalog)
		case "POST /api/plugins/run":
			var req pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Empty(t, req.Ticket)
			assert.Empty(t, req.TargetRevision)
			assert.JSONEq(t, `{}`, string(req.Args))
			if posts.Add(1) == 1 {
				requests <- req.RequestID
			}
			panic(http.ErrAbortHandler)
		default:
			assert.Equal(t, http.MethodGet, r.Method)
			id, ok := strings.CutPrefix(r.URL.Path, "/api/plugins/requests/")
			assert.True(t, ok)
			fmt.Fprintf(w, `{"request_id":%q,"status":"complete","result":{"count":7}}`, id)
		}
	}))
	defer srv.Close()
	stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "run", "ci/sync", "--url", srv.URL)
	require.Error(t, err)
	assert.Empty(t, stdout)
	require.EqualValues(t, 1, posts.Load(), stderr)
	id := <-requests
	require.NotEmpty(t, id)
	assert.Contains(t, stderr, "request_id: "+id)
	assert.Contains(t, stderr, "kontora plugin request")
	out, err := runCLI(t, nil, "plugin", "request", id, "--url", srv.URL)
	require.NoError(t, err, out)
	assert.JSONEq(t, fmt.Sprintf(`{"request_id":%q,"status":"complete","result":{"count":7}}`, id), out)
	assert.EqualValues(t, 1, catalogs.Load())
	assert.EqualValues(t, 1, posts.Load())
}

func TestPluginCommandNonSuccess(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{401, `{"error":"authentication required"}`, "authentication required"},
		{409, `{"error":"ticket changed"}`, "ticket changed"},
		{403, `{"error":"denied\u001b[2J"}`, "denied"},
		{200, `{"request_id":"abc","status":"failed","error":{"code":"denied","message":"not permitted"}}`, "failed"},
		{200, `{"request_id":"abc","status":"uncertain","error":{"code":"uncertain","message":"no response"}}`, "uncertain"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					fmt.Fprint(w, pluginTestCatalog)
					return
				}
				posts.Add(1)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "run", "ci/sync", "--url", srv.URL, "--request-id", "abc")
			require.Error(t, err)
			assert.Contains(t, stderr, tc.want)
			assert.NotContains(t, stderr, "\x1b")
			if tc.status == http.StatusOK {
				assert.JSONEq(t, tc.body, stdout)
			} else {
				assert.Empty(t, stdout)
			}
			assert.EqualValues(t, 1, posts.Load())
		})
	}
}

func TestPluginCommandRejectsUnsafeResult(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"request_id":"abc","status":"complete","result":{"state":"\u001b[2Jhidden"}}`)
	}))
	defer srv.Close()
	stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "request", "--url", srv.URL, "--", "abc")
	require.Error(t, err)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "invalid plugin result")
	assert.NotContains(t, stderr, "hidden")
}

func TestPluginDeliveriesCLI(t *testing.T) {
	const deliveries = `[
		{"subscription":"ci/index","identity":"current","event_id":"evt-1","kind":"ticket_created","state":"failed","reason":"callback failed","attempts":5,"created":"2026-12-01T00:00:00Z"},
		{"subscription":"ci/index","identity":"old-v1","event_id":"evt-2","kind":"ticket_created","state":"cancelled","attempts":0,"created":"2026-12-01T00:00:00Z","resolved_at":"2026-12-01T01:00:00Z","resolution":"operator reconciled"}
	]`
	var reads, posts, resolutions atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer credential", r.Header.Get("Authorization"))
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/plugins/deliveries":
			reads.Add(1)
			fmt.Fprint(w, deliveries)
		case "POST /api/plugins/redeliver":
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			var req map[string]string
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, map[string]string{"subscription": "ci/index", "event_id": "evt-1"}, req)
			if posts.Add(1) == 1 {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":"delivery is no longer exhausted"}`)
		case "POST /api/plugins/resolve-delivery":
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			var req map[string]any
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, map[string]any{"subscription": "ci/index", "event_id": "evt-3", "identity": "old-v1", "confirmed": true}, req)
			if resolutions.Add(1) == 1 {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":"delivery already resolved"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := []string{"KONTORA_URL=" + srv.URL, "KONTORA_TOKEN=credential", "KONTORA_ASSISTANT_THREAD=test"}
	out, err := runCLI(t, env, "plugin", "deliveries")
	require.NoError(t, err, out)
	assert.JSONEq(t, deliveries, out)
	assert.Zero(t, posts.Load())
	out, err = runCLI(t, env, "plugin", "redeliver", "ci/index", "evt-1")
	require.NoError(t, err, out)
	assert.Empty(t, out)
	out, err = runCLI(t, nil, "plugin", "redeliver", "ci/index", "--url", srv.URL, "evt-1", "--token", "credential")
	require.Error(t, err)
	assert.Contains(t, out, "no longer exhausted")
	out, err = runCLI(t, env, "plugin", "resolve-delivery", "ci/index", "evt-3", "--identity", "old-v1", "--confirm")
	require.NoError(t, err, out)
	assert.Empty(t, out)
	out, err = runCLI(t, nil, "plugin", "resolve-delivery", "--confirm", "ci/index", "--identity=old-v1", "evt-3", "--url", srv.URL, "--token", "credential")
	require.Error(t, err)
	assert.Contains(t, out, "delivery already resolved")
	assert.EqualValues(t, 2, resolutions.Load())
	assert.EqualValues(t, 1, reads.Load())
	assert.EqualValues(t, 2, posts.Load())
}

func TestPluginDiagnosticsCLI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET /api/plugins/diagnostics", r.Method+" "+r.URL.RequestURI())
		assert.Equal(t, "Bearer credential", r.Header.Get("Authorization"))
		fmt.Fprint(w, `{"plugins":[{"name":"ci","version":"2.1","permissions":["tickets.read","state.read"],"grants":["state.read"],"logs":[{"message":"worker reset"}]},{"name":"other"}]}`)
	}))
	defer srv.Close()
	for _, tc := range []struct{ args, want, omit string }{
		{"inspect", "other", "credential"},
		{"inspect ci", "2.1", "other"},
		{"permissions ci", "tickets.read", "worker reset"},
		{"logs ci", "worker reset", "tickets.read"},
	} {
		out, err := runCLI(t, []string{"KONTORA_URL=" + srv.URL, "KONTORA_TOKEN=credential"}, strings.Fields("plugin "+tc.args)...)
		require.NoError(t, err, out)
		require.True(t, json.Valid([]byte(out)))
		require.Contains(t, out, tc.want)
		require.NotContains(t, out, tc.omit)
	}
}

func TestPluginAuthorCLI(t *testing.T) {
	path := "../../docs/examples/plugins/forge-ci"
	out, err := runCLI(t, nil, "plugin", "test", path, filepath.Join(path, "tests/checks.json"))
	require.NoError(t, err, out)
	require.Equal(t, "OK: forge-ci (5 steps)", strings.TrimSpace(out))
	out, err = runCLI(t, nil, "plugin", "schema", "--lua", path)
	require.NoError(t, err, out)
	require.Contains(t, out, "---@meta")
	require.Contains(t, out, "Kontora.CommandResult_refresh")
}

func TestPluginCommandGuards(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	assistant := []string{"KONTORA_ASSISTANT_THREAD=test", "KONTORA_URL=" + srv.URL, "KONTORA_TOKEN=private"}
	stage := []string{"KONTORA_TICKET_ID=tst-running", "KONTORA_URL=" + srv.URL}
	for _, tc := range []struct {
		env, args []string
		want      string
	}{
		{assistant, []string{"plugin", "jobs", "--url="}, "cannot override"},
		{assistant, []string{"plugin", "job", "../id"}, "invalid plugin job ID"},
		{assistant, []string{"plugin", "cancel-job", "id", "--token=other"}, "cannot override"},
		{assistant, []string{"plugin", "cancel-job"}, "JOB_ID"},
		{assistant, []string{"plugin", "jobs", "other"}, "unexpected argument"},
		{stage, []string{"plugin", "cancel-job", "id"}, "stage agent"},
		{assistant, []string{"plugin", "deliveries", "--url="}, "cannot override"},
		{assistant, []string{"plugin", "redeliver", "ci/index", "evt-1", "--token=other"}, "cannot override"},
		{assistant, []string{"plugin", "redeliver", "index", "evt-1"}, "PLUGIN/SUBSCRIPTION"},
		{assistant, []string{"plugin", "redeliver", "ci/index", ""}, "event_id"},
		{assistant, []string{"plugin", "redeliver", "ci/index"}, "EVENT_ID"},
		{assistant, []string{"plugin", "resolve-delivery", "ci/index", "evt-1", "--identity=old", "--confirm", "--url="}, "cannot override"},
		{assistant, []string{"plugin", "resolve-delivery", "ci/index", "evt-1", "--confirm"}, "--identity"},
		{assistant, []string{"plugin", "resolve-delivery", "ci/index", "evt-1", "--identity", "old"}, "--confirm"},
		{assistant, []string{"plugin", "resolve-delivery", "ci/index", "evt-1", "--identity=old", "--confirm=false"}, "--confirm"},
		{assistant, []string{"plugin", "resolve-delivery", "ci/index", "evt-1", "--identity=old", "--identity=new", "--confirm"}, "--identity"},
		{assistant, []string{"plugin", "resolve-delivery", "ci/index", "evt-1", "--identity= old", "--confirm"}, "identity"},
		{assistant, []string{"plugin", "resolve-delivery", "index", "evt-1", "--identity=old", "--confirm"}, "PLUGIN/SUBSCRIPTION"},
		{assistant, []string{"plugin", "resolve-delivery", "ci/index", "../id", "--identity=old", "--confirm"}, "event_id"},
		{assistant, []string{"plugin", "resolve-delivery", "ci/index", "--identity=old", "--confirm"}, "EVENT_ID"},
		{stage, []string{"plugin", "resolve-delivery", "ci/index", "evt-1", "--identity=old", "--confirm"}, "stage agent"},
		{assistant, []string{"plugin", "deliveries", "ci/index"}, "unexpected argument"},
		{stage, []string{"plugin", "redeliver", "ci/index", "evt-1"}, "stage agent"},
		{assistant, []string{"plugin", "run", "ci/sync", "--token=other"}, "cannot override"},
		{assistant, []string{"plugin", "request", "abc", "--url="}, "cannot override"},
		{assistant, []string{"plugin", "catalog", "--url=http://localhost:9000"}, "cannot override"},
		{[]string{"KONTORA_ASSISTANT_THREAD=test"}, []string{"plugin", "run", "ci/sync"}, "daemon listener"},
		{stage, []string{"plugin", "run", "ci/sync"}, "stage agent"},
		{stage, []string{"plugin", "run", "ci/refresh", "--ticket", "tst-running", "--confirm"}, "stage agent"},
		{assistant, []string{"ls", "--tui"}, "Assistant"},
		{stage, []string{"ls", "--tui"}, "stage agents"},
	} {
		out, err := runCLI(t, tc.env, tc.args...)
		require.Error(t, err, out)
		assert.Contains(t, out, tc.want)
		assert.NotContains(t, out, "private")
	}
	out, err := runCLI(t, stage, "plugin", "resolve-delivery", "--help")
	require.NoError(t, err, out)
	assert.Contains(t, out, "PLUGIN/SUBSCRIPTION EVENT_ID --identity ID --confirm")
	assert.Contains(t, out, "not available to stage agents")
	assert.Zero(t, calls.Load())
}

func TestPluginCommandLocalRouting(t *testing.T) {
	dir := t.TempDir()
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer local", r.Header.Get("Authorization"))
		switch r.Method + " " + r.URL.Path {
		case "GET /api/config":
			fmt.Fprintf(w, `{"tickets_dir":%q}`, dir)
		case "GET /api/plugins/catalog":
			fmt.Fprint(w, pluginTestCatalog)
		case "POST /api/plugins/run":
			posts.Add(1)
			fmt.Fprint(w, `{"request_id":"req-1","status":"complete","result":{}}`)
		case "POST /api/plugins/resolve-delivery":
			posts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	path := filepath.Join(dir, "draft.yaml")
	draft := fmt.Sprintf("tickets_dir: %q\nweb: {port: %s, token: local}\nplugins: {ci: {package: missing}}\n", dir, port)
	resolve := []string{"plugin", "resolve-delivery", "ci/index", "evt-1", "--identity", "old", "--confirm", "--config", path}
	wrongBoard := strings.Replace(draft, dir, t.TempDir(), 1)
	require.NoError(t, os.WriteFile(path, []byte(wrongBoard), 0o600))
	out, err := runCLI(t, nil, resolve...)
	require.Error(t, err, out)
	assert.Contains(t, out, "does not match requested board")
	assert.Zero(t, posts.Load())
	require.NoError(t, os.WriteFile(path, []byte(draft), 0o600))
	out, err = runCLI(t, nil, resolve...)
	require.NoError(t, err, out)
	args := []string{"plugin", "run", "ci/sync", "--config", path, "--request-id", "req-1"}
	out, err = runCLI(t, nil, args...)
	require.NoError(t, err, out)
	unlock, err := ticket.LockTransferSource(dir)
	require.NoError(t, err)
	defer unlock()
	out, err = runCLI(t, nil, args...)
	require.Error(t, err, out)
	assert.Contains(t, out, "board authority is active")
	out, err = runCLI(t, nil, "plugin", "redeliver", "ci/index", "evt-1", "--config", path)
	require.Error(t, err, out)
	assert.Contains(t, out, "board authority is active")
	out, err = runCLI(t, nil, resolve...)
	require.Error(t, err, out)
	assert.Contains(t, out, "board authority is active")
	out, err = runCLI(t, nil, "plugin", "cancel-job", "J-1", "--config", path)
	require.Error(t, err, out)
	assert.Contains(t, out, "board authority is active")
	assert.EqualValues(t, 2, posts.Load())
}
