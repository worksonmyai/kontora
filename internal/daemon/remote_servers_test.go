package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func remoteHarness(t *testing.T, name string) *testHarness {
	t.Helper()
	h := newHarness(t)
	h.cfg.Web = config.Web{Host: "127.0.0.1", Enabled: new(true), Token: config.WebTokenSource{Literal: "operator-" + name}}
	h.cfg.RemoteAccess.ID = name
	h.cfg.InstanceName = name
	h.cfg.AutoPickUp = new(false)
	h.writeTicket("same.md", strings.Replace(h.taskMD("same", "open", "one-stage"), "Test ticket", name, 1))
	return h
}

func connectRemote(t *testing.T, from, to *testHarness, url string) {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte(from.cfg.InstanceName+"-to-"+to.cfg.InstanceName), 0600))
	from.cfg.RemoteServers = append(from.cfg.RemoteServers, config.RemoteServer{Name: to.cfg.InstanceName, URL: url, TokenFile: token})
	to.cfg.RemoteAccess.Clients = append(to.cfg.RemoteAccess.Clients, config.RemoteClient{Name: from.cfg.InstanceName, TokenFile: token})
}

func expectRemotePluginEvent(t *testing.T, events <-chan web.TicketEvent, source, kind string, change pluginwire.PluginChange) {
	t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		select {
		case event, ok := <-events:
			require.True(t, ok, "broker subscription closed")
			if !strings.HasPrefix(event.Type, "server_plugins_") {
				continue
			}
			require.Equal(t, source, event.Ticket.Source)
			if kind == "connected" && event.Type == "server_plugins_disconnected" {
				continue // The other daemon may still be starting.
			}
			require.Equal(t, "server_plugins_"+kind, event.Type)
			require.Equal(t, change, event.PluginChange)
			return
		case <-timer.C:
			t.Fatalf("waiting for %s plugin stream: %s", source, kind)
		}
	}
}

func TestRemoteServerReciprocalPluginChanges(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	studio.cfg.Web.Port = ln.Addr().(*net.TCPAddr).Port
	connectRemote(t, laptop, studio, "http://"+ln.Addr().String())
	connectRemote(t, studio, laptop, "")
	studio.cfg.RemoteAccess.Clients[0].PluginAccess = "views"
	laptop.cfg.RemoteAccess.Clients[0].PluginAccess = "views"
	a := laptop.newDaemon(laptop.cfg)
	onLaptop, stop := a.Subscribe()
	defer stop()
	runDaemon(t, a)
	require.NotNil(t, a.webAddr.Load())
	studio.cfg.RemoteServers[0].URL = "http://" + *a.webAddr.Load()
	b := studio.newDaemon(studio.cfg)
	onStudio, stop := b.Subscribe()
	defer stop()
	require.NoError(t, ln.Close())
	runDaemon(t, b)
	expectRemotePluginEvent(t, onLaptop, "server-studio", "connected", pluginwire.PluginChange{})
	expectRemotePluginEvent(t, onStudio, "server-laptop", "connected", pluginwire.PluginChange{})

	// No ticket edit or catalog reload accompanies this state change. Each
	// subsequent local event is a barrier: an echo would arrive before it.
	(&pluginHost{d: b, name: "ci"}).PluginStateChanged()
	expectRemotePluginEvent(t, onLaptop, "server-studio", "updated", pluginwire.PluginChange{Kind: "state", Plugin: "ci"})
	a.broker.Broadcast(web.TicketEvent{Type: "plugins_updated"})
	expectRemotePluginEvent(t, onStudio, "server-laptop", "updated", pluginwire.PluginChange{})
	(&pluginHost{d: b, name: "ci"}).PluginStateChanged()
	expectRemotePluginEvent(t, onLaptop, "server-studio", "updated", pluginwire.PluginChange{Kind: "state", Plugin: "ci"})
}

func TestRemoteServerConnectsWithoutLocalListener(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	connectRemote(t, laptop, studio, "")
	owner := studio.newDaemon(studio.cfg)
	runDaemon(t, owner)
	require.NotNil(t, owner.webAddr.Load())
	laptop.cfg.RemoteServers[0].URL = "http://" + *owner.webAddr.Load()

	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer blocker.Close()
	laptop.cfg.Web.Port = blocker.Addr().(*net.TCPAddr).Port
	board := laptop.newDaemon(laptop.cfg)
	runDaemon(t, board)
	require.Eventually(t, func() bool {
		sources := board.RemoteSources()
		return len(sources) == 1 && sources[0].Available
	}, 8*time.Second, 20*time.Millisecond)
	require.Nil(t, board.webAddr.Load())
}

func TestRemoteServerLiveCardsWithoutPluginStream(t *testing.T) {
	for _, scenario := range []string{"interrupted", "older peer"} {
		t.Run(scenario, func(t *testing.T) {
			laptop, studio := remoteActionHarnesses(t)
			connectRemote(t, laptop, studio, "")
			studio.cfg.RemoteAccess.Clients[0].PluginAccess = "views"
			owner := studio.newDaemon(studio.cfg)
			runDaemon(t, owner)
			require.NotNil(t, owner.webAddr.Load())
			target, err := url.Parse("http://" + *owner.webAddr.Load())
			require.NoError(t, err)
			proxy := &httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) { req.SetURL(target) }}
			var cards, plugins atomic.Int32
			drop := make(chan struct{})
			resume := make(chan struct{})
			link := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/peer/v1/cards/stream":
					cards.Add(1)
				case "/api/peer/v1/plugins/events":
					attempt := plugins.Add(1)
					if scenario == "older peer" {
						w.Header().Set("X-Kontora-Board", "studio")
						http.NotFound(w, r)
						return
					}
					if attempt == 1 {
						w.Header().Set("X-Kontora-Board", "studio")
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprint(w, ": ready\n\n")
						_ = http.NewResponseController(w).Flush()
						select {
						case <-drop:
						case <-r.Context().Done():
						}
						return
					}
					select {
					case <-resume:
					case <-r.Context().Done():
						return
					}
				}
				proxy.ServeHTTP(w, r)
			}))
			t.Cleanup(link.Close)
			laptop.cfg.RemoteServers[0].URL = link.URL
			board := laptop.newDaemon(laptop.cfg)
			events, stop := board.Subscribe()
			defer stop()
			runDaemon(t, board)
			waitForStudioCard(t, board, studio, ticket.StatusOpen)
			if scenario == "interrupted" {
				expectRemotePluginEvent(t, events, "server-studio", "connected", pluginwire.PluginChange{})
				close(drop)
				expectRemotePluginEvent(t, events, "server-studio", "disconnected", pluginwire.PluginChange{})
			} else {
				require.Eventually(t, func() bool { return plugins.Load() > 0 }, 5*time.Second, 10*time.Millisecond)
			}
			require.True(t, board.RemoteSources()[0].Available)
			require.NoError(t, owner.MoveTicket("same", "cancelled"))
			waitForStudioCard(t, board, studio, ticket.StatusCancelled)
			if scenario == "interrupted" {
				close(resume)
				expectRemotePluginEvent(t, events, "server-studio", "connected", pluginwire.PluginChange{})
				(&pluginHost{d: owner, name: "ci"}).PluginStateChanged()
				expectRemotePluginEvent(t, events, "server-studio", "updated", pluginwire.PluginChange{Kind: "state", Plugin: "ci"})
			}
			require.EqualValues(t, 1, cards.Load(), "card stream must not reconnect")
		})
	}
}

func TestRemoteServerCardEventsDoNotRepeatAsInvalidations(t *testing.T) {
	source := web.TicketSourceInfo{ID: "server-studio", Available: true}
	added := web.TicketInfo{Source: source.ID, ID: "added"}
	removed := web.TicketInfo{Source: source.ID, ID: "removed"}
	d := &Daemon{broker: web.NewSSEBroker()}
	d.publishRemote(source, map[string]web.TicketInfo{removed.ID: removed})
	events, stop := d.Subscribe()
	defer stop()
	d.publishRemoteChanges(source, map[string]web.TicketInfo{added.ID: added}, web.PeerChanges{
		Tickets: map[string]bool{added.ID: false, removed.ID: false, "epc-a": false},
	})
	var got []web.TicketEvent
	for len(events) > 0 {
		got = append(got, <-events)
	}
	require.ElementsMatch(t, []web.TicketEvent{
		{Type: "secondary_ticket_updated", Ticket: added},
		{Type: "secondary_ticket_deleted", Ticket: removed},
		{Type: "server_ticket_invalidated", Ticket: web.TicketInfo{Source: source.ID, ID: "epc-a"}},
	}, got)
}

func TestRemoteServerPassiveEpicInvalidation(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	studio.writeTicket("epc-a.md", studio.epicMD("epc-a", "open"))
	board, owner, _ := startRemoteActions(t, laptop, studio)
	waitForStudioCard(t, board, studio, ticket.StatusOpen)
	events, stop := board.Subscribe()
	defer stop()
	require.NoError(t, owner.AddNote("epc-a", web.AddNoteRequest{Text: "Updated brief"}))

	var change web.TicketEvent
	require.Eventually(t, func() bool {
		for len(events) > 0 {
			if event := <-events; event.Ticket.ID == "epc-a" {
				change = event
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, "server_ticket_invalidated", change.Type)
	require.Equal(t, web.TicketInfo{Source: "server-studio", ID: "epc-a"}, change.Ticket)
	cards, live := board.RemoteCards("server-studio")
	require.True(t, live)
	require.Len(t, cards, 1)
	require.Equal(t, "same", cards[0].ID)
}

func TestRemoteServerLostRunReply(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	connectRemote(t, laptop, studio, "")
	finish := make(chan struct{})
	var starts, writes atomic.Int32
	owner := studio.newDaemon(studio.cfg, WithRunner(func(ctx context.Context, _ RunnerParams) (process.Result, error) {
		starts.Add(1)
		now := time.Now()
		select {
		case <-ctx.Done():
		case <-finish:
		}
		return process.Result{StartedAt: now, ExitedAt: time.Now()}, ctx.Err()
	}))
	runDaemon(t, owner)
	require.NotNil(t, owner.webAddr.Load())
	target, err := url.Parse("http://" + *owner.webAddr.Load())
	require.NoError(t, err)
	var offline atomic.Bool
	proxy := &httputil.ReverseProxy{
		Rewrite: func(req *httputil.ProxyRequest) { req.SetURL(target) },
		ModifyResponse: func(resp *http.Response) error {
			if resp.Request.Method == http.MethodPost && resp.StatusCode == http.StatusOK {
				offline.Store(true)
				_ = resp.Body.Close()
				panic(http.ErrAbortHandler)
			}
			return nil
		},
	}
	link := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			writes.Add(1)
		}
		if offline.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(link.Close)
	laptop.cfg.RemoteServers[0].URL = link.URL
	board := laptop.newDaemon(laptop.cfg)
	runDaemon(t, board)
	waitForStudioCard(t, board, studio, ticket.StatusOpen)
	api := remoteActionAPI{base: "http://" + *board.webAddr.Load() + "/api/servers/server-studio/", token: laptop.cfg.Web.Token.Literal}
	api.request(t, "POST", "tickets/same/run", nil, http.StatusBadGateway, nil)
	link.CloseClientConnections()
	require.Eventually(t, func() bool {
		return !board.RemoteSources()[0].Available && starts.Load() == 1 && owner.RunningAgents() == 1
	}, 5*time.Second, 20*time.Millisecond)
	api.request(t, "POST", "tickets/same/pause", nil, http.StatusServiceUnavailable, nil)
	require.NoError(t, board.MoveTicket("same", "cancelled"))
	offline.Store(false)
	board.retryRemote("server-studio")
	waitForStudioCard(t, board, studio, ticket.StatusInProgress)
	close(finish)
	waitForStudioCard(t, board, studio, ticket.StatusDone)
	require.Equal(t, ticket.StatusCancelled, laptop.readTask("same.md").Status)
	require.EqualValues(t, 1, writes.Load())
	require.EqualValues(t, 1, starts.Load())
}

func TestRemoteServersReciprocal(t *testing.T) {
	laptop, studio, linux := remoteHarness(t, "laptop"), remoteHarness(t, "studio"), remoteHarness(t, "linux")
	// Reserve the addresses before any daemon starts. The laptop must start even while Studio is offline.
	var listeners []net.Listener
	for _, h := range []*testHarness{laptop, studio, linux} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		listeners = append(listeners, ln)
		h.cfg.Web.Port = ln.Addr().(*net.TCPAddr).Port
	}
	connectRemote(t, laptop, studio, "http://"+listeners[1].Addr().String())
	connectRemote(t, studio, laptop, "http://"+listeners[0].Addr().String())
	connectRemote(t, studio, linux, "http://"+listeners[2].Addr().String())
	laptop.writeTicket("blocked.md", strings.Replace(laptop.taskMD("blocked", "open", "one-stage"), "kontora: true", "kontora: true\ndeps: [prereq]", 1))
	studio.writeTicket("prereq.md", studio.taskMD("prereq", "done", "one-stage"))
	start := func(h *testHarness, i int) (*Daemon, func()) {
		require.NoError(t, listeners[i].Close())
		d := h.newDaemon(h.cfg)
		stop := runDaemon(t, d)
		require.NotNil(t, d.webAddr.Load())
		return d, stop
	}
	a, _ := start(laptop, 0)
	require.False(t, a.RemoteSources()[0].Available)
	b, stopStudio := start(studio, 1)
	_, _ = start(linux, 2)
	a.retryRemote("")
	require.Eventually(t, func() bool {
		return a.RemoteSources()[0].Available && b.RemoteSources()[0].Available && b.RemoteSources()[1].Available
	}, 8*time.Second, 20*time.Millisecond)
	check := func() {
		cards, live := a.RemoteCards("server-studio")
		require.True(t, live)
		require.Len(t, cards, 2)
		for _, card := range cards {
			require.Equal(t, "server-studio", card.Source)
			if card.ID == "same" {
				require.Equal(t, "studio same", card.Title)
			}
		}
		primary := a.PrimaryCards()
		require.Len(t, primary, 2)
		for _, card := range primary {
			if card.ID == "blocked" {
				require.Contains(t, card.Blockers, "prereq")
			}
		}
		require.Len(t, a.ListTicketSources(), 0)
		require.Len(t, a.RemoteSources(), 1)
	}
	check()
	events, unsubscribe := a.Subscribe()
	defer unsubscribe()
	for _, tc := range []struct{ sent, want string }{
		{"ticket_updated", "secondary_ticket_updated"},
		{"terminal_ready", "terminal_ready"},
		{"config_reloaded", "server_config_reloaded"},
	} {
		b.broker.Broadcast(web.TicketEvent{Type: tc.sent, Ticket: web.TicketInfo{ID: "same"}})
		require.Eventually(t, func() bool {
			for len(events) > 0 {
				event := <-events
				if event.Type == tc.want && event.Ticket.Source == "server-studio" && (tc.sent == "config_reloaded" || event.Ticket.ID == "same") {
					return true
				}
			}
			return false
		}, 3*time.Second, 10*time.Millisecond, tc.sent)
	}
	require.NoError(t, b.MoveTicket("same", "cancelled"))
	require.Eventually(t, func() bool { return a.remoteBoards()[0].board["same"].Status == "cancelled" }, 5*time.Second, 20*time.Millisecond)
	stopStudio()
	require.Eventually(t, func() bool { return !a.RemoteSources()[0].Available }, 5*time.Second, 20*time.Millisecond)
	require.Len(t, a.remoteBoards()[0].board, 2)
	require.Empty(t, a.QueryBoard(t.Context(), web.BoardQueryRequest{View: "desktop"}).SourceCounts["server-studio"])
	restarted := studio.newDaemon(studio.cfg)
	runDaemon(t, restarted)
	a.retryRemote("server-studio")
	require.Eventually(t, func() bool { return a.RemoteSources()[0].Available }, 5*time.Second, 20*time.Millisecond, fmt.Sprint(a.RemoteSources()))
	check()
}

// peerLink forwards to the owner, counts requests by path and can hide routes
// or drop the connection.
type peerLink struct {
	*httptest.Server
	mu     sync.Mutex
	paths  map[string]int
	hidden map[string]bool
	down   atomic.Bool
}

func newPeerLink(t *testing.T, owner *Daemon, hidden ...string) *peerLink {
	t.Helper()
	require.NotNil(t, owner.webAddr.Load())
	target, err := url.Parse("http://" + *owner.webAddr.Load())
	require.NoError(t, err)
	link := &peerLink{paths: map[string]int{}, hidden: map[string]bool{}}
	for _, path := range hidden {
		link.hidden["/api/peer/v1/"+path] = true
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) { req.SetURL(target) }}
	link.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		link.mu.Lock()
		link.paths[r.URL.Path]++
		link.mu.Unlock()
		if link.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if link.hidden[r.URL.Path] {
			w.Header().Set("X-Kontora-Board", "studio")
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { link.CloseClientConnections(); link.Close() })
	return link
}

func (l *peerLink) count(path string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.paths["/api/peer/v1/"+path]
}

func TestRemoteServerDerivedCards(t *testing.T) {
	for _, tc := range []struct {
		name   string
		hidden []string
	}{{"card stream", nil}, {"older owner", []string{"cards/stream"}}} {
		t.Run(tc.name, func(t *testing.T) {
			laptop, studio := remoteActionHarnesses(t)
			connectRemote(t, laptop, studio, "")
			const created = "2026-01-01T00:00:00Z"
			studio.writeTicket("prereq.md", studio.depTaskMD("prereq", "open", created))
			studio.writeTicket("blocked.md", studio.depTaskMD("blocked", "open", created, "prereq"))
			studio.writeTicket("child.md", studio.epicChildMD("child", "open", "epc-a", created))
			owner := studio.newDaemon(studio.cfg)
			runDaemon(t, owner)
			link := newPeerLink(t, owner, tc.hidden...)
			laptop.cfg.RemoteServers[0].URL = link.URL
			board := laptop.newDaemon(laptop.cfg)
			runDaemon(t, board)
			card := func(id string) web.TicketInfo {
				cards, _ := board.RemoteCards("server-studio")
				for _, card := range cards {
					if card.ID == id {
						return card
					}
				}
				return web.TicketInfo{}
			}
			eventually := func(name string, ok func() bool) {
				t.Helper()
				require.Eventually(t, ok, 8*time.Second, 10*time.Millisecond, name)
			}
			eventually("connected", func() bool { return board.RemoteSources()[0].Available })
			require.Equal(t, []string{"prereq"}, card("blocked").Blockers)
			require.False(t, card("blocked").Ready)
			require.False(t, card("child").EpicChild)
			require.Empty(t, card("child").Project)

			require.NoError(t, owner.MoveTicket("prereq", "done"))
			eventually("dependent is ready", func() bool { return card("blocked").Ready && len(card("blocked").Blockers) == 0 })
			studio.writeTicket("epc-a.md", studio.epicMD("epc-a", "open"))
			eventually("parent is an epic", func() bool { return card("child").EpicChild })
			next := *owner.config()
			next.Projects = map[string]config.Project{"studio-project": {Path: studio.repoDir}}
			require.NoError(t, owner.applyReloadConfig(&next))
			owner.broker.Broadcast(web.TicketEvent{Type: "config_reloaded"})
			eventually("project name", func() bool { return card("child").Project == "studio-project" })

			if tc.hidden == nil {
				require.Equal(t, 1, link.count("cards/stream"), "no reconnect")
				require.Zero(t, link.count("cards"), "no full download")
				require.Zero(t, link.count("events"))
				// Older clients still use the two routes this client skips.
				var cards []web.TicketInfo
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+*owner.webAddr.Load()+"/api/peer/v1/cards", nil)
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer laptop-to-studio")
				req.Header.Set("X-Kontora-Board", "studio")
				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				require.NoError(t, json.NewDecoder(resp.Body).Decode(&cards))
				require.Len(t, cards, 4)
			} else {
				require.Equal(t, 1, link.count("events"))
				require.Positive(t, link.count("cards"))
			}
		})
	}
}

func TestRemoteServerReconnectKeepsBrowserStream(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	connectRemote(t, laptop, studio, "")
	for i := range 65 {
		id := fmt.Sprintf("card-%02d", i)
		studio.writeTicket(id+".md", studio.taskMD(id, "open", "one-stage"))
	}
	owner := studio.newDaemon(studio.cfg)
	runDaemon(t, owner)
	link := newPeerLink(t, owner)
	laptop.cfg.RemoteServers[0].URL = link.URL
	var logMu sync.Mutex
	var logs []string
	board := laptop.newDaemon(laptop.cfg, WithLogger(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		if _, line, ok := strings.Cut(string(p), "msg=\"remote server "); ok {
			logs = append(logs, strings.TrimSpace(line))
		}
		return len(p), nil
	}), nil))))
	runDaemon(t, board)
	online := func() bool { return board.RemoteSources()[0].Available }
	require.Eventually(t, online, 8*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	get := func(path string) *http.Response {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+*board.webAddr.Load()+path, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+laptop.cfg.Web.Token.Literal)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		return resp
	}
	var start struct {
		Cursor string `json:"cursor"`
	}
	resp := get("/api/events?cursor=1")
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&start))
	resp.Body.Close()

	link.down.Store(true)
	link.CloseClientConnections()
	require.Eventually(t, func() bool { return !online() }, 8*time.Second, 10*time.Millisecond)
	for range 2 {
		tries := link.count("cards/stream")
		board.retryRemote("server-studio")
		require.Eventually(t, func() bool { return link.count("cards/stream") > tries }, 8*time.Second, 10*time.Millisecond)
	}
	link.down.Store(false)
	board.retryRemote("server-studio")
	require.Eventually(t, online, 8*time.Second, 10*time.Millisecond)
	require.NoError(t, owner.MoveTicket("same", "cancelled"))

	// Reading only after the reconnect needs every event since the cursor to fit the replay buffer.
	stream := get("/api/events?after=" + start.Cursor)
	defer stream.Body.Close()
	counts := map[string]int{}
	for scanner := bufio.NewScanner(stream.Body); counts["secondary_ticket_updated"] == 0 && scanner.Scan(); {
		if name, ok := strings.CutPrefix(scanner.Text(), "event: "); ok {
			counts[name]++
		}
	}
	require.Zero(t, counts["reset"], counts)
	require.Equal(t, 3, counts["ticket_sources_changed"], "disconnected, new reason, connected")
	require.Equal(t, 1, counts["server_config_reloaded"], counts)
	require.Equal(t, 1, counts["secondary_ticket_updated"], "only the ticket changed after the reconnect")
	logMu.Lock()
	defer logMu.Unlock()
	require.Equal(t, []string{
		`connected" server=studio`,
		`disconnected" server=studio reason="connection lost"`,
		`unavailable" server=studio reason="Another service answered at ` + strings.TrimPrefix(link.URL, "http://") + ` (HTTP 503)"`,
		`connected" server=studio`,
	}, logs, "a retry with the same reason is not logged again")
}

func TestRemoteServerBulkChange(t *testing.T) {
	source := web.TicketSourceInfo{ID: "server-studio", Available: true}
	boardOf := func(n int, title string) map[string]web.TicketInfo {
		board := map[string]web.TicketInfo{}
		for i := range n {
			id := fmt.Sprintf("card-%02d", i)
			board[id] = web.TicketInfo{Source: source.ID, ID: id, Title: title}
		}
		return board
	}
	for _, tc := range []struct {
		cards int
		want  map[string]int
	}{
		{maxRemoteCardEvents, map[string]int{"secondary_ticket_updated": maxRemoteCardEvents, "terminal_ready": 1}},
		{maxRemoteCardEvents + 1, map[string]int{"ticket_sources_changed": 1, "server_config_reloaded": 1, "terminal_ready": 1}},
	} {
		t.Run(fmt.Sprint(tc.cards), func(t *testing.T) {
			d := &Daemon{broker: web.NewSSEBroker()}
			d.publishRemote(source, boardOf(tc.cards, "before"))
			events, stop := d.Subscribe()
			defer stop()
			d.publishRemoteChanges(source, boardOf(tc.cards, "after"), web.PeerChanges{Tickets: map[string]bool{"card-00": true}})
			got := map[string]int{}
			for len(events) > 0 {
				got[(<-events).Type]++
			}
			require.Equal(t, tc.want, got)
		})
	}
}
