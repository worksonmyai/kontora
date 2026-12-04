package remote

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReloadPluginResponse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body, want string
		unknown    bool
	}{
		{name: "acknowledged", status: 204},
		{name: "unauthorized", status: 401, body: `{"error":"unauthorized"}`, want: "unauthorized"},
		{name: "not found", status: 404, body: `{"error":"plugin not found"}`, want: "plugin not found"},
		{name: "validation failed", status: 409, body: `{"error":"broken draft"}`, want: "broken draft"},
		{name: "bad error body", status: 409, body: `{"error":`, want: "HTTP 409 (reading error response: unexpected EOF)"},
		{name: "gateway timeout", status: 504, body: `{"error":"upstream timed out"}`, want: "upstream timed out", unknown: true},
		{name: "unexpected success", status: 200, body: `index page`, want: "unexpected HTTP 200", unknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/api/plugins/my%20ci/reload", r.URL.EscapedPath())
				assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
				w.WriteHeader(tc.status)
				if tc.body != "" {
					_, _ = io.WriteString(w, tc.body)
				}
			}))
			defer srv.Close()
			err := New(srv.URL, "secret").ReloadPlugin("my ci")
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
			if tc.unknown {
				assert.ErrorContains(t, err, "reload outcome unknown")
			} else {
				assert.NotContains(t, err.Error(), "outcome unknown")
			}
			assert.Equal(t, tc.status == 401, IsUnauthorized(err))
		})
	}
}

func TestReloadPluginWithoutAcknowledgment(t *testing.T) {
	t.Run("dial refused", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		err := New(srv.URL, "").ReloadPlugin("ci")
		require.ErrorContains(t, err, "daemon not reachable")
		assert.NotContains(t, err.Error(), "outcome unknown")
	})
	t.Run("invalid transport request", func(t *testing.T) {
		err := New("invalid://daemon", "").ReloadPlugin("ci")
		require.ErrorContains(t, err, "unsupported protocol scheme")
		assert.NotContains(t, err.Error(), "daemon not reachable")
		assert.NotContains(t, err.Error(), "outcome unknown")
	})
	t.Run("disconnected after dispatch", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if assert.NoError(t, err) {
				_ = conn.Close()
			}
		}))
		defer srv.Close()
		err := New(srv.URL, "").ReloadPlugin("ci")
		require.ErrorContains(t, err, "reload outcome unknown")
		require.ErrorIs(t, err, io.EOF)
		assert.NotContains(t, err.Error(), "daemon not reachable")
	})
	for _, status := range []int{http.StatusNoContent, http.StatusUnauthorized} {
		t.Run(fmt.Sprintf("redirect to GET returning %d", status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					http.Redirect(w, r, "/login", http.StatusFound)
					return
				}
				w.WriteHeader(status)
			}))
			defer srv.Close()
			err := New(srv.URL, "").ReloadPlugin("ci")
			require.ErrorContains(t, err, "reload outcome unknown")
		})
	}
	t.Run("dial failed after redirect", func(t *testing.T) {
		target := httptest.NewServer(http.NotFoundHandler())
		target.Close()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		}))
		defer srv.Close()
		err := New(srv.URL, "").ReloadPlugin("ci")
		require.ErrorContains(t, err, "reload outcome unknown")
		assert.NotContains(t, err.Error(), "daemon not reachable")
	})
}

func TestReloadPluginTimeout(t *testing.T) {
	oldTimeout := unaryRequestTimeout
	unaryRequestTimeout = 150 * time.Millisecond
	t.Cleanup(func() { unaryRequestTimeout = oldTimeout })
	for _, tc := range []struct {
		name   string
		status int
		want   string
	}{
		{"awaiting acknowledgment", 0, "reload outcome unknown"},
		{"reading rejection", http.StatusConflict, "HTTP 409 (reading error response:"},
		{"reading gateway error", http.StatusGatewayTimeout, "reload outcome unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var called atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called.Store(true)
				if tc.status != 0 {
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, `{"error":`)
					assert.NoError(t, http.NewResponseController(w).Flush())
				}
				<-r.Context().Done()
			}))
			defer srv.Close()
			err := New(srv.URL, "").ReloadPlugin("ci")
			require.True(t, called.Load(), "request was dispatched")
			require.ErrorContains(t, err, tc.want)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			assert.NotContains(t, err.Error(), "daemon not reachable")
		})
	}
}
