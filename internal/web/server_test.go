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

func TestServer_StartRetriesOnlyUnboundAddresses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		blocked int
	}{
		{name: "first address blocked", blocked: 0},
		{name: "second address blocked", blocked: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, listenIPv6Loopback(t).Close())
			hosts := []string{"127.0.0.1", "::1"}
			blocker, err := net.Listen("tcp", net.JoinHostPort(hosts[tc.blocked], "0"))
			require.NoError(t, err)
			defer blocker.Close()
			port := blocker.Addr().(*net.TCPAddr).Port
			want := make([]string, len(hosts))
			for i, host := range hosts {
				want[i] = net.JoinHostPort(host, strconv.Itoa(port))
			}
			free := want[1-tc.blocked]

			srv, err := New(&mockService{}, NewSSEBroker(), "", port, "secret", nil, "", slog.Default(), WithListenHosts(hosts))
			require.NoError(t, err)
			t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
			require.Empty(t, srv.Addr())
			client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
			requireHealthy := func(addr string) {
				t.Helper()
				resp, err := client.Get("http://" + addr + "/health")
				require.NoError(t, err)
				resp.Body.Close()
				require.Equal(t, http.StatusOK, resp.StatusCode)
			}

			err = srv.Start()
			require.ErrorIs(t, err, syscall.EADDRINUSE)
			require.ErrorContains(t, err, want[tc.blocked])
			require.NotContains(t, err.Error(), free)
			require.Equal(t, []string{free}, srv.Addrs())
			require.Equal(t, free, srv.Addr())
			requireHealthy(free)

			require.NoError(t, blocker.Close())
			require.NoError(t, srv.Start())
			require.Equal(t, want, srv.Addrs())
			require.Equal(t, want[0], srv.Addr())
			for _, addr := range want {
				requireHealthy(addr)
			}

			require.NoError(t, srv.Shutdown(t.Context()))
			for _, addr := range want {
				resp, err := client.Get("http://" + addr + "/health")
				if err == nil {
					resp.Body.Close()
				}
				assert.ErrorIs(t, err, syscall.ECONNREFUSED)
			}
		})
	}
}

func TestServer_RetryReusesAssignedPort(t *testing.T) {
	// 192.0.2.1 is reserved for documentation, so no machine has it.
	srv, err := New(&mockService{}, NewSSEBroker(), "", 0, "", nil, "", slog.Default(), WithListenHosts([]string{"192.0.2.1", "127.0.0.1"}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	require.ErrorContains(t, srv.Start(), "192.0.2.1:0")
	addr := srv.Addr()
	_, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	require.ErrorContains(t, srv.Start(), "192.0.2.1:"+port)
	require.Equal(t, []string{addr}, srv.Addrs())
}

type stubListener struct {
	net.Listener
	addr *net.TCPAddr
}

func (l stubListener) Addr() net.Addr { return l.addr }

func TestServer_AddrPrefersLoopback(t *testing.T) {
	tailnet := stubListener{addr: &net.TCPAddr{IP: net.IPv4(100, 64, 0, 10), Port: 8080}}
	loopback := stubListener{addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}}
	for _, tc := range []struct {
		name      string
		listeners []net.Listener
		wantAddr  string
		wantAddrs []string
	}{
		{name: "nothing bound", listeners: []net.Listener{nil, nil}, wantAddrs: []string{}},
		{name: "loopback still unbound", listeners: []net.Listener{tailnet, nil}, wantAddr: "100.64.0.10:8080", wantAddrs: []string{"100.64.0.10:8080"}},
		{name: "loopback bound after", listeners: []net.Listener{tailnet, loopback}, wantAddr: "127.0.0.1:8080", wantAddrs: []string{"100.64.0.10:8080", "127.0.0.1:8080"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &Server{listeners: tc.listeners}
			assert.Equal(t, tc.wantAddr, srv.Addr())
			assert.Equal(t, tc.wantAddrs, srv.Addrs())
		})
	}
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
