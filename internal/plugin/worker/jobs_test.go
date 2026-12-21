package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const jobScript = `
local count = 0
local request = k.http.request
return k.plugin{name='ci', api_version=2, required_features={'jobs'},
 permissions={'jobs.run','provider.http:readiness','provider.http:deploy','state.write','credential:TOKEN','exec:*','env:HOME','http:https://example.org'},
 commands={{id='deploy',label='Deploy',scope='board',run=function()
   return request{provider='deploy',method='POST',path='/deploy'}.status
 end}},
 jobs={{name='scan',step=function(i)
   count = count + 1
   assert(count == 1)
   assert(not pcall(k.credentials.get,'TOKEN'))
   assert(not pcall(k.exec,{cmd={'/bin/true'}}))
   assert(not pcall(k.state.set,'x',1))
   assert(not pcall(os.getenv,'HOME'))
   assert(not pcall(k.log.info,'private'))
   assert(not pcall(request,{url='https://example.org'}))
   assert(not pcall(request,{provider='deploy',method='POST',path='/deploy'}))
   assert(not pcall(request,{provider='deploy',method='GET',path='/unsafe'}))
   assert(not pcall(request,{provider='readiness',path='/body',body='command'}))
   if i.checkpoint then
     assert(i.checkpoint.ready and i.attempt == 2)
     return {result='Ready'}
   end
   local r = request{provider='readiness',path='/check?ref='..i.args.ref}
   assert(r.status == 200)
   return {checkpoint={ready=k.json.decode(r.body).ready},progress='Checked'}
 end}}}`

func TestWorkerJobStep(t *testing.T) {
	var reads, writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.RequestURI {
		case "GET /check?ref=main":
			reads.Add(1)
			assert.Equal(t, "Bearer synthetic-secret", r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, `{"ready":true}`)
		case "POST /deploy":
			writes.Add(1)
		default:
			t.Errorf("unexpected provider call %s %s", r.Method, r.RequestURI)
		}
	}))
	defer srv.Close()
	opts := lua.Options{Name: "release", Providers: pluginwire.ProviderPolicy{HTTP: map[string]pluginwire.HTTPProvider{
		"readiness": {Origin: srv.URL, Methods: []string{"GET"}, Credential: "TOKEN"},
		"deploy":    {Origin: srv.URL, Methods: []string{"GET", "POST"}},
	}}, Credential: func(string) (string, error) { return "synthetic-secret", nil }}
	grants := []string{"jobs.run", "provider.http:readiness", "provider.http:deploy", "state.write", "credential:TOKEN", "exec:*", "env:HOME", "http:https://example.org"}
	p, _, err := Load(t.Context(), source(jobScript), opts, grants)
	require.NoError(t, err)
	defer p.Close(t.Context())
	input := pluginwire.JobInput{Attempt: 1, Args: json.RawMessage(`{"ref":"main"}`)}
	_, err = p.Invoke(t.Context(), "job", "release/scan", input.Args)
	require.ErrorIs(t, err, errDenied)
	step, err := p.JobStep(t.Context(), "release/scan", input)
	require.NoError(t, err)
	require.Equal(t, "Checked", step.Progress)
	require.JSONEq(t, `{"ready":true}`, string(step.Checkpoint))
	input.Attempt, input.Checkpoint = 2, step.Checkpoint
	step, err = p.JobStep(t.Context(), "release/scan", input)
	require.NoError(t, err)
	require.Equal(t, pluginwire.JobStep{Result: "Ready"}, step)
	require.EqualValues(t, 1, reads.Load())
	require.Zero(t, writes.Load())
	_, err = p.Invoke(t.Context(), "command", "release/deploy", nil)
	require.NoError(t, err)
	require.EqualValues(t, 1, writes.Load())

	denied, _, err := Load(t.Context(), source(jobScript), opts, grants[1:])
	require.NoError(t, err)
	defer denied.Close(t.Context())
	_, err = denied.JobStep(t.Context(), "release/scan", input)
	require.ErrorIs(t, err, errDenied)
}

func TestJobParentRejectsHostFrames(t *testing.T) {
	var calls atomic.Int32
	p := &Plugin{life: t.Context(), allowed: map[string]bool{
		"jobs.run": true, "provider.http:readiness": true, "provider.http:unbound": true, "provider.http:mixed": true,
		"state.write": true, "tickets.read": true, "credential:TOKEN": true, "exec:*": true,
	}, opts: lua.Options{Providers: pluginwire.ProviderPolicy{HTTP: map[string]pluginwire.HTTPProvider{
		"readiness": {Origin: "https://example.org", Methods: []string{"GET", "HEAD"}},
		"mixed":     {Origin: "https://example.org", Methods: []string{"GET", "POST"}},
		"ungranted": {Origin: "https://example.org", Methods: []string{"GET"}},
	}}, ProviderHTTP: func(context.Context, pluginwire.ProviderHTTPRequest) (lua.HTTPResult, error) {
		calls.Add(1)
		return lua.HTTPResult{Status: 200}, nil
	}}}
	for _, op := range []string{"provider.exec", "state", "http", "env", "credential", "exec", "events.emit", "log", "tickets.get", "unknown"} {
		err := p.serve(t.Context(), request{Method: "job"}, message{Op: op}, io.Discard)
		require.ErrorIs(t, err, errDenied, op)
	}
	serve := func(data string) error {
		t.Helper()
		var reply bytes.Buffer
		err := p.serve(t.Context(), request{Method: "job"}, message{Op: "provider.http", Data: json.RawMessage(data)}, &reply)
		require.NoError(t, err)
		var m message
		require.NoError(t, receive(&reply, maxHostReply, &m))
		return m.result(nil)
	}
	for _, data := range []string{
		`{"provider":"unbound","method":"GET","path":"/"}`,
		`{"provider":"ungranted","method":"GET","path":"/"}`,
		`{"provider":"mixed","method":"POST","path":"/"}`,
		`{"provider":"mixed","method":"GET","path":"/"}`,
		`{"provider":"readiness","method":"GET","path":"/","body":"YWJj"}`,
		`{"provider":"readiness","method":"GET","path":"/","headers":{"X-HTTP-Method-Override":"DELETE"}}`,
	} {
		require.ErrorContains(t, serve(data), "permission denied", data)
	}
	require.Zero(t, calls.Load())
	require.NoError(t, serve(`{"provider":"readiness","method":"HEAD","path":"/"}`))
	p.opts.FixtureClock = &lua.FixtureClock{}
	require.NoError(t, serve(`{"provider":"unbound","method":"GET","path":"/"}`))
	require.ErrorContains(t, serve(`{"provider":"unbound","method":"POST","path":"/"}`), "permission denied")
	require.EqualValues(t, 2, calls.Load())
}

func TestWorkerJobRevocation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	stopped := make(chan struct{})
	opts := lua.Options{Providers: pluginwire.ProviderPolicy{HTTP: map[string]pluginwire.HTTPProvider{
		"readiness": {Origin: "https://example.org", Methods: []string{"GET"}},
	}}, ProviderHTTP: func(ctx context.Context, _ pluginwire.ProviderHTTPRequest) (lua.HTTPResult, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return lua.HTTPResult{}, ctx.Err()
	}}
	p, _, err := Load(ctx, source(jobScript), opts, []string{"jobs.run", "provider.http:readiness"})
	require.NoError(t, err)
	defer p.Close(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := p.JobStep(ctx, "scan", pluginwire.JobInput{Attempt: 1, Args: json.RawMessage(`{"ref":"main"}`)})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("job exited before provider call: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	p.Revoke()
	require.NoError(t, p.Close(ctx))
	require.ErrorIs(t, <-done, context.Canceled)
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("provider was not canceled")
	}
}
