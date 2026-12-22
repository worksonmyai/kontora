package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/coder/websocket"
	"golang.org/x/term"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/web"
)

// termMsg is the JSON frame the daemon's terminal endpoint expects for input
// and resize events. It mirrors the protocol in internal/web/terminal.go.
type termMsg struct {
	Type string `json:"type"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
	Data string `json:"data,omitempty"`
}

// Attach connects to a running ticket's terminal over the WebSocket endpoint
// and bridges the local TTY. The Bearer token (if any) is sent on the
// handshake. The agent's output comes down as binary frames and is written to
// stdout; SIGWINCH triggers a resize frame so the view renders at the right
// size. When rw is true, keystrokes go up as input frames and the local TTY is
// put into raw mode. For a read-only attach the terminal stays in cooked mode
// and stdin is not forwarded, so Ctrl-C still interrupts the local process. It
// returns when the connection closes.
func Attach(ctx context.Context, c *Client, id string, rw bool) error {
	if automation.IsID(id) {
		return AttachAutomation(ctx, c, id, 0, rw)
	}
	segment, err := escapeTicketID(id)
	if err != nil {
		return err
	}
	if err := checkAttachable(c, id); err != nil {
		return err
	}
	return attachTerminal(ctx, c, id, "/ws/terminal/"+segment, rw)
}

func (c *Client) AttachAutomation(id string, n uint64, rw bool) error {
	return AttachAutomation(context.Background(), c, id, n, rw)
}

func AttachAutomation(ctx context.Context, c *Client, id string, n uint64, rw bool) error {
	if n == 0 {
		row, err := c.Automation(id)
		if err != nil {
			return err
		}
		if !row.Running || row.CurrentRun == nil || row.CurrentRun.N == 0 {
			return fmt.Errorf("automation %s has no live session", id)
		}
		n = row.CurrentRun.N
	}
	path := "/ws/automations/" + url.PathEscape(id) + "/" + strconv.FormatUint(n, 10)
	return attachTerminal(ctx, c, id, path, rw)
}

func attachTerminal(ctx context.Context, c *Client, id, path string, rw bool) error {
	fd := int(os.Stdin.Fd())
	isTTY := term.IsTerminal(fd)

	cols, rows := 80, 24
	if isTTY {
		if w, h, err := term.GetSize(fd); err == nil && w > 0 && h > 0 {
			cols, rows = w, h
		}
	}

	endpoint, err := wsURL(c.base, path, rw, cols, rows)
	if err != nil {
		return err
	}

	opts := &websocket.DialOptions{
		HTTPClient:      c.hc,
		CompressionMode: websocket.CompressionContextTakeover,
	}
	opts.HTTPHeader = make(http.Header)
	if c.token != "" {
		opts.HTTPHeader.Set("Authorization", "Bearer "+c.token)
	}
	if c.operatorToken != "" {
		opts.HTTPHeader.Set(web.OperatorTokenHeader, c.operatorToken)
	}

	conn, resp, err := websocket.Dial(ctx, endpoint, opts)
	status, reason := 0, ""
	if resp != nil {
		status = resp.StatusCode
		if resp.Body != nil {
			if status >= 400 {
				refusal, _ := readHTTPError(resp)
				reason = refusal.message
			}
			_ = resp.Body.Close()
		}
	}
	if err != nil {
		// The handshake fails with a bare protocol error, so translate the
		// statuses a user can act on into the reason behind them.
		switch status {
		case http.StatusNotFound:
			return fmt.Errorf("no live terminal session for %s on the daemon", id)
		case http.StatusUnauthorized:
			return fmt.Errorf("the daemon rejected the token for %s", id)
		case http.StatusForbidden:
			if reason == "" {
				reason = "check web.allowed_hosts on the daemon"
			}
			return fmt.Errorf("the daemon refused this host or origin for %s: %s", id, reason)
		}
		return fmt.Errorf("connecting to remote terminal: %w", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(1 << 20)

	if rw && isTTY {
		old, err := term.MakeRaw(fd)
		if err != nil {
			return fmt.Errorf("setting terminal raw mode: %w", err)
		}
		defer func() { _ = term.Restore(fd, old) }()
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var writeMu sync.Mutex

	if isTTY {
		stop := watchWinch(ctx, fd, func(cols, rows int) {
			_ = writeFrame(ctx, conn, &writeMu, termMsg{Type: "resize", Cols: cols, Rows: rows})
		})
		defer stop()
	}

	return runBridge(ctx, conn, os.Stdin, os.Stdout, &writeMu, rw)
}

// checkAttachable reports why a ticket cannot be attached to, before the
// WebSocket handshake turns the reason into a bare "status code 101 but got
// 404". A daemon that cannot answer the query at all is left to the dial, which
// reports the transport problem better than a second copy of it here would.
func checkAttachable(c *Client, id string) error {
	info, err := c.GetTicket(id)
	if err != nil {
		if isHTTPStatus(err, http.StatusNotFound) {
			return fmt.Errorf("ticket %s not found on the daemon", id)
		}
		return nil
	}
	if !info.IsRunning() {
		return fmt.Errorf("ticket %s has status %q, must be running to attach", id, info.Status)
	}
	return nil
}

// runBridge writes binary output frames to out and, when rw is true, copies
// input -> JSON input frames. A read-only bridge does not read stdin at all, so
// the local terminal stays interactive (e.g. Ctrl-C). It returns when the
// connection closes or an output write fails. Kept separate from Attach so the
// framing can be tested without a real TTY.
func runBridge(ctx context.Context, conn *websocket.Conn, in io.Reader, out io.Writer, writeMu *sync.Mutex, rw bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if rw {
		go func() {
			buf := make([]byte, 4096)
			for {
				n, err := in.Read(buf)
				if n > 0 {
					if werr := writeFrame(ctx, conn, writeMu, termMsg{Type: "input", Data: string(buf[:n])}); werr != nil {
						// The connection is broken; unblock the output reader instead
						// of leaving it parked on conn.Read.
						cancel()
						return
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			// A normal/going-away close or a cancelled context is a clean end of
			// session. Anything else (abnormal close, transport reset, read limit
			// exceeded) is surfaced so the user sees why the session dropped.
			status := websocket.CloseStatus(err)
			if status == websocket.StatusNormalClosure || status == websocket.StatusGoingAway || ctx.Err() != nil {
				return nil
			}
			return err
		}
		if _, werr := out.Write(data); werr != nil {
			return werr
		}
	}
}

func writeFrame(ctx context.Context, conn *websocket.Conn, mu *sync.Mutex, m termMsg) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	return conn.Write(ctx, websocket.MessageText, b)
}

// wsURL builds the terminal WebSocket URL, converting http(s) to ws(s) and
// appending the requested path and rw/cols/rows query parameters.
func wsURL(base, path string, rw bool, cols, rows int) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("invalid daemon URL %q: %w", base, err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
		// already a websocket scheme
	default:
		return "", fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	u.RawPath = strings.TrimRight(u.EscapedPath(), "/") + path
	u.Path, err = url.PathUnescape(u.RawPath)
	if err != nil {
		return "", err
	}

	q := u.Query()
	rwVal := "0"
	if rw {
		rwVal = "1"
	}
	q.Set("rw", rwVal)
	q.Set("cols", strconv.Itoa(cols))
	q.Set("rows", strconv.Itoa(rows))
	u.RawQuery = q.Encode()

	return u.String(), nil
}
