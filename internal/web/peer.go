package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
)

const (
	peerPrefix      = "/api/peer/v1/"
	peerBoardHeader = "X-Kontora-Board"
)

var errPeerRefused = errors.New("server refused the connection")

type PeerClient struct {
	base, board, token string
	client             http.Client

	watchMu      sync.Mutex
	disconnected <-chan struct{}
}

func WithPeers(access config.RemoteAccess, servers []config.RemoteServer) ServerOption {
	return func(s *Server) error {
		if access.ID == "" && len(servers) == 0 {
			return nil
		}
		if s.token == "" && s.pocketID == nil || s.authority != nil {
			return errors.New("remote boards require web.token or Pocket ID")
		}
		seen := map[string]bool{s.token: true}
		load := func(file string) (string, error) {
			token, err := config.ReadPeerToken(file)
			if err != nil {
				return "", err
			}
			if seen[token] {
				return "", errors.New("use different tokens for the web login and each direction of each remote connection")
			}
			seen[token] = true
			return token, nil
		}
		s.boardID = access.ID
		for _, c := range access.Clients {
			token, err := load(c.TokenFile)
			if err != nil {
				return fmt.Errorf("remote_access client %s: %w", c.Name, err)
			}
			s.peerTokens = append(s.peerTokens, token)
		}
		s.peers = make(map[string]*PeerClient, len(servers))
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		transport.ResponseHeaderTimeout = 15 * time.Second
		for _, dest := range servers {
			token, err := load(dest.TokenFile)
			if err != nil {
				return fmt.Errorf("remote server %s: %w", dest.Name, err)
			}
			s.peers["server-"+dest.BoardID()] = &PeerClient{base: dest.URL + peerPrefix, board: dest.BoardID(), token: token, client: http.Client{
				Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}}
		}
		return nil
	}
}

func (s *Server) peerTransport(next http.Handler) http.Handler {
	// A separate mux prevents an operator credential or a new local route from granting peer access.
	mux := http.NewServeMux()
	s.registerPeerOperations(mux, true)
	mux.HandleFunc("GET "+peerPrefix+"cards", s.handlePeerCards)
	mux.HandleFunc("GET "+peerPrefix+"events", s.handlePeerEvents)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/peer/") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if s.boardID == "" || !strings.HasPrefix(r.URL.Path, peerPrefix) {
			http.NotFound(w, r)
			return
		}
		addr, err := netip.ParseAddrPort(r.RemoteAddr)
		local := err == nil && addr.Addr().Unmap().IsLoopback()
		host, _ := splitAuthority(r.Host)
		private := local && LoopbackHost(host)
		secure := r.TLS != nil || local && (isHTTPS(r) || isForwardedWSS(r))
		if !private && (s.pocketID != nil || !secure) {
			writeJSONError(w, http.StatusForbidden, "peer access requires a private loopback connection or HTTPS")
			return
		}
		token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		authorized := false
		for _, want := range s.peerTokens {
			if tokenMatches(want, token) {
				authorized = true
			}
		}
		if !authorized || !bearer {
			writeJSONError(w, http.StatusUnauthorized, "invalid peer credential")
			return
		}
		if r.Header.Get(peerBoardHeader) != s.boardID {
			writeJSONError(w, http.StatusForbidden, "wrong board")
			return
		}
		w.Header().Set(peerBoardHeader, s.boardID)
		mux.ServeHTTP(w, r)
	})
}

func (p *PeerClient) authorize(h http.Header) {
	h.Set("Authorization", "Bearer "+p.token)
	h.Set(peerBoardHeader, p.board)
}

func (p *PeerClient) get(ctx context.Context, operation string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+operation, nil)
	if err != nil {
		return nil, errors.New("invalid peer request")
	}
	return p.do(req)
}

func (p *PeerClient) do(req *http.Request) (*http.Response, error) {
	p.authorize(req.Header)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, errors.New("server unavailable")
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden && resp.Header.Get(peerBoardHeader) == "" {
		resp.Body.Close()
		return nil, errPeerRefused
	}
	if resp.Header.Get(peerBoardHeader) != p.board || resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.StatusCode != http.StatusNotModified {
		resp.Body.Close()
		return nil, errors.New("unexpected server response")
	}
	return resp, nil
}
