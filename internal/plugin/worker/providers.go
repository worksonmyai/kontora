package worker

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type providerHTTPRequest struct {
	pluginwire.ProviderHTTPRequest
	Deadline time.Time `json:"deadline"`
}

type providerExecRequest struct {
	pluginwire.ProviderExecRequest
	Deadline time.Time `json:"deadline"`
}

func (b bridge) providerHTTP(ctx context.Context, req pluginwire.ProviderHTTPRequest) (lua.HTTPResult, error) {
	deadline, _ := ctx.Deadline()
	var result lua.HTTPResult
	err := b("provider.http", providerHTTPRequest{req, deadline}, &result)
	return result, err
}

func (b bridge) providerExec(ctx context.Context, req pluginwire.ProviderExecRequest) (lua.ExecResult, error) {
	deadline, _ := ctx.Deadline()
	var result lua.ExecResult
	err := b("provider.exec", providerExecRequest{req, deadline}, &result)
	return result, err
}

func providerExec(ctx context.Context, opts lua.Options, allowed map[string]bool, input []byte) (lua.ExecResult, error) {
	var r providerExecRequest
	if jsonv2.Unmarshal(input, &r, jsonv2.RejectUnknownMembers(true)) != nil || !allowed["provider.exec:"+r.Profile] || r.Args == nil {
		return lua.ExecResult{}, errDenied
	}
	profile, bound := opts.Providers.Exec[r.Profile]
	if bound && !profile.Allows(r.Args) {
		return lua.ExecResult{}, errDenied
	}
	if !r.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, r.Deadline)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return lua.ExecResult{}, err
	}
	if opts.ProviderExec != nil {
		return opts.ProviderExec(ctx, r.ProviderExecRequest)
	}
	if !bound || !filepath.IsAbs(profile.Binary) {
		return lua.ExecResult{}, errDenied
	}
	// Execute starts with an empty environment. Only the operator can add variables.
	return opts.Execute(ctx, lua.ExecRequest{Args: append([]string{profile.Binary}, r.Args...), Env: profile.Env})
}

// A proxy from the daemon environment could receive the provider's bearer token.
var providerTransport = func() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return transport
}()

func providerHTTP(ctx context.Context, opts lua.Options, allowed map[string]bool, input []byte, job bool) (lua.HTTPResult, error) {
	var r providerHTTPRequest
	if jsonv2.Unmarshal(input, &r, jsonv2.RejectUnknownMembers(true)) != nil || !allowed["provider.http:"+r.Provider] || !validProviderPath(r.Path) {
		return lua.HTTPResult{}, errDenied
	}
	binding, bound := opts.Providers.HTTP[r.Provider]
	if r.Method == "" || bound && !slices.Contains(binding.Methods, r.Method) {
		return lua.HTTPResult{}, errDenied
	}
	if job {
		// The operator binds a dedicated GET/HEAD-only provider. Don't
		// inherit a mixed read/write binding even for a GET. Offline fixtures
		// bind a transcript instead of a network origin.
		if len(r.Body) != 0 || !jobReadMethod(r.Method) {
			return lua.HTTPResult{}, errDenied
		}
		if bound {
			if !pluginwire.ValidPermission("http:"+binding.Origin) || slices.ContainsFunc(binding.Methods, func(m string) bool { return !jobReadMethod(m) }) {
				return lua.HTTPResult{}, errDenied
			}
		} else if opts.FixtureClock == nil || opts.ProviderHTTP == nil {
			return lua.HTTPResult{}, errDenied
		}
	}
	headers := providerHeaders(r.Headers)
	if headers == nil {
		return lua.HTTPResult{}, errDenied
	}
	if !r.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, r.Deadline)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return lua.HTTPResult{}, err
	}
	var result lua.HTTPResult
	var err error
	if opts.ProviderHTTP != nil {
		result, err = opts.ProviderHTTP(ctx, r.ProviderHTTPRequest)
	} else if bound {
		result, err = requestProvider(ctx, opts, binding, r.ProviderHTTPRequest, headers)
	} else {
		return lua.HTTPResult{}, errDenied
	}
	if err != nil {
		return lua.HTTPResult{}, err
	}
	if result.Status < 200 || result.Status >= 300 && result.Status < 400 && result.Status != http.StatusNotModified {
		return lua.HTTPResult{}, errDenied
	}
	return result, nil
}

func jobReadMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// Proxies and servers can use other headers to override routing, methods or authentication.
func providerHeaders(input map[string]string) http.Header {
	headers := make(http.Header, len(input))
	for key, value := range input {
		name := http.CanonicalHeaderKey(key)
		switch name {
		case "Accept", "Content-Type", "User-Agent", "Idempotency-Key", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since":
		default:
			return nil
		}
		if headers[name] != nil || strings.ContainsFunc(value, unicode.IsControl) {
			return nil
		}
		headers.Set(name, value)
	}
	return headers
}

func validProviderPath(path string) bool {
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "# \\") {
		return false
	}
	u, err := url.ParseRequestURI(path)
	if err != nil || strings.HasPrefix(u.Path, "//") || strings.ContainsRune(u.Path, '\\') || strings.ContainsFunc(u.Path, unicode.IsControl) {
		return false
	}
	for part := range strings.SplitSeq(u.Path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func requestProvider(ctx context.Context, opts lua.Options, binding pluginwire.HTTPProvider, r pluginwire.ProviderHTTPRequest, headers http.Header) (lua.HTTPResult, error) {
	var transport http.RoundTripper = providerTransport
	if client := opts.HTTPClient; client != nil {
		if client.Transport != nil {
			transport = client.Transport
		}
		if client.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, client.Timeout)
			defer cancel()
		}
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, binding.Origin+r.Path, bytes.NewReader(r.Body))
	if err != nil || !pluginwire.ValidPermission("http:"+binding.Origin) || req.URL.Scheme+"://"+req.URL.Host != binding.Origin {
		return lua.HTTPResult{}, errDenied
	}
	req.Header = headers
	var token string
	if binding.Credential != "" {
		if opts.Credential == nil {
			return lua.HTTPResult{}, errDenied
		}
		token, err = opts.Credential(binding.Credential)
		if err != nil || token == "" || strings.ContainsFunc(token, unicode.IsControl) || strings.ContainsFunc(token, unicode.IsSpace) {
			return lua.HTTPResult{}, errors.New("provider credential unavailable")
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	// RoundTrip skips redirects and the client cookie jar. Never send transport diagnostics to the child.
	result, err := lua.HTTPRoundTrip(transport, req)
	if err != nil {
		if ctx.Err() != nil {
			return lua.HTTPResult{}, ctx.Err()
		}
		return lua.HTTPResult{}, errors.New("provider HTTP transport failed")
	}
	if token != "" {
		if echoesCredential(result.Body, token) {
			return lua.HTTPResult{}, errDenied
		}
		for key, values := range result.Headers {
			if strings.Contains(key, token) || slices.ContainsFunc(values, func(value string) bool { return echoesCredential([]byte(value), token) }) {
				return lua.HTTPResult{}, errDenied
			}
		}
	}
	return result, nil
}

func echoesCredential(data []byte, credential string) bool {
	if bytes.Contains(data, []byte(credential)) {
		return true
	}
	if bytes.IndexByte(data, '\\') < 0 {
		return false
	}
	// JSON escapes can hide a credential in either a key or a value. Scan
	// tokens rather than a map so repeated keys cannot discard an echo.
	dec := jsontext.NewDecoder(bytes.NewBuffer(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	for {
		token, err := dec.ReadToken()
		if err != nil {
			return false // EOF or non-JSON response
		}
		if token.Kind() == '"' && strings.Contains(token.String(), credential) {
			return true
		}
	}
}
