package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestWorkerProviderHTTP(t *testing.T) {
	pkg := source(`return k.plugin{name='ci',api_version=2,permissions={'provider.http:ci'},
 commands={{id='check',label='Check',scope='board',run=function(input)
   assert(not pcall(k.credentials.get,'TOKEN'))
   assert(not pcall(k.http.request,{provider='ci',path='/submit',url='https://invalid.example'}))
   local r = k.http.request{provider='ci',path=input.path,method='POST',body=string.char(0,128,255),headers={['content-type']='application/octet-stream'}}
   return {status=r.status,body=r.body,receipt=r.headers['X-Receipt']}
 end}}}`)
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			token := name + "-synthetic-secret"
			escaped := strings.Replace(token, "-", `\u002d`, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				assert.Equal(t, "POST", r.Method)
				assert.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
				assert.Equal(t, "application/octet-stream", r.Header.Get("Content-Type"))
				data, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Equal(t, []byte{0, 128, 255}, data)
				switch r.RequestURI {
				case "/submit?ref=main":
					w.Header().Set("X-Receipt", name)
					w.WriteHeader(http.StatusAccepted)
					_, _ = io.WriteString(w, `{"status":"accepted\u0021"}`)
				case "/redirect":
					http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
				case "/echo":
					_, _ = io.WriteString(w, r.Header.Get("Authorization"))
				case "/echo-json":
					_, _ = io.WriteString(w, `{"headers":{"Authorization":["Bearer `+escaped+`"]}}`)
				case "/echo-duplicate":
					_, _ = io.WriteString(w, `{"auth":null,"auth":"`+escaped+`","auth":null}`)
				case "/echo-key":
					_, _ = io.WriteString(w, `{"`+escaped+`":true}`)
				case "/echo-header":
					w.Header().Set("X-Receipt", `{"auth":"`+escaped+`"}`)
				default:
					t.Errorf("unexpected provider request: %s", r.RequestURI)
				}
			}))
			defer srv.Close()
			opts := lua.Options{
				Providers: pluginwire.ProviderPolicy{HTTP: map[string]pluginwire.HTTPProvider{
					"ci": {Origin: srv.URL, Methods: []string{"POST"}, Credential: "TOKEN"},
				}},
				Credential: func(key string) (string, error) {
					assert.Equal(t, "TOKEN", key)
					return token, nil
				},
			}
			p, _, err := Load(t.Context(), pkg, opts, []string{"provider.http:ci"})
			require.NoError(t, err)
			defer p.Close(t.Context())
			out, err := p.Invoke(t.Context(), "command", "check", json.RawMessage(`{"path":"/submit?ref=main"}`))
			require.NoError(t, err)
			require.JSONEq(t, `{"status":202,"body":"{\"status\":\"accepted\\u0021\"}","receipt":"`+name+`"}`, string(out))
			denied := []string{"redirect", "echo", "echo-json", "echo-duplicate", "echo-key", "echo-header"}
			for _, path := range denied {
				_, err := p.Invoke(t.Context(), "command", "check", json.RawMessage(`{"path":"/`+path+`"}`))
				require.ErrorContains(t, err, "permission denied", path)
				require.NotContains(t, err.Error(), token, path)
				require.NotContains(t, err.Error(), escaped, path)
			}
			require.Equal(t, 1+len(denied), int(calls.Load()))
		})
	}
}

func TestWorkerProviderExec(t *testing.T) {
	t.Setenv("SYNTHETIC_SECRET", "not inherited")
	binary := filepath.Join(t.TempDir(), "checks")
	require.NoError(t, os.WriteFile(binary, []byte(`#!/bin/sh
printf '%s|%s|%s|%s|%s' "$1" "$2" "$3" "$FIXED" "$SYNTHETIC_SECRET"
printf 'check failed' >&2
exit 7
`), 0o700))
	pkg := source(`return k.plugin{name='ci',api_version=2,permissions={'provider.exec:checks'},
 commands={{id='check',label='Check',scope='board',run=function(input)
   local args={'inspect','owner/repo',input.sha}
   for _,options in ipairs({{cmd={'/bin/echo'}},{dir='/'},{stdin='data'},{env={FIXED='override'}},{stdout_tail=5}}) do
     options.profile='checks'; options.args=args
     assert(not pcall(k.exec,options))
   end
   return k.exec{profile='checks',args=args}
 end}}}`)
	opts := lua.Options{Providers: pluginwire.ProviderPolicy{Exec: map[string]pluginwire.ExecProfile{
		"checks": {Binary: binary, Args: [][]string{{"inspect", "{repo}", "{sha}"}}, Env: map[string]string{"FIXED": "policy"}},
	}}}
	p, _, err := Load(t.Context(), pkg, opts, []string{"provider.exec:checks"})
	require.NoError(t, err)
	defer p.Close(t.Context())
	for _, n := range []int{40, 64} {
		sha := strings.Repeat("a", n)
		out, err := p.Invoke(t.Context(), "command", "check", json.RawMessage(`{"sha":"`+sha+`"}`))
		require.NoError(t, err)
		require.JSONEq(t, `{"code":7,"stdout":"inspect|owner/repo|`+sha+`|policy|","stderr":"check failed"}`, string(out))
	}
}

func TestParentProviderPolicy(t *testing.T) {
	allowed := map[string]bool{"provider.http:ci": true, "provider.exec:checks": true, "exec:*": true}
	opts := lua.Options{
		Providers: pluginwire.ProviderPolicy{
			HTTP: map[string]pluginwire.HTTPProvider{"ci": {Methods: []string{"GET"}}},
			Exec: map[string]pluginwire.ExecProfile{"checks": {Args: [][]string{{"inspect", "{repo}"}}}},
		},
		ProviderHTTP: func(context.Context, pluginwire.ProviderHTTPRequest) (lua.HTTPResult, error) {
			t.Fatal("denied HTTP request reached provider")
			return lua.HTTPResult{}, nil
		},
		ProviderExec: func(context.Context, pluginwire.ProviderExecRequest) (lua.ExecResult, error) {
			t.Fatal("denied command reached provider")
			return lua.ExecResult{}, nil
		},
	}
	for _, tc := range []struct{ op, input string }{
		{"provider.http", `{"provider":"other","method":"GET","path":"/"}`},
		{"provider.http", `{"provider":"ci","method":"POST","path":"/"}`},
		{"provider.http", `{"provider":"ci","method":"GET","path":"/","url":"https://invalid.example"}`},
		{"provider.http", `{"provider":"ci","method":"GET","path":"/","headers":{"Accept":"a","accept":"b"}}`},
		{"provider.http", `{"provider":"ci","method":"GET","path":"/","headers":{"Accept":"a\r\nb"}}`},
		{"provider.exec", `{"profile":"other","args":[]}`},
		{"provider.exec", `{"profile":"checks","args":["inspect","--flag/repo"]}`},
		{"provider.exec", `{"profile":"checks","args":["inspect","owner/repo","extra"]}`},
		{"provider.exec", `{"profile":"checks","args":["inspect","owner/repo"],"env":{"A":"B"}}`},
	} {
		_, err := parentCall(t.Context(), opts, allowed, tc.op, json.RawMessage(tc.input))
		require.ErrorIs(t, err, errDenied, tc.input)
	}
	deny := func(path string, headers map[string]string) {
		t.Helper()
		input, err := json.Marshal(pluginwire.ProviderHTTPRequest{Provider: "ci", Method: "GET", Path: path, Headers: headers})
		require.NoError(t, err)
		_, err = parentCall(t.Context(), opts, allowed, "provider.http", input)
		require.ErrorIs(t, err, errDenied, "%s %v", path, headers)
	}
	for _, path := range []string{"", "relative", "https://invalid.example", "//invalid.example", "/%2Finvalid.example", `/\host`, "/%5Chost", "/%2E%2E/admin", "/#fragment", "/%0d%0a"} {
		deny(path, nil)
	}
	for _, header := range []string{"hOsT", "authorization", "Proxy-Authorization", "Cookie", "X-Forwarded-Host", "X-HTTP-Method-Override", "Connection", "Upgrade", "Content-Length"} {
		deny("/", map[string]string{header: "override"})
	}
}

func TestWorkerProviderRefusal(t *testing.T) {
	pkg := source(`return k.plugin{name='ci',api_version=2,permissions={'provider.http:ci','provider.exec:checks'},
 commands={{id='check',label='Check',scope='board',refusals={missing='Missing'},run=function(input)
   if input.exec then
     k.exec{profile='checks',args={},timeout='5s'}
   else
     k.http.request{provider='ci',path='/checks',timeout='5s'}
   end
   return k.refuse('missing')
 end}},
 views={{id='badge',kind='card_badge',label='Badge',render=function()
   assert(not pcall(k.exec,{profile='checks',args={}}))
   assert(not pcall(k.http.request,{provider='ci',path='/checks'}))
   return {hidden=true}
 end}}}`)
	var calls int
	called := func(ctx context.Context) {
		calls++
		deadline, ok := ctx.Deadline()
		assert.True(t, ok && time.Until(deadline) <= 5*time.Second)
	}
	opts := lua.Options{
		ProviderHTTP: func(ctx context.Context, req pluginwire.ProviderHTTPRequest) (lua.HTTPResult, error) {
			called(ctx)
			assert.Equal(t, "GET", req.Method)
			return lua.HTTPResult{Status: 200}, nil
		},
		ProviderExec: func(ctx context.Context, _ pluginwire.ProviderExecRequest) (lua.ExecResult, error) {
			called(ctx)
			return lua.ExecResult{}, nil
		},
	}
	for _, grants := range [][]string{nil, {"provider.http:ci", "provider.exec:checks"}} {
		p, _, err := Load(t.Context(), pkg, opts, grants)
		require.NoError(t, err)
		for _, input := range []string{`{}`, `{"exec":true}`} {
			entries := 0
			ctx := lua.WithCallbackAttempt(t.Context(), func() { entries++ })
			_, err := p.Invoke(ctx, "command", "check", json.RawMessage(input))
			require.Equal(t, 1, entries)
			if grants == nil {
				require.ErrorContains(t, err, "permission denied")
			} else {
				require.ErrorContains(t, err, "uncertain")
			}
		}
		_, err = p.Invoke(t.Context(), "view", "badge", nil)
		require.NoError(t, err)
		require.NoError(t, p.Close(t.Context()))
	}
	require.Equal(t, 2, calls)
}

func TestProviderCredentialFailure(t *testing.T) {
	opts := lua.Options{
		Providers: pluginwire.ProviderPolicy{HTTP: map[string]pluginwire.HTTPProvider{
			"ci": {Origin: "http://127.0.0.1", Methods: []string{"GET"}, Credential: "TOKEN"},
		}},
		Credential: func(string) (string, error) { return "", errors.New("synthetic-secret") },
	}
	_, err := parentCall(t.Context(), opts, map[string]bool{"provider.http:ci": true}, "provider.http", json.RawMessage(`{"provider":"ci","path":"/","method":"GET"}`))
	require.EqualError(t, err, "provider credential unavailable")
}
