package web

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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
		name   string
		status int
		board  string
		ok     bool
	}{
		{"accepted", 200, "studio", true}, {"missing identity", 200, "", false}, {"wrong identity", 200, "other", false}, {"rejected", 401, "studio", false}, {"redirect", 307, "studio", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/peer/v1/config" || r.Header.Get("Authorization") != "Bearer private" || r.Header.Get("Cookie") != "" || r.Header.Get(peerBoardHeader) != "studio" {
					t.Error("unexpected peer request")
				}
				w.Header().Set("Location", "/redirected")
				w.Header().Set(peerBoardHeader, tc.board)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "private")
			}))
			defer srv.Close()
			s := &Server{token: "web"}
			require.NoError(t, WithPeers(config.RemoteAccess{}, []config.RemoteServer{{Name: "studio", URL: srv.URL, TokenFile: peerTokenFile(t, "private")}})(s))
			resp, err := s.peers["server-studio"].get(context.Background(), "config")
			if tc.ok {
				require.NoError(t, err)
				resp.Body.Close()
			} else {
				require.Error(t, err)
				require.NotContains(t, err.Error(), "private")
			}
		})
	}
}
