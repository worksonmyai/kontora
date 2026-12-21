package web

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/worksonmyai/kontora/internal/config"
)

const (
	pocketIDStart         = "/auth/pocket-id/start"
	pocketIDCallback      = "/auth/pocket-id/callback"
	pocketIDLogout        = "/auth/pocket-id/logout"
	pocketIDPendingCookie = "__Host-kontora_oidc"
	pocketIDSessionCookie = "__Host-kontora_session"
	pocketIDTimeout       = 10 * time.Second
	pocketIDPendingTTL    = 5 * time.Minute
	pocketIDSessionTTL    = 14 * 24 * time.Hour
	pocketIDPendingLimit  = 256
	pocketIDSessionLimit  = 1024
)

type pocketIDAttempt struct {
	browser, nonce, verifier string
	expires                  time.Time
}

// PocketID keeps sign-ins and sessions local to this daemon invocation.
type PocketID struct {
	host, origin, issuer string
	client               *http.Client
	oauth                oauth2.Config
	verifier             *oidc.IDTokenVerifier

	now      func() time.Time
	mu       sync.Mutex
	pending  map[string]pocketIDAttempt
	sessions map[string]time.Time
}

func NewPocketID(ctx context.Context, credentials config.PocketID, boardHost string) (*PocketID, error) {
	return newPocketID(ctx, credentials, boardHost, nil)
}

func newPocketID(ctx context.Context, credentials config.PocketID, boardHost string, transport http.RoundTripper) (*PocketID, error) {
	client := &http.Client{
		Transport: transport,
		Timeout:   pocketIDTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	issuer := credentials.IssuerURL
	if !pocketIDHTTPSURL(issuer) || strings.Contains(issuer, "?") {
		return nil, fmt.Errorf("issuer_url must be an HTTPS URL without user info, a query, or a fragment")
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, client), pocketIDTimeout)
	defer cancel()
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		// Provider errors can contain the response body.
		if ctx.Err() != nil {
			return nil, fmt.Errorf("complete Pocket ID discovery: %w", ctx.Err())
		}
		return nil, fmt.Errorf("cannot complete Pocket ID discovery; check issuer_url, TLS trust, and network access")
	}
	endpoint := provider.Endpoint()
	var metadata struct {
		JWKSURL string `json:"jwks_uri"`
	}
	if err := provider.Claims(&metadata); err != nil || !pocketIDHTTPSURL(metadata.JWKSURL) ||
		!pocketIDHTTPSURL(endpoint.AuthURL) || !pocketIDHTTPSURL(endpoint.TokenURL) {
		return nil, fmt.Errorf("expected HTTPS authorization, token, and key endpoints from Pocket ID discovery")
	}
	origin := "https://" + strings.ToLower(boardHost)
	return &PocketID{
		host:   strings.ToLower(boardHost),
		origin: origin,
		issuer: issuer,
		client: client,
		oauth: oauth2.Config{
			ClientID:     credentials.ClientID,
			ClientSecret: credentials.ClientSecret,
			Endpoint:     endpoint,
			RedirectURL:  origin + pocketIDCallback,
			Scopes:       []string{oidc.ScopeOpenID},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: credentials.ClientID}),
		now:      time.Now,
		pending:  make(map[string]pocketIDAttempt),
		sessions: make(map[string]time.Time),
	}, nil
}

func pocketIDHTTPSURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && !strings.Contains(value, "#")
}

func (p *PocketID) register(mux *http.ServeMux, log *slog.Logger) {
	endpoint := func(method string, handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if !p.boardRequest(r) {
				writeJSONError(w, http.StatusForbidden, "Pocket ID sign-in requires the HTTPS board hostname")
				return
			}
			if r.Method != method {
				w.Header().Set("Allow", method)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			handler(w, r)
		}
	}
	mux.HandleFunc("GET "+pocketIDStart, endpoint(http.MethodGet, p.start))
	mux.HandleFunc("GET "+pocketIDCallback, endpoint(http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		p.callback(w, r, log)
	}))
	mux.HandleFunc("POST "+pocketIDLogout, endpoint(http.MethodPost, p.logout))
}

func (p *PocketID) boardRequest(r *http.Request) bool {
	host := strings.ToLower(r.Host)
	if host != p.host && host != p.host+":443" {
		return false
	}
	return isHTTPS(r) || (boardSocketPath(r.URL.Path) && isForwardedWSS(r))
}

func boardSocketPath(path string) bool {
	return strings.HasPrefix(path, "/ws/") || serverTerminalPath(path)
}

// Traefik reports WSS instead of HTTPS for secure WebSocket upgrades.
func isForwardedWSS(r *http.Request) bool {
	if r.Method != http.MethodGet || !strings.EqualFold(forwardedProto(r), "wss") ||
		!strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, value := range r.Header.Values("Connection") {
		for token := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

func (p *PocketID) sameOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	return len(origins) == 1 && origins[0] == p.origin
}

func localPocketIDBearer(r *http.Request, token string) bool {
	host, _ := splitAuthority(r.Host)
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !peer.Addr().Unmap().IsLoopback() || !LoopbackHost(host) {
		return false
	}
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && tokenMatches(token, bearer)
}

func (p *PocketID) protect(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requiresAuth(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("X-Kontora-Auth-Mode", "pocket-id")
		w.Header().Set("Cache-Control", "no-store")
		if localPocketIDBearer(r, token) {
			next.ServeHTTP(w, r)
			return
		}
		cookie, err := r.Cookie(pocketIDSessionCookie)
		if !p.boardRequest(r) || err != nil || !p.validSession(cookie.Value) {
			writeJSONError(w, http.StatusUnauthorized, "sign in with Pocket ID")
			return
		}
		safeRead := r.Method == http.MethodGet || r.Method == http.MethodHead
		if (!safeRead || boardSocketPath(r.URL.Path)) && !p.sameOrigin(r) {
			writeJSONError(w, http.StatusForbidden, "Pocket ID session requires the board origin")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func setPocketIDCookie(w http.ResponseWriter, name, value string, age time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(age / time.Second),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func pocketIDPendingBrowser(r *http.Request) string {
	cookies := r.CookiesNamed(pocketIDPendingCookie)
	if len(cookies) == 1 {
		return cookies[0].Value
	}
	return ""
}

func (p *PocketID) start(w http.ResponseWriter, r *http.Request) {
	previousBrowser := pocketIDPendingBrowser(r)
	state := rand.Text()
	now := p.now()
	attempt := pocketIDAttempt{
		browser:  rand.Text(),
		nonce:    rand.Text(),
		verifier: oauth2.GenerateVerifier(),
		expires:  now.Add(pocketIDPendingTTL),
	}
	p.mu.Lock()
	for key, entry := range p.pending {
		// Only the pending cookie can identify a superseded attempt.
		if !now.Before(entry.expires) ||
			(len(previousBrowser) == len(entry.browser) && tokenMatches(entry.browser, previousBrowser)) {
			delete(p.pending, key)
		}
	}
	room := len(p.pending) < pocketIDPendingLimit
	if room {
		p.pending[state] = attempt
	}
	p.mu.Unlock()
	if !room {
		writeJSONError(w, http.StatusServiceUnavailable, "too many pending Pocket ID sign-ins; try again later")
		return
	}
	setPocketIDCookie(w, pocketIDPendingCookie, attempt.browser, pocketIDPendingTTL)
	location := p.oauth.AuthCodeURL(state, oidc.Nonce(attempt.nonce), oauth2.S256ChallengeOption(attempt.verifier))
	http.Redirect(w, r, location, http.StatusSeeOther)
}

func (p *PocketID) takeAttempt(state, browser string) (pocketIDAttempt, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	attempt, ok := p.pending[state]
	if !ok || !tokenMatches(attempt.browser, browser) {
		return pocketIDAttempt{}, false
	}
	delete(p.pending, state)
	return attempt, p.now().Before(attempt.expires)
}

func (p *PocketID) callback(w http.ResponseWriter, r *http.Request, log *slog.Logger) {
	failed := func(stage, reason string) {
		level := slog.LevelWarn
		if stage == "callback" {
			level = slog.LevelDebug
		}
		log.Log(r.Context(), level, "Pocket ID sign-in failed", "stage", stage, "reason", reason)
		writeJSONError(w, http.StatusUnauthorized, "Pocket ID sign-in failed; return to the board and try again")
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	browser := pocketIDPendingBrowser(r)
	if err != nil || browser == "" || len(query["state"]) != 1 {
		failed("callback", "invalid_request")
		return
	}
	attempt, ok := p.takeAttempt(query.Get("state"), browser)
	if !ok {
		failed("callback", "invalid_attempt")
		return
	}
	setPocketIDCookie(w, pocketIDPendingCookie, "", -time.Second)
	if query.Has("error") {
		failed("callback", "authorization_denied")
		return
	}
	if len(query["code"]) != 1 || query.Get("code") == "" ||
		(query.Has("iss") && (len(query["iss"]) != 1 || query.Get("iss") != p.issuer)) {
		failed("callback", "invalid_response")
		return
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(r.Context(), p.client), pocketIDTimeout)
	defer cancel()
	token, err := p.oauth.Exchange(ctx, query.Get("code"), oauth2.VerifierOption(attempt.verifier))
	if err != nil {
		failed("token_exchange", pocketIDExchangeReason(err))
		return
	}
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		failed("id_token", "missing_token")
		return
	}
	id, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		failed("id_token", "verification_failed")
		return
	}
	var claims struct {
		AuthorizedParty string `json:"azp"`
	}
	if id.Subject == "" || !tokenMatches(attempt.nonce, id.Nonce) || len(id.Audience) != 1 ||
		id.Claims(&claims) != nil || (claims.AuthorizedParty != "" && claims.AuthorizedParty != p.oauth.ClientID) {
		failed("id_token", "invalid_claims")
		return
	}
	session, ok := p.createSession()
	if !ok {
		log.WarnContext(r.Context(), "Pocket ID sign-in failed", "stage", "session", "reason", "capacity_reached")
		writeJSONError(w, http.StatusServiceUnavailable, "too many active Pocket ID sessions; try again later")
		return
	}
	setPocketIDCookie(w, pocketIDSessionCookie, session, pocketIDSessionTTL)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// Provider errors can contain credentials. Map them to fixed reasons before logging.
func pocketIDExchangeReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	if rejected, ok := errors.AsType[*oauth2.RetrieveError](err); ok {
		status := rejected.Response.StatusCode
		switch {
		case status >= 500 || status == http.StatusTooManyRequests:
			return "issuer_unavailable"
		case rejected.ErrorCode == "invalid_client", rejected.ErrorCode == "unauthorized_client", status == http.StatusUnauthorized:
			return "client_rejected"
		case rejected.ErrorCode == "invalid_grant":
			return "grant_rejected"
		default:
			return "exchange_rejected"
		}
	}
	if _, ok := errors.AsType[*url.Error](err); ok {
		return "request_failed"
	}
	return "invalid_response"
}

func (p *PocketID) createSession() (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for key, expires := range p.sessions {
		if !now.Before(expires) {
			delete(p.sessions, key)
		}
	}
	if len(p.sessions) >= pocketIDSessionLimit {
		return "", false
	}
	id := rand.Text()
	p.sessions[id] = now.Add(pocketIDSessionTTL)
	return id, true
}

func (p *PocketID) validSession(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.now().Before(p.sessions[id]) {
		return true
	}
	delete(p.sessions, id)
	return false
}

func (p *PocketID) logout(w http.ResponseWriter, r *http.Request) {
	if !p.sameOrigin(r) {
		writeJSONError(w, http.StatusForbidden, "Pocket ID sign-out requires the board origin")
		return
	}
	if cookie, err := r.Cookie(pocketIDSessionCookie); err == nil {
		p.mu.Lock()
		delete(p.sessions, cookie.Value)
		p.mu.Unlock()
	}
	setPocketIDCookie(w, pocketIDSessionCookie, "", -time.Second)
	w.WriteHeader(http.StatusNoContent)
}
