package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestWorkerHTTPAcceptedWithPartialBody(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Length", "100")
		w.Header().Set("X-Receipt", "accepted")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("partial"))
	}))
	defer srv.Close()
	pkg := source(fmt.Sprintf(`return k.plugin{name='ci',api_version=2,permissions={'http:%s'},
 commands={{id='post',label='Post',scope='board',run=function()
   local r = k.http.request{method='POST',url='%s'}
   return {status=r.status,receipt=r.headers['X-Receipt'],body=r.body,body_error=r.body_error}
 end}}}`, srv.URL, srv.URL))
	p, _, err := Load(t.Context(), pkg, lua.Options{}, []string{"http:" + srv.URL})
	require.NoError(t, err)
	defer p.Close(t.Context())
	ctx, finish := observeWorker(t)
	result, err := p.Invoke(ctx, "command", "post", json.RawMessage(`{}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"status":202,"receipt":"accepted","body":"partial","body_error":"read failed"}`, string(result))
	require.Equal(t, int32(1), requests.Load())
	trace := finish()
	require.Len(t, trace.Host, 1)
	require.Equal(t, http.StatusAccepted, trace.Host[0].HTTPStatus)
	require.Equal(t, pluginwire.Error, trace.Host[0].Status)
}

func TestWorkerHTTPUpgradeDenied(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "example")
		w.WriteHeader(http.StatusSwitchingProtocols)
	}))
	defer srv.Close()
	pkg := source(fmt.Sprintf(`return k.plugin{name='ci',api_version=2,permissions={'http:%s'},
 commands={{id='upgrade',label='Upgrade',scope='board',run=function()
   return k.http.request{url='%s'}
 end}}}`, srv.URL, srv.URL))
	p, _, err := Load(t.Context(), pkg, lua.Options{}, []string{"http:" + srv.URL})
	require.NoError(t, err)
	defer p.Close(t.Context())
	ctx, finish := observeWorker(t)
	_, err = p.Invoke(ctx, "command", "upgrade", nil)
	require.ErrorContains(t, err, "HTTP request before response headers")
	trace := finish()
	require.Len(t, trace.Host, 1)
	require.Equal(t, pluginwire.Denied, trace.Host[0].Status)
	require.Equal(t, http.StatusSwitchingProtocols, trace.Host[0].HTTPStatus)
}

type canceledResourceHost struct{ pluginwire.Host }

func (canceledResourceHost) GetTicket(ctx context.Context, _ string) (json.RawMessage, error) {
	<-ctx.Done()
	return nil, &pluginwire.ResourceError{Code: "cancelled", Message: ctx.Err().Error()}
}

func TestWorkerResourceCancellation(t *testing.T) {
	for _, want := range []pluginwire.Reason{pluginwire.Timeout, pluginwire.Canceled} {
		t.Run(string(want), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, finish := observeWorker(t)
				p := Plugin{life: ctx, allowed: map[string]bool{"tickets.read": true}}
				p.SetHost(canceledResourceHost{})
				ctx, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				if want == pluginwire.Canceled {
					time.AfterFunc(time.Millisecond, cancel)
				}
				require.NoError(t, p.serve(ctx, request{Method: "action"}, message{Op: "tickets.get", Data: []byte(`"ticket"`)}, io.Discard))
				trace := finish()
				require.Len(t, trace.Host, 1)
				require.Equal(t, want, trace.Host[0].Status)
			})
		})
	}
}

func TestWorkerHostTracePrivacy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Private", "SECRET_RESPONSE_HEADER")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "SECRET_RESPONSE")
	}))
	defer srv.Close()
	pkg := source(fmt.Sprintf(`return k.plugin{name='ci',api_version=2,
 permissions={'env:SECRET_ENV','credential:SECRET_TOKEN','state.write','http:%s','exec:/SECRET_PROGRAM'},
 commands={{id='check',label='Check',scope='board',run=function(input)
   local env=os.getenv('SECRET_ENV')
   local token=k.credentials.get('SECRET_TOKEN')
   k.state.set('SECRET_STATE',env)
   local r=k.http.request{method='POST',url='%s/SECRET_PATH',headers={Authorization=token},body=input.body}
   assert(r.status==503)
   assert(not pcall(k.exec,{cmd={'/SECRET_PROGRAM','SECRET_ARG'}}))
   assert(not pcall(k.tickets.get,'SECRET_TICKET'))
   k.log.info('SECRET_LOG',{value=r.body})
   error('SECRET_ERROR')
 end}}}`, srv.URL, srv.URL))
	opts := lua.Options{
		StateDir:  t.TempDir(),
		LookupEnv: func(string) string { return "SECRET_VALUE" },
		Exec: func(context.Context, lua.ExecRequest) (lua.ExecResult, error) {
			return lua.ExecResult{}, fmt.Errorf("SECRET_EXEC: %w", context.DeadlineExceeded)
		},
	}
	p, _, err := Load(t.Context(), pkg, opts, []string{"env:SECRET_ENV", "credential:SECRET_TOKEN", "state.write", "http:" + srv.URL, "exec:/SECRET_PROGRAM"})
	require.NoError(t, err)
	defer p.Close(t.Context())
	p.Attach(slog.New(slog.DiscardHandler), nil)
	ctx, finish := observeWorker(t)
	_, err = p.Invoke(ctx, "command", "check", json.RawMessage(`{"body":"SECRET_BODY"}`))
	require.ErrorContains(t, err, "SECRET_ERROR")
	trace := finish()
	data, err := json.Marshal(trace)
	require.NoError(t, err)
	require.NotContains(t, string(data), "SECRET_")
	require.NotContains(t, string(data), srv.URL)
	for _, phase := range []string{"worker_queue", "startup", "handler_entry", "handler", "host"} {
		require.Contains(t, trace.PhasesMS, phase)
	}
	var total float64
	for i, op := range trace.Host {
		total += op.DurationMS
		trace.Host[i].DurationMS = 0
	}
	require.Positive(t, total)
	require.Equal(t, trace.PhasesMS["host"], total)
	require.LessOrEqual(t, total, trace.PhasesMS["handler"])
	require.Equal(t, []pluginwire.HostOperation{
		{Operation: "env", Status: pluginwire.OK},
		{Operation: "credential", Status: pluginwire.OK},
		{Operation: "state", Status: pluginwire.OK},
		{Operation: "http", Status: pluginwire.OK, HTTPStatus: http.StatusServiceUnavailable},
		{Operation: "exec", Status: pluginwire.Timeout},
		{Operation: "tickets.get", Status: pluginwire.Denied},
		{Operation: "log", Status: pluginwire.OK},
	}, trace.Host)
}

func TestWorkerUnknownHostOperation(t *testing.T) {
	ctx, finish := observeWorker(t)
	p := Plugin{life: ctx}
	require.NoError(t, p.serve(ctx, request{}, message{Op: "SECRET_OPERATION"}, io.Discard))
	trace := finish()
	require.Len(t, trace.Host, 1)
	require.Equal(t, "other", trace.Host[0].Operation)
	require.Equal(t, pluginwire.Denied, trace.Host[0].Status)
}

func TestHostPermissionIntersection(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, "/never", http.StatusFound)
	}))
	defer srv.Close()
	pkg := source(fmt.Sprintf(`
local function fetch()
  local token=k.credentials.get('TOKEN')
  local res=k.http.request{url='%s',headers={Authorization=token}}
  k.state.set('status',res.status)
  return {status=k.state.get('status')}
end
return k.plugin{name='ci',api_version=2,
 permissions={'credential:TOKEN','http:%s','state.read','state.write'},
 commands={{id='fetch',label='Fetch',scope='board',run=fetch}},
 views={{id='badge',kind='card_badge',label='Badge',render=fetch}}}`, srv.URL, srv.URL))
	for _, tc := range []struct {
		name, kind, id string
		grants         []string
		wantRequests   int32
	}{
		{"wrong origin", "command", "fetch", []string{"credential:TOKEN", "http:https://example.org"}, 0},
		{"missing credential", "command", "fetch", []string{"http:" + srv.URL}, 0},
		{"view", "view", "badge", []string{"credential:TOKEN", "http:" + srv.URL, "state.read", "state.write"}, 0},
		{"granted", "command", "fetch", []string{"credential:TOKEN", "http:" + srv.URL, "state.read", "state.write"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests.Store(0)
			p, _, err := Load(t.Context(), pkg, lua.Options{StateDir: t.TempDir(), LookupEnv: func(string) string { return "fixture" }}, tc.grants)
			require.NoError(t, err)
			defer p.Close(t.Context())
			ctx, finish := observeWorker(t)
			result, err := p.Invoke(ctx, tc.kind, tc.id, json.RawMessage(`{}`))
			trace := finish()
			if tc.wantRequests == 0 {
				require.Error(t, err)
				require.NotEmpty(t, trace.Host)
				require.Equal(t, pluginwire.Denied, trace.Host[len(trace.Host)-1].Status)
			} else {
				require.NoError(t, err)
				require.JSONEq(t, `{"status":302}`, string(result))
			}
			require.Equal(t, tc.wantRequests, requests.Load())
		})
	}
}
