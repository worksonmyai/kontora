package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"golang.org/x/sys/unix"
)

func source(script string) packagefs.Snapshot {
	return packagefs.Snapshot{Files: map[string][]byte{"plugin.lua": []byte(`local k = require('kontora')
` + script)}}
}

func TestWorkerFrozenPackage(t *testing.T) {
	s := source(`
local version = require('version')
local count = 0
return k.plugin{name='example', api_version=2,
  commands={{id='run', label='Run', scope='board', run=function(input)
    k.log.info('counting', {number=input.number})
    count=count+1
    return {answer=input.number + count, version=version}
  end}},
  doctor=function() return {{level='ok',name='check',detail=version}} end,
  on={ticket_created=function(e) assert(e.ticket_id=='abc') end},
  channels={{type='chat',deliver=function(c,e) assert(c.name=='bot' and e.text=='hello') end}}
}`)
	s.Files["lib/version.lua"] = []byte(`return 'original'`)
	s.Digest[0] = 9
	p, desc, err := Load(t.Context(), s, lua.Options{}, nil)
	require.NoError(t, err)
	require.Equal(t, 2, desc.APIVersion)
	require.Equal(t, s.Digest, p.ContentHash())
	s.Files["lib/version.lua"][0] = '!'
	delete(s.Files, "plugin.lua")
	var logs bytes.Buffer
	p.Attach(slog.New(slog.NewTextHandler(&logs, nil)), nil)
	for range 2 {
		out, err := p.Invoke(t.Context(), "command", "example/run", json.RawMessage(`{"number":2}`))
		require.NoError(t, err)
		require.JSONEq(t, `{"answer":3,"version":"original"}`, string(out))
	}
	require.Contains(t, logs.String(), "msg=counting number=2")
	rows, err := p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.Equal(t, "original", rows[0].Detail)
	require.NoError(t, p.HandleEvent(t.Context(), event.Event{Kind: event.TicketCreated, TicketID: "abc"}, pluginwire.PluginContext{}))
	require.NoError(t, p.Deliver(t.Context(), pluginwire.Channel{Type: "chat", Name: "bot"}, pluginwire.Event{Text: "hello"}))
	require.NoError(t, p.Close(t.Context()))
	_, err = p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.ErrorIs(t, err, context.Canceled)
}

type scopedHost struct{ pluginwire.Host }

func (scopedHost) GetTicket(ctx context.Context, _ string) (json.RawMessage, error) {
	return json.Marshal(pluginwire.ScopeFrom(ctx).Ticket)
}

func TestWorkerGrantsAndScope(t *testing.T) {
	t.Setenv("WORKER_SECRET", "not granted")
	s := source(`
assert(not pcall(os.getenv,'APPROVED'))
return k.plugin{name='example', api_version=2, permissions={'env:APPROVED','env:WORKER_SECRET','tickets.read'},
 actions={{name='act',ports={'done'},run=function()
   assert(os.getenv('WORKER_SECRET') == nil and os.getenv('UNDECLARED') == nil)
   return {port='done',summary=k.tickets.get('other'),output=os.getenv('APPROVED')}
 end}},
 waits={{mode='poll',ports={'ready'},default_poll='1s',probe=function()
   return {port='ready',summary=k.tickets.get('other')}
 end}},
 views={{id='card',kind='card_badge',label='Card',render=function()
   return {hidden=os.getenv('APPROVED')==nil}
 end}}
}`)
	var lookups []string
	opts := lua.Options{LookupEnv: func(key string) string { lookups = append(lookups, key); return "value" }}
	p, _, err := Load(t.Context(), s, opts, []string{"env:APPROVED", "env:UNDECLARED", "tickets.read"})
	require.NoError(t, err)
	require.Empty(t, lookups)
	p.SetHost(scopedHost{})
	a, err := p.Action(t.Context(), pluginwire.ActionInput{Mode: "act", TicketID: "t1"})
	require.NoError(t, err)
	require.Equal(t, "t1", a.Summary)
	require.Equal(t, "value", a.Output)
	w, err := p.Probe(t.Context(), pluginwire.ProbeInput{Mode: "poll", TicketID: "t2"})
	require.NoError(t, err)
	require.Equal(t, "t2", w.Summary)
	out, err := p.Invoke(t.Context(), "view", "card", nil)
	require.NoError(t, err)
	require.JSONEq(t, `{"hidden":true}`, string(out))
	require.Equal(t, []string{"APPROVED"}, lookups)
}

func TestWorkerCommandRefusal(t *testing.T) {
	s := source(`return k.plugin{name='example',api_version=2,permissions={'tickets.read'},
 commands={{id='run',label='Run',scope='board',refusals={missing='Missing report'},run=function(i)
   for n=1,i.calls do k.tickets.get('target') end
   if i.log then k.log.info('log without a sink') end
   if i.print then print('print without a sink') end
   if i.state then
     local huge = string.rep('x', 4*1024*1024)
     local ok, err = pcall(k.state[i.state], huge, true)
     assert(not ok and string.find(err, 'frame size'))
   end
   return k.refuse('missing')
 end}},
 views={{id='view',kind='card_badge',label='Badge',render=function() return k.refuse('missing') end}}
}`)
	p, _, err := Load(t.Context(), s, lua.Options{Host: scopedHost{}}, []string{"tickets.read"})
	require.NoError(t, err)
	defer p.Close(t.Context())
	for _, tc := range []struct {
		kind, id, input, want string
	}{
		{"command", "run", fmt.Sprintf(`{"calls":%d}`, maxHostCalls), ""},
		{"command", "run", fmt.Sprintf(`{"calls":%d}`, maxHostCalls+1), "excessive"},
		{"command", "run", `{"calls":0,"log":true}`, "uncertain"},
		{"command", "run", `{"calls":0,"print":true}`, "uncertain"},
		{"command", "run", `{"calls":0,"state":"get"}`, "uncertain"},
		{"command", "run", `{"calls":0,"state":"set"}`, "uncertain"},
		{"view", "view", `{}`, "current command"},
	} {
		t.Run(tc.kind+"/"+tc.input, func(t *testing.T) {
			invoke := func(ctx context.Context) int {
				t.Helper()
				entries, resets := 0, 0
				p.Attach(nil, func() { resets++ })
				ctx = lua.WithCallbackAttempt(ctx, func() { entries++ })
				_, err := p.Invoke(ctx, tc.kind, tc.id, json.RawMessage(tc.input))
				require.Equal(t, 1, entries)
				if tc.want == "" {
					require.Equal(t, &pluginwire.CommandRefusal{ID: "missing"}, err)
				} else {
					require.ErrorContains(t, err, tc.want)
				}
				return resets
			}
			baseline := invoke(t.Context())
			ctx, finish := observeWorker(t)
			require.Equal(t, baseline, invoke(ctx))
			trace := finish()
			if tc.want == "" || tc.want == "excessive" {
				require.Equal(t, maxHostCalls, len(trace.Host)+trace.HostOmitted)
			} else {
				require.Empty(t, trace.Host)
			}
		})
	}
}

func TestWorkerFailureRecovery(t *testing.T) {
	s := source(`return k.plugin{name='example',api_version=2,actions={{name='act',ports={'done'},run=function(i)
 if i.ticket_id=='hang' then while true do end end
 if i.ticket_id=='oversize' then return {port='done',output=string.rep('x',5*1024*1024)} end
 if i.ticket_id=='retry' then error(k.retry_after('5s','retry later')) end
 return {port='done'}
end}}}`)
	p, _, err := Load(t.Context(), s, lua.Options{}, nil)
	require.NoError(t, err)
	var resets int
	p.Attach(nil, func() { resets++ })
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	_, err = p.Action(ctx, pluginwire.ActionInput{Mode: "act", TicketID: "hang"})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, 1, resets)
	_, err = p.Action(t.Context(), pluginwire.ActionInput{Mode: "act", TicketID: "oversize"})
	require.ErrorContains(t, err, "frame size")
	_, err = p.Action(t.Context(), pluginwire.ActionInput{Mode: "act", TicketID: "retry"})
	var call *pluginwire.CallError
	require.ErrorAs(t, err, &call)
	require.Equal(t, 5*time.Second, call.RetryAfter)
	out, err := p.Action(t.Context(), pluginwire.ActionInput{Mode: "act"})
	require.NoError(t, err)
	require.Equal(t, "done", out.Port)
}

func TestWorkerRevoke(t *testing.T) {
	s := source(`return k.plugin{name='example',api_version=2,permissions={'exec:/test'},actions={{name='act',ports={'done'},run=function()
 pcall(k.exec,{cmd={'/test'}})
 return {port='done'}
end}}}`)
	for _, revoke := range []bool{false, true} {
		started := make(chan struct{})
		opts := lua.Options{Exec: func(ctx context.Context, _ lua.ExecRequest) (lua.ExecResult, error) {
			close(started)
			if revoke {
				<-ctx.Done()
				return lua.ExecResult{}, ctx.Err()
			}
			return lua.ExecResult{}, process.ErrTerminationUncertain
		}}
		p, _, err := Load(t.Context(), s, opts, []string{"exec:/test"})
		require.NoError(t, err)
		ctx, finish := observeWorker(t)
		done := make(chan error, 1)
		go func() { _, err := p.Action(ctx, pluginwire.ActionInput{Mode: "act"}); done <- err }()
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("exec did not start")
		}
		wantStatus := pluginwire.Uncertain
		if revoke {
			p.Revoke()
			require.ErrorIs(t, <-done, context.Canceled)
			wantStatus = pluginwire.Canceled
		} else {
			require.ErrorIs(t, <-done, process.ErrTerminationUncertain)
		}
		trace := finish()
		require.Contains(t, trace.PhasesMS, "handler_entry")
		require.NotContains(t, trace.PhasesMS, "handler")
		require.Len(t, trace.Host, 1)
		require.Equal(t, wantStatus, trace.Host[0].Status)
	}
}

func TestWorkerCompilesLazyModulesBeforeLoad(t *testing.T) {
	s := source(`return k.plugin{name='example',api_version=2,doctor=function()
  local module = require('nested.check')
  assert(module == require('nested.check') and module.name == 'nested.check')
  return {}
end}`)
	const path = "lib/nested/check.lua"
	for _, code := range []string{`local = 1`, `break`} {
		s.Files[path] = []byte(code)
		_, _, err := Load(t.Context(), s, lua.Options{}, nil)
		require.ErrorContains(t, err, path+":1:")
	}

	s.Files[path] = []byte(`return {name=...}`)
	s.Files["lib/unused.lua"] = []byte(`error('must not run during load')`)
	s.Files["tests/invalid.lua"] = []byte(`local = 1`)
	p, _, err := Load(t.Context(), s, lua.Options{}, nil)
	require.NoError(t, err)
	defer p.Close(t.Context())
	_, err = p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
}

func TestWorkerRejectsInvalidLoad(t *testing.T) {
	_, _, err := Load(t.Context(), source(`return k.plugin{name='legacy'}`), lua.Options{}, nil)
	require.ErrorIs(t, err, lua.ErrInvalidDescriptor)
	_, _, err = Load(t.Context(), source(`while true do end`), lua.Options{}, nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestFrameBounds(t *testing.T) {
	for _, frame := range [][]byte{{0, 0, 0, 0}, {255, 255, 255, 255}, {0, 0, 0, 5, '1'}, {0, 0, 0, 1, '{'}} {
		var m message
		require.Error(t, receive(bytes.NewReader(frame), maxFrame, &m))
	}
}

func TestWorkerLimits(t *testing.T) {
	if os.Getenv("KONTORA_TEST_WORKER_LIMITS") == "1" {
		require.NoError(t, setLimits())
		err := exec.Command("/bin/true").Run()
		require.Error(t, err, "worker created a child process")
		time.Sleep(50 * time.Millisecond) // let the memory watcher run
		return
	}
	// Start the worker from a parent above the memory limit, because Linux
	// reports the parent's peak RSS to a new process. Map the memory directly
	// so the race detector does not shadow it.
	mem, err := unix.Mmap(-1, 0, memoryLimit+64<<20, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, unix.Munmap(mem)) })
	for i := 0; i < len(mem); i += os.Getpagesize() {
		mem[i] = 1
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkerLimits$")
	cmd.Env = []string{"KONTORA_TEST_WORKER_LIMITS=1", "GORACE=atexit_sleep_ms=0"}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}
