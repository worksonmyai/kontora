package web

import (
	"context"
	"net/http"
	"net/netip"
	"slices"
	"time"
)

type tokenlessKey struct{}

// loopbackAccess admits direct loopback requests that present no credential.
// A presented one still has to be valid, so an expired or restricted
// credential cannot fall back to board access. Stale sign-in cookies are
// ignored because the browser sends them on its own.
func (s *Server) loopbackAccess(authenticated, routes http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requiresAuth(r.URL.Path) || !directLoopbackRequest(r) || s.presentsCredential(r) {
			authenticated.ServeHTTP(w, r)
			return
		}
		routes.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tokenlessKey{}, true)))
	})
}

func (s *Server) presentsCredential(r *http.Request) bool {
	return hasAnyHeader(r.Header, "Authorization", OperatorTokenHeader) || r.URL.Query().Has("token") ||
		slices.ContainsFunc(r.CookiesNamed(tokenCookieName), func(c *http.Cookie) bool {
			return s.validBrowserSession(c.Value, time.Now()) || tokenMatches(s.token, c.Value)
		})
}

// refuseTokenless answers a request that only loopbackAccess admitted.
func refuseTokenless(w http.ResponseWriter, r *http.Request) bool {
	if r.Context().Value(tokenlessKey{}) == nil {
		return false
	}
	writeJSONError(w, http.StatusUnauthorized, "plugin operations need the web token even with web.trust_loopback: set KONTORA_TOKEN, or open the UI once with ?token=...")
	return true
}

// directLoopbackRequest reports a connection from this machine that names it
// by a loopback host and shows no sign of a proxy.
func directLoopbackRequest(r *http.Request) bool {
	host, port := splitAuthority(r.Host)
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !peer.Addr().Unmap().IsLoopback() || !LoopbackHost(host) {
		return false
	}
	// web.allowed_hosts also admits other origins, which are not local pages.
	if origin := r.Header.Get("Origin"); origin != "" && !sameLocalOrigin(origin, port, nil) {
		return false
	}
	return !hasAnyHeader(r.Header, "Forwarded", "Via", "X-Real-Ip", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto")
}
