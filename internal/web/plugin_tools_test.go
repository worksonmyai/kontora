package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	pluginToolTestToken = PluginToolTokenPrefix + "test-capability"
	pluginToolTestBody  = `{"ticket_id":"kon-ci","invocation_id":"inv-1","visit_id":"run.2","tool":"explain_ci","args":{"limit": 2}}`
)

type pluginToolStub struct {
	mockService
	calls    []PluginToolRequest
	token    string
	operator bool
	attempt  bool
	wait     bool
	text     string
	err      error
}

func (s *pluginToolStub) UsePluginTool(ctx context.Context, token string, req PluginToolRequest) (pluginwire.ToolResult, error) {
	s.calls = append(s.calls, req)
	s.token = token
	_, s.operator = OperatorIdentity(ctx)
	_, s.attempt = AttemptIdentity(ctx)
	if s.wait {
		<-ctx.Done()
	}
	return pluginwire.ToolResult{Text: s.text}, s.err
}

func pluginToolPOST(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/plugin-tools", strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:2345"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+pluginToolTestToken)
	return r
}

func sendPluginToolRequest(srv *Server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w, r)
	return w
}

func TestPluginToolTransport(t *testing.T) {
	for _, tc := range []struct {
		name, board string
		options     []ServerOption
	}{
		{"open", "", nil},
		{"shared", "board-secret", nil},
		{"operator", "", []ServerOption{WithAuthority(*testAuthorityConfig())}},
		{"Pocket ID", "", []ServerOption{WithPocketID(&PocketID{})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &pluginToolStub{text: "CI passed"}
			srv := automationTestServer(t, svc, tc.board, tc.options...)
			w := sendPluginToolRequest(srv, pluginToolPOST(pluginToolTestBody))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.JSONEq(t, `{"text":"CI passed"}`, w.Body.String())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.Empty(t, w.Header().Values("Set-Cookie"))
			require.False(t, svc.operator)
			require.False(t, svc.attempt)
			require.Equal(t, pluginToolTestToken, svc.token)
			require.Equal(t, []PluginToolRequest{{TicketID: "kon-ci", InvocationID: "inv-1", VisitID: "run.2", Tool: "explain_ci", Args: []byte(`{"limit": 2}`)}}, svc.calls)

			svc.err = ErrPluginToolDenied
			w = sendPluginToolRequest(srv, pluginToolPOST(pluginToolTestBody))
			require.Equal(t, http.StatusForbidden, w.Code)
			require.NotContains(t, w.Body.String(), svc.text)
			require.Len(t, svc.calls, 2)
		})
	}
}

func TestPluginToolCredentialOnlyAuthorizesToolRoute(t *testing.T) {
	svc := &pluginToolStub{}
	open := automationTestServer(t, svc, "")
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/config"}, {"POST", "/api/tickets/kon-ci/pause"}, {"GET", "/ws/terminal/kon-ci"},
		{"GET", "/api/peer/v1/config"}, {"GET", "/api/servers/server-ci/tickets"},
		{"GET", "/api/assistant"}, {"POST", "/api/plugins/run"}, {"POST", "/api/bot-tool"},
		{"POST", "/api/supervisor-tool"}, {"POST", "/api/plugin-webhooks/forge-ci/checks"},
		{"POST", "/api/plugin-tools/"}, {"POST", "/api%2Fplugin-tools"}, {"POST", "/api/../api/plugin-tools"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "http://127.0.0.1"+tc.path, strings.NewReader(pluginToolTestBody))
			r.RemoteAddr = "127.0.0.1:2345"
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+pluginToolTestToken)
			w := sendPluginToolRequest(open, r)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), pluginToolTestToken)
		})
	}
	for _, tc := range []struct {
		name string
		set  func(*http.Request)
	}{
		{"query", func(r *http.Request) { r.URL.RawQuery = "token=other&token=" + pluginToolTestToken }},
		{"cookie", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: tokenCookieName, Value: pluginToolTestToken}) }},
		{"operator", func(r *http.Request) { r.Header.Set(OperatorTokenHeader, pluginToolTestToken) }},
		{"second bearer", func(r *http.Request) {
			r.Header.Add("Authorization", "Bearer board-secret")
			r.Header.Add("Authorization", "Bearer "+pluginToolTestToken)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://localhost/api/config", nil)
			tc.set(r)
			require.Equal(t, http.StatusForbidden, sendPluginToolRequest(open, r).Code)
		})
	}
	authority := automationTestServer(t, svc, "", WithAuthority(*testAuthorityConfig()))
	w := automationRequest(authority, "GET", "/api/config", "", map[string]string{
		OperatorTokenHeader: "operator-secret", "Authorization": "Bearer " + pluginToolTestToken,
	})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, svc.calls)
}

func TestPluginToolAccess(t *testing.T) {
	unsupported := automationTestServer(t, &mockService{}, "")
	require.Equal(t, http.StatusUnauthorized, sendPluginToolRequest(unsupported, pluginToolPOST(pluginToolTestBody)).Code)
	svc := &pluginToolStub{}
	srv := automationTestServer(t, svc, "board-secret")
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
		status int
	}{
		{"missing", func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"no bearer", func(r *http.Request) { r.Header.Set("Authorization", pluginToolTestToken) }, 401},
		{"prefix only", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+PluginToolTokenPrefix) }, 401},
		{"shared", func(r *http.Request) { r.Header.Set("Authorization", "Bearer board-secret") }, 401},
		{"bot", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+botTransportTestToken) }, 401},
		{"supervisor", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+supervisorTestToken) }, 401},
		{"duplicate", func(r *http.Request) { r.Header.Add("Authorization", "Bearer board-secret") }, 401},
		{"operator", func(r *http.Request) { r.Header.Set(OperatorTokenHeader, "operator-secret") }, 401},
		{"peer", func(r *http.Request) { r.Header.Set(peerBoardHeader, "elsewhere") }, 401},
		{"webhook", func(r *http.Request) { r.Header.Set(webhookSignatureHeader, "sha256=00") }, 401},
		{"cookie", func(r *http.Request) { r.Header.Set("Cookie", tokenCookieName+"=board-secret") }, 401},
		{"query", func(r *http.Request) { r.URL.RawQuery = "token=board-secret" }, 400},
		{"remote", func(r *http.Request) { r.RemoteAddr = "192.0.2.1:1234" }, 403},
		{"proxy", func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.1") }, 403},
		{"host", func(r *http.Request) { r.Host = "elsewhere.invalid" }, 403},
		{"origin", func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.invalid") }, 403},
		{"GET", func(r *http.Request) { r.Method = http.MethodGet }, 405},
		{"text", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"multiple types", func(r *http.Request) { r.Header.Add("Content-Type", "text/plain") }, 415},
		{"compressed", func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }, 415},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := pluginToolPOST(pluginToolTestBody)
			tc.change(r)
			w := sendPluginToolRequest(srv, r)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Empty(t, svc.calls)
		})
	}
}

func TestPluginToolPrefixDoesNotChangeCredentialRoles(t *testing.T) {
	svc := &pluginToolStub{}
	authority := testAuthorityConfig()
	authority.Operators[0].Token = pluginToolTestToken
	authority.Attempts[0].Token = PluginToolTokenPrefix + "reader"
	peer := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "client", TokenFile: peerTokenFile(t, pluginToolTestToken)}}}
	shared := automationTestServer(t, svc, pluginToolTestToken)
	operator := automationTestServer(t, svc, "", WithAuthority(*authority))
	authority.Operators[0].Token = "changed"
	authority.Attempts[0].Token = "changed"
	remote := automationTestServer(t, svc, "board-secret", WithPeers(peer, nil))
	for _, srv := range []*Server{shared, operator, remote} {
		require.Equal(t, http.StatusUnauthorized, sendPluginToolRequest(srv, pluginToolPOST(pluginToolTestBody)).Code)
	}
	r := pluginToolPOST(pluginToolTestBody)
	r.Header.Set("Authorization", "Bearer "+PluginToolTokenPrefix+"reader")
	require.Equal(t, http.StatusUnauthorized, sendPluginToolRequest(operator, r).Code)
	require.Empty(t, svc.calls)
	require.Equal(t, http.StatusOK, automationRequest(shared, "GET", "/api/config", "", map[string]string{"Authorization": "Bearer " + pluginToolTestToken}).Code)
	require.Equal(t, http.StatusOK, automationRequest(operator, "GET", "/api/config", "", map[string]string{OperatorTokenHeader: pluginToolTestToken}).Code)
	r = httptest.NewRequest(http.MethodGet, "http://localhost/api/peer/v1/config", nil)
	r.RemoteAddr = "[::1]:2345"
	r.Header.Set("Authorization", "Bearer "+pluginToolTestToken)
	r.Header.Set(peerBoardHeader, "studio")
	require.Equal(t, http.StatusOK, sendPluginToolRequest(remote, r).Code)
}

func TestPluginToolRequest(t *testing.T) {
	svc := &pluginToolStub{text: "OK"}
	srv := automationTestServer(t, svc, "")
	replace := func(old, value string) string { return strings.Replace(pluginToolTestBody, old, value, 1) }
	atLimit := `{` + strings.Repeat(" ", pluginwire.MaxToolArgsBytes-2) + `}`
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"empty", "", 400}, {"null", "null", 400}, {"array", "[]", 400},
		{"trailing", pluginToolTestBody + `{}`, 400},
		{"unknown field", replace(`"args"`, `"snapshot":{},"args"`), 400},
		{"wrong case", replace(`"tool"`, `"Tool"`), 400},
		{"duplicate", replace(`"tool"`, `"tool":"other","tool"`), 400},
		{"ticket traversal", replace("kon-ci", "../kon-ci"), 400},
		{"invocation", replace(`"inv-1"`, `null`), 400},
		{"visit", replace(`"visit_id":"run.2",`, ``), 400},
		{"qualified tool", replace("explain_ci", "forge/explain_ci"), 400},
		{"alias", replace("explain_ci", "Explain"), 400},
		{"long alias", replace("explain_ci", strings.Repeat("a", 41)), 400},
		{"missing args", replace(`,"args":{"limit": 2}`, ``), 400},
		{"null args", replace(`{"limit": 2}`, `null`), 400},
		{"array args", replace(`{"limit": 2}`, `[]`), 400},
		{"duplicate argument", replace(`"limit"`, `"limit":3,"\u006cimit"`), 400},
		{"invalid UTF-8", replace("limit", "bad\xff"), 400},
		{"oversized args", replace(`{"limit": 2}`, `{ `+atLimit[1:]), 400},
		{"oversized body", pluginToolTestBody + strings.Repeat(" ", 16<<10), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := pluginToolPOST(tc.body)
			r.ContentLength = -1
			w := sendPluginToolRequest(srv, r)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Empty(t, svc.calls)
		})
	}
	w := sendPluginToolRequest(srv, pluginToolPOST(replace(`{"limit": 2}`, atLimit)))
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, atLimit, string(svc.calls[0].Args))
}

func TestPluginToolResponse(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		err        error
		status     int
	}{
		{"denied", "private", fmt.Errorf("private: %w", ErrPluginToolDenied), 403},
		{"failure", "private", errors.New("private"), 503},
		{"invalid", "private\x00", nil, 502},
		{"oversized", "private" + strings.Repeat("a", pluginwire.MaxToolResultBytes), nil, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &pluginToolStub{text: tc.text, err: tc.err}
			w := sendPluginToolRequest(automationTestServer(t, svc, ""), pluginToolPOST(pluginToolTestBody))
			require.Equal(t, tc.status, w.Code)
			require.NotContains(t, w.Body.String(), "private")
		})
	}
}

func TestPluginToolLimits(t *testing.T) {
	svc := &pluginToolStub{text: "CI passed"}
	srv := automationTestServer(t, svc, "")
	synctest.Test(t, func(t *testing.T) {
		for range pluginToolRequestsPerSec {
			require.Equal(t, http.StatusOK, sendPluginToolRequest(srv, pluginToolPOST(pluginToolTestBody)).Code)
		}
		r := pluginToolPOST(pluginToolTestBody)
		r.Header.Set("Authorization", "Bearer "+PluginToolTokenPrefix+"other")
		w := sendPluginToolRequest(srv, r)
		require.Equal(t, http.StatusTooManyRequests, w.Code)
		require.Equal(t, "1", w.Header().Get("Retry-After"))
		require.Len(t, svc.calls, pluginToolRequestsPerSec)
		time.Sleep(time.Second)
		svc.wait = true
		r = pluginToolPOST(pluginToolTestBody)
		reader, writer := io.Pipe()
		r.Body = reader
		start := time.Now()
		go func() {
			time.Sleep(time.Second)
			_, _ = io.WriteString(writer, pluginToolTestBody)
			_ = writer.Close()
		}()
		w = sendPluginToolRequest(srv, r)
		require.NoError(t, reader.Close())
		require.Equal(t, 3*time.Second, time.Since(start))
		require.Equal(t, http.StatusGatewayTimeout, w.Code)
		require.NotContains(t, w.Body.String(), svc.text)
	})
}
