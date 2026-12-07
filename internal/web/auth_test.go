package web

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/tmux"
)

func startAuthTestServer(t *testing.T, svc TicketService, token string) *Server {
	t.Helper()
	return startTestServer(t, svc, NewSSEBroker(), token, tmux.DefaultSessionName)
}

type authResult struct {
	statusCode int
	body       string
	cookies    []*http.Cookie
}

func doAuthRequest(t *testing.T, srv *Server, path string, mutate func(*http.Request)) authResult {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+srv.Addr()+path, nil)
	require.NoError(t, err)
	if mutate != nil {
		mutate(req)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return authResult{statusCode: resp.StatusCode, body: string(body), cookies: resp.Cookies()}
}

func TestAuth_RejectsWithoutToken(t *testing.T) {
	srv := startAuthTestServer(t, &mockService{}, "secret")

	res := doAuthRequest(t, srv, "/api/tickets", nil)
	assert.Equal(t, http.StatusUnauthorized, res.statusCode)
	assert.NotContains(t, res.body, "tickets")
}

func TestAuth_BearerHeaderAuthorizes(t *testing.T) {
	srv := startAuthTestServer(t, &mockService{}, "secret")

	res := doAuthRequest(t, srv, "/api/tickets", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer secret")
	})
	assert.Equal(t, http.StatusOK, res.statusCode)
	assert.Contains(t, res.body, "tickets")
}

func TestAuth_WrongBearerRejected(t *testing.T) {
	srv := startAuthTestServer(t, &mockService{}, "secret")

	res := doAuthRequest(t, srv, "/api/tickets", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer wrong")
	})
	assert.Equal(t, http.StatusUnauthorized, res.statusCode)
}

func TestAuth_CookieAuthorizes(t *testing.T) {
	srv := startAuthTestServer(t, &mockService{}, "secret")

	res := doAuthRequest(t, srv, "/api/tickets", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: tokenCookieName, Value: "secret"})
	})
	assert.Equal(t, http.StatusOK, res.statusCode)
	assert.Contains(t, res.body, "tickets")
}

func TestAuth_QueryTokenAuthorizes(t *testing.T) {
	srv := startAuthTestServer(t, &mockService{}, "secret")

	res := doAuthRequest(t, srv, "/api/tickets?token=secret", nil)
	assert.Equal(t, http.StatusOK, res.statusCode)
}

func TestAuth_NoTokenConfiguredAllowsOpenAccess(t *testing.T) {
	srv := startAuthTestServer(t, &mockService{}, "")

	res := doAuthRequest(t, srv, "/api/tickets", nil)
	assert.Equal(t, http.StatusOK, res.statusCode)
	assert.Contains(t, res.body, "tickets")
}

// The stats endpoint answers 401 before it validates the range, so a bad
// request without credentials never reaches the aggregator.
func TestAuth_StatsRejectedBeforeRangeValidation(t *testing.T) {
	computed := false
	svc := &mockService{statsFn: func(StatsQuery) (StatsInfo, error) {
		computed = true
		return StatsInfo{}, nil
	}}
	srv := startAuthTestServer(t, svc, "secret")

	res := doAuthRequest(t, srv, "/api/stats?range=bogus", nil)
	assert.Equal(t, http.StatusUnauthorized, res.statusCode)

	authed := doAuthRequest(t, srv, "/api/stats?range=bogus", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer secret")
	})
	assert.Equal(t, http.StatusBadRequest, authed.statusCode)
	assert.False(t, computed, "no payload should be computed for either request")
}

func TestAuth_HealthAndStaticPublic(t *testing.T) {
	srv := startAuthTestServer(t, &mockService{}, "secret")

	for _, tc := range []struct {
		path string
		want int
	}{
		{"/health", http.StatusOK},
		{"/", http.StatusOK},
		{"/api/tickets", http.StatusUnauthorized},
		{"/ws/terminal/tst-001", http.StatusUnauthorized},
	} {
		t.Run(tc.path, func(t *testing.T) {
			res := doAuthRequest(t, srv, tc.path, nil)
			assert.Equal(t, tc.want, res.statusCode)
		})
	}
}

func TestAuth_QueryTokenOnStaticSetsCookieAndRedirects(t *testing.T) {
	srv := startAuthTestServer(t, &mockService{}, "secret")

	req, err := http.NewRequest(http.MethodGet, "http://"+srv.Addr()+"/board%20view?token=secret&ui=bb&view=active", nil)
	require.NoError(t, err)
	// Don't follow the redirect so we can inspect the cookie and Location.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusSeeOther, resp.StatusCode)

	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == tokenCookieName {
			cookie = c
		}
	}
	require.NotNil(t, cookie, "expected kontora_token cookie to be set")
	assert.NotEqual(t, "secret", cookie.Value)
	assert.Equal(t, int(tokenCookieMaxAge.Seconds()), cookie.MaxAge)
	assert.True(t, cookie.HttpOnly)
	assert.False(t, cookie.Secure, "plain HTTP must not mark the cookie Secure, or the browser drops it")
	assert.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
	assert.Empty(t, cookie.Domain, "sign-in leaves the cookie host-only")
	assert.Equal(t, "/board%20view?ui=bb&view=active", resp.Header.Get("Location"))
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))

	res := doAuthRequest(t, srv, "/api/tickets", func(r *http.Request) {
		r.AddCookie(cookie)
	})
	assert.Equal(t, http.StatusOK, res.statusCode)
}

func TestBugHuntServerBrowserSessionLifetime(t *testing.T) {
	srv := startAuthTestServer(t, &mockService{}, "secret")
	other := startAuthTestServer(t, &mockService{}, "secret")
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	value := srv.browserSession(now)
	assert.True(t, srv.validBrowserSession(value, now.Add(tokenCookieMaxAge-time.Second)))
	assert.False(t, srv.validBrowserSession(value, now.Add(tokenCookieMaxAge)))
	assert.False(t, other.validBrowserSession(value, now), "a new server instance requires sign-in even with the same shared token")
}

func TestTokenMatches(t *testing.T) {
	for _, tc := range []struct {
		name, want, got string
		match           bool
	}{
		{name: "equal", want: "secret", got: "secret", match: true},
		{name: "different same length", want: "secret", got: "secrex"},
		{name: "different length", want: "secret", got: "s"},
		{name: "missing", want: "secret"},
		{name: "unconfigured", got: "secret"},
		{name: "both empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.match, tokenMatches(tc.want, tc.got))
		})
	}
}

func TestIsHTTPS(t *testing.T) {
	tests := []struct {
		name           string
		directTLS      bool
		forwardedProto string
		want           bool
	}{
		{name: "plain http", want: false},
		{name: "direct tls", directTLS: true, want: true},
		{name: "proxy https", forwardedProto: "https", want: true},
		{name: "proxy https uppercase", forwardedProto: "HTTPS", want: true},
		{name: "proxy http", forwardedProto: "http", want: false},
		{name: "proxy chain takes first", forwardedProto: "https, http", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.directTLS {
				r.TLS = &tls.ConnectionState{}
			}
			if tt.forwardedProto != "" {
				r.Header.Set("X-Forwarded-Proto", tt.forwardedProto)
			}
			assert.Equal(t, tt.want, isHTTPS(r))
		})
	}
}
