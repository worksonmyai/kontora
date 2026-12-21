package lua

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const toolPackage = `local k = require('kontora')
local cached
return k.plugin{name='ci', api_version=2, required_features={'plugin_tools'},
  settings={{name='key',type='string',sensitive=true}},
  commands={{id='refresh',label='Refresh',scope='ticket',run=function(input)
    cached = input.plugin.settings.key
  end}},
  tools={{id='explain', label='Explain CI', description='Show the accepted commit.',
    fields={{name='detail',type='bool',required=true}},
    snapshot={version=1,fields={{name='commit',type='string',required=true}}},
    run=function(input)
      assert(k.features.plugin_tools and cached == nil)
      for key in pairs(input) do assert(key == 'snapshot' or key == 'args') end
      cached = input.snapshot.commit
      if input.args.detail then return 'Accepted: ' .. cached end
      return cached
    end,
  }}}`

func TestAPI2ToolInvocation(t *testing.T) {
	p, d, err := loadAPI2(t, toolPackage)
	require.NoError(t, err)
	require.Equal(t, []pluginwire.ToolDescriptor{{
		ID: "explain", Label: "Explain CI", Description: "Show the accepted commit.",
		Fields:   []pluginwire.Field{{Name: "detail", Type: "bool", Required: true}},
		Snapshot: pluginwire.Contract{Version: 1, Fields: []pluginwire.Field{{Name: "commit", Type: "string", Required: true}}},
	}}, d.Tools)
	_, err = p.Invoke(t.Context(), "command", "refresh", json.RawMessage(`{"plugin":{"settings":{"key":"private"}}}`))
	require.NoError(t, err)
	entered := 0
	ctx := WithCallbackAttempt(t.Context(), func() { entered++ })
	for i, tc := range []struct{ detail, want string }{{`true`, `Accepted: abc`}, {`false`, `abc`}} {
		input := pluginwire.ToolInput{Snapshot: json.RawMessage(`{"commit":"abc"}`), Args: json.RawMessage(`{"detail":` + tc.detail + `}`)}
		raw, err := json.Marshal(input)
		require.NoError(t, err)
		out, err := p.Invoke(ctx, "tool", "explain", raw)
		require.NoError(t, err)
		require.Equal(t, i+1, entered)
		require.JSONEq(t, `{"text":"`+tc.want+`"}`, string(out))
	}
}

func TestAPI2ToolRejectsInputBeforeHandler(t *testing.T) {
	p, _, err := loadAPI2(t, toolPackage)
	require.NoError(t, err)
	ctx := WithCallbackAttempt(t.Context(), func() { t.Fatal("invalid input reached the handler") })
	for _, raw := range []string{
		``, `null`, `[]`, `{}`, `{"args":{"detail":false}}`, `{"snapshot":{"commit":"abc"}}`,
		`{"snapshot":{"commit":"abc"},"args":{"detail":false},"plugin":{"settings":{}}}`,
		`{"snapshot":{"commit":"abc"},"args":{"detail":false},"settings":{}}`,
		`{"snapshot":{"commit":"abc"},"args":{"detail":false},"args":{}}`,
		`{"snapshot":{"commit":"abc","key":"extra"},"args":{"detail":false}}`,
		`{"snapshot":{"commit":1},"args":{"detail":false}}`,
		`{"snapshot":{"commit":"abc"},"args":{"detail":"no"}}`,
		`{"snapshot":{"commit":"abc"},"args":{"detail":false,"key":"extra"}}`,
	} {
		out, err := p.Invoke(ctx, "tool", "explain", json.RawMessage(raw))
		require.Error(t, err, raw)
		require.Nil(t, out)
	}
	for _, id := range []string{"refresh", "builds/explain", "other/explain"} {
		_, err := p.Invoke(ctx, "tool", id, json.RawMessage(`{"snapshot":{"commit":"abc"},"args":{"detail":false}}`))
		require.ErrorContains(t, err, "unknown tool callback")
	}
}

func TestAPI2ToolInvalidDeclarations(t *testing.T) {
	for _, tc := range []struct{ change, want string }{
		{`tool.run=nil`, "requires a run function"},
		{`tool.id='ci/show'`, "invalid id"},
		{`tool.id='refresh'`, "duplicate id"},
		{`tool.label=''`, "label"},
		{`tool.description=nil`, "description"},
		{`tool.timeout='1s'`, "unknown key"},
		{`tool.settings={}`, "unknown key"},
		{`tool.snapshot=nil`, "snapshot is required"},
		{`tool.snapshot.version=nil`, "version is required"},
		{`tool.snapshot.extra=true`, "unknown key"},
		{`tool.snapshot.fields[1].sensitive=true`, "sensitive"},
		{`tool.fields={{name='detail',type='bool',default=false}}`, "default"},
		{`tool.fields={{name='secret',type='string',sensitive=true}}`, "sensitive"},
		{`tool.fields={{name='items',type='string_list'}}`, "string, bool or int"},
	} {
		source := `local k = require('kontora')
local tool = {id='explain',label='Show',description='Show the commit.',run=function() end,
  snapshot={version=1,fields={{name='commit',type='string'}}}}
` + tc.change + `
return k.plugin{name='ci',api_version=2,required_features={'plugin_tools'},tools={tool},
  commands={{id='refresh',label='Refresh',scope='board',run=function() end}}}`
		_, _, err := loadAPI2(t, source)
		require.ErrorIs(t, err, ErrInvalidDescriptor, tc.change)
		require.ErrorContains(t, err, tc.want, tc.change)
	}
	const legacy = `return require('kontora').plugin{name='ci',api_version=1,tools={}}`
	_, _, err := Load(t.Context(), scriptFS("legacy.lua", legacy), "legacy.lua", Options{})
	require.ErrorContains(t, err, `unknown key "tools"`)
}

func TestAPI2ToolDeniesHostCalls(t *testing.T) {
	const source = `local k = require('kontora')
local clock, log, get = os.time, k.log.info, k.credentials.get
local haveTime = pcall(clock)
return k.plugin{name='ci',api_version=2,required_features={'plugin_tools'},
  permissions={'state.read','state.write','credential:TOKEN','tickets.read','env:HOME','exec:*','http:https://ci.example.org'},
  commands={{id='verify',label='Verify',scope='board',run=function()
    assert(haveTime and get('TOKEN') == 'private')
    log('ordinary command')
  end}},
  tools={{id='show',label='Show',description='Show the build.',
    snapshot={version=1,fields={{name='build',type='int'}}},run=function(input)
      assert(not haveTime)
      local function denied(fn, ...)
        local ok, err = pcall(fn, ...)
        assert(not ok and string.find(tostring(err), 'denied'), tostring(err))
      end
      denied(clock)
      denied(os.clock)
      denied(os.date)
      denied(os.getenv, 'HOME')
      denied(k.remaining_time)
      denied(get, 'TOKEN')
      denied(k.state.get, 'key')
      denied(k.state.set, 'key', true)
      denied(k.tickets.get, 't1')
      denied(k.events.emit, {})
      denied(k.http.request, {url='https://ci.example.org'})
      denied(k.exec, {'never'})
      denied(print, 'tool print')
      denied(log, 'tool log')
      assert(coroutine.resume(coroutine.create(function() denied(k.log.debug, 'debug') end)))
      return 'Build ' .. input.snapshot.build
    end}}}`
	var logs bytes.Buffer
	var reads int
	p, _, err := Load(t.Context(), scriptFS("plugin.lua", source), "plugin.lua", Options{
		PackageFiles: map[string][]byte{}, FixtureClock: &FixtureClock{},
		Credential: func(string) (string, error) { reads++; return "private", nil },
		Logger:     slog.New(slog.NewTextHandler(&logs, nil)),
	})
	require.NoError(t, err)
	defer p.Close(t.Context())
	entered := 0
	ctx := WithCallbackAttempt(t.Context(), func() { entered++ })
	out, err := p.Invoke(ctx, "tool", "show", json.RawMessage(`{"snapshot":{"build":42},"args":{}}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"text":"Build 42"}`, string(out))
	require.Equal(t, 1, entered)
	require.Zero(t, reads)
	require.Empty(t, logs.String())
	_, err = p.Invoke(t.Context(), "command", "verify", nil)
	require.NoError(t, err)
	require.Equal(t, 1, reads)
	require.Contains(t, logs.String(), "ordinary command")
}

func TestAPI2ToolInvalidResults(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`return {text='ok'}`, "string"}, {`return 1`, "string"}, {`return nil`, "string"},
		{`return`, "exactly one"}, {`return 'ok','extra'`, "exactly one"},
		{`return string.rep('x', 8193)`, "8 KiB"}, {`return '<b>ok</b>'`, "plain text"},
		{`print('hello')`, "denied"}, {`k.log.warn('hello')`, "denied"},
	} {
		p, _, err := loadAPI2(t, `local k = require('kontora')
return k.plugin{name='ci',api_version=2,required_features={'plugin_tools'},tools={{
  id='show',label='Show',description='Show the build.',snapshot={version=1,fields={{name='build',type='int'}}},
  run=function() `+tc.body+` end}}}`)
		require.NoError(t, err)
		entered := 0
		ctx := WithCallbackAttempt(t.Context(), func() { entered++ })
		out, err := p.Invoke(ctx, "tool", "show", json.RawMessage(`{"snapshot":{},"args":{}}`))
		require.ErrorContains(t, err, tc.want, tc.body)
		require.Nil(t, out)
		require.Equal(t, 1, entered)
	}
}

func TestAPI2ToolCancellation(t *testing.T) {
	p, _, err := loadAPI2(t, toolPackage)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := 0
	ctx = WithCallbackAttempt(ctx, func() { entered++; cancel() })
	out, err := p.Invoke(ctx, "tool", "explain", json.RawMessage(`{"snapshot":{"commit":"abc"},"args":{"detail":false}}`))
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, out)
	require.Equal(t, 1, entered)
}
