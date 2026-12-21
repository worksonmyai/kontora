package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty/v2"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/tmux"
)

const (
	// A blocking pty read returns whatever is already queued, so a buffer this
	// size turns a burst into a few WebSocket frames instead of dozens without
	// making a lone keystroke wait for more bytes.
	ptyReadBufSize = 32 * 1024

	// Without a per-write bound, a browser tab that stops reading blocks the pty
	// read loop. That backpressure reaches the tmux server and slows the pane for
	// every viewer, including a CLI user attached to the main session.
	wsWriteTimeout = 10 * time.Second

	// Upper bound on browser-requested geometry. pty.Winsize stores dimensions as
	// uint16, so an unclamped 65536 truncates to 0. At the UI's 13px JetBrains
	// Mono, 1000 columns needs a viewport near 7800px, past any real display.
	maxTerminalDim = 1000
)

type clientMsg struct {
	Type string `json:"type"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
	Data string `json:"data,omitempty"`
	RW   bool   `json:"rw,omitempty"`
}

func clampDim(v int) uint16 {
	if v < 1 {
		return 1
	}
	if v > maxTerminalDim {
		return maxTerminalDim
	}
	return uint16(v)
}

func serverTerminalPath(path string) bool {
	return strings.HasPrefix(path, "/api/servers/") && strings.Count(path, "/") == 6 && strings.HasSuffix(path, "/terminal")
}

func (s *Server) relayPeerTerminal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !ticket.IsSafeID(id) || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeJSONError(w, http.StatusBadRequest, "invalid terminal request")
		return
	}
	p := s.livePeer(w, r.PathValue("source"))
	if p == nil {
		return
	}
	p.watchMu.Lock()
	disconnected := p.disconnected
	p.watchMu.Unlock()
	query := url.Values{}
	params := r.URL.Query()
	for _, key := range []string{"cols", "rows", "stream", "rw"} {
		if value := params.Get(key); value != "" {
			query.Set(key, value)
		}
	}
	headers := make(http.Header)
	p.authorize(headers)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(s.peerStop, cancel)
	defer stop()
	target := p.base + "tickets/" + url.PathEscape(id) + "/terminal?" + query.Encode()
	owner, resp, err := websocket.Dial(ctx, target, &websocket.DialOptions{
		HTTPClient: &p.client, HTTPHeader: headers, CompressionMode: websocket.CompressionContextTakeover,
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "server terminal unavailable")
		return
	}
	defer func() { _ = owner.CloseNow() }()
	if resp.Header.Get(peerBoardHeader) != p.board {
		writeJSONError(w, http.StatusBadGateway, "unexpected server terminal")
		return
	}
	browser, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: s.wsPatterns, CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		return
	}
	defer func() { _ = browser.CloseNow() }()

	// A viewer owns exactly one pair of sockets. Never buffer input for a replacement.
	forward := func(dst, src *websocket.Conn) {
		defer cancel()
		for {
			typ, data, err := src.Read(ctx)
			if err != nil {
				if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
					_ = dst.Close(websocket.StatusNormalClosure, "")
				}
				return
			}
			writeCtx, finish := context.WithTimeout(ctx, wsWriteTimeout)
			err = dst.Write(writeCtx, typ, data)
			finish()
			if err != nil {
				return
			}
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { forward(browser, owner) })
	wg.Go(func() { forward(owner, browser) })
	select {
	case <-disconnected:
		cancel()
	case <-ctx.Done():
	}
	wg.Wait()
}

func (s *Server) handleTerminalWS(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	target, err := s.svc.ResolveTicketTerminal(id)
	if err != nil {
		http.Error(w, "no terminal session", http.StatusNotFound)
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: s.wsPatterns,
		// tmux repaints repeat across frames, so a deflate window kept between
		// messages compresses them several times over on a remote link. The cost
		// is about 1.2 MB per viewer.
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		s.log.Error("websocket accept failed", "err", err)
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	cols, rows := uint16(80), uint16(24)
	if c, err := strconv.Atoi(r.URL.Query().Get("cols")); err == nil && c > 0 {
		cols = clampDim(c)
	}
	if ro, err := strconv.Atoi(r.URL.Query().Get("rows")); err == nil && ro > 0 {
		rows = clampDim(ro)
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(s.peerStop, cancel)
	defer stop()
	rw := r.URL.Query().Get("rw") == "1"
	if r.URL.Query().Get("stream") == "pane" {
		s.handlePaneTerminal(ctx, conn, id, target, int(cols), int(rows), rw)
		return
	}
	s.handleRenderedTerminal(ctx, conn, id, target, cols, rows, rw)
}

func (s *Server) handleRenderedTerminal(ctx context.Context, conn *websocket.Conn, id string, target tmux.WindowIdentity, cols, rows uint16, rw bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	view, err := createRenderedViewer(ctx, target, "kontora-view-", cols, rows)
	if err != nil {
		s.log.Error("linked session create failed", "err", err, "ticket", id)
		conn.Close(websocket.StatusInternalError, "failed to create viewer session")
		return
	}
	defer view.Close()
	if !s.ticketTerminalMatches(id, target) {
		conn.Close(websocket.StatusNormalClosure, "ticket terminal changed")
		return
	}

	s.log.Info("terminal session connected", "ticket", id, "view_session", view.SessionID(), "rw", rw, "stream", "attach")
	defer s.log.Info("terminal session disconnected", "ticket", id, "view_session", view.SessionID(), "rw", rw, "stream", "attach")
	cmd := renderedAttachCommand(ctx, view, rw, false)
	if err := s.streamRenderedPTY(ctx, cancel, conn, cmd, pty.Winsize{Rows: rows, Cols: cols}, id, rw, view.Refresh); err != nil {
		s.log.Error("pty start failed", "err", err, "ticket", id)
		conn.Close(websocket.StatusInternalError, "failed to start terminal")
	}
}

func (s *Server) ticketTerminalMatches(id string, want tmux.WindowIdentity) bool {
	current, err := s.svc.ResolveTicketTerminal(id)
	return err == nil && current == want
}

func createRenderedViewer(ctx context.Context, id tmux.WindowIdentity, namePrefix string, cols, rows uint16) (*tmux.Viewer, error) {
	return tmux.OpenViewer(ctx, id, fmt.Sprintf("%s%x", namePrefix, rand.Uint64()), cols, rows)
}

func renderedAttachCommand(ctx context.Context, view *tmux.Viewer, rw, ignoreSize bool) *exec.Cmd {
	cmd := view.AttachCommand(ctx, rw, ignoreSize)
	cmd.Env = append(cmd.Env, "TERM=xterm-256color")
	return cmd
}

// cmd uses ctx so disconnect kills the attach client and releases the PTY
// slave. On natural exit, read through EOF before closing the master or
// canceling the websocket writes. This function is the sole owner of Wait.
func (s *Server) streamRenderedPTY(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, cmd *exec.Cmd, size pty.Winsize, id string, rw bool, refresh func(context.Context, string)) error {
	ptmx, err := pty.StartWithSize(cmd, &size)
	if err != nil {
		return err
	}
	tty := cmd.Stdin.(*os.File).Name() // pty.StartWithSize installs the slave.
	go func() {
		defer cancel()
		readRenderedClientMessages(ctx, conn, ptmx, tty, rw, refresh)
	}()
	s.pipeOutput(ctx, conn, ptmx, id, wsWriteTimeout)
	cancel()
	_ = ptmx.Close()
	_ = cmd.Wait()
	return nil
}

func readRenderedClientMessages(ctx context.Context, conn *websocket.Conn, ptmx *os.File, tty string, rw bool, refresh func(context.Context, string)) {
	// Let the handler's Close finish the websocket handshake after draining.
	// Canceling an in-flight websocket Read would force the connection shut.
	readCtx := context.WithoutCancel(ctx)
	for {
		_, data, err := conn.Read(readCtx)
		if err != nil || ctx.Err() != nil {
			return
		}
		var msg clientMsg
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "resize":
			if msg.Cols > 0 && msg.Rows > 0 {
				_ = pty.Setsize(ptmx, &pty.Winsize{
					Rows: clampDim(msg.Rows),
					Cols: clampDim(msg.Cols),
				})
				// Redraw after resizing to avoid stale cursor positions.
				if refresh != nil {
					refresh(ctx, tty)
				}
			}
		case "input":
			if rw && msg.Data != "" {
				_, _ = ptmx.WriteString(msg.Data)
			}
		}
	}
}

// binaryWriter is the part of *websocket.Conn that pipeOutput uses, so a test
// can supply a writer that stalls.
type binaryWriter interface {
	Write(ctx context.Context, typ websocket.MessageType, p []byte) error
}

func (s *Server) pipeOutput(ctx context.Context, conn binaryWriter, r io.Reader, taskID string, writeTimeout time.Duration) {
	buf := make([]byte, ptyReadBufSize)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			writeCtx, cancel := context.WithTimeout(ctx, writeTimeout)
			writeErr := conn.Write(writeCtx, websocket.MessageBinary, buf[:n])
			cancel()
			if writeErr != nil {
				return
			}
		}
		if err != nil {
			if err != io.EOF {
				s.log.Debug("pty read error", "err", err, "ticket", taskID)
			}
			return
		}
	}
}
