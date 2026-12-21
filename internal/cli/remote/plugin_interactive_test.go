package remote

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestInteractivePluginClient(t *testing.T) {
	const id = "R_1-test"
	const ticket = "test 1+2&source=secondary"
	const complete = `{"request_id":"R_1-test","status":"complete","result":{"count":3}}`
	command := pluginwire.CommandRequest{
		Board: "board", Revision: "generation", Source: "primary", Ticket: ticket, TargetRevision: "rev",
		Command: "ci/check", RequestID: id, Confirmed: true, Args: json.RawMessage(`{"build":"123"}`),
	}
	view := pluginwire.ViewRequest{Board: "board", Revision: "generation", Source: "primary", View: "ci/badge", Tickets: []string{ticket, "t-2"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
		assert.Equal(t, "operator", r.Header.Get(web.OperatorTokenHeader))
		assert.Empty(t, r.Header.Get("X-Kontora-Plugin-Features"), "ordinary CLI requests must not opt in")
		if r.Method == http.MethodPost {
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/plugins/diagnostics":
			_, _ = io.WriteString(w, `{"plugins":[{"name":"ci","api_version":2,"grants":["tickets.read"],"worker_resets":3,"logs":[{"at":"2026-12-01T00:00:00Z","message":"worker reset"}]}]}`)
		case "GET /api/plugins/deliveries":
			_, _ = io.WriteString(w, `[{"subscription":"ci/index","identity":"current","event_id":"evt-1","kind":"ticket_created","state":"pending","attempts":1,"created":"2026-12-01T00:00:00Z","next":"2026-12-01T00:01:00Z"}]`)
		case "GET /api/plugins/catalog":
			_, _ = io.WriteString(w, `{"board":"board","revision":"generation","views":[{"id":"ci/badge","commands":["ci/check"]}]}`)
		case "GET /api/plugins/catalog?ticket=test+1%2B2%26source%3Dsecondary":
			_, _ = io.WriteString(w, `{"board":"board","revision":"generation","target_revision":"rev","commands":[{"id":"ci/check","scope":"ticket"}]}`)
		case "POST /api/plugins/view":
			var got pluginwire.ViewRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
			assert.Equal(t, view, got)
			_, _ = io.WriteString(w, `{"components":[{"type":"badge","text":"Passed","tone":"ok"}]}`)
		case "POST /api/plugins/run":
			var got pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
			assert.Equal(t, command, got)
			_, _ = io.WriteString(w, complete)
		case "GET /api/plugins/requests/" + id:
			_, _ = io.WriteString(w, complete)
		default:
			t.Errorf("unexpected plugin request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	client := New(srv.URL, "secret").WithOperatorToken("operator")
	diagnostics, err := client.PluginDiagnostics()
	require.NoError(t, err)
	require.Len(t, diagnostics.Plugins, 1)
	plugin := diagnostics.Plugins[0]
	require.Equal(t, []string{"tickets.read"}, plugin.Grants)
	require.EqualValues(t, 3, plugin.WorkerResets)
	require.Equal(t, "worker reset", plugin.Logs[0].Message)
	rows, err := client.PluginDeliveries()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "evt-1", rows[0].EventID)
	require.Equal(t, "current", rows[0].Identity)
	require.Equal(t, time.Minute, rows[0].Next.Sub(rows[0].Created))
	catalog, err := client.PluginCatalog("")
	require.NoError(t, err)
	require.Equal(t, []string{"ci/check"}, catalog.Views[0].Commands)
	catalog, err = client.PluginCatalog(ticket)
	require.NoError(t, err)
	require.Equal(t, "rev", catalog.TargetRevision)
	require.Equal(t, command.Command, catalog.Commands[0].ID)
	model, err := client.PluginView(view)
	require.NoError(t, err)
	require.Equal(t, []pluginwire.Component{{Type: "badge", Text: "Passed", Tone: "ok"}}, model.Components)
	result, err := client.RunPlugin(command)
	require.NoError(t, err)
	require.Equal(t, "complete", result.Status)
	require.JSONEq(t, `{"count":3}`, string(result.Result))
	stored, err := client.PluginRequest(id)
	require.NoError(t, err)
	require.Equal(t, result, stored)
}

func TestPluginHistoryAndTrace(t *testing.T) {
	const id = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const cursor = "ZYXWVUTSRQPONMLKJIHGFEDCBA"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
		assert.Equal(t, "operator", r.Header.Get(web.OperatorTokenHeader))
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/plugins/history?cursor=" + cursor + "&failures=true&limit=1&plugin=my+ci%26test&ticket=t%2B1%26x%3D2":
			_, _ = io.WriteString(w, `{"omitted":1,"evicted":2,"attempts":[{"trace_id":"`+id+`","outcome":"timeout","decision":"retry","failed":true}],"next_cursor":"`+id+`"}`)
		case "GET /api/plugins/traces/" + id:
			_, _ = io.WriteString(w, `{"trace_id":"`+id+`","phases_ms":{"handler":4},"host":[{"operation":"http","duration_ms":3,"status":"ok","http_status":503}]}`)
		case "GET /api/plugins/traces/" + id + "2":
			_, _ = io.WriteString(w, `{"trace_id":"`+id+`"}`)
		case "GET /api/plugins/history?cursor=" + id, "GET /api/plugins/traces/" + cursor:
			w.WriteHeader(http.StatusGone)
			_, _ = io.WriteString(w, `{"error":"plugin history expired or unavailable"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	client := New(srv.URL, "secret").WithOperatorToken("operator")
	page, err := client.PluginHistory(pluginwire.HistoryQuery{Plugin: "my ci&test", TicketID: "t+1&x=2", Failures: true, Limit: 1, Cursor: cursor})
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Omitted)
	require.EqualValues(t, 2, page.Evicted)
	require.Equal(t, id, page.NextCursor)
	require.Len(t, page.Attempts, 1)
	require.Equal(t, pluginwire.Timeout, page.Attempts[0].Outcome)
	require.Equal(t, pluginwire.Retry, page.Attempts[0].Decision)
	trace, err := client.PluginTrace(page.Attempts[0].TraceID)
	require.NoError(t, err)
	require.Equal(t, 4.0, trace.PhasesMS["handler"])
	require.Equal(t, []pluginwire.HostOperation{{Operation: "http", DurationMS: 3, Status: pluginwire.OK, HTTPStatus: 503}}, trace.Host)
	_, err = client.PluginHistory(pluginwire.HistoryQuery{Cursor: id})
	require.True(t, IsPluginHistoryExpired(err))
	_, err = client.PluginTrace(cursor)
	require.ErrorContains(t, err, "history expired")
	trace, err = client.PluginTrace(id + "2")
	require.ErrorContains(t, err, "requested plugin trace")
	require.Zero(t, trace)
	for _, invalid := range []string{"../run", "request-id", id + "?token=other", strings.ToLower(id)} {
		_, err := client.PluginTrace(invalid)
		require.ErrorContains(t, err, "trace ID")
		_, err = client.PluginHistory(pluginwire.HistoryQuery{Cursor: invalid})
		require.ErrorContains(t, err, "cursor")
	}
}

func TestInteractivePluginControlInspection(t *testing.T) {
	const control = `{"type":"form","row":2,"command":"ci/check","ticket":"one","preset":{"attempt":0,"publish":false},"choices":{"region":["east","west"]}}`
	const model = `{"components":[{"type":"table","columns":["Build"],"rows":[["Zulu"],["Alpha"]],"actions":[` + control + `],"page_size":1,"searchable":true,"sortable":true}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/view":
			_, _ = io.WriteString(w, model)
		case "/api/plugins/run":
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.JSONEq(t, `{"board":"b","source":"primary","revision":"gen","request_id":"r","command":"ci/check","ticket":"one","target_revision":"rev","confirmed":true,"args":{"attempt":0,"publish":false,"region":"east"},"inspection":{"view":"ci/jobs","tickets":["one"],"control":`+control+`}}`, string(body))
			_, _ = io.WriteString(w, `{"request_id":"r","status":"complete"}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	client := New(srv.URL, "")
	view, err := client.PluginView(pluginwire.ViewRequest{Board: "b", Source: "primary", Revision: "gen", View: "ci/jobs", Tickets: []string{"one"}})
	require.NoError(t, err)
	raw, err := json.Marshal(view)
	require.NoError(t, err)
	require.JSONEq(t, model, string(raw))
	_, err = client.RunPlugin(pluginwire.CommandRequest{
		Board: "b", Source: "primary", Revision: "gen", RequestID: "r", Command: "ci/check", Ticket: "one", TargetRevision: "rev", Confirmed: true,
		Args:       json.RawMessage(`{"attempt":0,"publish":false,"region":"east"}`),
		Inspection: &pluginwire.ControlInspection{View: "ci/jobs", Tickets: []string{"one"}, Control: view.Components[0].Actions[0]},
	})
	require.NoError(t, err)
}

func TestInteractivePluginRejectsAmbiguousControls(t *testing.T) {
	for _, field := range []string{`"future_constraint":true`, `"disabled_reason":"blocked","disabled_reason":""`, `"preset":{"job":"a","job":"b"}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"components":[{"type":"button","command":"ci/run",`+field+`}]}`)
		}))
		t.Cleanup(srv.Close)
		result, err := New(srv.URL, "").PluginView(pluginwire.ViewRequest{})
		require.ErrorContains(t, err, "invalid plugin view response")
		require.Zero(t, result)
	}
}

func TestInteractivePluginOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		code                      int
		response, status, wantErr string
	}{
		{"stored failure", 200, `{"request_id":"r","status":"failed","error":{"code":"denied","message":"not granted","retry_after":1000000000}}`, "failed", ""},
		{"stored uncertain", 200, `{"request_id":"r","status":"uncertain","error":{"code":"uncertain","message":"check the target"}}`, "uncertain", ""},
		{"unauthorized", 401, `{"error":"sign in"}`, "", "sign in"},
		{"conflict", 409, `{"error":"stale target"}`, "", "stale target"},
		{"gateway timeout", 504, `{"error":"timeout"}`, "", "outcome unknown"},
		{"missing body", 204, "", "", "outcome unknown"},
		{"truncated", 200, `{"request_id":"r",`, "", "outcome unknown"},
		{"wrong ID", 200, `{"request_id":"other","status":"complete"}`, "", "invalid plugin command response"},
		{"unknown status", 200, `{"request_id":"r","status":"running"}`, "", "invalid plugin command response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.response)
			}))
			defer srv.Close()
			got, err := New(srv.URL, "secret").RunPlugin(pluginwire.CommandRequest{RequestID: "r"})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Equal(t, tc.code == 401, IsUnauthorized(err))
				require.Zero(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.status, got.Status)
			require.NotNil(t, got.Error)
			if tc.status == "failed" {
				require.Equal(t, time.Second, got.Error.RetryAfter)
			}
		})
	}
}

func TestInteractivePluginNoReplay(t *testing.T) {
	var dispatched atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/run":
			dispatched.Add(1)
			conn, _, err := http.NewResponseController(w).Hijack()
			if assert.NoError(t, err) {
				_ = conn.Close()
			}
		case "/api/plugins/requests/r":
			_, _ = io.WriteString(w, `{"request_id":"r","status":"complete"}`)
		default:
			t.Errorf("unexpected plugin request: %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	client := New(srv.URL, "secret")
	_, err := client.RunPlugin(pluginwire.CommandRequest{RequestID: "r"})
	require.ErrorContains(t, err, `outcome unknown; check request "r"`)
	result, err := client.PluginRequest("r")
	require.NoError(t, err)
	require.Equal(t, "complete", result.Status)
	require.EqualValues(t, 1, dispatched.Load())
	for _, id := range []string{"", "..", "../run", "r?token=x", strings.Repeat("x", 129)} {
		_, err := client.PluginRequest(id)
		require.ErrorContains(t, err, "invalid plugin request ID")
	}
}

func TestPluginRedeliveryNoReplay(t *testing.T) {
	testDeliveryNoReplay(t, "redeliver", func(c *Client) error {
		return c.RedeliverPlugin("ci/index", "evt-1")
	})
}

func TestPluginResolutionNoReplay(t *testing.T) {
	testDeliveryNoReplay(t, "resolve-delivery", func(c *Client) error {
		return c.ResolvePluginDelivery(web.PluginResolutionRequest{Subscription: "ci/index", EventID: "evt-1", Identity: "old-v1", Confirmed: true})
	})
}

func testDeliveryNoReplay(t *testing.T, path string, send func(*Client) error) {
	t.Helper()
	for _, tc := range []struct {
		status int
		want   string
	}{
		{0, "outcome unknown"},
		{http.StatusOK, "outcome unknown"},
		{http.StatusRequestTimeout, "outcome unknown"},
		{http.StatusServiceUnavailable, "outcome unknown"},
		{http.StatusUnauthorized, "rejected"},
		{http.StatusConflict, "rejected"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				assert.Equal(t, "operator", r.Header.Get(web.OperatorTokenHeader))
				assert.Equal(t, "POST /api/plugins/"+path, r.Method+" "+r.URL.RequestURI())
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":"rejected"}`)
			}))
			defer srv.Close()
			err := send(New(srv.URL, "").WithOperatorToken("operator"))
			require.ErrorContains(t, err, tc.want)
			if tc.want == "outcome unknown" {
				require.ErrorContains(t, err, "kontora plugin deliveries")
			}
			require.Equal(t, tc.status == http.StatusUnauthorized, IsUnauthorized(err))
			require.EqualValues(t, 1, calls.Load())
		})
	}
}

func TestInteractivePluginJobFailures(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/api/plugins/jobs/expired/cancel":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"job expired"}`)
		case "/api/plugins/jobs/mismatch", "/api/plugins/jobs/mismatch/cancel":
			_, _ = io.WriteString(w, `{"id":"other","status":"cancelled"}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	client := New(srv.URL, "")
	for _, id := range []string{"", "..", "a/b", "a?query"} {
		_, err := client.PluginJob(id)
		require.ErrorContains(t, err, "invalid plugin job ID")
		_, err = client.CancelPluginJob(id)
		require.ErrorContains(t, err, "invalid plugin job ID")
	}
	_, err := client.PluginJob("mismatch")
	require.ErrorContains(t, err, "requested plugin job")
	_, err = client.CancelPluginJob("mismatch")
	require.ErrorContains(t, err, "outcome unknown; inspect kontora plugin job -- mismatch")
	_, err = client.CancelPluginJob("expired")
	require.EqualError(t, err, "job expired")
	require.EqualValues(t, 3, calls.Load())
}

func TestInteractivePluginRedirectPolicy(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	assistant, err := NewAssistant(srv.URL, "secret")
	require.NoError(t, err)
	local, err := NewLocal("localhost", srv.Listener.Addr().(*net.TCPAddr).Port, "secret")
	require.NoError(t, err)
	for _, client := range []*Client{assistant, local, New(srv.URL, "secret")} {
		_, err := client.PluginDiagnostics()
		require.Error(t, err)
		_, err = client.PluginJobs()
		require.Error(t, err)
		_, err = client.PluginJob("job-1")
		require.Error(t, err)
		_, err = client.CancelPluginJob("job-1")
		require.ErrorContains(t, err, "outcome unknown")
		_, err = client.PluginDeliveries()
		require.Error(t, err)
		_, err = client.PluginHistory(pluginwire.HistoryQuery{})
		require.Error(t, err)
		_, err = client.PluginTrace("ABCDEFGHIJKLMNOPQRSTUVWXYZ")
		require.Error(t, err)
		require.ErrorContains(t, client.RedeliverPlugin("ci/index", "evt-1"), "outcome unknown")
		req := web.PluginResolutionRequest{Subscription: "ci/index", EventID: "evt-1", Identity: "old-v1", Confirmed: true}
		require.ErrorContains(t, client.ResolvePluginDelivery(req), "outcome unknown")
		_, err = client.RunPlugin(pluginwire.CommandRequest{RequestID: "r"})
		require.ErrorContains(t, err, "outcome unknown")
	}
	for _, client := range []*Client{assistant, local} {
		transport := client.pluginCommandHTTP.Transport.(*http.Transport)
		require.Nil(t, transport.Proxy)
		require.Zero(t, transport.ResponseHeaderTimeout)
		_, err := client.PluginCatalog("")
		require.Error(t, err)
		_, err = client.PluginView(pluginwire.ViewRequest{})
		require.Error(t, err)
		_, err = client.PluginRequest("r")
		require.Error(t, err)
	}
	_, err = local.pluginCommandHTTP.Transport.(*http.Transport).DialContext(t.Context(), "tcp", "example.com:80")
	require.ErrorContains(t, err, "refusing non-loopback")
	require.False(t, redirected.Load())
}

func TestInteractivePluginMutationGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/run":
			t.Error("plugin command bypassed the write guard")
		case "/api/plugins/view":
			_, _ = io.WriteString(w, `{"components":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"request_id":"r","status":"complete"}`)
	}))
	defer srv.Close()
	refused := errors.New("test guard refused")
	client, err := NewLocal("localhost", srv.Listener.Addr().(*net.TCPAddr).Port, "secret")
	require.NoError(t, err)
	client.GuardMutations(func(func() error) error { return refused })
	_, err = client.PluginCatalog("")
	require.NoError(t, err)
	_, err = client.PluginRequest("r")
	require.NoError(t, err)
	_, err = client.PluginView(pluginwire.ViewRequest{})
	require.NoError(t, err)
	_, err = client.RunPlugin(pluginwire.CommandRequest{RequestID: "r"})
	require.ErrorIs(t, err, refused)
	req := web.PluginResolutionRequest{Subscription: "ci/index", EventID: "evt-1", Identity: "old-v1"}
	require.ErrorContains(t, client.ResolvePluginDelivery(req), "confirmed")
	req.Confirmed = true
	require.ErrorIs(t, client.ResolvePluginDelivery(req), refused)
	_, err = client.CancelPluginJob("job-1")
	require.ErrorIs(t, err, refused)
}
