package web

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/httpsend"
)

const (
	peerPrefix      = "/api/peer/v1/"
	peerBoardHeader = "X-Kontora-Board"
)

type peerCredential struct {
	token    string
	identity config.RemoteClient
}

type peerContextKey struct{}

func peerIdentity(ctx context.Context) config.RemoteClient {
	client, _ := ctx.Value(peerContextKey{}).(config.RemoteClient)
	return client
}

type PeerClient struct {
	name, base, board, token string
	client                   http.Client
	// Forwarded operations set their own time limits.
	operationClient http.Client

	watchMu      sync.Mutex
	disconnected <-chan struct{}

	pluginsConnected atomic.Bool
}

func WithPeers(access config.RemoteAccess, servers []config.RemoteServer) ServerOption {
	return func(s *Server) error {
		if err := access.Validate(s.pocketID != nil); err != nil {
			return err
		}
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
			s.peerCredentials = append(s.peerCredentials, peerCredential{
				token:    token,
				identity: config.RemoteClient{Name: c.Name, PluginAccess: c.EffectivePluginAccess(), Transport: c.Transport, TicketTransfer: c.TicketTransfer},
			})
		}
		s.peers = make(map[string]*PeerClient, len(servers))
		transport := newPeerTransport()
		for _, dest := range servers {
			token, err := load(dest.TokenFile)
			if err != nil {
				return fmt.Errorf("remote server %s: %w", dest.Name, err)
			}
			peer, err := newPeerClient(dest, token, transport)
			if err != nil {
				return fmt.Errorf("remote server %s: %w", dest.Name, err)
			}
			s.peers["server-"+dest.BoardID()] = peer
		}
		return nil
	}
}

func newPeerTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return transport
}

func newPeerClient(dest config.RemoteServer, token string, transport *http.Transport) (*PeerClient, error) {
	base, err := peerBase(dest)
	if err != nil {
		return nil, err
	}
	streams := transport.Clone()
	streams.ResponseHeaderTimeout = 15 * time.Second
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &PeerClient{
		name: dest.Name, base: base, board: dest.BoardID(), token: token,
		client:          http.Client{Transport: streams, CheckRedirect: noRedirect},
		operationClient: http.Client{Transport: transport, CheckRedirect: noRedirect},
	}, nil
}

// ProbeServer checks that the configured server accepts this client. The error
// contains the cause but not the token.
func ProbeServer(ctx context.Context, dest config.RemoteServer) error {
	token, err := config.ReadPeerToken(dest.TokenFile)
	if err != nil {
		return fmt.Errorf("token_file: %w", err)
	}
	transport := newPeerTransport()
	defer transport.CloseIdleConnections()
	peer, err := newPeerClient(dest, token, transport)
	if err != nil {
		return err
	}
	defer peer.client.CloseIdleConnections()
	resp, err := peer.get(ctx, "config")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned HTTP %d", peer.host(), resp.StatusCode)
	}
	return nil
}

func peerBase(dest config.RemoteServer) (string, error) {
	if dest.Transport != config.TailnetHTTP {
		return dest.URL + peerPrefix, nil
	}
	u, err := url.Parse(dest.URL)
	if err != nil {
		return "", err
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return "", err
	}
	ip = ip.Unmap()
	host := ip.String()
	if ip.Is6() {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	u.Host = host
	return u.String() + peerPrefix, nil
}

func (s *Server) peerTransport(next http.Handler) http.Handler {
	// A separate mux prevents an operator credential or a new local route from granting peer access.
	mux := http.NewServeMux()
	s.registerPeerOperations(mux, true)
	s.registerPeerPluginRoutes(mux, true)
	mux.HandleFunc("POST "+peerPrefix+"transfers/{action}", s.handlePeerTransfer)
	mux.HandleFunc("GET "+peerPrefix+"cards", s.handlePeerCards)
	mux.HandleFunc("GET "+peerPrefix+"cards/stream", s.handlePeerCardStream)
	mux.HandleFunc("GET "+peerPrefix+"events", s.handlePeerEvents)
	routes := gzipMiddleware(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/peer/") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if s.boardID == "" {
			writeJSONError(w, http.StatusNotFound, peerAccessDisabled)
			return
		}
		if !strings.HasPrefix(r.URL.Path, peerPrefix) {
			http.NotFound(w, r)
			return
		}
		token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		var identity config.RemoteClient
		for _, credential := range s.peerCredentials {
			if tokenMatches(credential.token, token) {
				identity = credential.identity
			}
		}
		if identity.Name == "" || !bearer || len(r.Header.Values("Authorization")) != 1 {
			writeJSONError(w, http.StatusUnauthorized, peerCredentialRefused)
			return
		}
		addr, err := netip.ParseAddrPort(r.RemoteAddr)
		local := err == nil && addr.Addr().Unmap().IsLoopback()
		host, _ := splitAuthority(r.Host)
		private := local && LoopbackHost(host)
		secure := r.TLS != nil || local && (isHTTPS(r) || isForwardedWSS(r))
		tailnet := err == nil && identity.Transport == config.TailnetHTTP && config.IsTailnetAddr(addr.Addr())
		if !private && s.pocketID != nil {
			writeJSONError(w, http.StatusForbidden, "peer access with Pocket ID requires a loopback connection and loopback Host")
			return
		}
		if !private && !secure && !tailnet {
			writeJSONError(w, http.StatusForbidden, "peer access requires loopback, HTTPS or transport: tailnet-http on a Tailscale address")
			return
		}
		if len(r.Header.Values(peerBoardHeader)) != 1 || r.Header.Get(peerBoardHeader) != s.boardID {
			writeJSONError(w, http.StatusForbidden, peerBoardRefused)
			return
		}
		w.Header().Set(peerBoardHeader, s.boardID)
		ctx := context.WithValue(r.Context(), peerContextKey{}, identity)
		routes.ServeHTTP(w, r.WithContext(ctx))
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
	return p.doWith(&p.client, req)
}

func (p *PeerClient) doWith(client *http.Client, req *http.Request) (*http.Response, error) {
	p.authorize(req.Header)
	resp, sent, err := httpsend.Do(client, req)
	if err != nil {
		return nil, p.transportError(req.Context(), sent, err)
	}
	if err := p.replyError(resp); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp, nil
}
