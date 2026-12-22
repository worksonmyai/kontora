package web

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
)

func peerTokenFile(t *testing.T, value string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(value), 0600))
	return file
}

type peerAccessService struct {
	mockService
	identity config.RemoteClient
}

func (s *peerAccessService) EditTicket(ctx context.Context, id string, _ EditTicketRequest) (TicketInfo, error) {
	s.identity = peerIdentity(ctx)
	return TicketInfo{ID: id}, nil
}

func TestPeerAccess(t *testing.T) {
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{
		{Name: "laptop", TokenFile: peerTokenFile(t, "private")},
		{Name: "desktop", TokenFile: peerTokenFile(t, "second"), PluginAccess: "commands"},
		{Name: "tailnet", TokenFile: peerTokenFile(t, "third"), Transport: "tailnet-http"},
	}}
	svc := &peerAccessService{}
	srv, err := New(svc, NewSSEBroker(), "127.0.0.1", 0, "operator", nil, "", slog.Default(), WithPeers(access, nil))
	require.NoError(t, err)
	for _, tc := range []struct {
		name, path, token, id, addr string
		want                        int
	}{
		{"allowed", "/api/peer/v1/config", "private", "studio", "127.0.0.1:1234", 200},
		{"HTTPS", "https://127.0.0.1/api/peer/v1/config", "private", "studio", "192.168.1.10:5000", 200},
		{"tailnet", peerPrefix + "config", "third", "studio", "100.70.1.2:5000", 200},
		{"tailnet IPv6", peerPrefix + "config", "third", "studio", "[fd7a:115c:a1e0::1]:5000", 200},
		{"tailnet mapped", peerPrefix + "config", "third", "studio", "[::ffff:100.70.1.2]:5000", 200},
		{"tailnet default", peerPrefix + "config", "private", "studio", "100.70.1.2:5000", 403},
		{"tailnet invalid", peerPrefix + "config", "old", "studio", "100.70.1.2:5000", 401},
		{"LAN", peerPrefix + "config", "third", "studio", "192.168.1.10:5000", 403},
		{"LAN default", peerPrefix + "config", "private", "studio", "192.168.1.10:5000", 403},
		{"operator", "/api/peer/v1/config", "operator", "studio", "127.0.0.1:1234", 401},
		{"revoked", "/api/peer/v1/config", "old", "studio", "127.0.0.1:1234", 401},
		{"wrong owner", "/api/peer/v1/config", "private", "other", "127.0.0.1:1234", 403},
		{"old protocol", "/api/peer/v0/config", "private", "studio", "127.0.0.1:1234", 404},
		{"raw config", "/api/peer/v1/config/raw", "private", "studio", "127.0.0.1:1234", 404},
		{"terminal token", "/api/peer/v1/tickets/same/terminal", "old", "studio", "127.0.0.1:1234", 401},
		{"terminal board", "/api/peer/v1/tickets/same/terminal", "private", "other", "127.0.0.1:1234", 403},
		{"terminal version", "/api/peer/v0/tickets/same/terminal", "private", "studio", "127.0.0.1:1234", 404},
		{"no transit", "/api/peer/v1/servers/server-next/config", "private", "studio", "127.0.0.1:1234", 404},
		{"no local API", "/api/config", "private", "studio", "127.0.0.1:1234", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := tc.path
			if strings.HasPrefix(target, "/") {
				target = "http://127.0.0.1" + target
			}
			r := httptest.NewRequest(http.MethodGet, target, nil)
			r.RemoteAddr = tc.addr
			r.Header.Set("Authorization", "Bearer "+tc.token)
			r.Header.Set(peerBoardHeader, tc.id)
			w := httptest.NewRecorder()
			srv.httpSrv.Handler.ServeHTTP(w, r)
			require.Equal(t, tc.want, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), "private")
			if tc.want == http.StatusOK && r.URL.Path == peerPrefix+"config" {
				require.Contains(t, w.Body.String(), `"supports_init_base_branch":true`)
			}
		})
	}
	for _, tc := range []struct {
		path, token string
		want        config.RemoteClient
	}{
		{peerPrefix + "tickets/same/edit", "second", config.RemoteClient{Name: "desktop", PluginAccess: "commands"}},
		{peerPrefix + "tickets/same/edit", "private", config.RemoteClient{Name: "laptop", PluginAccess: "off"}},
		{"/api/tickets/same/edit", "operator", config.RemoteClient{}},
	} {
		body := `{"expected_edit_revision":"before","description":"updated"}`
		r := httptest.NewRequest(http.MethodPut, "http://127.0.0.1"+tc.path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer "+tc.token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(peerBoardHeader, "studio")
		w := httptest.NewRecorder()
		srv.httpSrv.Handler.ServeHTTP(w, r)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, tc.want, svc.identity)
	}
}

func TestPeerPocketID(t *testing.T) {
	s := &Server{svc: &mockService{}, pocketID: &PocketID{}}
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "laptop", TokenFile: peerTokenFile(t, "secret")}}}
	require.NoError(t, WithPeers(access, nil)(s))
	// Exercise the runtime restriction even if startup validation is bypassed.
	s.peerCredentials[0].identity.Transport = config.TailnetHTTP
	for _, tc := range []struct {
		origin, addr string
		want         int
	}{
		{"http://100.68.187.116:8080", "100.70.1.2:5000", 403},
		{"https://studio.example", "127.0.0.1:1234", 403}, {"https://localhost", "192.0.2.1:1234", 403}, {"http://127.0.0.1", "127.0.0.1:1234", 200},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.origin+peerPrefix+"config", nil)
		r.Header.Set("Authorization", "Bearer secret")
		r.Header.Set(peerBoardHeader, "studio")
		r.RemoteAddr = tc.addr
		w := httptest.NewRecorder()
		s.peerTransport(http.NotFoundHandler()).ServeHTTP(w, r)
		require.Equal(t, tc.want, w.Code, tc.origin)
	}
}

func TestPeerStartup(t *testing.T) {
	t.Run("Pocket ID permits outbound tailnet HTTP only", func(t *testing.T) {
		s := &Server{pocketID: &PocketID{}}
		servers := []config.RemoteServer{{Name: "macbook", URL: "http://100.68.187.116:8080", Transport: "tailnet-http", TokenFile: peerTokenFile(t, "outbound")}}
		require.NoError(t, WithPeers(config.RemoteAccess{}, servers)(s))
		access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "macbook", Transport: "tailnet-http", TokenFile: peerTokenFile(t, "incoming")}}}
		require.ErrorContains(t, WithPeers(access, nil)(s), "pocket_id")
	})
	for _, tc := range []struct{ name, login, file string }{
		{"anonymous", "", peerTokenFile(t, "peer")}, {"same token", "web", peerTokenFile(t, "web")}, {"missing file", "web", filepath.Join(t.TempDir(), "missing")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(&mockService{}, NewSSEBroker(), "127.0.0.1", 0, tc.login, nil, "", slog.Default(), WithPeers(config.RemoteAccess{}, []config.RemoteServer{{Name: "studio", URL: "https://studio.example", TokenFile: tc.file}}))
			require.Error(t, err)
		})
	}
	for _, tc := range []struct{ name, token, access, want string }{
		{"invalid access", "other", "all", "remote_access.clients[1].plugin_access"},
		{"shared client token", "private", "commands", "different tokens"},
		{"operator token", "web", "views", "different tokens"},
		{"outbound token", "outbound", "off", "different tokens"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{
				{Name: "laptop", TokenFile: peerTokenFile(t, "private")},
				{Name: "desktop", TokenFile: peerTokenFile(t, tc.token), PluginAccess: tc.access},
			}}
			servers := []config.RemoteServer{{Name: "remote", URL: "https://remote.example", TokenFile: peerTokenFile(t, "outbound")}}
			err := WithPeers(access, servers)(&Server{token: "web"})
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "private")
		})
	}
}

func TestPeerSnapshotRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	reading := make(chan struct{})
	changed := make(chan struct{})
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(peerBoardHeader, "studio")
		switch r.URL.Path {
		case peerPrefix + "events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			select {
			case <-reading:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, "data: {\"tickets\":{\"a\":true}}\n\n")
			w.(http.Flusher).Flush()
			close(changed)
			<-r.Context().Done()
		case peerPrefix + "cards":
			if reads.Add(1) == 1 {
				close(reading)
				select {
				case <-changed:
				case <-r.Context().Done():
					return
				}
				_, _ = io.WriteString(w, `[{"id":"a","title":"old"}]`)
				return
			}
			_, _ = io.WriteString(w, `[{"id":"a","title":"new"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := PeerClient{base: srv.URL + peerPrefix, board: "studio"}
	var titles []string
	_ = p.Watch(ctx, nil, func(cards map[string]TicketInfo, changes PeerChanges) {
		titles = append(titles, cards["a"].Title)
		if len(titles) == 2 {
			require.True(t, changes.Tickets["a"])
			cancel()
		}
	})
	require.Equal(t, []string{"old", "new"}, titles)
}

func TestPeerOnlyObservesPrimary(t *testing.T) {
	b := NewSSEBroker()
	ch, stop := b.subscribePrimary()
	defer stop()
	for range 100 {
		b.Broadcast(TicketEvent{Type: "secondary_ticket_updated", Ticket: TicketInfo{Source: "server-linux"}})
		b.Broadcast(TicketEvent{Type: "ticket_sources_changed"})
	}
	require.Empty(t, ch)
	b.Broadcast(TicketEvent{Type: "terminal_ready", Ticket: TicketInfo{ID: "a"}})
	b.Broadcast(TicketEvent{Type: "terminal_ready", Ticket: TicketInfo{ID: "b", Source: "server-linux"}})
	for range 100 {
		b.Broadcast(TicketEvent{Type: "ticket_updated", Ticket: TicketInfo{ID: "a"}})
		b.Broadcast(TicketEvent{Type: "ticket_updated", Ticket: TicketInfo{ID: "b"}})
	}
	b.Broadcast(TicketEvent{Type: "config_reloaded"})
	require.Len(t, ch, 1)
	require.Equal(t, PeerChanges{Config: true, Tickets: map[string]bool{"a": true, "b": false}}, <-ch)
}

func TestPeerClient(t *testing.T) {
	for _, tc := range []struct{ origin, bind, dial string }{
		{"http://[::ffff:100.68.187.116]:8080", "100.68.187.116", "100.68.187.116:8080"},
		{"http://[fd7a:115c:a1e0:0:0:0:0:1]", "fd7a:115c:a1e0::1", "[fd7a:115c:a1e0::1]:80"},
		{"http://[fd7a:115c:a1e0::1]:8080", "fd7a:115c:a1e0::1", "[fd7a:115c:a1e0::1]:8080"},
	} {
		t.Run(tc.origin, func(t *testing.T) {
			token := peerTokenFile(t, "private")
			access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "laptop", Transport: config.TailnetHTTP, TokenFile: token}}}
			owner, err := New(&mockService{}, NewSSEBroker(), tc.bind, 0, "owner", nil, "", slog.Default(), WithPeers(access, nil))
			require.NoError(t, err)
			defer owner.stopPeers()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.RemoteAddr = "100.70.1.2:5000"
				owner.httpSrv.Handler.ServeHTTP(w, r)
			}))
			defer srv.Close()
			s := &Server{token: "web"}
			dest := config.RemoteServer{Name: "studio", URL: tc.origin, Transport: config.TailnetHTTP, TokenFile: token}
			require.NoError(t, WithPeers(config.RemoteAccess{}, []config.RemoteServer{dest})(s))
			peer := s.Peer("server-studio")
			peer.client.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr != tc.dial {
					t.Errorf("peer dialed %s, want %s", addr, tc.dial)
				}
				return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
			}
			resp, err := peer.get(t.Context(), "config")
			require.NoError(t, err)
			resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
		})
	}
	for _, tc := range []struct {
		name    string
		status  int
		board   string
		body    string
		want    string
		refused bool
		hold    bool
	}{
		{name: "accepted", status: 200, board: "studio", body: "private"},
		{name: "owner error", status: 500, board: "studio", body: "private"},
		{name: "another service", status: 200, body: "private", want: "Another service answered at HOST (HTTP 200)"},
		{name: "another service refuses", status: 403, body: "private", want: "Another service answered at HOST (HTTP 403)"},
		{name: "another service without the page", status: 404, body: "404 page not found\n", want: "Another service answered at HOST (HTTP 404)"},
		{name: "redirect", status: 307, board: "studio", body: "private", want: "Another service answered at HOST (HTTP 307)"},
		{name: "wrong board in the reply", status: 200, board: "other", body: "private", want: "HOST has a board ID other than studio"},
		{name: "wrong board", status: 403, body: `{"error":"wrong board"}`, want: "HOST has a board ID other than studio", refused: true},
		{name: "token", status: 401, board: "studio", body: "private", want: "HOST rejected the token", refused: true},
		{name: "transport", status: 403, body: `{"error":"peer access requires HTTPS"}`, want: "HOST does not allow this connection type. Use loopback, HTTPS or transport: tailnet-http", refused: true},
		{name: "host name", status: 403, body: `{"error":"refused: Host \"studio\" is not this machine"}`, want: "HOST does not accept this host name. Add it to web.allowed_hosts there", refused: true},
		{name: "peer access", status: 404, body: `{"error":"peer access is not enabled"}`, want: "Peer access is not enabled on HOST. Set remote_access there", refused: true},
		{name: "held open", status: 200, want: "Another service answered at HOST (HTTP 200)", hold: true},
		{name: "token refusal held open", status: 401, want: "HOST rejected the token", refused: true, hold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/peer/v1/config" || r.Header.Get("Authorization") != "Bearer private" || r.Header.Get("Cookie") != "" || r.Header.Get(peerBoardHeader) != "studio" {
					t.Error("unexpected peer request")
				}
				w.Header().Set("Location", "/redirected")
				if tc.board != "" {
					w.Header().Set(peerBoardHeader, tc.board)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
				if tc.hold {
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
					case <-time.After(3 * peerRefusalLimit):
						t.Error("the client kept the reply open")
					}
				}
			}))
			defer srv.Close()
			s := &Server{token: "web"}
			require.NoError(t, WithPeers(config.RemoteAccess{}, []config.RemoteServer{{Name: "studio", URL: srv.URL, TokenFile: peerTokenFile(t, "private")}})(s))
			resp, err := s.peers["server-studio"].get(context.Background(), "config")
			if tc.want == "" {
				require.NoError(t, err)
				resp.Body.Close()
				return
			}
			require.EqualError(t, err, strings.ReplaceAll(tc.want, "HOST", strings.TrimPrefix(srv.URL, "http://")))
			require.Equal(t, tc.refused, peerRefused(err))
		})
	}
}

func TestPeerClientConnectionErrors(t *testing.T) {
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	defer untrusted.Close()
	untrusted.Config.ErrorLog = log.New(io.Discard, "", 0)
	dropped := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer dropped.Close()
	silent := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer silent.Close()
	dialError := func(err error) func(string) (net.Conn, error) {
		return func(string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Source: &net.TCPAddr{Port: 50123}, Err: err}
		}
	}
	dialTo := func(srv *httptest.Server) func(string) (net.Conn, error) {
		return func(network string) (net.Conn, error) { return net.Dial(network, srv.Listener.Addr().String()) }
	}
	for _, tc := range []struct {
		name, want string
		dial       func(string) (net.Conn, error)
		trust      *httptest.Server
		sent       bool
	}{
		{"unknown name", "Host name not found: studio.example", dialError(&net.DNSError{Err: "no such host", Name: "studio.example"}), nil, false},
		{"refused", "Connection refused by studio.example", dialError(os.NewSyscallError("connect", syscall.ECONNREFUSED)), nil, false},
		{"no route", "No route to studio.example", dialError(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), nil, false},
		{"dial timeout", "studio.example did not answer in time", dialError(os.ErrDeadlineExceeded), nil, false},
		{"other dial error", "Could not connect to studio.example", dialError(errors.New("private")), nil, false},
		{"certificate", "The certificate of studio.example is not trusted", dialTo(untrusted), nil, false},
		{"lost reply", "Lost the connection to studio.example", dialTo(dropped), dropped, true},
		{"no reply", "studio.example did not answer in time", dialTo(silent), silent, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := config.RemoteServer{Name: "studio", ID: "studio", URL: "https://studio.example"}
			transport := newPeerTransport()
			transport.DialContext = func(_ context.Context, network, _ string) (net.Conn, error) { return tc.dial(network) }
			if tc.trust != nil {
				roots := x509.NewCertPool()
				roots.AddCert(tc.trust.Certificate())
				transport.TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com"}
			}
			peer, err := newPeerClient(dest, "private", transport)
			require.NoError(t, err)
			peer.client.Transport.(*http.Transport).ResponseHeaderTimeout = 100 * time.Millisecond
			_, err = peer.get(t.Context(), "config") //nolint:bodyclose // Every case fails without a response.
			require.EqualError(t, err, tc.want)
			require.Equal(t, !tc.sent, peerRefused(err))
		})
	}
}

type peerCardsService struct {
	*mockService
	mu    sync.Mutex
	cards []TicketInfo
}

func (s *peerCardsService) PrimaryCards() []TicketInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.cards)
}
func (s *peerCardsService) RemoteCards(string) ([]TicketInfo, bool) { return nil, false }
func (s *peerCardsService) RemoteSources() []TicketSourceInfo       { return nil }

func TestPeerCardStream(t *testing.T) {
	for _, encoding := range []string{"gzip", "identity"} {
		t.Run(encoding, func(t *testing.T) {
			release := func(ms int64) *PluginReleaseInfo { return &PluginReleaseInfo{ConfigRevision: 1, RemainingMS: ms} }
			svc := &peerCardsService{mockService: &mockService{}, cards: []TicketInfo{
				{ID: "a", Title: strings.Repeat("long ", 20<<10)}, {ID: "b", Title: "B"}, {ID: "wait", PluginRelease: release(9000)},
			}}
			broker := NewSSEBroker()
			access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "laptop", TokenFile: peerTokenFile(t, "private")}}}
			owner, err := New(svc, broker, "127.0.0.1", 0, "owner", nil, "", slog.Default(), WithPeers(access, nil))
			require.NoError(t, err)
			srv := httptest.NewServer(owner.httpSrv.Handler)
			defer srv.Close()
			defer owner.stopPeers()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+peerPrefix+"cards/stream", nil)
			require.NoError(t, err)
			(&PeerClient{token: "private", board: "studio"}).authorize(req.Header)
			req.Header.Set("Accept-Encoding", encoding)
			resp, err := http.DefaultTransport.RoundTrip(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
			var body io.Reader = resp.Body
			if encoding == "gzip" {
				require.Equal(t, "gzip", resp.Header.Get("Content-Encoding"))
				body, err = gzip.NewReader(resp.Body)
				require.NoError(t, err)
			} else {
				require.Empty(t, resp.Header.Get("Content-Encoding"))
			}
			scanner := newPeerScanner(body)
			// Each frame must arrive before the test causes the next one.
			next := func() peerCardUpdate {
				t.Helper()
				for scanner.Scan() {
					if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
						var update peerCardUpdate
						require.NoError(t, json.Unmarshal([]byte(data), &update))
						return update
					}
				}
				t.Fatalf("card stream ended: %v", scanner.Err())
				return peerCardUpdate{}
			}
			first := next()
			require.True(t, first.Reset)
			require.Equal(t, svc.PrimaryCards(), first.Cards)
			for _, tc := range []struct {
				name  string
				edit  func()
				event TicketEvent
				want  peerCardUpdate
			}{
				{"one card changed", func() { svc.cards[1].Title = "B2" }, TicketEvent{Type: "ticket_updated", Ticket: TicketInfo{ID: "b"}},
					peerCardUpdate{Cards: []TicketInfo{{ID: "b", Title: "B2"}}, Tickets: map[string]bool{"b": false}}},
				{"another card changed", func() { svc.cards[1].Ready = true }, TicketEvent{Type: "ticket_updated", Ticket: TicketInfo{ID: "prereq"}},
					peerCardUpdate{Cards: []TicketInfo{{ID: "b", Title: "B2", Ready: true}}, Tickets: map[string]bool{"prereq": false}}},
				{"reaction", func() {}, TicketEvent{Type: "ticket_updated", Ticket: TicketInfo{ID: "b"}},
					peerCardUpdate{Tickets: map[string]bool{"b": false}}},
				{"plugin wait countdown", func() { svc.cards[2].PluginRelease = release(10) }, TicketEvent{Type: "terminal_ready", Ticket: TicketInfo{ID: "a"}},
					peerCardUpdate{Tickets: map[string]bool{"a": true}}},
				{"plugin wait released", func() { svc.cards[2].PluginRelease = nil }, TicketEvent{Type: "config_reloaded"},
					peerCardUpdate{Cards: []TicketInfo{{ID: "wait"}}, Config: true}},
				{"removed", func() { svc.cards = svc.cards[1:] }, TicketEvent{Type: "ticket_deleted", Ticket: TicketInfo{ID: "a"}},
					peerCardUpdate{Removed: []string{"a"}, Tickets: map[string]bool{"a": false}}},
			} {
				svc.mu.Lock()
				tc.edit()
				svc.mu.Unlock()
				broker.Broadcast(tc.event)
				require.Equal(t, tc.want, next(), tc.name)
			}
			var diff peerCardDiff
			_, err = diff.next(nil, PeerChanges{})
			require.NoError(t, err)
			update, err := diff.next(nil, PeerChanges{})
			require.NoError(t, err)
			require.True(t, update.empty())
		})
	}
}

func TestPeerClientCardStream(t *testing.T) {
	type published struct {
		titles  map[string]string
		changes PeerChanges
	}
	long := strings.Repeat("x", 100<<10)
	reset := func(cards string) string { return `data: {"reset":true,"cards":[` + cards + "]}\n\n" }
	for _, tc := range []struct {
		name    string
		streams []string
		retry   bool
		want    []published
		err     string
	}{
		{"applies differences", []string{reset(`{"id":"a","title":"A"},{"id":"b","title":"`+long+`"}`) +
			"data: {\"cards\":[{\"id\":\"a\",\"title\":\"A2\"},{\"id\":\"c\",\"title\":\"C\"}],\"removed\":[\"b\"],\"tickets\":{\"c\":true}}\n\n"}, false,
			[]published{{map[string]string{"a": "A", "b": long}, PeerChanges{}},
				{map[string]string{"a": "A2", "c": "C"}, PeerChanges{Tickets: map[string]bool{"c": true}}}}, "connection lost"},
		{"retry replaces the board", []string{reset(`{"id":"a","title":"A"}`), reset(`{"id":"b","title":"B"}`)}, true,
			[]published{{map[string]string{"a": "A"}, PeerChanges{}}, {map[string]string{"b": "B"}, PeerChanges{Config: true}}}, "connection lost"},
		{"difference before the board", []string{"data: {\"cards\":[{\"id\":\"a\"}]}\n\n"}, false, nil, "invalid server snapshot"},
		{"card from another server", []string{reset(`{"id":"a","source":"server-other"}`)}, false, nil, "invalid server ticket"},
		{"repeated card", []string{reset(`{"id":"a"},{"id":"a"}`)}, false, nil, "invalid server ticket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			retry := make(chan struct{}, 1)
			var opened atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := int(opened.Add(1))
				if r.URL.Path != peerPrefix+"cards/stream" || n > len(tc.streams) {
					t.Errorf("unexpected request %d for %s", n, r.URL.Path)
				}
				w.Header().Set(peerBoardHeader, "studio")
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.streams[min(n, len(tc.streams))-1])
				w.(http.Flusher).Flush()
				if n < len(tc.streams) {
					<-r.Context().Done()
				}
			}))
			defer srv.Close()
			p := PeerClient{base: srv.URL + peerPrefix, board: "studio"}
			var got []published
			var boards []map[string]TicketInfo
			err := p.Watch(ctx, retry, func(cards map[string]TicketInfo, changes PeerChanges) {
				titles := map[string]string{}
				for id, card := range cards {
					require.Equal(t, "server-studio", card.Source)
					titles[id] = card.Title
				}
				got, boards = append(got, published{titles, changes}), append(boards, cards)
				if tc.retry && len(got) == 1 {
					retry <- struct{}{}
				}
			})
			require.EqualError(t, err, tc.err)
			require.Equal(t, tc.want, got)
			for i, board := range boards {
				require.Len(t, board, len(tc.want[i].titles), "a later frame changed a published board")
			}
		})
	}
}
