package web

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
)

func peerBoard(t *testing.T, url string, local TicketService) *Server {
	t.Helper()
	srv, err := New(local, NewSSEBroker(), "127.0.0.1", 0, "operator", nil, "", slog.Default(), WithPeers(config.RemoteAccess{}, []config.RemoteServer{{Name: "Studio", ID: "studio", URL: url, TokenFile: peerTokenFile(t, "secret-peer")}}))
	require.NoError(t, err)
	t.Cleanup(srv.stopPeers)
	return srv
}

func serverRequest(s *Server, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1/api/servers/"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer operator")
	r.Header.Set("Cookie", "login=browser")
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	s.httpSrv.Handler.ServeHTTP(w, r)
	return w
}

func TestPeerOperations(t *testing.T) {
	var actions atomic.Int32
	owner, err := New(&mockService{getTicket: &TicketInfo{ID: "same", Title: "studio", CanControl: true}, actionFn: func(string) error { actions.Add(1); return nil }}, NewSSEBroker(), "127.0.0.1", 0, "owner", nil, "", slog.Default(), WithPeers(config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "laptop", TokenFile: peerTokenFile(t, "secret-peer")}}}, nil))
	require.NoError(t, err)
	defer owner.stopPeers()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.URL.Query().Has("token") || r.Header.Get("Authorization") != "Bearer secret-peer" {
			t.Error("unexpected browser credentials on peer request")
		}
		w.Header().Set("Set-Cookie", "session=other")
		owner.httpSrv.Handler.ServeHTTP(w, r)
	}))
	defer remote.Close()
	s := peerBoard(t, remote.URL, &mockService{getTicket: &TicketInfo{ID: "same", Title: "laptop"}, actionFn: func(string) error { t.Fatal("local action"); return nil }})
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "server-studio/tickets/same?token=login", 200},
		{"POST", "server-studio/tickets/same/run", 200},
		{"POST", "server-studio/tickets/same/pause", 200},
		{"POST", "server-studio/tickets/same/retry", 200},
		{"POST", "folder/tickets/same/run", 404},
		{"GET", "server-studio/config/raw", 404},
		{"GET", "server-studio/servers/server-linux/tickets/same", 404},
		{"GET", "server-studio/tickets/other", 502},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := serverRequest(s, tc.method, tc.path, "")
			require.Equal(t, tc.want, w.Code, w.Body.String())
			require.Empty(t, w.Header().Get("Set-Cookie"))
			require.NotContains(t, w.Body.String(), "secret-peer")
			if w.Code == 200 {
				var card TicketInfo
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &card))
				require.Equal(t, "server-studio", card.Source)
				require.Equal(t, "studio", card.Title)
			}
		})
	}
	require.EqualValues(t, 3, actions.Load())
}

type peerBoardService struct {
	*mockService
	available bool
}

func (s *peerBoardService) PrimaryCards() []TicketInfo              { return nil }
func (s *peerBoardService) RemoteCards(string) ([]TicketInfo, bool) { return nil, s.available }
func (s *peerBoardService) RemoteSources() []TicketSourceInfo {
	return []TicketSourceInfo{{ID: "server-studio", Available: s.available}}
}

func TestPeerWriteRefusedBeforeForwarding(t *testing.T) {
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set(peerBoardHeader, "studio")
		w.Header().Set("X-Kontora-Not-Sent", "1")
		writeJSONError(w, http.StatusServiceUnavailable, "owner unavailable")
	}))
	defer remote.Close()
	local := &peerBoardService{mockService: &mockService{}}
	s := peerBoard(t, remote.URL, local)
	for _, tc := range []struct {
		path      string
		available bool
		status    int
	}{
		{"server-unknown/tickets", true, http.StatusNotFound},
		{"server-studio/tickets", false, http.StatusServiceUnavailable},
		{"server-studio/tickets/a..b/run", true, http.StatusBadRequest},
		{"server-studio/tickets/same/run?q=%zz", true, http.StatusBadRequest},
	} {
		t.Run(tc.path, func(t *testing.T) {
			local.available = tc.available
			w := serverRequest(s, "POST", tc.path, "{}")
			require.Equal(t, tc.status, w.Code)
			require.Equal(t, "1", w.Header().Get("X-Kontora-Not-Sent"))
			require.Zero(t, calls.Load())
		})
	}
	local.available = true
	w := serverRequest(s, "POST", "server-studio/tickets", "{}")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Empty(t, w.Header().Get("X-Kontora-Not-Sent"))
	require.EqualValues(t, 1, calls.Load())
}

func TestPeerLostWrite(t *testing.T) {
	for _, path := range []string{"tickets", "tickets/same/run"} {
		t.Run(path, func(t *testing.T) {
			var calls atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				panic(http.ErrAbortHandler)
			}))
			defer remote.Close()
			s := peerBoard(t, remote.URL, &mockService{})
			w := serverRequest(s, "POST", "server-studio/"+path, "{}")
			require.Equal(t, 502, w.Code)
			require.Empty(t, w.Header().Get("X-Kontora-Not-Sent"))
			require.EqualValues(t, 1, calls.Load())
		})
	}
}

func TestPeerRejectionPreservesSession(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "private details", http.StatusUnauthorized)
	}))
	defer remote.Close()
	s := peerBoard(t, remote.URL, &mockService{})
	w := serverRequest(s, "GET", "server-studio/config", "")
	require.Equal(t, 502, w.Code)
	require.NotContains(t, w.Body.String(), "private details")
	w = serverRequest(s, "POST", "server-studio/tickets", "{}")
	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Equal(t, "1", w.Header().Get("X-Kontora-Not-Sent"))
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/config", nil)
	r.Header.Set("Authorization", "Bearer operator")
	w = httptest.NewRecorder()
	s.httpSrv.Handler.ServeHTTP(w, r)
	require.Equal(t, 200, w.Code)
}
