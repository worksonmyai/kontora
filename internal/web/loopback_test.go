package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestTrustLoopback(t *testing.T) {
	const board = "/api/tickets"
	newServer := func(t *testing.T, trust bool) (*Server, *peerCommandStub) {
		svc := &peerCommandStub{TicketService: &mockService{getTicket: &TicketInfo{ID: "tst-001"}, actionFn: func(string) error { return nil }}}
		srv, err := New(svc, NewSSEBroker(), "127.0.0.1", 0, "operator", []string{"kontora.example"}, "", slog.Default(),
			WithTrustLoopback(trust),
			WithPeers(config.RemoteAccess{ID: "macbook", Clients: []config.RemoteClient{{Name: "Studio", TokenFile: peerTokenFile(t, "inbound"), PluginAccess: "commands"}}},
				[]config.RemoteServer{{Name: "Studio", ID: "studio", URL: "http://127.0.0.1:1", TokenFile: peerTokenFile(t, "outbound")}}))
		require.NoError(t, err)
		t.Cleanup(srv.stopPeers)
		return srv, svc
	}
	for _, tc := range []struct {
		name, remote, host, path, body string
		headers                        map[string]string
		cookie                         func(*Server) string
		off                            bool
		want                           int
	}{
		{name: "IPv4", want: 200},
		{name: "IPv6", remote: "[::1]:5000", host: "[::1]:8080", want: 200},
		{name: "localhost page", host: "localhost:8080", headers: map[string]string{"Origin": "http://localhost:8080", "Sec-Fetch-Site": "same-origin"}, want: 200},
		{name: "write", path: "/api/tickets/tst-001/run", body: "{}", want: 200},
		{name: "setting off", off: true, want: 401},
		{name: "network client", remote: "100.64.0.9:5000", want: 401},
		{name: "network client with an allowed host", remote: "100.64.0.9:5000", host: "kontora.example", want: 401},
		{name: "allowed host over loopback", host: "kontora.example", want: 401},
		{name: "page on an allowed host", headers: map[string]string{"Origin": "http://kontora.example:8080"}, want: 401},
		{name: "page on another site", headers: map[string]string{"Origin": "http://evil.example"}, want: 403},
		{name: "page on another local port", headers: map[string]string{"Sec-Fetch-Site": "same-site"}, want: 403},
		{name: "Forwarded", headers: map[string]string{"Forwarded": "for=192.0.2.1"}, want: 401},
		{name: "Via", headers: map[string]string{"Via": "1.1 proxy"}, want: 401},
		{name: "X-Real-IP", headers: map[string]string{"X-Real-IP": "192.0.2.1"}, want: 401},
		{name: "X-Forwarded-For", headers: map[string]string{"X-Forwarded-For": "192.0.2.1"}, want: 401},
		{name: "wrong bearer", headers: map[string]string{"Authorization": "Bearer wrong"}, want: 401},
		{name: "wrong operator", headers: map[string]string{OperatorTokenHeader: "wrong"}, want: 401},
		{name: "wrong query token", path: board + "?token=wrong", want: 401},
		{name: "bot credential", headers: map[string]string{"Authorization": "Bearer " + BotTokenPrefix + "x"}, want: 403},
		{name: "supervisor credential", headers: map[string]string{"Authorization": "Bearer " + SupervisorTokenPrefix + "x"}, want: 403},
		{name: "stale cookie", cookie: func(*Server) string { return "stale" }, want: 200},
		{name: "peer API", path: peerPrefix + "config", want: 401},
		{name: "plugin command", path: "/api/plugins/run", body: pluginRunBody, want: 401},
		{name: "plugin command with a stale cookie", path: "/api/plugins/run", body: pluginRunBody, cookie: func(*Server) string { return "stale" }, want: 401},
		{name: "plugin command with the token", path: "/api/plugins/run", body: pluginRunBody, headers: map[string]string{"Authorization": "Bearer operator"}, want: 200},
		{name: "plugin command after sign-in", path: "/api/plugins/run", body: pluginRunBody, cookie: func(s *Server) string { return s.browserSession(time.Now()) }, want: 200},
		{name: "remote plugin command", path: "/api/servers/server-studio/plugins/run", body: peerPluginRunBody, want: 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, svc := newServer(t, !tc.off)
			srv.Peer("server-studio").pluginsConnected.Store(true)
			path, method := tc.path, http.MethodGet
			if path == "" {
				path = board
			}
			if tc.body != "" {
				method = http.MethodPost
			}
			r := httptest.NewRequest(method, path, strings.NewReader(tc.body))
			r.Host, r.RemoteAddr = "127.0.0.1:8080", "127.0.0.1:5000"
			if tc.host != "" {
				r.Host = tc.host
			}
			if tc.remote != "" {
				r.RemoteAddr = tc.remote
			}
			if tc.body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			for key, value := range tc.headers {
				r.Header.Set(key, value)
			}
			if tc.cookie != nil {
				r.AddCookie(&http.Cookie{Name: tokenCookieName, Value: tc.cookie(srv)})
			}
			w := httptest.NewRecorder()
			srv.httpSrv.Handler.ServeHTTP(w, r)
			require.Equal(t, tc.want, w.Code, w.Body.String())
			if tc.want >= 400 {
				require.Empty(t, svc.calls)
			}
		})
	}
}

func TestTrustLoopbackRefusesSeparateIdentities(t *testing.T) {
	for name, option := range map[string]ServerOption{
		"operator authority": WithAuthority(*testAuthorityConfig()),
		"Pocket ID":          WithPocketID(&PocketID{}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := New(&mockService{}, NewSSEBroker(), "127.0.0.1", 0, "operator", nil, "", slog.Default(), option, WithTrustLoopback(true))
			require.ErrorContains(t, err, "web.trust_loopback cannot be used")
		})
	}
}
