package daemon

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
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
