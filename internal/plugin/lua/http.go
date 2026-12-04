package lua

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	glua "github.com/yuin/gopher-lua"
)

const maxHTTPBody = 4 << 20

func (v *vm) httpModule(client *http.Client) *glua.LTable {
	if client == nil {
		client = http.DefaultClient
	}
	transport, timeout, jar := client.Transport, client.Timeout, client.Jar
	if transport == nil {
		transport = http.DefaultTransport
	}
	mod := v.L.NewTable()
	mod.RawSetString("request", v.callOnly("k.http.request", func(L *glua.LState) int {
		options := checkHostOptions(L, "url", "method", "headers", "body", "timeout")
		url := hostOption[glua.LString](L, options, "url")
		if url == "" {
			L.RaiseError("k.http.request: url is required")
		}
		method := hostOption[glua.LString](L, options, "method")
		body := hostOption[glua.LString](L, options, "body")
		headers := hostStringMap(L, options, "headers")
		ctx, cancel := hostTimeout(L, options, 30*time.Second)
		defer cancel()
		if timeout > 0 {
			var cancelClient context.CancelFunc
			ctx, cancelClient = context.WithTimeout(ctx, timeout)
			defer cancelClient()
		}

		req, err := http.NewRequestWithContext(ctx, string(method), string(url), strings.NewReader(string(body)))
		if err != nil {
			L.RaiseError("HTTP request: invalid method or URL")
		}
		seen := make(map[string]bool, len(headers))
		for key, value := range headers {
			name := strings.ToLower(key)
			if seen[name] {
				L.RaiseError("duplicate header %q", name)
			}
			seen[name] = true
			if name == "host" {
				req.Host = value
			} else {
				req.Header.Set(key, value)
			}
		}
		// RoundTrip does not apply the client's URL credentials or cookies.
		if user := req.URL.User; user != nil && req.Header.Get("Authorization") == "" {
			password, _ := user.Password()
			req.SetBasicAuth(user.Username(), password)
		}
		cookieURL := *req.URL
		if jar != nil {
			if req.Host != "" {
				cookieURL.Host = req.Host
			}
			for _, cookie := range jar.Cookies(&cookieURL) {
				req.AddCookie(cookie)
			}
		}

		// Client.Do parses Location even when redirects are disabled.
		resp, err := transport.RoundTrip(req)
		if err != nil || resp == nil {
			L.RaiseError("HTTP request before response headers: %s", httpErrorReason(ctx, err, "transport failed"))
		}
		if jar != nil {
			if cookies := resp.Cookies(); len(cookies) > 0 {
				jar.SetCookies(&cookieURL, cookies)
			}
		}

		result := L.CreateTable(0, 4)
		var data []byte
		if resp.Body != nil {
			defer resp.Body.Close()
			// A 101 body is the upgraded stream, not an HTTP response body.
			if resp.StatusCode != http.StatusSwitchingProtocols {
				var readErr error
				data, readErr = io.ReadAll(io.LimitReader(resp.Body, maxHTTPBody))
				if readErr != nil {
					result.RawSetString("body_error", glua.LString(httpErrorReason(ctx, readErr, "read failed")))
				}
			}
		}
		result.RawSetString("status", glua.LNumber(resp.StatusCode))
		result.RawSetString("headers", httpResponseHeaders(L, resp.Header))
		result.RawSetString("body", glua.LString(data))
		L.Push(result)
		return 1
	}))
	return mod
}

func httpResponseHeaders(state *glua.LState, headers http.Header) *glua.LTable {
	result := state.CreateTable(0, len(headers))
	var cookies *glua.LTable
	for key, values := range headers {
		key = http.CanonicalHeaderKey(key)
		if key == "Set-Cookie" {
			if cookies == nil {
				cookies = state.CreateTable(len(values), 0)
				result.RawSetString(key, cookies)
			}
			for _, value := range values {
				cookies.Append(glua.LString(value))
			}
		} else {
			result.RawSetString(key, glua.LString(strings.Join(values, ", ")))
		}
	}
	return result
}

func httpErrorReason(ctx context.Context, err error, fallback string) string {
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "context canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline exceeded"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return "network timeout"
	}
	return fallback
}
