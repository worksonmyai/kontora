package web

import (
	"context"
	"io"
	"log/slog"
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
	}}
	svc := &peerAccessService{}
	srv, err := New(svc, NewSSEBroker(), "127.0.0.1", 0, "operator", nil, "", slog.Default(), WithPeers(access, nil))
	require.NoError(t, err)
	for _, tc := range []struct {
		name, path, token, id string
		want                  int
	}{
		{"allowed", "/api/peer/v1/config", "private", "studio", 200},
		{"operator", "/api/peer/v1/config", "operator", "studio", 401},
		{"revoked", "/api/peer/v1/config", "old", "studio", 401},
		{"wrong owner", "/api/peer/v1/config", "private", "other", 403},
		{"old protocol", "/api/peer/v0/config", "private", "studio", 404},
		{"raw config", "/api/peer/v1/config/raw", "private", "studio", 404},
		{"terminal token", "/api/peer/v1/tickets/same/terminal", "old", "studio", 401},
		{"terminal board", "/api/peer/v1/tickets/same/terminal", "private", "other", 403},
		{"terminal version", "/api/peer/v0/tickets/same/terminal", "private", "studio", 404},
		{"no transit", "/api/peer/v1/servers/server-next/config", "private", "studio", 404},
		{"no local API", "/api/config", "private", "studio", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+tc.path, nil)
			r.RemoteAddr = "127.0.0.1:1234"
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
	for _, tc := range []struct {
		origin, addr string
		want         int
	}{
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
