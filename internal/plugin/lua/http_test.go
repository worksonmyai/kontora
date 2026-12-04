package lua

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPRequest(t *testing.T) {
	const bodyLimit = 4 << 20
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "15")
		w.Header().Add("X-Multi", "one")
		w.Header().Add("X-Multi", "two")
		w.Header().Add("Set-Cookie", "a=1; Expires=Wed, 21 Oct 2037 07:28:00 GMT")
		w.Header().Add("Set-Cookie", "b=2")
		switch r.URL.Path {
		case "/echo":
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			_, _ = io.WriteString(w, r.Method+"|"+r.Header.Get("X-Test")+"|"+string(body))
		case "/host":
			_, _ = io.WriteString(w, r.Host)
		case "/missing":
			http.Error(w, "not found", http.StatusNotFound)
		case "/redirect", "/malformed":
			location := "/echo"
			if r.URL.Path == "/malformed" {
				location = "/%zz"
			}
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusFound)
			_, _ = io.WriteString(w, "redirect")
		case "/large":
			_, _ = io.WriteString(w, strings.Repeat("a", bodyLimit+1))
		}
	}))
	t.Cleanup(srv.Close)
	p := loadHostProbe(t, Options{HTTPClient: srv.Client()}, `
		local r = k.http.request(input.settings)
		assert(r.headers["Retry-After"] == "15")
		assert(r.headers["X-Multi"] == "one, two")
		local cookies = r.headers["Set-Cookie"]
		assert(type(cookies) == "table" and #cookies == 2)
		assert(cookies[1] == "a=1; Expires=Wed, 21 Oct 2037 07:28:00 GMT")
		assert(cookies[2] == "b=2")
		assert(r.body_error == nil)
		if r.status == 302 then
			local location = string.match(input.settings.url, "/malformed$") and "/%zz" or "/echo"
			assert(r.headers.Location == location)
		end
		return {summary = tostring(r.status), output = r.body}
	`)
	for _, tc := range []struct {
		name, path, method, body, output string
		status                           int
	}{
		{name: "default GET", path: "/echo", status: 200, output: "GET|echo|"},
		{name: "POST", path: "/echo", method: "POST", body: "payload", status: 200, output: "POST|echo|payload"},
		{name: "host override", path: "/host", status: 200, output: "virtual.example"},
		{name: "not found", path: "/missing", status: 404, output: "not found\n"},
		{name: "redirect", path: "/redirect", status: 302, output: "redirect"},
		{name: "malformed redirect", path: "/malformed", status: 302, output: "redirect"},
		{name: "body limit", path: "/large", status: 200, output: strings.Repeat("a", bodyLimit)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := hostProbe(t.Context(), t, p, map[string]any{
				"url": srv.URL + tc.path, "method": tc.method, "body": tc.body,
				"headers": map[string]string{"X-Test": "echo", "hOsT": "virtual.example"},
			})
			require.NoError(t, err)
			assert.Equal(t, strconv.Itoa(tc.status), got.Summary)
			assertHostOutput(t, "body", tc.output, got.Output)
		})
	}
}

func TestHTTPRequestOptions(t *testing.T) {
	const loopback = `url = "http://127.0.0.1"`
	for _, tc := range []struct {
		name, options, wantErr string
	}{
		{"missing URL", `{}`, "k.http.request: url is required"},
		{"empty URL", `{url = ""}`, "k.http.request: url is required"},
		{"typed URL", `{url = false}`, "url must be a string; got boolean"},
		{"unknown option", `{` + loopback + `, timeuot = "1s"}`, `unknown option "timeuot"`},
		{"typed option key", `{` + loopback + `, [1] = "x"}`, "option keys must be strings; got number"},
		{"bad timeout", `{` + loopback + `, timeout = "0s"}`, "timeout must be a positive duration string"},
		{"typed headers", `{` + loopback + `, headers = "x"}`, "headers must be a table; got string"},
		{"typed header key", `{` + loopback + `, headers = {[1] = "x"}}`, "headers keys must be strings; got number"},
		{"typed header value", `{` + loopback + `, headers = {Token = true}}`, `headers["Token"] must be a string; got boolean`},
		{"duplicate header", `{` + loopback + `, headers = {Token = "one", token = "two"}}`, `duplicate header "token"`},
		{"duplicate host", `{` + loopback + `, headers = {Host = "one", host = "two"}}`, `duplicate header "host"`},
		{"malformed URL", `{url = "http://user:fixture-secret@127.0.0.1/%zz"}`, "invalid method or URL"},
		{"malformed method", `{` + loopback + `, method = "fixture-secret GET"}`, "invalid method or URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: httpTestTransport(func(*http.Request) (*http.Response, error) {
				t.Error("invalid options reached the transport")
				return nil, errors.New("unexpected request")
			})}
			p := loadHostProbe(t, Options{HTTPClient: client}, `k.http.request(`+tc.options+`)`)
			_, err := hostProbe(t.Context(), t, p, nil)
			requireTemporaryHostError(t, err, tc.wantErr)
			assert.NotContains(t, err.Error(), "fixture-secret")
		})
	}
}

func TestHTTPRequestTransportError(t *testing.T) {
	client := &http.Client{Transport: httpTestTransport(func(r *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: r.Method, URL: r.URL.String(), Err: errors.New("transport-secret")}
	})}
	p := loadHostProbe(t, Options{HTTPClient: client}, `k.http.request(input.settings)`)
	_, err := hostProbe(t.Context(), t, p, map[string]string{"url": "http://user:url-secret@127.0.0.1/?token=query-secret"})
	requireTemporaryHostError(t, err, "HTTP request before response headers: transport failed")
	assert.NotContains(t, err.Error(), "secret")
}

func TestHTTPResponseBody(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, bodyError string
		status                  int
	}{
		{name: "upgrade", status: http.StatusSwitchingProtocols},
		{name: "partial body", status: http.StatusOK, prefix: "partial", bodyError: "read failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &httpTestBody{Reader: io.MultiReader(strings.NewReader(tc.prefix), iotest.ErrReader(errors.New("body-secret")))}
			client := &http.Client{Transport: httpTestTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: http.Header{"X-Test": {"received"}}, Body: body}, nil
			})}
			p := loadHostProbe(t, Options{HTTPClient: client}, `
				local r = k.http.request(input.settings)
				assert(r.headers["X-Test"] == "received")
				return {summary = tostring(r.status) .. "|" .. (r.body_error or ""), output = r.body}
			`)
			got, err := hostProbe(t.Context(), t, p, map[string]string{"url": "http://127.0.0.1"})
			require.NoError(t, err)
			assert.Equal(t, strconv.Itoa(tc.status)+"|"+tc.bodyError, got.Summary)
			assert.Equal(t, tc.prefix, got.Output)
			assert.True(t, body.closed, "response body was not closed")
			if tc.status == http.StatusSwitchingProtocols {
				assert.Zero(t, body.reads, "upgrade stream was read")
			}
		})
	}
}

func TestHTTPRequestCancellationBeforeHeaders(t *testing.T) {
	for _, tc := range []struct {
		name, timeout, wantErr string
		cancelCall             bool
	}{
		{name: "call canceled", wantErr: "context canceled", cancelCall: true},
		{name: "request timeout", timeout: "500ms", wantErr: "context deadline exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			stopped := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if tc.cancelCall {
					cancel()
				}
				<-r.Context().Done()
				close(stopped)
			}))
			defer srv.Close()
			defer srv.CloseClientConnections()
			p := loadHostProbe(t, Options{}, `k.http.request(input.settings)`)
			settings := map[string]string{"url": srv.URL}
			if tc.timeout != "" {
				settings["timeout"] = tc.timeout
			}
			_, err := hostProbe(ctx, t, p, settings)
			requireTemporaryHostError(t, err, "HTTP request before response headers: "+tc.wantErr)
			if tc.cancelCall {
				require.ErrorIs(t, err, context.Canceled)
			}
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatalf("server handler did not observe request context cancellation within 1s (probe error: %v)", err)
			}
		})
	}
}

func TestHTTPRequestTimeoutAfterHeaders(t *testing.T) {
	for _, tc := range []struct {
		name, timeout string
		clientTimeout time.Duration
	}{
		{name: "request timeout", timeout: "500ms", clientTimeout: 5 * time.Second},
		{name: "client timeout", timeout: "5s", clientTimeout: 500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			stopped := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Test", "received")
				w.WriteHeader(http.StatusAccepted)
				_, err := io.WriteString(w, "partial")
				assert.NoError(t, err)
				assert.NoError(t, http.NewResponseController(w).Flush())
				<-r.Context().Done()
				close(stopped)
			}))
			defer srv.Close()
			defer srv.CloseClientConnections()
			client := srv.Client()
			client.Timeout = tc.clientTimeout
			p := loadHostProbe(t, Options{HTTPClient: client}, `
				local r = k.http.request(input.settings)
				assert(r.status == 202 and r.headers["X-Test"] == "received")
				return {summary = r.body_error, output = r.body}
			`)
			got, err := hostProbe(ctx, t, p, map[string]string{"url": srv.URL, "timeout": tc.timeout})
			require.NoError(t, err)
			assert.Equal(t, "context deadline exceeded", got.Summary)
			assert.Equal(t, "partial", got.Output)
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatalf("server handler did not observe request context cancellation within 1s (body error: %q, body: %q)", got.Summary, got.Output)
			}
		})
	}
}

type httpTestTransport func(*http.Request) (*http.Response, error)

func (f httpTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type httpTestBody struct {
	io.Reader
	reads  int
	closed bool
}

func (b *httpTestBody) Read(p []byte) (int, error) {
	b.reads++
	return b.Reader.Read(p)
}

func (b *httpTestBody) Close() error {
	b.closed = true
	return nil
}

func loadHostProbe(t *testing.T, opts Options, body string) *Plugin {
	t.Helper()
	const path = "host.lua"
	script := `local k = require('kontora')
	return k.plugin {name = 'host', waits = {{
		mode = 'test', ports = {'pass'}, default_poll = '1s', min_poll = '1s',
		probe = function(input)` + body + `
		end,
	}}}`
	p, _, err := Load(t.Context(), scriptFS(path, script), path, opts)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, p.Close(context.Background())) })
	return p
}

func hostProbe(ctx context.Context, t *testing.T, p *Plugin, settings any) (ProbeResult, error) {
	t.Helper()
	raw, err := json.Marshal(settings)
	require.NoError(t, err)
	return p.Probe(ctx, ProbeInput{Mode: "test", Settings: raw})
}

func assertHostOutput(t *testing.T, name, want, got string) {
	t.Helper()
	if want == got {
		return
	}
	offset := 0
	for offset < min(len(want), len(got)) && want[offset] == got[offset] {
		offset++
	}
	t.Errorf("%s differs at byte offset %d (want %d bytes, got %d)", name, offset, len(want), len(got))
}

func requireTemporaryHostError(t *testing.T, err error, message string) {
	t.Helper()
	var callErr *CallError
	require.ErrorAs(t, err, &callErr)
	assert.False(t, callErr.Permanent)
	assert.ErrorContains(t, err, message)
}
