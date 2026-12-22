package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const peerPluginRunBody = `{"board":"b","revision":"r","source":"primary","command":"ci/check","request_id":"R-1","ticket":"same","target_revision":"inspected","confirmed":true,"args":{"ref":"main"}}`

type peerPluginStub struct{ interactivePluginStub }

func (*peerPluginStub) PluginCatalog(context.Context, string) (pluginwire.PluginCatalog, error) {
	return pluginwire.PluginCatalog{
		Board: "b", Revision: "r", TargetRevision: "rev",
		Packages: []pluginwire.PeerPackage{{Name: "ci", Version: "2", Status: "loaded"}},
		Forms:    []pluginwire.SettingsForm{{ID: "hidden"}},
		Commands: []pluginwire.CommandDescriptor{{ID: "ci/check", Scope: "ticket"}, {ID: "ci/hidden", Scope: "board"}},
		Views:    []pluginwire.ViewDescriptor{{ID: "ci/badge", Kind: "card_badge", Commands: []string{"ci/check", "ci/hidden"}}, {ID: "ci/hidden", Kind: "page"}},
	}, nil
}

func peerPluginHTTP(s *Server, path, body, token, board string) *httptest.ResponseRecorder {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r := httptest.NewRequest(method, "http://127.0.0.1/api/"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(peerBoardHeader, board)
	r.Header.Set(peerFeaturesHeader, "forged")
	r.Header.Set("Cookie", "secret=hidden")
	w := httptest.NewRecorder()
	s.httpSrv.Handler.ServeHTTP(w, r)
	return w
}

func TestPeerPluginAccess(t *testing.T) {
	access := config.RemoteAccess{ID: "studio"}
	for _, level := range []string{"", "off", "views", "commands"} {
		access.Clients = append(access.Clients, config.RemoteClient{Name: "peer-" + level, TokenFile: peerTokenFile(t, "token-"+level), PluginAccess: level})
	}
	svc := &peerPluginStub{}
	owner := pluginTestServer(t, svc, "web", WithPeers(access, nil))
	local := peerPluginHTTP(owner, "plugins/catalog", "", "web", "")
	require.Equal(t, http.StatusOK, local.Code)
	require.NotContains(t, local.Body.String(), `"packages"`)
	for _, tc := range []struct {
		path, body, level, board string
		want                     int
	}{
		{"catalog", "", "", "studio", 403}, {"catalog", "", "off", "studio", 403}, {"events", "", "off", "studio", 403},
		{"catalog", "", "unknown", "studio", 401}, {"catalog", "", "views", "wrong", 403},
		{"catalog?ticket=same", "", "views", "studio", 200}, {"catalog", "", "commands", "studio", 200},
		{"catalog?source=other", "", "commands", "studio", 400}, {"diagnostics", "", "commands", "studio", 404},
		{"view", pluginViewBody, "off", "studio", 403}, {"view", pluginViewBody, "views", "studio", 200},
		{"view", strings.Replace(pluginViewBody, "primary", "server-next", 1), "views", "studio", 403},
		{"view", strings.Replace(pluginViewBody, `"b"`, `"other"`, 1), "views", "studio", 409},
		{"view", strings.Replace(pluginViewBody, "ci/badge", "ci/hidden", 1), "commands", "studio", 403},
	} {
		t.Run(tc.path+"/"+tc.level, func(t *testing.T) {
			w := peerPluginHTTP(owner, "peer/v1/plugins/"+tc.path, tc.body, "token-"+tc.level, tc.board)
			require.Equal(t, tc.want, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), "hidden")
			if w.Code == 200 && strings.HasPrefix(tc.path, "catalog") {
				var c pluginwire.PeerCatalog
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &c))
				require.True(t, validPeerPluginReply(&c))
				require.Len(t, c.Views, 1)
				require.Len(t, c.Packages, 1)
				require.Equal(t, "2", c.Packages[0].Version)
				require.Equal(t, tc.level == "commands", len(c.Commands) == 1)
				require.Equal(t, tc.level == "commands", len(c.Views[0].Commands) == 1)
			}
		})
	}
}

type peerCommandStub struct {
	interactivePluginStub
	callers []PluginPeerIdentity
}

func (s *peerCommandStub) PluginCatalog(ctx context.Context, id string) (pluginwire.PluginCatalog, error) {
	s.callers = append(s.callers, PluginPeer(ctx))
	return s.interactivePluginStub.PluginCatalog(ctx, id)
}

func (s *peerCommandStub) RunPlugin(ctx context.Context, req pluginwire.CommandRequest) (pluginwire.CommandResponse, error) {
	s.calls = append(s.calls, req)
	return s.outcome(ctx)
}

func (s *peerCommandStub) PluginRequest(ctx context.Context, id string) (pluginwire.CommandResponse, error) {
	s.calls = append(s.calls, id)
	return s.outcome(ctx)
}

func (s *peerCommandStub) outcome(ctx context.Context) (pluginwire.CommandResponse, error) {
	peer := PluginPeer(ctx)
	s.callers = append(s.callers, peer)
	if peer.Client != "" && peer.Board != "b" {
		return pluginwire.CommandResponse{}, &pluginwire.ResourceError{Code: "conflict", Message: "wrong plugin board"}
	}
	return pluginwire.CommandResponse{RequestID: "R-1", Status: "complete", Result: json.RawMessage(`{"stored":true}`)}, nil
}

func TestPeerPluginCommandAccess(t *testing.T) {
	svc := &peerCommandStub{}
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{
		{Name: "laptop", TokenFile: peerTokenFile(t, "peer"), PluginAccess: "commands"},
		{Name: "desktop", TokenFile: peerTokenFile(t, "other"), PluginAccess: "commands"},
	}}
	owner := pluginTestServer(t, svc, "web", WithPeers(access, nil))
	for _, tc := range []struct {
		path, body, token, caller, board string
		want                             int
	}{
		{"peer/v1/plugins/catalog", "", "peer", "", "", 200},
		{"peer/v1/plugins/run", peerPluginRunBody, "peer", "laptop", "b", 200},
		{"peer/v1/plugins/requests/R-1?board=b", "", "peer", "laptop", "b", 200},
		{"peer/v1/plugins/run", peerPluginRunBody, "other", "desktop", "b", 200},
		{"peer/v1/plugins/requests/R-1?board=b", "", "other", "desktop", "b", 200},
		{"peer/v1/plugins/run", strings.Replace(peerPluginRunBody, `"b"`, `"studio"`, 1), "peer", "laptop", "studio", 409},
		{"peer/v1/plugins/requests/R-1?board=b%2B%26x", "", "peer", "laptop", "b+&x", 409},
		{"plugins/run", pluginRunBody, "web", "", "", 200},
		{"plugins/requests/R-1", "", "web", "", "", 200},
	} {
		w := peerPluginHTTP(owner, tc.path, tc.body, tc.token, "studio")
		require.Equal(t, tc.want, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		want := PluginPeerIdentity{Client: tc.caller, Board: tc.board}
		if tc.caller != "" {
			want.Owner = "studio"
		}
		require.Equal(t, want, svc.callers[len(svc.callers)-1])
	}
	svc.calls = nil
	for header, status := range map[string]int{"Authorization": 401, peerBoardHeader: 403} {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+peerPrefix+"plugins/requests/R-1?board=b", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer peer")
		r.Header.Set(peerBoardHeader, "studio")
		r.Header.Add(header, "other")
		w := httptest.NewRecorder()
		owner.httpSrv.Handler.ServeHTTP(w, r)
		require.Equal(t, status, w.Code)
		require.Empty(t, svc.calls)
	}
	for _, tc := range []struct {
		level, token, board string
		want                int
	}{
		{"commands", "revoked", "studio", 401}, {"commands", "web", "studio", 401},
		{"commands", "peer", "", 403}, {"commands", "peer", "other", 403},
		{"views", "peer", "studio", 403}, {"off", "peer", "studio", 403}, {"", "peer", "studio", 403},
	} {
		access.Clients[0].PluginAccess = tc.level
		restarted := pluginTestServer(t, svc, "web", WithPeers(access, nil))
		for path, body := range map[string]string{"run": peerPluginRunBody, "requests/R-1?board=b": ""} {
			w := peerPluginHTTP(restarted, "peer/v1/plugins/"+path, body, tc.token, tc.board)
			require.Equal(t, tc.want, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), "stored")
			require.Empty(t, svc.calls)
		}
	}
}

func TestPeerPluginCommandInputs(t *testing.T) {
	svc := &peerCommandStub{}
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "laptop", TokenFile: peerTokenFile(t, "peer"), PluginAccess: "commands"}}}
	owner := pluginTestServer(t, svc, "web", WithPeers(access, nil))
	remote := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("forwarded invalid request") }))
	defer remote.Close()
	board := peerBoard(t, remote.URL, svc)
	board.Peer("server-studio").pluginsConnected.Store(true)
	replace := func(old, value string) string { return strings.Replace(peerPluginRunBody, old, value, 1) }
	for _, tc := range []struct {
		path, body string
		want       int
	}{
		{"run", pluginRunBody, 403}, {"run?board=b", peerPluginRunBody, 400},
		{"run", replace("primary", "server-next"), 403}, {"run", replace("same", "../same"), 400},
		{"run", replace("inspected", ""), 400}, {"run", replace("R-1", "a/b"), 400},
		{"run", replace(`"args"`, `"client":"other","args"`), 400}, {"run", replace(`"b"`, `"b","board":"other"`), 400},
		{"run", replace(`"main"`, `"main","ref":"other"`), 400}, {"run", peerPluginRunBody + `{}`, 400},
		{"requests/R-1", "", 400}, {"requests/R-1?board=", "", 400}, {"requests/R-1?board=%xz", "", 400},
		{"requests/R-1?board=%00", "", 400}, {"requests/R-1?board=b&board=b", "", 400},
		{"requests/R-1?board=b&source=server-next", "", 400}, {"requests/a%2Fb?board=b", "", 400},
		{"requests/" + strings.Repeat("a", 129) + "?board=b", "", 400}, {"requests/R-1/extra?board=b", "", 404},
	} {
		w := peerPluginHTTP(owner, "peer/v1/plugins/"+tc.path, tc.body, "peer", "studio")
		require.Equal(t, tc.want, w.Code, "%s: %s", tc.path, w.Body.String())
		w = peerPluginHTTP(board, "servers/server-studio/plugins/"+tc.path, tc.body, "operator", "")
		require.Equal(t, tc.want, w.Code, "%s: %s", tc.path, w.Body.String())
	}
	require.Equal(t, 400, serverRequest(board, "GET", "server-studio/plugins/requests/R-1?board=b", `{}`).Code)
	require.Equal(t, 405, serverRequest(board, "HEAD", "server-studio/plugins/requests/R-1?board=b", "").Code)
	require.Equal(t, 404, serverRequest(board, "POST", "server-next/plugins/run", peerPluginRunBody).Code)
	require.Equal(t, 401, peerPluginHTTP(board, "servers/server-studio/plugins/run", peerPluginRunBody, "peer", "studio").Code)
	require.Empty(t, svc.calls)
}

type peerCommandTransport func(*http.Request) (*http.Response, error)

func (f peerCommandTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestPeerPluginCommandRecovery(t *testing.T) {
	svc := &peerCommandStub{}
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "laptop", TokenFile: peerTokenFile(t, "secret-peer"), PluginAccess: "commands"}}}
	owner := pluginTestServer(t, svc, "web", WithPeers(access, nil))
	local := &peerBoardService{mockService: &mockService{}, available: true}
	board := peerBoard(t, "http://127.0.0.1", local)
	p := board.Peer("server-studio")
	require.Equal(t, 15*time.Second, p.client.Transport.(*http.Transport).ResponseHeaderTimeout)
	require.Zero(t, p.operationClient.Transport.(*http.Transport).ResponseHeaderTimeout)
	require.Nil(t, p.operationClient.Transport.(*http.Transport).Proxy)
	p.operationClient.Transport = peerCommandTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		deadline, ok := req.Context().Deadline()
		require.True(t, ok)
		require.InDelta(t, 75, time.Until(deadline).Seconds(), 1)
		require.Nil(t, req.GetBody)
		require.Equal(t, peerPrefix+"plugins/run", req.URL.RequestURI())
		require.Empty(t, req.Header.Get("Cookie"))
		req.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		owner.httpSrv.Handler.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code, w.Body.String())
		return nil, io.ErrUnexpectedEOF
	})
	p.client.Transport = peerCommandTransport(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, peerPrefix+"plugins/requests/R-1?board=b", req.URL.RequestURI())
		require.Empty(t, req.Header.Get("Cookie"))
		req.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		owner.httpSrv.Handler.ServeHTTP(w, req)
		return w.Result(), nil
	})
	run := func() *httptest.ResponseRecorder {
		return serverRequest(board, "POST", "server-studio/plugins/run?token=operator", peerPluginRunBody)
	}
	lookup := func() *httptest.ResponseRecorder {
		return serverRequest(board, "GET", "server-studio/plugins/requests/R-1?board=b&token=operator", "")
	}
	require.Equal(t, 503, run().Code)
	require.Empty(t, svc.calls)
	p.pluginsConnected.Store(true)
	require.Equal(t, 502, run().Code)
	p.pluginsConnected.Store(false)
	w := lookup()
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"request_id":"R-1","status":"complete","result":{"stored":true}}`, w.Body.String())
	local.available = false
	require.Equal(t, 503, lookup().Code)
	var req pluginwire.CommandRequest
	require.NoError(t, json.Unmarshal([]byte(peerPluginRunBody), &req))
	require.Equal(t, []any{req, "R-1"}, svc.calls)
	peer := PluginPeerIdentity{Owner: "studio", Client: "laptop", Board: "b"}
	require.Equal(t, []PluginPeerIdentity{peer, peer}, svc.callers)
}

func TestPeerPluginChangesCoalesceLocalInstances(t *testing.T) {
	b := NewSSEBroker()
	changes, stop := b.subscribePlugins()
	defer stop()
	cards, stopCards := b.subscribePrimary()
	defer stopCards()
	require.False(t, b.HasSubscribers(), "peer streams must not enable live output sampling")
	for _, kind := range []string{"plugins_updated", "server_plugins_connected", "server_plugins_updated", "server_plugins_disconnected"} {
		b.Broadcast(TicketEvent{Type: kind, Ticket: TicketInfo{Source: "server-studio"}})
	}
	b.Broadcast(TicketEvent{Type: "server_plugins_updated"})
	require.Empty(t, changes)
	ci := pluginwire.PluginChange{Kind: "state", Plugin: "ci"}
	extra := pluginwire.PluginChange{Kind: "state", Plugin: "ci-extra"}
	for range 100 {
		b.Broadcast(TicketEvent{Type: "plugins_updated", PluginChange: ci})
		b.Broadcast(TicketEvent{Type: "plugins_updated", PluginChange: extra})
	}
	require.Len(t, changes, 1)
	require.Equal(t, pluginChanges{"ci": ci, "ci-extra": extra}, <-changes)
	b.Broadcast(TicketEvent{Type: "plugins_updated", PluginChange: ci})
	b.Broadcast(TicketEvent{Type: "plugins_updated"})
	b.Broadcast(TicketEvent{Type: "plugins_updated", PluginChange: extra})
	require.Len(t, changes, 1)
	require.Equal(t, pluginChanges{"": {}}, <-changes)
	require.Empty(t, cards)
	for range 100 {
		b.Broadcast(TicketEvent{Type: "ticket_updated", Ticket: TicketInfo{ID: "same"}})
	}
	require.Empty(t, changes)
}

type pluginFrameWriter struct {
	*httptest.ResponseRecorder
	deadline time.Time
	writes   []time.Time
}

func (w *pluginFrameWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func (w *pluginFrameWriter) FlushError() error {
	w.writes = append(w.writes, w.deadline)
	w.deadline = time.Time{}
	return nil
}

func TestPeerPluginEventsRejectHead(t *testing.T) {
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "client", TokenFile: peerTokenFile(t, "client"), PluginAccess: "views"}}}
	s := pluginTestServer(t, &peerPluginStub{}, "web", WithPeers(access, nil))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodHead, "http://127.0.0.1/api/peer/v1/plugins/events", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("Authorization", "Bearer client")
	r.Header.Set(peerBoardHeader, "studio")
	w := httptest.NewRecorder()
	s.httpSrv.Handler.ServeHTTP(w, r)
	require.Equal(t, http.StatusMethodNotAllowed, w.Code)
	require.Equal(t, "GET", w.Header().Get("Allow"))
}

func TestPeerPluginEventsLiveAndReplay(t *testing.T) {
	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != peerPrefix+"plugins/events" || r.Header.Get(peerBoardHeader) != "studio" || r.Header.Get("Authorization") != "Bearer peer" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected plugin subscription")
		}
		w.Header().Set(peerBoardHeader, "studio")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": ready\n\n"+`data: {"source":"primary","kind":"state","plugin":"ci"}`+"\n\ndata: {}\n\n")
	}))
	defer owner.Close()
	s := pluginTestServer(t, &mockService{}, "web", WithPeers(config.RemoteAccess{}, []config.RemoteServer{{Name: "Studio desktop", ID: "studio", URL: owner.URL, TokenFile: peerTokenFile(t, "peer")}}))
	p := s.Peer("server-studio")
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/servers/server-studio/plugins/events", nil)
	r.Header.Set("Authorization", "Bearer web")
	r.Header.Set("Accept-Encoding", "gzip")
	w := &pluginFrameWriter{ResponseRecorder: httptest.NewRecorder()}
	startWrite := time.Now()
	s.httpSrv.Handler.ServeHTTP(w, r)
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, w.writes, 3)
	for _, deadline := range w.writes {
		require.True(t, deadline.After(startWrite))
	}
	require.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
	require.Equal(t, ": alive\n\ndata: {\"kind\":\"state\",\"plugin\":\"ci\"}\n\ndata: {}\n\n", w.Body.String())
	require.False(t, p.pluginsConnected.Load())

	start := s.broker.cursor()
	var ids []string
	got := readSSEFrames(t, s.broker, "", "", 4, func(n int) {
		if n != 0 {
			return
		}
		p.WatchPlugins(t.Context(), func(event TicketEvent) {
			require.Equal(t, event.Type != "server_plugins_disconnected", p.pluginsConnected.Load())
			s.broker.Broadcast(event)
			ids = append(ids, s.broker.cursor())
		})
	})
	const full = `{"source":"server-studio","change":{}}`
	const scoped = `{"source":"server-studio","change":{"kind":"state","plugin":"ci"}}`
	var live, replay string
	for i, frame := range []struct{ name, data string }{
		{"server_plugins_connected", full}, {"server_plugins_updated", scoped},
		{"server_plugins_updated", full}, {"server_plugins_disconnected", full},
	} {
		live += "event: " + frame.name + "\ndata: " + frame.data + "\n\n"
		replay += wantSSEFrame(frame.name, frame.data, ids[i])
	}
	require.Equal(t, live, got)
	require.Equal(t, replay, readSSEFrames(t, s.broker, "?after="+start, "", 4, nil))
}

func TestPeerPluginCatalogConnectionBeforeRead(t *testing.T) {
	p := &PeerClient{board: "studio", token: "peer"}
	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Change the local stream status mid-read and claim that new status in
		// the remote reply. Neither can establish coverage for this read.
		connected := !p.pluginsConnected.Load()
		p.pluginsConnected.Store(connected)
		catalog := pluginwire.NewPeerCatalog(pluginwire.PluginCatalog{Board: "b", Revision: "r"}, false, nil)
		catalog.Connected = connected
		w.Header().Set(peerBoardHeader, "studio")
		writeJSON(w, http.StatusOK, catalog)
	}))
	defer owner.Close()
	p.base = owner.URL + peerPrefix
	s := pluginTestServer(t, &mockService{}, "web")
	s.peers = map[string]*PeerClient{"server-studio": p}
	for _, want := range []bool{false, true} {
		w := peerPluginHTTP(s, "servers/server-studio/plugins/catalog", "", "web", "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var reply struct {
			Connected *bool `json:"connected"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
		require.NotNil(t, reply.Connected)
		require.Equal(t, want, *reply.Connected)
	}
}

func TestPeerPluginHeartbeatTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		defer reader.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go scanPluginEvents(reader, cancel, func(change *pluginwire.PluginChange) bool { return change == nil })
		for range 3 {
			time.Sleep(20 * time.Second)
			_, err := io.WriteString(writer, ": alive\n\n")
			require.NoError(t, err)
			require.NoError(t, ctx.Err())
		}
		time.Sleep(36 * time.Second)
		require.ErrorIs(t, ctx.Err(), context.Canceled)
	})
}

func TestPeerPluginProxy(t *testing.T) {
	for _, tc := range []struct {
		path, body string
		status     int
		reply      string
		want       int
	}{
		{"catalog?token=web", "", 401, "hidden", 502}, {"catalog", "", 200, `{"protocol":2}`, 502}, {"catalog", "", 200, `{}`, 502},
		{"view", pluginViewBody, 200, `{"components":[]}`, 200},
		{"run", peerPluginRunBody, 401, "hidden", 502}, {"run", peerPluginRunBody, 403, `{"error":"hidden"}`, 403},
		{"run", peerPluginRunBody, 409, `{"error":"hidden"}`, 409}, {"run", peerPluginRunBody, 504, "hidden", 502},
		{"run", peerPluginRunBody, 400, `{"error":"hidden"`, 502}, {"run", peerPluginRunBody, 307, "hidden", 502},
		{"run", peerPluginRunBody, 200, `{"request_id":"other","status":"complete"}`, 502},
		{"run", peerPluginRunBody, 200, `{"request_id":"R-1","status":"complete","status":"failed"}`, 502},
		{"run", peerPluginRunBody, 200, `{"request_id":"R-1","status":"complete","result":[]}`, 502},
		{"run", peerPluginRunBody, 200, `{"request_id":"R-1","status":"complete","result":{"key":"<script>"}}`, 502},
		{"run", peerPluginRunBody, 200, `{"request_id":"R-1","status":"complete","error":{"code":"conflict","message":"changed"}}`, 502},
		{"run", peerPluginRunBody, 200, `{"request_id":"R-1","status":"failed"}`, 502},
		{"run", peerPluginRunBody, 200, `{"request_id":"R-1","status":"unknown"}`, 502},
		{"run", peerPluginRunBody, 200, `{"request_id":"R-1","status":"complete"}{}`, 502},
		{"run", peerPluginRunBody, 200, `{"request_id":"R-1","status":"failed","error":{"code":"conflict","message":"changed"}}`, 200},
		{"requests/R-1?board=b", "", 200, `{"request_id":"other","status":"complete"}`, 502},
		{"requests/R-1?board=b", "", 200, `{"request_id":"R-1","status":"uncertain","error":{"code":"uncertain","message":"check status"}}`, 200},
	} {
		t.Run(tc.path, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimSuffix(tc.path, "?token=web")
				if r.Header.Get("Authorization") != "Bearer peer" || r.Header.Get("Cookie") != "" || r.URL.RequestURI() != peerPrefix+"plugins/"+path {
					t.Error("unexpected forwarding")
				}
				read := path == "catalog" || path == "view"
				if (len(r.Header.Values(peerFeaturesHeader)) > 0) != read || r.Header.Get(peerFeaturesHeader) == "forged" {
					t.Error("unexpected feature negotiation")
				}
				if tc.status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "/another-owner")
				}
				w.Header().Set(peerBoardHeader, "studio")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer srv.Close()
			s := pluginTestServer(t, &mockService{}, "web", WithPeers(config.RemoteAccess{}, []config.RemoteServer{{Name: "studio", URL: srv.URL, TokenFile: peerTokenFile(t, "peer")}}))
			s.Peer("server-studio").pluginsConnected.Store(true)
			w := peerPluginHTTP(s, "servers/server-studio/plugins/"+tc.path, tc.body, "web", "")
			require.Equal(t, tc.want, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), "hidden")
			require.Equal(t, 404, peerPluginHTTP(s, "servers/server-next/plugins/catalog", "", "web", "").Code)
		})
	}
}
