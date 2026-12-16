package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/tmux"
)

func TestServer_Index(t *testing.T) {
	srv := newTestServer(t)

	resp, err := http.Get("http://" + srv.Addr() + "/")
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "text/html")

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "kontora")
}

func TestServer_StartShutdown(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hosts []string
	}{
		{name: "single", hosts: []string{"127.0.0.1"}},
		{name: "multiple", hosts: []string{"[::1]", "127.0.0.1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var options []ServerOption
			if len(tc.hosts) > 1 {
				require.NoError(t, listenIPv6Loopback(t).Close())
				options = append(options, WithListenHosts(tc.hosts))
			}
			srv, err := New(&mockService{}, NewSSEBroker(), "127.0.0.1", 0, "secret", nil, "", slog.Default(), options...)
			require.NoError(t, err)
			require.NoError(t, srv.Start())
			t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
			addrs := srv.Addrs()
			require.Len(t, addrs, len(tc.hosts))
			_, port, err := net.SplitHostPort(srv.Addr())
			require.NoError(t, err)
			client := &http.Client{Timeout: 2 * time.Second}
			for i, addr := range addrs {
				assert.Equal(t, net.JoinHostPort(UnbracketHost(tc.hosts[i]), port), addr)
				for _, attempt := range []struct {
					host, token string
					wantStatus  int
				}{
					{wantStatus: http.StatusUnauthorized},
					{token: "secret", wantStatus: http.StatusOK},
					{host: "outside.example", token: "secret", wantStatus: http.StatusForbidden},
				} {
					req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/api/tickets", nil)
					require.NoError(t, err)
					if attempt.host != "" {
						req.Host = attempt.host
					}
					if attempt.token != "" {
						req.Header.Set("Authorization", "Bearer "+attempt.token)
					}
					resp, err := client.Do(req)
					require.NoError(t, err)
					resp.Body.Close()
					assert.Equal(t, attempt.wantStatus, resp.StatusCode)
				}
			}
			require.NoError(t, srv.Shutdown(t.Context()))
			for _, addr := range addrs {
				resp, err := client.Get("http://" + addr + "/health")
				if err == nil {
					resp.Body.Close()
				}
				assert.ErrorIs(t, err, syscall.ECONNREFUSED)
			}
		})
	}
}

func TestServer_ClosesEarlierListenersAfterBindFailure(t *testing.T) {
	occupied := listenIPv6Loopback(t)
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	srv, err := New(&mockService{}, NewSSEBroker(), "", port, "", nil, "", slog.Default(), WithListenHosts([]string{"127.0.0.1", "::1"}))
	require.NoError(t, err)
	err = srv.Start()
	require.ErrorIs(t, err, syscall.EADDRINUSE)
	require.ErrorContains(t, err, occupied.Addr().String())
	require.Empty(t, srv.Addrs())

	released, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	require.NoError(t, err)
	require.NoError(t, released.Close())
}

func listenIPv6Loopback(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp6", "[::1]:0")
	if errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL) {
		t.Skipf("IPv6 loopback is unavailable: %v", err)
	}
	require.NoError(t, err)
	return ln
}

// startTestServer builds a server, starts it on a loopback port and shuts it
// down with the test. The named helpers around the package each vary one
// argument of it.
func startTestServer(t *testing.T, svc TicketService, broker *SSEBroker, token, tmuxSession string) *Server {
	t.Helper()
	srv, err := New(svc, broker, "127.0.0.1", 0, token, nil, tmuxSession, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return srv
}

func newTestServer(t *testing.T) *Server {
	t.Helper()
	return startTestServer(t, &mockService{}, NewSSEBroker(), "", tmux.DefaultSessionName)
}
