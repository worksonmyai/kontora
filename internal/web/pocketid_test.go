package web

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

const (
	testBoardHost    = "board.example"
	testBoardOrigin  = "https://" + testBoardHost
	testPocketClient = "pocket-client"
	testPocketSecret = "pocket-secret"
)

type fakePocketIssuer struct {
	*httptest.Server
	authorization atomic.Pointer[url.Values]
	exchanges     atomic.Int32
}

func startFakePocketIssuer(t *testing.T, variant string) *fakePocketIssuer {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := &fakePocketIssuer{}
	base64url := base64.RawURLEncoding
	issuer.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			writeJSON(w, http.StatusOK, map[string]any{
				"issuer": issuer.URL, "authorization_endpoint": issuer.URL + "/authorize",
				"token_endpoint": issuer.URL + "/token", "jwks_uri": issuer.URL + "/jwks",
				"id_token_signing_alg_values_supported": []string{"EdDSA"},
			})
		case "/token":
			issuer.exchanges.Add(1)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "invalid exchange", http.StatusBadRequest)
				return
			}
			id, secret, ok := r.BasicAuth()
			if !ok {
				id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
			}
			if id != testPocketClient || secret != testPocketSecret || variant == "client rejected" {
				writeJSON(w, http.StatusUnauthorized, map[string]string{
					"error": "invalid_client", "error_description": "rejected " + id + " with " + secret,
				})
				return
			}
			params := *issuer.authorization.Load()
			challenge := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if r.Method != http.MethodPost || r.PostForm.Get("code") != "fixture-code" ||
				r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("redirect_uri") != params.Get("redirect_uri") ||
				base64url.EncodeToString(challenge[:]) != params.Get("code_challenge") {
				http.Error(w, "invalid exchange", http.StatusBadRequest)
				return
			}
			switch variant {
			case "exchange rejected":
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"error": "invalid_grant", "error_description": "rejected " + r.PostForm.Get("code"),
				})
				return
			case "issuer unavailable":
				http.Error(w, "fixture issuer service unavailable", http.StatusServiceUnavailable)
				return
			case "malformed token response":
				http.Error(w, "fixture malformed response", http.StatusOK)
				return
			case "missing ID token":
				writeJSON(w, http.StatusOK, map[string]string{"access_token": "fixture-access-token"})
				return
			}
			claims := map[string]any{
				"iss": issuer.URL, "sub": "pocket-user", "aud": testPocketClient, "nonce": params.Get("nonce"),
				"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
			}
			switch variant {
			case "bad nonce":
				claims["nonce"] = "wrong"
			case "bad audience":
				claims["aud"] = "wrong"
			case "bad issuer":
				claims["iss"] = "https://wrong.example"
			case "expired token":
				claims["exp"] = time.Now().Add(-time.Hour).Unix()
			}
			payload, err := json.Marshal(claims)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			message := base64url.EncodeToString([]byte(`{"alg":"EdDSA","kid":"test-key"}`)) + "." + base64url.EncodeToString(payload)
			signature := ed25519.Sign(private, []byte(message))
			if variant == "bad signature" {
				signature[0] ^= 1
			}
			writeJSON(w, http.StatusOK, map[string]string{
				"access_token": "fixture-access-token", "token_type": "Bearer",
				"id_token": message + "." + base64url.EncodeToString(signature),
			})
		case "/jwks":
			writeJSON(w, http.StatusOK, map[string]any{"keys": []map[string]string{{
				"kid": "test-key", "kty": "OKP", "crv": "Ed25519", "x": base64url.EncodeToString(public),
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(issuer.Close)
	return issuer
}

func pocketTestServer(t *testing.T, svc TicketService, p *PocketID) *Server {
	t.Helper()
	return pocketTestServerWithLogger(t, svc, p, slog.New(slog.DiscardHandler))
}

func pocketTestServerWithLogger(t *testing.T, svc TicketService, p *PocketID, log *slog.Logger) *Server {
	t.Helper()
	srv, err := New(svc, NewSSEBroker(), "127.0.0.1", 0, "daemon-secret", []string{testBoardHost, "other.example"}, "", log, WithPocketID(p))
	require.NoError(t, err)
	return srv
}

func pocketRequest(srv *Server, method, path, host, origin string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://"+host+path, nil)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if r.URL.Path == pocketIDCallback {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
	}
	for _, cookie := range cookies {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w, r)
	return w
}

func findPocketCookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	resp := w.Result()
	defer resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no %s cookie in response %d", name, resp.StatusCode)
	return nil
}

func TestPocketIDCallback(t *testing.T) {
	for _, tc := range []struct {
		name, stage, reason string
		remote              bool
	}{
		{name: "valid", remote: true},
		{"missing state", "callback", "invalid_request", false},
		{"mismatched state", "callback", "invalid_attempt", false},
		{"different browser", "callback", "invalid_attempt", false},
		{"expired state", "callback", "invalid_attempt", false},
		{"provider denial", "callback", "authorization_denied", false},
		{"missing code", "callback", "invalid_response", false},
		{"bad signature", "id_token", "verification_failed", true},
		{"bad nonce", "id_token", "invalid_claims", true},
		{"bad audience", "id_token", "verification_failed", true},
		{"bad issuer", "id_token", "verification_failed", true},
		{"expired token", "id_token", "verification_failed", true},
		{"missing ID token", "id_token", "missing_token", true},
		{"exchange rejected", "token_exchange", "grant_rejected", true},
		{"client rejected", "token_exchange", "client_rejected", true},
		{"issuer unavailable", "token_exchange", "issuer_unavailable", true},
		{"malformed token response", "token_exchange", "invalid_response", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issuer := startFakePocketIssuer(t, tc.name)
			p, err := newPocketID(t.Context(), config.PocketID{IssuerURL: issuer.URL, ClientID: testPocketClient, ClientSecret: testPocketSecret}, testBoardHost, issuer.Client().Transport)
			require.NoError(t, err)
			now := time.Now()
			p.now = func() time.Time { return now }
			var logs bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			srv := pocketTestServerWithLogger(t, &mockService{}, p, log)
			start := pocketRequest(srv, http.MethodGet, pocketIDStart, testBoardHost, "")
			require.Equal(t, http.StatusSeeOther, start.Code)
			require.Equal(t, "no-referrer", start.Header().Get("Referrer-Policy"))
			cookie := findPocketCookie(t, start, pocketIDPendingCookie)
			assert.True(t, cookie.HttpOnly && cookie.Secure)
			assert.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
			authorizeURL, err := url.Parse(start.Header().Get("Location"))
			require.NoError(t, err)
			assert.Equal(t, issuer.URL+"/authorize", "https://"+authorizeURL.Host+authorizeURL.Path)
			params := authorizeURL.Query()
			assert.Equal(t, "code", params.Get("response_type"))
			assert.Equal(t, "openid", params.Get("scope"))
			assert.Equal(t, testPocketClient, params.Get("client_id"))
			assert.Equal(t, testBoardOrigin+pocketIDCallback, params.Get("redirect_uri"))
			assert.Equal(t, "S256", params.Get("code_challenge_method"))
			for _, key := range []string{"state", "nonce", "code_challenge"} {
				assert.NotEmpty(t, params.Get(key))
			}
			assert.NotContains(t, authorizeURL.String(), testPocketSecret)
			issuer.authorization.Store(&params)
			query := url.Values{"state": {params.Get("state")}, "code": {"fixture-code"}, "iss": {issuer.URL}}
			switch tc.name {
			case "missing state":
				query.Del("state")
			case "mismatched state":
				query.Set("state", "unknown")
			case "different browser":
				cookie.Value = "another-browser"
			case "expired state":
				now = now.Add(pocketIDPendingTTL)
			case "provider denial":
				query.Del("code")
				query.Set("error", "access_denied")
				query.Set("error_description", "fixture provider details")
			case "missing code":
				query.Del("code")
			}
			callback := pocketIDCallback + "?" + query.Encode()
			result := pocketRequest(srv, http.MethodGet, callback, testBoardHost, "", cookie)
			if tc.name == "valid" {
				assert.Empty(t, logs.String())
				require.Equal(t, http.StatusSeeOther, result.Code)
				assert.Equal(t, "/", result.Header().Get("Location"))
				session := findPocketCookie(t, result, pocketIDSessionCookie)
				assert.True(t, session.HttpOnly && session.Secure)
				assert.Empty(t, session.Domain)
				assert.Equal(t, "/", session.Path)
				assert.Equal(t, http.SameSiteLaxMode, session.SameSite)
				assert.Equal(t, 14*24*60*60, session.MaxAge)
				assert.Equal(t, http.StatusOK, pocketRequest(srv, http.MethodGet, "/api/config", testBoardHost, "", session).Code)
			} else {
				assert.Equal(t, http.StatusUnauthorized, result.Code)
				assert.JSONEq(t, `{"error":"Pocket ID sign-in failed; return to the board and try again"}`, result.Body.String())
				for _, cookie := range result.Header().Values("Set-Cookie") {
					assert.NotContains(t, cookie, pocketIDSessionCookie+"=")
				}
				assert.Empty(t, p.sessions)

				var entry map[string]any
				require.NoError(t, json.Unmarshal(logs.Bytes(), &entry))
				delete(entry, "time")
				level := "WARN"
				if tc.stage == "callback" {
					level = "DEBUG"
				}
				assert.Equal(t, map[string]any{
					"level": level, "msg": "Pocket ID sign-in failed", "stage": tc.stage, "reason": tc.reason,
				}, entry)
			}
			calls := issuer.exchanges.Load()
			if tc.remote {
				assert.Positive(t, calls)
			} else {
				assert.Zero(t, calls)
			}
			replay := pocketRequest(srv, http.MethodGet, callback, testBoardHost, "", cookie)
			assert.Equal(t, http.StatusUnauthorized, replay.Code)
			assert.Equal(t, calls, issuer.exchanges.Load())
		})
	}
}

func TestPocketIDPendingCapacity(t *testing.T) {
	issuer := startFakePocketIssuer(t, "valid")
	p, err := newPocketID(t.Context(), config.PocketID{IssuerURL: issuer.URL, ClientID: testPocketClient, ClientSecret: testPocketSecret}, testBoardHost, issuer.Client().Transport)
	require.NoError(t, err)
	now := time.Now()
	p.now = func() time.Time { return now }
	srv := pocketTestServer(t, &mockService{}, p)

	start := func(cookies ...*http.Cookie) *httptest.ResponseRecorder {
		return pocketRequest(srv, http.MethodGet, pocketIDStart, testBoardHost, "", cookies...)
	}
	paramsOf := func(w *httptest.ResponseRecorder) url.Values {
		t.Helper()
		u, err := url.Parse(w.Header().Get("Location"))
		require.NoError(t, err)
		return u.Query()
	}
	callback := func(params url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		query := url.Values{"state": {params.Get("state")}, "code": {"fixture-code"}}
		return pocketRequest(srv, http.MethodGet, pocketIDCallback+"?"+query.Encode(), testBoardHost, "", cookies...)
	}

	first, other := start(), start()
	require.Equal(t, http.StatusSeeOther, first.Code)
	require.Equal(t, http.StatusSeeOther, other.Code)
	firstCookie := findPocketCookie(t, first, pocketIDPendingCookie)
	otherCookie := findPocketCookie(t, other, pocketIDPendingCookie)
	for i := 2; i < pocketIDPendingLimit; i++ {
		require.Equal(t, http.StatusSeeOther, start().Code)
	}
	unknown := &http.Cookie{Name: pocketIDPendingCookie, Value: "unknown"}
	for _, rejected := range []*httptest.ResponseRecorder{start(), start(unknown), start(firstCookie, otherCookie)} {
		assert.Equal(t, http.StatusServiceUnavailable, rejected.Code)
		assert.Empty(t, rejected.Header().Values("Set-Cookie"))
	}

	replacement := start(firstCookie)
	require.Equal(t, http.StatusSeeOther, replacement.Code)
	replacementCookie := findPocketCookie(t, replacement, pocketIDPendingCookie)
	assert.NotEqual(t, firstCookie.Value, replacementCookie.Value)
	firstParams, replacementParams := paramsOf(first), paramsOf(replacement)
	for _, key := range []string{"state", "nonce", "code_challenge"} {
		assert.NotEqual(t, firstParams.Get(key), replacementParams.Get(key))
	}
	assert.Equal(t, http.StatusServiceUnavailable, start().Code)
	assert.Equal(t, http.StatusServiceUnavailable, start(firstCookie).Code)
	for _, rejected := range []*httptest.ResponseRecorder{
		callback(firstParams, firstCookie),
		callback(firstParams, replacementCookie),
		callback(replacementParams, firstCookie),
		callback(replacementParams, replacementCookie, otherCookie),
	} {
		assert.Equal(t, http.StatusUnauthorized, rejected.Code)
		assert.Empty(t, rejected.Header().Values("Set-Cookie"))
	}
	assert.Zero(t, issuer.exchanges.Load())

	otherParams := paramsOf(other)
	issuer.authorization.Store(&otherParams)
	assert.Equal(t, http.StatusSeeOther, callback(otherParams, otherCookie).Code)
	issuer.authorization.Store(&replacementParams)
	assert.Equal(t, http.StatusSeeOther, callback(replacementParams, replacementCookie).Code)

	now = now.Add(pocketIDPendingTTL)
	assert.Equal(t, http.StatusSeeOther, start().Code)
	assert.Len(t, p.pending, 1)
}

func TestPocketIDRequestPolicy(t *testing.T) {
	now := time.Now()
	p := &PocketID{
		host: testBoardHost, origin: testBoardOrigin, now: func() time.Time { return now },
		sessions: map[string]time.Time{"session": now.Add(time.Hour)},
	}
	srv := pocketTestServer(t, &mockService{tickets: []TicketInfo{{ID: "t"}}, actionFn: func(string) error { return nil }}, p)
	for _, tc := range []struct {
		name, host, peer, method, path, origin, bearer, cookie, proto string
		upgrade                                                       bool
		status                                                        int
	}{
		{name: "public bearer", bearer: "daemon-secret", status: 401},
		{name: "public query", path: "/api/config?token=daemon-secret", status: 401},
		{name: "public legacy cookie", cookie: "kontora_token=daemon-secret", status: 401},
		{name: "public session", cookie: "__Host-kontora_session=session", status: 200},
		{name: "wss on API", proto: "wss", upgrade: true, cookie: "__Host-kontora_session=session", status: 401},
		{name: "wss without upgrade", proto: "wss", path: "/ws/terminal/t", origin: testBoardOrigin, cookie: "__Host-kontora_session=session", status: 401},
		{name: "wrong host session", host: "other.example", cookie: "__Host-kontora_session=session", status: 401},
		{name: "no origin on write", method: "POST", path: "/api/tickets/t/pause", cookie: "__Host-kontora_session=session", status: 403},
		{name: "different allowed origin on write", method: "POST", path: "/api/tickets/t/pause", origin: "https://other.example", cookie: "__Host-kontora_session=session", status: 403},
		{name: "board origin on write", method: "POST", path: "/api/tickets/t/pause", origin: testBoardOrigin, cookie: "__Host-kontora_session=session", status: 200},
		{name: "local IPv4 bearer", host: "localhost:8080", bearer: "daemon-secret", status: 200},
		{name: "local IPv6 bearer", host: "[::1]:8080", peer: "[::1]:1234", bearer: "daemon-secret", status: 200},
		{name: "forwarded loopback", host: "localhost", peer: "192.0.2.10:1234", bearer: "daemon-secret", status: 401},
		{name: "local query", host: "localhost", path: "/api/config?token=daemon-secret", status: 401},
		{name: "local legacy cookie", host: "localhost", cookie: "kontora_token=daemon-secret", status: 401},
		{name: "local without bearer", host: "localhost", status: 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, method, path := tc.host, tc.method, tc.path
			if host == "" {
				host = testBoardHost
			}
			if method == "" {
				method = http.MethodGet
			}
			if path == "" {
				path = "/api/config"
			}
			r := httptest.NewRequest(method, "http://"+host+path, nil)
			r.RemoteAddr = "127.0.0.1:1234"
			if tc.peer != "" {
				r.RemoteAddr = tc.peer
			}
			proto := tc.proto
			if proto == "" {
				proto = "https"
			}
			r.Header.Set("X-Forwarded-Proto", proto)
			if tc.upgrade {
				r.Header.Set("Connection", "Upgrade")
				r.Header.Set("Upgrade", "websocket")
			}
			r.Header.Set("X-Forwarded-For", "127.0.0.1")
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Cookie", tc.cookie)
			if tc.bearer != "" {
				r.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			w := httptest.NewRecorder()
			srv.httpSrv.Handler.ServeHTTP(w, r)
			assert.Equal(t, tc.status, w.Code, w.Body.String())
			assert.Equal(t, "pocket-id", w.Header().Get("X-Kontora-Auth-Mode"))
		})
	}
	legacyQuery := pocketRequest(srv, http.MethodGet, "/?token=daemon-secret", testBoardHost, "")
	assert.Equal(t, http.StatusOK, legacyQuery.Code)
	assert.Empty(t, legacyQuery.Header().Values("Set-Cookie"))

	session := &http.Cookie{Name: pocketIDSessionCookie, Value: "session"}
	assert.Equal(t, http.StatusForbidden, pocketRequest(srv, http.MethodPost, pocketIDLogout, testBoardHost, "", session).Code)
	assert.True(t, p.validSession(session.Value))
	logout := pocketRequest(srv, http.MethodPost, pocketIDLogout, testBoardHost, testBoardOrigin, session)
	assert.Equal(t, http.StatusNoContent, logout.Code)
	assert.Equal(t, -1, findPocketCookie(t, logout, pocketIDSessionCookie).MaxAge)
	assert.Equal(t, http.StatusUnauthorized, pocketRequest(srv, http.MethodGet, "/api/config", testBoardHost, "", session).Code)

	id, ok := p.createSession()
	require.True(t, ok)
	session.Value = id
	now = now.Add(14*24*time.Hour - time.Second)
	assert.Equal(t, http.StatusOK, pocketRequest(srv, http.MethodGet, "/api/config", testBoardHost, "", session).Code)
	now = now.Add(time.Second)
	assert.Equal(t, http.StatusUnauthorized, pocketRequest(srv, http.MethodGet, "/api/config", testBoardHost, "", session).Code)
}

func TestPocketIDStreamAdmission(t *testing.T) {
	p := &PocketID{host: testBoardHost, origin: testBoardOrigin, now: time.Now,
		sessions: map[string]time.Time{"session": time.Now().Add(time.Hour)}}
	srv := pocketTestServer(t, &mockService{}, p)
	board := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = testBoardHost
		srv.httpSrv.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(board.Close)
	for _, tc := range []struct {
		name, cookie string
		status       int
	}{
		{"no session", "", 401}, {"with session", pocketIDSessionCookie + "=session", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			r, err := http.NewRequestWithContext(ctx, http.MethodGet, board.URL+"/api/events", nil)
			require.NoError(t, err)
			r.Header.Set("Cookie", tc.cookie)
			r.Header.Set("Authorization", "Bearer daemon-secret")
			resp, err := board.Client().Do(r)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, tc.status, resp.StatusCode)
			if tc.status == 200 {
				assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
				srv.broker.Broadcast(TicketEvent{Type: "config_reloaded"})
				want := "event: config_reloaded\ndata: {}\n\n"
				got := make([]byte, len(want))
				_, err := io.ReadFull(resp.Body, got)
				require.NoError(t, err)
				assert.Equal(t, want, string(got))
			}
		})
	}
}

func TestPocketIDWebSocketAdmission(t *testing.T) {
	target := viewerTarget(t, 1)
	svc := &automationViewerService{
		mockTerminalService{target: target.Identity, hasSession: true},
		func(string, uint64) (AutomationTerminalTarget, error) { return target, nil },
	}
	p := &PocketID{host: testBoardHost, origin: testBoardOrigin, now: time.Now,
		sessions: map[string]time.Time{"session": time.Now().Add(time.Hour)}}
	srv := pocketTestServer(t, svc, p)
	owner := pocketTestServer(t, svc, p)
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "laptop", TokenFile: peerTokenFile(t, "secret-peer")}}}
	require.NoError(t, WithPeers(access, nil)(owner))
	studio := httptest.NewServer(owner.httpSrv.Handler)
	t.Cleanup(studio.Close)
	srv.peers = peerBoard(t, studio.URL, &mockService{}).peers
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = testBoardHost
		srv.httpSrv.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(board.Close)
	session := pocketIDSessionCookie + "=session"
	for _, path := range []string{"/ws/terminal/t?stream=pane", "/ws/automations/a/1", "/api/servers/server-studio/tickets/t/terminal?stream=pane"} {
		for _, tc := range []struct {
			name, proto, cookie, origin string
			status                      int
		}{
			{"https with session", "https", session, testBoardOrigin, 101},
			{"wss with session", "wss", session, testBoardOrigin, 101},
			{"wss without session", "wss", "", testBoardOrigin, 401},
			{"wss without origin", "wss", session, "", 403},
			{"wss with different origin", "wss", session, "https://other.example", 403},
			{"ws with session", "ws", session, testBoardOrigin, 401},
		} {
			t.Run(fmt.Sprintf("%s/%s", path, tc.name), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				headers := http.Header{"Authorization": {"Bearer daemon-secret"}}
				headers.Set("X-Forwarded-Proto", tc.proto)
				if tc.cookie != "" {
					headers.Set("Cookie", tc.cookie)
				}
				if tc.origin != "" {
					headers.Set("Origin", tc.origin)
				}
				conn, resp, err := websocket.Dial(ctx, board.URL+path, &websocket.DialOptions{HTTPClient: board.Client(), HTTPHeader: headers})
				require.NotNil(t, resp, "%v", err)
				if resp.Body != nil {
					defer resp.Body.Close()
				}
				if tc.status == 101 {
					require.NoError(t, err)
					defer closeAutomationViewerConnection(t, conn)
				} else {
					require.Error(t, err)
				}
				assert.Equal(t, tc.status, resp.StatusCode)
			})
		}
	}
}
