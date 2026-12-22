// Package httpsend sends HTTP requests and reports whether a failed one may
// have reached the server.
package httpsend

import (
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
)

// Do sends req. When it returns an error, sent is false only if no attempt got
// a connection. Once a connection exists, neither a failed write nor a failed
// redirect proves that the server did not start work.
func Do(client *http.Client, req *http.Request) (resp *http.Response, sent bool, err error) {
	var connected atomic.Bool
	ctx := httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	resp, err = client.Do(req.WithContext(ctx)) //nolint:bodyclose // The caller owns the returned response body.
	return resp, err == nil || connected.Load() || !reportsConnections(client.Transport), err
}

// A custom transport may ignore the trace. It can opt in with Unwrap if it only
// wraps the standard transport.
func reportsConnections(transport http.RoundTripper) bool {
	for {
		switch t := transport.(type) {
		case nil, *http.Transport:
			return true
		case interface{ Unwrap() http.RoundTripper }:
			transport = t.Unwrap()
		default:
			return false
		}
	}
}
