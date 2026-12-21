package lua

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type luaPublisher struct {
	pluginwire.Host
	calls []pluginwire.EmitRequest
}

func (h *luaPublisher) Emit(_ context.Context, req pluginwire.EmitRequest) (pluginwire.EventAcceptance, error) {
	h.calls = append(h.calls, req)
	return pluginwire.EventAcceptance{EventID: "accepted"}, nil
}

func TestLuaEmitCallbackPolicy(t *testing.T) {
	p, _, err := loadAPI2(t, `local k = require('kontora')
local emit = k.events.emit
local function publish()
  return emit{topic='build',request_id='build:1',data={commit='00042'}}
end
assert(not pcall(publish))
local waiting = coroutine.create(function() coroutine.yield(); publish() end)
return k.plugin{name='ci',api_version=2,required_features={'plugin_events'},
  topics={build={version=1,fields={{name='commit',type='string',required=true},{name='ready',type='bool',default=false}}}},
  permissions={'events.publish:build','events.subscribe:build'},
  actions={{name='report',ports={'done'},run=function()
    assert(k.features.plugin_events and coroutine.resume(waiting))
    return {port='done',summary=publish().event_id}
  end}},
  commands={{id='send',label='Send',scope='board',run=publish}},
  schedules={{id='check',schedule='5m',run=publish}},
  subscriptions={{id='receive',topic='build',durable=true,handle=function()
    local ok, err = coroutine.resume(waiting)
    assert(not ok and err.code=='denied')
    publish()
  end}},
  waits={{mode='poll',ports={'ready'},default_poll='1m',probe=publish}},
  hooks={{id='before',event='stage_start',run=publish}},
  views={{id='badge',kind='card_badge',label='Badge',render=publish}},
  channels={{type='chat',deliver=publish}},on={ticket_created=publish},doctor=publish}`)
	require.NoError(t, err)
	h := new(luaPublisher)
	p.SetHost(h)
	ctx := t.Context()
	a, err := p.Action(ctx, ActionInput{Mode: "report"})
	require.NoError(t, err)
	require.Equal(t, "accepted", a.Summary)
	for _, tc := range []struct{ kind, id string }{{"command", "send"}, {"schedule", "check"}} {
		out, err := p.Invoke(ctx, tc.kind, tc.id, nil)
		require.NoError(t, err)
		require.JSONEq(t, `{"event_id":"accepted"}`, string(out))
	}
	require.Len(t, h.calls, 3)
	for _, req := range h.calls {
		require.Equal(t, "build", req.Topic)
		require.Equal(t, "build:1", req.RequestID)
		require.JSONEq(t, `{"commit":"00042","ready":false}`, string(req.Data))
	}
	for _, tc := range []struct{ kind, id string }{{"subscription", "receive"}, {"view", "badge"}, {"hook", "before"}} {
		_, err := p.Invoke(ctx, tc.kind, tc.id, nil)
		require.ErrorContains(t, err, "denied", tc.kind)
	}
	_, err = p.Probe(ctx, ProbeInput{Mode: "poll"})
	require.ErrorContains(t, err, "denied")
	_, err = p.Doctor(ctx, PluginContext{})
	require.ErrorContains(t, err, "denied")
	require.ErrorContains(t, p.Deliver(ctx, Channel{Type: "chat"}, pluginwire.Event{}), "denied")
	require.ErrorContains(t, p.HandleEvent(ctx, event.Event{Kind: event.TicketCreated}, PluginContext{}), "denied")
	require.Len(t, h.calls, 3)
}

func TestLuaEmitValidation(t *testing.T) {
	const script = `local k = require('kontora')
local contract = {version=1,fields={{name='commit',type='string',required=true}}}
return k.plugin{name='ci',api_version=2,topics={build=contract,other=contract},
  permissions={'events.publish:build','events.subscribe:other','credential:TOKEN'},
  commands={{id='send',label='Send',scope='board',refusals={missing='Missing'},run=function(i)
    if i.refuse then
      k.events.emit{topic='build',request_id='r',data={commit='abc'}}
      return k.refuse('missing')
    end
    local function reject(code, ...)
      local ok, err = pcall(k.events.emit, ...)
      assert(not ok and err.code==code, tostring(err))
    end
    local data = {commit='abc'}
    reject('invalid')
    reject('invalid',{topic='build',request_id='r',data=data},nil)
    reject('invalid',{topic='build',request_id='r',data=data,plugin='other'})
    reject('invalid',{topic='build',request_id=42,data=data})
    reject('invalid',{topic='build',request_id='',data=data})
    reject('invalid',{topic='build',request_id='r'})
    reject('invalid',{topic='build',request_id='r',data={}})
    reject('invalid',{topic='build',request_id='r',data=k.json.array({})})
    reject('invalid',{topic='build',request_id='r',data={commit=false}})
    reject('invalid',{topic='build',request_id='r',data={commit=string.rep('x',32768)}})
    reject('denied',{topic='unknown',request_id='r',data=data})
    reject('denied',{topic='other',request_id='r',data=data})
    local secret = k.credentials.get('TOKEN')
    reject('invalid',{topic='build',request_id='r',data={commit='prefix<'..secret}})
    reject('invalid',{topic='build',request_id='prefix-'..secret,data=data})
  end}}}`
	h := new(luaPublisher)
	p, _, err := Load(t.Context(), scriptFS("plugin.lua", script), "plugin.lua", Options{
		PackageFiles: map[string][]byte{}, Host: h,
		Credential: func(string) (string, error) { return "synthetic-token", nil },
	})
	require.NoError(t, err)
	defer p.Close(t.Context())
	_, err = p.Invoke(t.Context(), "command", "send", nil)
	require.NoError(t, err)
	require.Empty(t, h.calls)
	_, err = p.Invoke(t.Context(), "command", "send", json.RawMessage(`{"refuse":true}`))
	require.ErrorContains(t, err, "uncertain")
	require.Len(t, h.calls, 1)
}

func TestLuaEmitNoLegacyFallback(t *testing.T) {
	legacy := loadDaemonHostProbe(t, Options{}, `assert(k.events == nil)`)
	_, err := runHostProbe(t, legacy)
	require.NoError(t, err)
	p, _, err := loadAPI2(t, `local k = require('kontora')
return k.plugin{name='ci',api_version=2,permissions={'events.publish:build'},
  topics={build={version=1,fields={{name='ok',type='bool'}}}},
  schedules={{id='check',schedule='5m',run=function() k.events.emit{topic='build',request_id='r',data={}} end}}}`)
	require.NoError(t, err)
	h := new(resourceProbeHost)
	p.SetHost(h)
	_, err = p.Invoke(t.Context(), "schedule", "check", nil)
	require.ErrorContains(t, err, "unavailable")
	require.Empty(t, h.calls)
}
