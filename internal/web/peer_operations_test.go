package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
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
	"github.com/worksonmyai/kontora/internal/ticket"
)

func peerBoard(t *testing.T, url string, local TicketService) *Server {
	t.Helper()
	srv, err := New(local, NewSSEBroker(), "127.0.0.1", 0, "operator", nil, "", slog.Default(), WithPeers(config.RemoteAccess{}, []config.RemoteServer{{Name: "Studio", ID: "studio", URL: url, TokenFile: peerTokenFile(t, "secret-peer")}}))
	require.NoError(t, err)
	t.Cleanup(srv.stopPeers)
	return srv
}

func serverRequest(s *Server, method, path, body string) *httptest.ResponseRecorder {
	return serverRequestWithHeaders(s, method, path, body, nil)
}

func serverRequestWithHeaders(s *Server, method, path, body string, headers http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1/api/servers/"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer operator")
	r.Header.Set("Cookie", "login=browser")
	maps.Copy(r.Header, headers)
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

// peerOwner answers every ticket operation that a server can forward.
type peerOwner struct {
	*mockService
	*releaseMockService
	*restartFromMockService
	*captureMockService
}

func (o peerOwner) RestartPeerWorkflow(_ context.Context, id string) error { return o.actionFn(id) }
func (o peerOwner) RestartPeerWorkflowFrom(_ context.Context, id string, req WorkflowRestartFromRequest) (TicketInfo, error) {
	return o.apply(id, req)
}

func newPeerOwner(t *testing.T, record func(string), files map[string]string) peerOwner {
	info := TicketInfo{ID: "same", Title: "studio", CanControl: true}
	mock := &mockService{
		getTicket: &info,
		actionFn:  func(id string) error { record("action " + id); return nil },
		archiveFn: func(_, note string) error { record("archive " + note); return nil },
		restoreFn: func(string) error { record("restore"); return nil },
		deleteFn:  func(string) error { record("delete"); return nil },
		costFn:    func(id string) (TicketCostInfo, error) { return TicketCostInfo{ID: id}, nil },
	}
	return peerOwner{
		mockService: mock,
		releaseMockService: &releaseMockService{human: func(_ string, req WorkflowReleaseRequest) (*ticket.WorkflowReceipt, error) {
			record("release by " + req.Operator)
			return &ticket.WorkflowReceipt{ID: "receipt", RequestID: req.RequestID}, nil
		}},
		restartFromMockService: &restartFromMockService{
			preview: func(_, node string) (WorkflowRestartPreview, error) {
				record("preview " + node)
				return WorkflowRestartPreview{Node: node, PreviewToken: "token"}, nil
			},
			apply: func(_ string, req WorkflowRestartFromRequest) (TicketInfo, error) {
				record("restart from " + req.Node)
				return info, nil
			},
		},
		captureMockService: &captureMockService{t: t, files: files},
	}
}

func TestPeerTicketOperations(t *testing.T) {
	const release = `{"execution_id":"e","wait_id":"w","revision":1,"request_id":"r","reason":"Checked"}`
	image := filepath.Join(t.TempDir(), "shot.png")
	require.NoError(t, os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n"+strings.Repeat("0", 64)), 0o600))
	page := filepath.Join(t.TempDir(), "page.html")
	require.NoError(t, os.WriteFile(page, []byte("<!doctype html><script>alert(1)</script>"), 0o600))
	var calls []string
	record := func(name string) { calls = append(calls, name) }
	svc := newPeerOwner(t, record, map[string]string{"same/run/shot": image, "same/run/page": page})
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "laptop", TokenFile: peerTokenFile(t, "secret-peer")}}}
	owner, err := New(svc, NewSSEBroker(), "127.0.0.1", 0, "owner", nil, "", slog.Default(), WithPeers(access, nil))
	require.NoError(t, err)
	defer owner.stopPeers()
	current := httptest.NewServer(owner.httpSrv.Handler)
	defer current.Close()
	older := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(peerBoardHeader, "studio")
		if r.Method == http.MethodDelete {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		http.NotFound(w, r)
	}))
	defer older.Close()
	lost := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer lost.Close()

	board := func(url string, available bool) *Server {
		return peerBoard(t, url, &peerBoardService{mockService: &mockService{actionFn: func(string) error { t.Error("local action"); return nil }}, available: available})
	}
	boards := []struct {
		name    string
		server  *Server
		status  int
		notSent string
		message string
	}{
		{"older owner", board(older.URL, true), http.StatusNotImplemented, "1", "Studio does not support this yet. Upgrade Kontora on Studio."},
		{"lost reply", board(lost.URL, true), http.StatusBadGateway, "", "Lost the connection"},
		{"offline", board(current.URL, false), http.StatusServiceUnavailable, "1", "server offline"},
	}
	online := board(current.URL, true)
	for _, tc := range []struct {
		method, path, body string
		status             int
		call, want         string
		contentType        string
	}{
		{"POST", "workflow-release", release, 200, "release by laptop", `"request_id":"r"`, "application/json"},
		{"POST", "workflow-restart", "", 200, "action same", `"source":"server-studio"`, "application/json"},
		{"GET", "workflow-restart-preview?node=fix", "", 200, "preview fix", `"preview_token":"token"`, "application/json"},
		{"POST", "workflow-restart-from", `{"node":"fix","preview_token":"token"}`, 200, "restart from fix", `"source":"server-studio"`, "application/json"},
		{"POST", "archive", `{"note":"Shipped"}`, 200, "archive Shipped", `"source":"server-studio"`, "application/json"},
		{"POST", "restore", "", 200, "restore", `"source":"server-studio"`, "application/json"},
		{"DELETE", "", "", 204, "delete", "", ""},
		{"GET", "cost", "", 200, "", `"id":"same"`, "application/json"},
		{"GET", "runs/run/files/shot?view=1", "", 200, "", "PNG", "image/png"},
		{"GET", "runs/run/files/shot", "", 200, "", "PNG", "application/octet-stream"},
		{"GET", "runs/run/files/page?view=1", "", 200, "", "<script>", "application/octet-stream"},
		{"GET", "runs/run/files/missing", "", 404, "", "file not found", "application/json"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			path := strings.TrimSuffix("server-studio/tickets/same/"+tc.path, "/")
			confirm := http.Header{}
			if tc.method == http.MethodDelete {
				confirm.Set("X-Kontora-Confirm", "delete-ticket-file")
			}
			calls = nil
			w := serverRequestWithHeaders(online, tc.method, path, tc.body, confirm)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), tc.want)
			if tc.call != "" {
				require.Equal(t, []string{tc.call}, calls)
			}
			if tc.contentType != "" {
				require.Contains(t, w.Header().Get("Content-Type"), tc.contentType)
			}
			if strings.HasPrefix(tc.path, "runs/") && tc.status == 200 {
				require.Equal(t, captureCSP, w.Header().Get("Content-Security-Policy"))
			}
			if tc.method == http.MethodDelete {
				require.Equal(t, http.StatusBadRequest, serverRequest(online, tc.method, path, "").Code, "the owner checks the confirmation")
			}
			calls = nil
			for _, failure := range boards {
				w := serverRequestWithHeaders(failure.server, tc.method, path, tc.body, confirm)
				require.Equal(t, failure.status, w.Code, failure.name)
				require.Equal(t, failure.notSent, w.Header().Get(peerNotSentHeader), failure.name)
				var reply struct {
					Error string `json:"error"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply), failure.name)
				require.Contains(t, reply.Error, failure.message, failure.name)
			}
			require.Empty(t, calls)
		})
	}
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

func TestPeerOperationLimits(t *testing.T) {
	release := make(chan struct{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set(peerBoardHeader, "studio")
		if r.URL.Path == peerPrefix+"config" {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
			_, _ = io.WriteString(w, "{}")
			return
		}
		<-release
	}))
	defer remote.Close()
	defer close(release)
	s := peerBoard(t, remote.URL, &mockService{})
	forward := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/api/servers/server-studio/"+path, http.NoBody)
		r.SetPathValue("source", "server-studio")
		s.forwardPeerOperation(w, r, peerOperation{limit: 50 * time.Millisecond})
		return w
	}
	w := forward(http.MethodPost, "tickets")
	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Contains(t, w.Body.String(), "did not answer in time")
	require.Empty(t, w.Header().Get(peerNotSentHeader), "the owner may still finish the write")

	w = forward(http.MethodGet, "config")
	require.Equal(t, http.StatusOK, w.Code, "the limit ends when the reply starts")
	require.Equal(t, "{}", w.Body.String())

	s.peers["server-studio"].operationClient.CloseIdleConnections()
	remote.Listener.Close()
	w = forward(http.MethodPost, "tickets")
	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Contains(t, w.Body.String(), "Connection refused by 127.0.0.1")
	require.Equal(t, "1", w.Header().Get(peerNotSentHeader))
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
