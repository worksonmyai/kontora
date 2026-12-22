package web

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	peerNotSentHeader = "X-Kontora-Not-Sent"

	peerCredentialRefused = "invalid peer credential"
	peerBoardRefused      = "wrong board"
	peerAccessDisabled    = "peer access is not enabled"

	peerRefusalLimit = 2 * time.Second
)

var errPeerDeadline = errors.New("server time limit exceeded")

// peerError says why a request to a server failed. Its text names only the
// configured host. A raw dial error includes a port that changes on each retry.
type peerError struct {
	message string
	// refused means that the operation did not start.
	refused bool
}

func (e *peerError) Error() string { return e.message }

func peerRefused(err error) bool {
	e, ok := errors.AsType[*peerError](err)
	return ok && e.refused
}

func (p *PeerClient) host() string {
	if u, err := url.Parse(p.base); err == nil {
		return u.Host
	}
	return "the server"
}

// transportError explains a request that got no reply.
func (p *PeerClient) transportError(ctx context.Context, sent bool, err error) error {
	host := p.host()
	fail := func(format string) error {
		return &peerError{message: fmt.Sprintf(format, host), refused: !sent}
	}
	var dns *net.DNSError
	var netErr net.Error
	var certificate *tls.CertificateVerificationError
	switch {
	case errors.Is(context.Cause(ctx), errPeerDeadline), errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &netErr) && netErr.Timeout():
		return fail("%s did not answer in time")
	case ctx.Err() != nil:
		return fail("The request to %s was cancelled")
	case errors.As(err, &dns):
		return fail("Host name not found: %s")
	case errors.Is(err, syscall.ECONNREFUSED):
		return fail("Connection refused by %s")
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH),
		errors.Is(err, syscall.EHOSTDOWN), errors.Is(err, syscall.ENETDOWN):
		return fail("No route to %s")
	case errors.As(err, &certificate):
		return fail("The certificate of %s is not trusted")
	case sent:
		return fail("Lost the connection to %s")
	}
	return fail("Could not connect to %s")
}

// replyError explains a reply that did not come from the configured board. It
// returns nil for a reply from that board, whatever its status.
func (p *PeerClient) replyError(resp *http.Response) error {
	host, boards := p.host(), resp.Header.Values(peerBoardHeader)
	if len(boards) == 1 && boards[0] == p.board && resp.StatusCode != http.StatusUnauthorized &&
		(resp.StatusCode < 300 || resp.StatusCode >= 400 || resp.StatusCode == http.StatusNotModified) {
		return nil
	}
	refused := func(format string, args ...any) error {
		return &peerError{message: fmt.Sprintf(format, args...), refused: true}
	}
	// The other end can hold the body open, and a stream's context has no deadline.
	limit := time.AfterFunc(peerRefusalLimit, func() { resp.Body.Close() })
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	limit.Stop()
	var reply struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(data, &reply)
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return refused("%s rejected the token", host)
	case len(boards) == 1 && boards[0] != "" && boards[0] != p.board,
		resp.StatusCode == http.StatusForbidden && reply.Error == peerBoardRefused:
		return &peerError{message: fmt.Sprintf("%s has a board ID other than %s", host, p.board), refused: resp.StatusCode == http.StatusForbidden}
	case resp.StatusCode == http.StatusForbidden && strings.HasPrefix(reply.Error, "peer access "):
		return refused("%s does not allow this connection type. Use loopback, HTTPS or transport: tailnet-http", host)
	case resp.StatusCode == http.StatusForbidden && strings.HasPrefix(reply.Error, "refused: Host "):
		return refused("%s does not accept this host name. Add it to web.allowed_hosts there", host)
	case resp.StatusCode == http.StatusNotFound && (reply.Error == peerAccessDisabled ||
		// Older owners send the standard reply.
		strings.TrimSpace(string(data)) == "404 page not found" && resp.Header.Get("Cache-Control") == "no-store"):
		return refused("Peer access is not enabled on %s. Set remote_access there", host)
	}
	return &peerError{message: fmt.Sprintf("Another service answered at %s (HTTP %d)", host, resp.StatusCode)}
}
