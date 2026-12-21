package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const toolScript = `
local now = os.time
return k.plugin{name='ci', api_version=2, required_features={'plugin_tools'},
 permissions={'tickets.read','env:SECRET','state.read','state.write','credential:KEY'},
 tools={{id='explain', label='Explain CI', description='Show the accepted commit',
   fields={{name='mode', type='string', enum={'short','loop','large'}, required=true}},
   snapshot={version=1,fields={{name='commit',type='string',required=true}}},
   run=function(i)
     for key in pairs(i) do assert(key=='snapshot' or key=='args') end
     if i.args.mode=='loop' then while true do end end
     if i.args.mode=='large' then return string.rep('x', 8193) end
     assert(not pcall(now))
     assert(not pcall(os.getenv, 'SECRET'))
     assert(not pcall(k.credentials.get, 'KEY'))
     assert(not pcall(k.tickets.get, 'other'))
     assert(not pcall(k.state.get, 'live'))
     assert(not pcall(k.state.set, 'live', true))
     assert(not pcall(k.log.info, i.snapshot.commit))
     assert(not pcall(print, i.snapshot.commit))
     return i.args.mode..': '..i.snapshot.commit
   end}}}`

const toolInput = `{"snapshot":{"commit":"00042"},"args":{"mode":"short"}}`

func TestWorkerTool(t *testing.T) {
	var logs bytes.Buffer
	var lookups int
	opts := lua.Options{
		Name: "instance", Host: scopedHost{}, Logger: slog.New(slog.NewTextHandler(&logs, nil)),
		LookupEnv: func(string) string { lookups++; return "private" },
	}
	p, desc, err := Load(t.Context(), source(toolScript), opts, []string{"tickets.read", "env:SECRET", "credential:KEY", "state.read", "state.write"})
	require.NoError(t, err)
	defer p.Close(t.Context())
	desc.Tools[0].Fields[0].Enum[0] = "changed"
	desc.Tools[0].Snapshot.Fields[0].Type = "bool"
	entries := 0
	ctx := lua.WithCallbackAttempt(t.Context(), func() { entries++ })
	out, err := p.Invoke(ctx, "tool", "explain", json.RawMessage(toolInput))
	require.NoError(t, err)
	require.JSONEq(t, `{"text":"short: 00042"}`, string(out))
	require.Equal(t, 1, entries)
	require.Zero(t, lookups)
	require.Empty(t, logs.String())

	for _, tc := range []struct{ name, id, input string }{
		{"qualified", "instance/explain", toolInput},
		{"undeclared", "other", toolInput},
		{"settings", "explain", `{"snapshot":{"commit":"abc"},"args":{"mode":"short"},"plugin":{}}`},
		{"extra evidence", "explain", `{"snapshot":{"commit":"abc","secret":"key"},"args":{"mode":"short"}}`},
		{"missing evidence", "explain", `{"snapshot":{},"args":{"mode":"short"}}`},
		{"duplicate", "explain", `{"snapshot":{"commit":"abc"},"args":{},"args":{"mode":"short"}}`},
		{"enum", "explain", strings.Replace(toolInput, "short", "changed", 1)},
		{"oversized before framing", "explain", strings.Replace(toolInput, `"mode"`, strings.Repeat(" ", 8192)+`"mode"`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := p.Invoke(ctx, "tool", tc.id, json.RawMessage(tc.input))
			require.Error(t, err)
			require.Empty(t, out)
			require.Equal(t, 1, entries)
		})
	}
	out, err = p.Invoke(ctx, "tool", "explain", json.RawMessage(strings.Replace(toolInput, "short", "large", 1)))
	require.Error(t, err)
	require.Empty(t, out)
	require.Equal(t, 2, entries)
}

func TestWorkerToolHostFrames(t *testing.T) {
	var logs bytes.Buffer
	var lookups int
	p := &Plugin{
		life: t.Context(), setup: []byte(`{}`), descriptor: json.RawMessage(`{}`),
		opts: lua.Options{
			Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
			LookupEnv: func(string) string { lookups++; return "private" },
		},
		allowed: map[string]bool{"env:SECRET": true, "credential:SECRET": true, "tickets.read": true, "state.read": true},
	}
	for _, tc := range []struct{ op, data string }{
		{"log", `{"level":"INFO","msg":"leak"}`}, {"env", `"SECRET"`}, {"credential", `"SECRET"`},
		{"tickets.get", `"other"`}, {"state", `{"Op":"get","Key":"live"}`}, {"provider.http", `{}`},
		{"exec", `{}`}, {"events.emit", `{}`}, {"unknown", `{}`},
	} {
		t.Run(tc.op, func(t *testing.T) {
			var child, parent bytes.Buffer
			require.NoError(t, send(&child, response(struct{}{}, nil)))
			require.NoError(t, send(&child, message{Type: "entered"}))
			require.NoError(t, send(&child, message{Type: "host", Op: tc.op, Data: json.RawMessage(tc.data)}))
			require.NoError(t, send(&child, response(pluginwire.ToolResult{Text: "ignore denial"}, nil)))
			timer := time.NewTimer(time.Minute)
			defer timer.Stop()
			_, err := p.exchange(t.Context(), request{Method: "invoke", Kind: "tool", ID: "explain"}, &parent, &child, timer, time.Now())
			require.ErrorIs(t, err, errDenied)
			require.NotContains(t, parent.String(), "private")
			require.Zero(t, lookups)
			require.Empty(t, logs.String())
		})
	}
}

func TestWorkerToolResultFrames(t *testing.T) {
	req := request{Method: "invoke", Kind: "tool", ID: "explain"}
	for _, tc := range []struct {
		name, data string
		entered    bool
	}{
		{"no handler entry", `{"text":"ok"}`, false},
		{"unknown field", `{"text":"ok","secret":true}`, true},
		{"duplicate", `{"text":"ok","text":"other"}`, true},
		{"empty", `{"text":" "}`, true},
		{"oversize", `{"text":"` + strings.Repeat("a", 8193) + `"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := message{Type: "result", Data: json.RawMessage(tc.data)}
			_, err := m.callbackResult(req, tc.entered, false)
			require.Error(t, err)
		})
	}
}

func TestWorkerToolCancellation(t *testing.T) {
	p, _, err := Load(t.Context(), source(toolScript), lua.Options{}, nil)
	require.NoError(t, err)
	defer p.Close(t.Context())
	loop := json.RawMessage(strings.Replace(toolInput, "short", "loop", 1))
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err = p.Invoke(ctx, "tool", "explain", loop)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	ctx = lua.WithCallbackAttempt(t.Context(), p.Revoke)
	_, err = p.Invoke(ctx, "tool", "explain", loop)
	require.ErrorIs(t, err, context.Canceled)
	_, err = p.Invoke(t.Context(), "tool", "explain", json.RawMessage(toolInput))
	require.ErrorIs(t, err, context.Canceled)
}
