package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestPeerTerminal(t *testing.T) {
	pane := newPaneTerminalTest(t)
	ready := pane.file("ready")
	pane.respawn("printf 'studio-ready\\n'; : > " + paneShellQuote(ready) + "; while IFS= read -r line; do printf 'echo:%s\\n' \"$line\"; done")
	pane.waitFile(ready)
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "laptop", TokenFile: peerTokenFile(t, "secret-peer")}}}
	owner, err := New(pane.srv.svc, NewSSEBroker(), "127.0.0.1", 0, "studio-web", nil, "", slog.Default(), WithPeers(access, nil))
	require.NoError(t, err)
	defer owner.stopPeers()
	studio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.URL.Query().Has("token") || r.Header.Get("Origin") != "" {
			t.Error("browser credentials or origin sent to Studio")
		}
		owner.httpSrv.Handler.ServeHTTP(w, r)
	}))
	defer studio.Close()
	board := peerBoard(t, studio.URL, &mockService{})
	laptop := httptest.NewServer(board.httpSrv.Handler)
	defer laptop.Close()
	lost := make(chan struct{})
	peer := board.Peer("server-studio")
	peer.disconnected = lost
	dial := func() *websocket.Conn {
		t.Helper()
		addr := laptop.URL + "/api/servers/server-studio/tickets/" + pane.id + "/terminal?stream=pane&cols=87&rows=25&token=operator"
		conn, resp, err := websocket.Dial(pane.ctx, addr, &websocket.DialOptions{HTTPHeader: http.Header{
			"Cookie": {"login=laptop"}, "Origin": {laptop.URL}, "Accept-Encoding": {"gzip"},
		}})
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.CloseNow() })
		pane.firstReset(conn, 87, 25)
		return conn
	}
	conn := dial()
	var output strings.Builder
	pane.readThrough(conn, &output, "studio-ready")
	pane.send(conn, clientMsg{Type: "input", Data: "ignored\r"})
	pane.send(conn, clientMsg{Type: "mode", RW: true})
	pane.send(conn, clientMsg{Type: "input", Data: "once\r"})
	pane.readThrough(conn, &output, "echo:once")
	pane.send(conn, clientMsg{Type: "resize", Cols: 91, Rows: 27})
	pane.readReset(conn, 91, 27)
	close(lost)
	for {
		if _, _, err := conn.Read(pane.ctx); err != nil {
			require.NoError(t, pane.ctx.Err())
			break
		}
	}
	peer.watchMu.Lock()
	peer.disconnected = make(chan struct{})
	peer.watchMu.Unlock()
	conn = dial()
	output.Reset()
	pane.send(conn, clientMsg{Type: "input", Data: "still-read-only\r"})
	pane.send(conn, clientMsg{Type: "mode", RW: true})
	pane.send(conn, clientMsg{Type: "input", Data: "again\r"})
	pane.readThrough(conn, &output, "echo:again")
	require.Equal(t, 1, strings.Count(output.String(), "echo:once"))
	require.NotContains(t, output.String(), "ignored")
	require.NotContains(t, output.String(), "still-read-only")
	require.NoError(t, conn.Close(websocket.StatusNormalClosure, ""))
	require.Contains(t, pane.command("capture-pane", "-p", "-t", pane.target), "echo:again")
}
