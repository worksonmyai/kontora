package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newBBFrameTestServer(t *testing.T, bbOrigin string) *Server {
	t.Helper()
	srv, err := New(&mockService{}, NewSSEBroker(), "127.0.0.1", 0, "", nil, "", slog.New(slog.NewTextHandler(io.Discard, nil)), WithBBOrigin(bbOrigin))
	require.NoError(t, err)
	return srv
}

func TestBBFrameResponse(t *testing.T) {
	const bbOrigin = "http://127.0.0.1:38886"
	enabled := newBBFrameTestServer(t, bbOrigin).httpSrv.Handler
	disabled := newBBFrameTestServer(t, "").httpSrv.Handler

	for _, tc := range []struct {
		name, method, path, site, mode, dest, origin, remote, host string
		disabled, wantFrame                                        bool
		wantStatus                                                 int
	}{
		{name: "default denied", path: bbFramePath, site: "same-site", mode: "navigate", dest: "iframe", disabled: true, wantStatus: 403},
		{name: "default route absent", path: bbFramePath, disabled: true, wantStatus: 404},
		{name: "dashboard iframe", path: bbFramePath + "?ui=bb", site: "same-site", mode: "navigate", dest: "iframe", wantFrame: true, wantStatus: 200},
		{name: "different loopback hostname", path: bbFramePath, site: "cross-site", mode: "navigate", dest: "iframe", wantFrame: true, wantStatus: 200},
		{name: "ordinary dashboard stays protected", path: "/?ui=bb", wantStatus: 200},
		{name: "ordinary dashboard iframe still denied", path: "/?ui=bb", site: "same-site", mode: "navigate", dest: "iframe", wantStatus: 403},
		{name: "encoded path denied", path: "/embed/%62b", site: "same-site", mode: "navigate", dest: "iframe", wantStatus: 403},
		{name: "iframe exception not used for fetch", path: bbFramePath, site: "same-site", mode: "cors", dest: "empty", wantStatus: 403},
		{name: "unknown fetch site denied", path: bbFramePath, site: "unknown", mode: "navigate", dest: "iframe", wantStatus: 403},
		{name: "iframe exception not used for POST", method: "POST", path: bbFramePath, site: "same-site", mode: "navigate", dest: "iframe", wantStatus: 403},
		{name: "non-loopback peer denied", path: bbFramePath, site: "same-site", mode: "navigate", dest: "iframe", remote: "192.0.2.1:5544", wantStatus: 403},
		{name: "non-loopback host denied", path: bbFramePath, host: "192.0.2.1:8080", wantStatus: 403},
		{name: "Origin is still checked", path: bbFramePath, site: "same-site", mode: "navigate", dest: "iframe", origin: bbOrigin, wantStatus: 403},
		{name: "API read still denied", path: "/api/tickets", site: "same-site", mode: "cors", dest: "empty", wantStatus: 403},
		{name: "API write still denied", method: "POST", path: "/api/tickets/abc/run", origin: bbOrigin, wantStatus: 403},
		{name: "WebSocket still denied", path: "/ws/terminal/abc", origin: bbOrigin, wantStatus: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://127.0.0.1:8080"+tc.path, nil)
			req.RemoteAddr = "127.0.0.1:54321"
			if tc.remote != "" {
				req.RemoteAddr = tc.remote
			}
			if tc.host != "" {
				req.Host = tc.host
			}
			req.Header.Set("Sec-Fetch-Site", tc.site)
			req.Header.Set("Sec-Fetch-Mode", tc.mode)
			req.Header.Set("Sec-Fetch-Dest", tc.dest)
			req.Header.Set("Origin", tc.origin)
			if tc.wantFrame {
				req.Header.Set("If-None-Match", "*")
			}

			handler := enabled
			if tc.disabled {
				handler = disabled
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			require.Equal(t, tc.wantStatus, rec.Code)
			if tc.wantFrame {
				assert.Empty(t, rec.Header().Get("X-Frame-Options"))
				assert.Equal(t, documentCSPBase+"frame-ancestors "+bbOrigin, rec.Header().Get("Content-Security-Policy"))
				assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
				assert.Empty(t, rec.Header().Get("ETag"))
				assert.True(t, strings.Contains(rec.Body.String(), `src="/app.js?`), "expected the dashboard document")
			} else {
				assert.Equal(t, "DENY", rec.Header().Get("X-Frame-Options"))
				assert.Contains(t, rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'")
			}
		})
	}
}

func TestBBFrameBrowser(t *testing.T) {
	if os.Getenv("KONTORA_TEST_BROWSER") != "1" {
		t.Skip("set KONTORA_TEST_BROWSER=1 to run the Playwright browser suite")
	}
	t.Setenv("KONTORA_WEB_DIR", "")
	parent := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<!doctype html><title>Frame host</title>")
	})
	allowed := httptest.NewServer(parent)
	t.Cleanup(allowed.Close)
	other := httptest.NewServer(parent)
	t.Cleanup(other.Close)
	srv := httptest.NewServer(newBBFrameTestServer(t, allowed.URL).httpSrv.Handler)
	t.Cleanup(srv.Close)

	t.Run("chromium", func(t *testing.T) {
		cmd := exec.CommandContext(t.Context(), "node", "--test", "testdata/bb_frame_browser.test.mjs")
		cmd.Env = append(cmd.Environ(), "KONTORA_FRAME_URL="+srv.URL+bbFramePath+"?ui=bb", "KONTORA_ALLOWED_PARENT="+allowed.URL, "KONTORA_OTHER_PARENT="+other.URL)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
	})
}
