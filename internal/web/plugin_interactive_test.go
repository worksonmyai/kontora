package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	pluginTestTraceID   = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	pluginRedeliverBody = `{"subscription":"ci/index","event_id":"evt-1"}`
	pluginResolveBody   = `{"subscription":"ci/index","event_id":"evt-1","identity":"old-v1","confirmed":true}`
	pluginRunBody       = `{"board":"b","revision":"r","source":"primary","command":"ci/check","request_id":"R-1"}`
	pluginViewBody      = `{"board":"b","revision":"r","source":"primary","view":"ci/badge","tickets":["t-2","t-1"]}`
)

type interactivePluginStub struct {
	TicketService
	calls  []any
	result pluginwire.CommandResponse
	rows   []pluginwire.DeliveryStatus
	record *observe.Recorder
	err    error
}

func (s *interactivePluginStub) PluginCatalog(_ context.Context, id string) (pluginwire.PluginCatalog, error) {
	s.calls = append(s.calls, id)
	return pluginwire.PluginCatalog{Board: "b", Revision: "r", TargetRevision: "rev-1", Commands: []pluginwire.CommandDescriptor{}, Views: []pluginwire.ViewDescriptor{}, Forms: []pluginwire.SettingsForm{}}, s.err
}

func (s *interactivePluginStub) RunPlugin(_ context.Context, req pluginwire.CommandRequest) (pluginwire.CommandResponse, error) {
	s.calls = append(s.calls, req)
	return s.result, s.err
}

func (s *interactivePluginStub) PluginRequest(_ context.Context, id string) (pluginwire.CommandResponse, error) {
	s.calls = append(s.calls, id)
	return s.result, s.err
}

func (s *interactivePluginStub) PluginView(_ context.Context, req pluginwire.ViewRequest) (pluginwire.ViewResponse, error) {
	s.calls = append(s.calls, req)
	return pluginwire.ViewResponse{Components: []pluginwire.Component{{Type: "badge", Ticket: "t-1", Text: "passed"}}}, s.err
}

func (s *interactivePluginStub) PluginDiagnostics(context.Context) (pluginwire.Diagnostics, error) {
	s.calls = append(s.calls, "diagnostics")
	return pluginwire.Diagnostics{Plugins: []pluginwire.PluginDiagnostics{}}, s.err
}

func (s *interactivePluginStub) PluginHistory(_ context.Context, q pluginwire.HistoryQuery) (pluginwire.History, error) {
	s.calls = append(s.calls, q)
	if s.record != nil {
		return s.record.History(q)
	}
	return pluginwire.History{}, s.err
}

func (s *interactivePluginStub) PluginTrace(_ context.Context, id string) (pluginwire.Trace, error) {
	s.calls = append(s.calls, id)
	if s.record != nil {
		return s.record.Trace(id)
	}
	return pluginwire.Trace{}, s.err
}

func (s *interactivePluginStub) PluginDeliveries(context.Context) ([]pluginwire.DeliveryStatus, error) {
	s.calls = append(s.calls, "deliveries")
	return s.rows, s.err
}

func (s *interactivePluginStub) RedeliverPlugin(_ context.Context, subscription, eventID string) error {
	s.calls = append(s.calls, PluginRedeliveryRequest{Subscription: subscription, EventID: eventID})
	return s.err
}

func (s *interactivePluginStub) ResolvePluginDelivery(_ context.Context, subscription, eventID, identity string) error {
	s.calls = append(s.calls, []string{subscription, eventID, identity})
	return s.err
}

func pluginTestServer(t *testing.T, svc TicketService, token string, opts ...ServerOption) *Server {
	t.Helper()
	srv, err := New(svc, NewSSEBroker(), "127.0.0.1", 0, token, []string{testBoardHost, "other.example"}, "", slog.New(slog.DiscardHandler), opts...)
	require.NoError(t, err)
	return srv
}

func pluginHTTP(srv *Server, path, body string, headers ...string) *httptest.ResponseRecorder {
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	r := httptest.NewRequest(method, testBoardOrigin+"/api/plugins/"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w, r)
	return w
}

func TestInteractivePluginRoutes(t *testing.T) {
	svc := &interactivePluginStub{result: pluginwire.CommandResponse{RequestID: "R-1", Status: "complete", Result: json.RawMessage(`{"ok":true}`)}}
	srv := pluginTestServer(t, svc, "secret")
	run := strings.TrimSuffix(pluginRunBody, "}") + `,"ticket":"t-1","target_revision":"rev-1","confirmed":true,"args":{"branch":"main"}}`
	const complete = `{"request_id":"R-1","status":"complete","result":{"ok":true}}`
	for _, tc := range []struct{ path, body, want string }{
		{"catalog?ticket=t-1", "", `{"board":"b","revision":"r","target_revision":"rev-1","commands":[],"views":[],"forms":[]}`},
		{"view", pluginViewBody, `{"components":[{"type":"badge","text":"passed","ticket":"t-1"}]}`},
		{"run", run, complete},
		{"requests/R-1", "", complete},
		{"diagnostics", "", `{"plugins":[]}`},
	} {
		w := pluginHTTP(srv, tc.path, tc.body, "Authorization", "Bearer secret")
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.JSONEq(t, tc.want, w.Body.String())
	}
	require.Equal(t, []any{
		"t-1",
		pluginwire.ViewRequest{Board: "b", Revision: "r", Source: "primary", View: "ci/badge", Tickets: []string{"t-2", "t-1"}},
		pluginwire.CommandRequest{Board: "b", Revision: "r", Source: "primary", Command: "ci/check", RequestID: "R-1", Ticket: "t-1", TargetRevision: "rev-1", Confirmed: true, Args: json.RawMessage(`{"branch":"main"}`)},
		"R-1", "diagnostics",
	}, svc.calls)
	for status, code := range map[string]string{"failed": "denied", "uncertain": "uncertain"} {
		svc.result = pluginwire.CommandResponse{RequestID: "R-1", Status: status, Error: &pluginwire.ResourceError{Code: code, Message: "inspect the request"}}
		for path, body := range map[string]string{"run": run, "requests/R-1": ""} {
			w := pluginHTTP(srv, path, body, "Authorization", "Bearer secret")
			require.Equal(t, 200, w.Code)
			require.JSONEq(t, `{"request_id":"R-1","status":"`+status+`","error":{"code":"`+code+`","message":"inspect the request"}}`, w.Body.String())
		}
	}
}

func TestInteractivePluginAccess(t *testing.T) {
	svc := &interactivePluginStub{}
	open := pluginTestServer(t, svc, "")
	shared := pluginTestServer(t, svc, "secret")
	authority := pluginTestServer(t, svc, "", WithAuthority(*testAuthorityConfig()))
	pocket := pluginTestServer(t, svc, "", WithPocketID(&PocketID{
		host: testBoardHost, origin: testBoardOrigin, now: time.Now,
		sessions: map[string]time.Time{"session": time.Now().Add(time.Hour)},
	}))
	const cookie = pocketIDSessionCookie + "=session"
	for _, tc := range []struct {
		name    string
		srv     *Server
		status  int
		headers []string
	}{
		{"open", open, 401, nil},
		{"invented bearer", open, 401, []string{"Authorization", "Bearer invented"}},
		{"invented cookie", open, 401, []string{"Cookie", "kontora_token=invented"}},
		{"bot", open, 403, []string{"Authorization", "Bearer " + BotTokenPrefix + "bot"}},
		{"supervisor", open, 403, []string{"Authorization", "Bearer " + SupervisorTokenPrefix + "supervisor"}},
		{"missing token", shared, 401, nil},
		{"wrong token", shared, 401, []string{"Authorization", "Bearer wrong"}},
		{"browser", shared, 200, []string{"Cookie", tokenCookieName + "=" + shared.browserSession(time.Now())}},
		{"foreign origin", shared, 403, []string{"Authorization", "Bearer secret", "Origin", "https://foreign.example"}},
		{"worker", authority, 403, []string{"Authorization", "Bearer worker-secret"}},
		{"operator", authority, 200, []string{OperatorTokenHeader, "operator-secret"}},
		{"Pocket ID session", pocket, 200, []string{"Cookie", cookie, "Origin", testBoardOrigin}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for path, body := range map[string]string{
				"run": pluginRunBody, "requests/R-1": "", "diagnostics": "", "deliveries": "",
				"history": "", "traces/" + pluginTestTraceID: "",
				"redeliver": pluginRedeliverBody, "resolve-delivery": pluginResolveBody,
			} {
				svc.calls = nil
				w := pluginHTTP(tc.srv, path, body, tc.headers...)
				want := tc.status
				if (path == "redeliver" || path == "resolve-delivery") && want == http.StatusOK {
					want = http.StatusNoContent
				}
				require.Equal(t, want, w.Code, "%s: %s", path, w.Body.String())
				require.Equal(t, tc.status == 200, len(svc.calls) == 1)
			}
		})
	}
	svc.calls = nil
	require.Equal(t, 401, pluginHTTP(open, "run?token=invented", pluginRunBody).Code)
	require.Equal(t, 401, pluginHTTP(open, "requests/R-1?token=invented", "").Code)
	for _, origin := range []string{"", "https://other.example"} {
		require.Equal(t, 403, pluginHTTP(pocket, "run", pluginRunBody, "Cookie", cookie, "Origin", origin).Code)
		require.Equal(t, 403, pluginHTTP(pocket, "redeliver", pluginRedeliverBody, "Cookie", cookie, "Origin", origin).Code)
		require.Equal(t, 403, pluginHTTP(pocket, "resolve-delivery", pluginResolveBody, "Cookie", cookie, "Origin", origin).Code)
	}
	require.Empty(t, svc.calls)
	for path, body := range map[string]string{"catalog": "", "view": pluginViewBody} {
		require.Equal(t, 200, pluginHTTP(open, path, body).Code)
		require.Equal(t, 401, pluginHTTP(shared, path, body).Code)
	}
}

func TestPluginHistory(t *testing.T) {
	svc := &interactivePluginStub{record: observe.New(nil)}
	srv := pluginTestServer(t, svc, "secret")
	read := func(path string, status int, dest any) {
		t.Helper()
		w := pluginHTTP(srv, path, "", "Authorization", "Bearer secret")
		require.Equal(t, status, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.NotContains(t, w.Body.String(), "secret")
		if status == http.StatusGone {
			require.Contains(t, w.Body.String(), "expired")
			return
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), dest))
	}
	add := func(name, ticket string, attempt int, decision pluginwire.Reason) {
		ctx, c := svc.record.Start(t.Context(), pluginwire.Trigger{Plugin: name, Kind: "probe", TicketID: ticket, Attempt: attempt, RequestID: "secret payload"})
		c.Outcome(pluginwire.OK)
		c.Host(ctx, "secret url", time.Millisecond, pluginwire.Denied, 0)
		c.Finish(pluginwire.Resolution{Decision: decision})
	}
	for i := 1; i <= 101; i++ {
		add("ci", "t-1", i, pluginwire.Discarded)
	}
	add("other", "t-1", 102, pluginwire.Failed)
	add("ci", "t-2", 103, pluginwire.Failed)
	add("ci", "t-1", 104, pluginwire.Pending)
	const path = "history?plugin=ci&ticket=t-1&failures=true"
	var first, rest pluginwire.History
	read(path, 200, &first)
	require.Len(t, first.Attempts, 50)
	require.NotEmpty(t, first.NextCursor)
	add("ci", "t-1", 105, pluginwire.Failed)
	read(path+"&limit=100&cursor="+first.NextCursor, 200, &rest)
	require.Len(t, rest.Attempts, 51)
	require.Empty(t, rest.NextCursor)
	for i, a := range append(first.Attempts, rest.Attempts...) {
		require.Equal(t, 101-i, a.Attempt)
	}
	detail := "traces/" + first.Attempts[0].TraceID
	var trace pluginwire.Trace
	read(detail, 200, &trace)
	require.Equal(t, first.Attempts[0], trace.Attempt)
	require.Equal(t, []pluginwire.HostOperation{{Operation: "other", DurationMS: 1, Status: pluginwire.Denied}}, trace.Host)
	svc.record = observe.New(nil)
	read(path+"&cursor="+first.NextCursor, 410, nil)
	read(detail, 410, nil)
}

func TestPluginDeliveries(t *testing.T) {
	svc := &interactivePluginStub{}
	srv := pluginTestServer(t, svc, "secret")
	inspect := func() *httptest.ResponseRecorder {
		return pluginHTTP(srv, "deliveries", "", "Authorization", "Bearer secret")
	}
	redeliver := func() *httptest.ResponseRecorder {
		return pluginHTTP(srv, "redeliver", pluginRedeliverBody, "Authorization", "Bearer secret")
	}
	require.JSONEq(t, `[]`, inspect().Body.String())
	created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	svc.rows = []pluginwire.DeliveryStatus{
		{Subscription: "ci/index", Identity: "current", EventID: "evt-1", Kind: "ticket_created", State: "failed", Reason: "callback failed", Attempts: 5, Created: created},
		{Subscription: "ci/notify", Identity: "current", EventID: "evt-1", Kind: "ticket_created", State: "pending", Attempts: 1, Created: created, Next: created.Add(time.Minute)},
		{Subscription: "ci/index", Identity: "old-v1", EventID: "evt-2", Kind: "ticket_created", State: "cancelled", Attempts: 0, Created: created, ResolvedAt: created.Add(time.Hour), Resolution: "operator reconciled"},
	}
	w := inspect()
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.JSONEq(t, `[
		{"subscription":"ci/index","identity":"current","event_id":"evt-1","kind":"ticket_created","state":"failed","reason":"callback failed","attempts":5,"created":"2026-12-01T00:00:00Z"},
		{"subscription":"ci/notify","identity":"current","event_id":"evt-1","kind":"ticket_created","state":"pending","attempts":1,"created":"2026-12-01T00:00:00Z","next":"2026-12-01T00:01:00Z"},
		{"subscription":"ci/index","identity":"old-v1","event_id":"evt-2","kind":"ticket_created","state":"cancelled","attempts":0,"created":"2026-12-01T00:00:00Z","resolved_at":"2026-12-01T01:00:00Z","resolution":"operator reconciled"}
	]`, w.Body.String())
	w = redeliver()
	require.Equal(t, http.StatusNoContent, w.Code)
	require.Empty(t, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.Equal(t, []any{"deliveries", "deliveries", PluginRedeliveryRequest{Subscription: "ci/index", EventID: "evt-1"}}, svc.calls)
	svc.err = &pluginwire.ResourceError{Code: "conflict", Message: "not redeliverable"}
	w = redeliver()
	require.Equal(t, http.StatusConflict, w.Code)
	require.Contains(t, w.Body.String(), "not redeliverable")
	svc.err = registry.ErrUnavailable
	require.Equal(t, http.StatusServiceUnavailable, inspect().Code)
	require.Equal(t, http.StatusServiceUnavailable, redeliver().Code)
}

func TestPluginDeliveryResolution(t *testing.T) {
	svc := &interactivePluginStub{}
	srv := pluginTestServer(t, svc, "secret")
	resolve := func() *httptest.ResponseRecorder {
		return pluginHTTP(srv, "resolve-delivery", pluginResolveBody, "Authorization", "Bearer secret")
	}
	w := resolve()
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	require.Empty(t, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.Equal(t, []any{[]string{"ci/index", "evt-1", "old-v1"}}, svc.calls)
	svc.err = &pluginwire.ResourceError{Code: "conflict", Message: "identity mismatch"}
	w = resolve()
	require.Equal(t, http.StatusConflict, w.Code)
	require.Contains(t, w.Body.String(), "identity mismatch")
	svc.err = registry.ErrUnavailable
	require.Equal(t, http.StatusServiceUnavailable, resolve().Code)
}

func TestInteractivePluginStrictInputs(t *testing.T) {
	svc := &interactivePluginStub{}
	srv := pluginTestServer(t, svc, "secret")
	with := func(extra string) string { return strings.TrimSuffix(pluginRunBody, "}") + "," + extra + "}" }
	resolve := func(old, replacement string) string { return strings.Replace(pluginResolveBody, old, replacement, 1) }
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = fmt.Sprintf(`"t-%d"`, i)
	}
	batch := func(n int) string {
		return strings.ReplaceAll(pluginViewBody, `"t-2","t-1"`, strings.Join(ids[:n], ","))
	}
	require.Equal(t, 200, pluginHTTP(srv, "view", batch(100), "Authorization", "Bearer secret").Code)
	svc.calls = nil
	for _, tc := range []struct {
		name, path, body string
		status           int
	}{
		{"diagnostic filter", "diagnostics?source=other", "", 400},
		{"unknown filter", "history?source=other", "", 400},
		{"duplicate filter", "history?plugin=ci&plugin=ci", "", 400},
		{"empty filter", "history?plugin=", "", 400},
		{"bad ticket", "history?ticket=..%2Ftest", "", 400},
		{"malformed filter", "history?ticket=%xz", "", 400},
		{"bad failure filter", "history?failures=1", "", 400},
		{"bad cursor", "history?cursor=x", "", 400},
		{"zero limit", "history?limit=0", "", 400},
		{"large limit", "history?limit=101", "", 400},
		{"bad limit", "history?limit=1.5", "", 400},
		{"trace filter", "traces/" + pluginTestTraceID + "?plugin=ci", "", 400},
		{"unsafe trace", "traces/a%2Fb", "", 400},
		{"delivery filter", "deliveries?source=other", "", 400},
		{"redelivery override", "redeliver?subscription=ci/other", pluginRedeliverBody, 400},
		{"missing subscription", "redeliver", `{"event_id":"evt-1"}`, 400},
		{"unqualified subscription", "redeliver", `{"subscription":"index","event_id":"evt-1"}`, 400},
		{"unsafe plugin key", "redeliver", `{"subscription":"../index","event_id":"evt-1"}`, 400},
		{"invalid subscription", "redeliver", `{"subscription":"ci/index/other","event_id":"evt-1"}`, 400},
		{"missing event", "redeliver", `{"subscription":"ci/index"}`, 400},
		{"unsafe event", "redeliver", `{"subscription":"ci/index","event_id":"../test"}`, 400},
		{"duplicate event", "redeliver", `{"subscription":"ci/index","event_id":"one","event_id":"two"}`, 400},
		{"force replay", "redeliver", `{"subscription":"ci/index","event_id":"evt-1","force":true}`, 400},
		{"resolution override", "resolve-delivery?identity=other", pluginResolveBody, 400},
		{"unqualified resolution", "resolve-delivery", resolve("ci/index", "index"), 400},
		{"unsafe resolution event", "resolve-delivery", resolve("evt-1", "../test"), 400},
		{"missing identity", "resolve-delivery", resolve(`"identity":"old-v1",`, ""), 400},
		{"empty identity", "resolve-delivery", resolve("old-v1", ""), 400},
		{"padded identity", "resolve-delivery", resolve("old-v1", " old-v1"), 400},
		{"unsafe identity", "resolve-delivery", resolve("old-v1", `old\u0000v1`), 400},
		{"path as identity", "resolve-delivery", resolve("old-v1", "../other"), 400},
		{"duplicate identity", "resolve-delivery", resolve("old-v1", `old-v1","identity":"other`), 400},
		{"missing confirmation", "resolve-delivery", resolve(`,"confirmed":true`, ""), 400},
		{"false confirmation", "resolve-delivery", resolve("true", "false"), 400},
		{"null confirmation", "resolve-delivery", resolve("true", "null"), 400},
		{"string confirmation", "resolve-delivery", resolve("true", `"true"`), 400},
		{"duplicate confirmation", "resolve-delivery", resolve("true", `false,"confirmed":true`), 400},
		{"unknown resolution field", "resolve-delivery", resolve("true", `true,"force":true`), 400},
		{"trailing resolution", "resolve-delivery", pluginResolveBody + `{}`, 400},
		{"duplicate ticket", "catalog?ticket=a&ticket=b", "", 400},
		{"invalid query", "catalog?ticket=%xz", "", 400},
		{"secondary catalog", "catalog?source=other&ticket=a", "", 400},
		{"unsafe ID", "catalog?ticket=..%2Ftest", "", 400},
		{"unsafe request ID", "requests/a%2Fb", "", 400},
		{"long request ID", "requests/" + strings.Repeat("a", 129), "", 400},
		{"unexpected query", "run?ticket=t-1", pluginRunBody, 400},
		{"unknown field", "run", with(`"operator_id":"alice"`), 400},
		{"duplicate", "run", with(`"command":"ci/other"`), 400},
		{"case", "run", with(`"Source":"primary"`), 400},
		{"null", "run", with(`"confirmed":null`), 400},
		{"duplicate argument", "run", with(`"args":{"a":1,"a":2}`), 400},
		{"list argument", "run", with(`"args":[]`), 400},
		{"large argument", "run", with(`"args":{"q":"` + strings.Repeat("x", 32<<10) + `"}`), 400},
		{"unpaired ticket", "run", with(`"ticket":"t-1"`), 400},
		{"unpaired revision", "run", with(`"target_revision":"r"`), 400},
		{"unqualified command", "run", strings.ReplaceAll(pluginRunBody, "ci/check", "check"), 400},
		{"secondary run", "run", strings.ReplaceAll(pluginRunBody, "primary", "secondary"), 403},
		{"missing revision", "run", strings.ReplaceAll(pluginRunBody, `"revision":"r",`, ""), 400},
		{"trailing object", "run", pluginRunBody + `{}`, 400},
		{"large body", "run", strings.Repeat(" ", pluginRequestMax) + pluginRunBody, 413},
		{"secondary view", "view", strings.ReplaceAll(pluginViewBody, "primary", "secondary"), 403},
		{"view arguments", "view", pluginRunBody, 400},
		{"duplicate tickets", "view", strings.ReplaceAll(pluginViewBody, "t-2", "t-1"), 400},
		{"unsafe ticket", "view", strings.ReplaceAll(pluginViewBody, "t-2", "../test"), 400},
		{"oversized batch", "view", batch(101), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := pluginHTTP(srv, tc.path, tc.body, "Authorization", "Bearer secret")
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Empty(t, svc.calls)
		})
	}
}

func TestInteractivePluginErrors(t *testing.T) {
	srv := pluginTestServer(t, &pluginMockService{}, "secret")
	for path, body := range map[string]string{
		"catalog": "", "requests/R-1": "", "run": pluginRunBody, "view": pluginViewBody, "diagnostics": "",
		"history": "", "traces/" + pluginTestTraceID: "",
		"deliveries": "", "redeliver": pluginRedeliverBody, "resolve-delivery": pluginResolveBody,
	} {
		require.Equal(t, 503, pluginHTTP(srv, path, body, "Authorization", "Bearer secret").Code)
	}
	svc := &interactivePluginStub{}
	srv = pluginTestServer(t, svc, "secret")
	for code, status := range map[string]int{"invalid": 400, "denied": 403, "not_found": 404, "conflict": 409, "unavailable": 503, "rate_limited": 429, "timeout": 504, "cancelled": 408, "other": 500} {
		failure := &pluginwire.ResourceError{Code: code, Message: "rejected", RetryAfter: 1500 * time.Millisecond}
		svc.err = fmt.Errorf("admission: %w", failure)
		w := pluginHTTP(srv, "run", pluginRunBody, "Authorization", "Bearer secret")
		require.Equal(t, status, w.Code, code)
		require.Equal(t, "2", w.Header().Get("Retry-After"))
		require.JSONEq(t, `{"error":"`+code+`: rejected"}`, w.Body.String())
	}
}
