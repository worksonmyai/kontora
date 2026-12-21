package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const emitScript = `
local contract = {version=1,fields={{name='commit',type='string',required=true},{name='attempt',type='int',default=1}}}
local function send()
  return k.events.emit{topic='build',request_id='build:1',data={commit='00042'}}
end
return k.plugin{name='ci',api_version=2,topics={build=contract,other=contract},
  permissions={'events.publish:build','events.subscribe:build'},
  actions={{name='report',ports={'done'},run=function() return {port='done',summary=send().event_id} end}},
  schedules={{id='check',schedule='5m',run=send}},
  subscriptions={{id='receive',topic='build',durable=true,handle=send}},
  commands={{id='send',label='Send',scope='board',refusals={missing='Missing'},run=function(i)
    if i.skip then return k.refuse('missing') end
    local ok, result = pcall(send)
    if i.refuse then return k.refuse('missing') end
    if not ok then return {code=result.code} end
    return result
  end}}}`

type publisherFunc func(context.Context, pluginwire.EmitRequest) (pluginwire.EventAcceptance, error)

type publisherHost struct {
	pluginwire.Host
	publish publisherFunc
}

func (h publisherHost) Emit(ctx context.Context, req pluginwire.EmitRequest) (pluginwire.EventAcceptance, error) {
	return h.publish(ctx, req)
}

func TestWorkerEmit(t *testing.T) {
	type generationKey struct{}
	var calls []pluginwire.EmitRequest
	var tickets []string
	h := publisherHost{publish: func(ctx context.Context, req pluginwire.EmitRequest) (pluginwire.EventAcceptance, error) {
		calls = append(calls, req)
		tickets = append(tickets, pluginwire.ScopeFrom(ctx).Ticket)
		return pluginwire.EventAcceptance{EventID: ctx.Value(generationKey{}).(string)}, nil
	}}
	p, desc, err := Load(t.Context(), source(emitScript), lua.Options{Name: "instance"}, []string{"events.publish:build"})
	require.NoError(t, err)
	defer p.Close(t.Context())
	desc.Topics["build"].Fields[0].Type = "bool"
	p.SetHost(h)
	entries := 0
	ctx := context.WithValue(t.Context(), generationKey{}, "generation")
	ctx = lua.WithCallbackAttempt(ctx, func() { entries++ })
	out, err := p.Action(ctx, pluginwire.ActionInput{Mode: "instance/report", TicketID: "ticket"})
	require.NoError(t, err)
	require.Equal(t, "generation", out.Summary)
	for _, tc := range []struct{ kind, id string }{{"command", "instance/send"}, {"schedule", "instance/check"}} {
		out, err := p.Invoke(ctx, tc.kind, tc.id, nil)
		require.NoError(t, err)
		require.JSONEq(t, `{"event_id":"generation"}`, string(out))
	}
	_, err = p.Invoke(ctx, "subscription", "instance/receive", nil)
	require.ErrorContains(t, err, "denied")
	require.Equal(t, 4, entries)
	require.Equal(t, []string{"ticket", "", ""}, tickets)
	for _, req := range calls {
		require.Equal(t, "build", req.Topic)
		require.Equal(t, "build:1", req.RequestID)
		require.JSONEq(t, `{"commit":"00042","attempt":1}`, string(req.Data))
	}
}

func TestWorkerEmitRefusal(t *testing.T) {
	for _, tc := range []struct {
		name, grant, code string
		calls             int
	}{
		{"accepted", "events.publish:build", "", 2},
		{"conflict", "events.publish:build", "conflict", 2},
		{"missing grant", "events.subscribe:build", "denied", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := publisherHost{publish: func(context.Context, pluginwire.EmitRequest) (pluginwire.EventAcceptance, error) {
				calls++
				if tc.code != "" {
					return pluginwire.EventAcceptance{}, &pluginwire.ResourceError{Code: tc.code, Message: "failed"}
				}
				return pluginwire.EventAcceptance{EventID: "accepted"}, nil
			}}
			p, _, err := Load(t.Context(), source(emitScript), lua.Options{Host: h}, []string{tc.grant})
			require.NoError(t, err)
			defer p.Close(t.Context())
			entries := 0
			ctx := lua.WithCallbackAttempt(t.Context(), func() { entries++ })
			out, err := p.Invoke(ctx, "command", "send", nil)
			require.NoError(t, err)
			if tc.code == "" {
				require.JSONEq(t, `{"event_id":"accepted"}`, string(out))
			} else {
				require.JSONEq(t, `{"code":"`+tc.code+`"}`, string(out))
			}
			_, err = p.Invoke(ctx, "command", "send", json.RawMessage(`{"refuse":true}`))
			require.ErrorContains(t, err, "uncertain")
			_, err = p.Invoke(ctx, "command", "send", json.RawMessage(`{"skip":true}`))
			require.Equal(t, &pluginwire.CommandRefusal{ID: "missing"}, err)
			require.Equal(t, 3, entries)
			require.Equal(t, tc.calls, calls)
		})
	}
}

func TestWorkerEmitParentPolicy(t *testing.T) {
	var calls []pluginwire.EmitRequest
	h := publisherHost{publish: func(_ context.Context, req pluginwire.EmitRequest) (pluginwire.EventAcceptance, error) {
		calls = append(calls, req)
		return pluginwire.EventAcceptance{EventID: "accepted"}, nil
	}}
	p, _, err := Load(t.Context(), source(emitScript), lua.Options{Host: h}, []string{"events.publish:build", "events.publish:other"})
	require.NoError(t, err)
	defer p.Close(t.Context())
	const valid = `{"topic":"build","request_id":"r","data":{"commit":"abc"}}`
	call := func(req request, body, code string) {
		t.Helper()
		var reply bytes.Buffer
		err := p.serve(t.Context(), req, message{Op: "events.emit", Data: json.RawMessage(body)}, &reply)
		require.NoError(t, err)
		var m message
		require.NoError(t, receive(&reply, maxHostReply, &m))
		var result pluginwire.EventAcceptance
		err = m.result(&result)
		if code == "" {
			require.NoError(t, err)
			require.Equal(t, "accepted", result.EventID)
			return
		}
		var failure *pluginwire.ResourceError
		require.ErrorAs(t, err, &failure, req)
		require.Equal(t, code, failure.Code, req)
	}
	for _, req := range []request{
		{Method: "invoke", Kind: "subscription"}, {Method: "invoke", Kind: "view"}, {Method: "invoke", Kind: "hook"},
		{Method: "invoke", Kind: "action"}, {Method: "probe"}, {Method: "event"}, {Method: "deliver"}, {Method: "doctor"},
	} {
		call(req, valid, "denied")
	}
	action := request{Method: "action"}
	call(action, `{"topic":"other","request_id":"r","data":{"commit":"abc"}}`, "denied")
	call(action, `{"topic":"build","request_id":"r","data":{"commit":"abc"},"plugin":"other"}`, "invalid")
	call(action, `{"topic":"build","request_id":"r","data":{"commit":true}}`, "invalid")
	call(action, `{"topic":"build","request_id":"","data":{"commit":"abc"}}`, "invalid")
	call(action, `{"topic":"build","topic":"build","request_id":"r","data":{"commit":"abc"}}`, "invalid")
	require.Empty(t, calls)
	call(action, valid, "")
	require.Len(t, calls, 1)
	require.JSONEq(t, `{"commit":"abc","attempt":1}`, string(calls[0].Data))
}

func TestWorkerEmitRevoke(t *testing.T) {
	started := make(chan struct{})
	h := publisherHost{publish: func(ctx context.Context, _ pluginwire.EmitRequest) (pluginwire.EventAcceptance, error) {
		close(started)
		<-ctx.Done()
		return pluginwire.EventAcceptance{}, ctx.Err()
	}}
	p, _, err := Load(t.Context(), source(emitScript), lua.Options{Host: h}, []string{"events.publish:build"})
	require.NoError(t, err)
	defer p.Close(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := p.Invoke(t.Context(), "schedule", "check", nil)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("publisher did not start")
	}
	p.Revoke()
	require.ErrorIs(t, <-done, context.Canceled)
}
