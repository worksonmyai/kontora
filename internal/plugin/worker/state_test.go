package worker

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type stateChangeHost struct {
	pluginwire.Host
	changes atomic.Int32
}

func (h *stateChangeHost) PluginStateChanged() { h.changes.Add(1) }

func TestWorkerStateStore(t *testing.T) {
	pkg := source(`
local scan, batch = k.state.scan, k.state.batch
local function inspect()
  assert(not pcall(batch, {{op='delete', key='entry/a'}}))
  return scan('entry/')
end
return k.plugin{name='ci', api_version=2, state_version=1, required_features={'state_store'},
 permissions={'state.read','state.write'},
 commands={{id='write',label='Write',scope='board',run=function()
  batch({})
  assert(not pcall(k.state.set, string.char(255), 'invalid key'))
  batch({{op='set',key='entry/b',value=k.json.null},
         {op='set',key='entry/a',value={id=1},ttl=60},
         {op='delete',key='unused'}})
  assert(not pcall(batch, {{op='delete',key='entry/a'}, {op='set',key='entry/a',value=false,ttl=0}}))
  assert(k.state.get('entry/a').id==1)
  assert(scan('entry/')[2].value==k.json.null)
  assert(k.json.encode(scan('absent'))=='[]')
  return {count=#scan('')}
 end}},
 views={{id='card',kind='card_badge',label='Card',render=inspect}}}`)
	for _, backend := range []string{"disk", "memory"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			h := new(stateChangeHost)
			clock := &lua.FixtureClock{Now: time.Unix(0, 0).UTC()}
			o := lua.Options{FixtureClock: clock, Host: h}
			if backend == "disk" {
				o.StateDir = t.TempDir()
			} else {
				memory, err := lua.NewMemoryState(nil)
				require.NoError(t, err)
				o.MemoryState = memory
			}
			p, _, err := Load(ctx, pkg, o, []string{"state.read", "state.write"})
			require.NoError(t, err)
			defer p.Close(ctx)
			out, err := p.Invoke(ctx, "command", "write", json.RawMessage(`{}`))
			require.NoError(t, err)
			require.JSONEq(t, `{"count":2}`, string(out))
			out, err = p.Invoke(ctx, "view", "card", nil)
			require.NoError(t, err)
			require.JSONEq(t, `[{"key":"entry/a","value":{"id":1}},{"key":"entry/b","value":null}]`, string(out))
			clock.Now = clock.Now.Add(time.Minute)
			out, err = p.Invoke(ctx, "view", "card", nil)
			require.NoError(t, err)
			require.JSONEq(t, `[{"key":"entry/b","value":null}]`, string(out))
			if backend == "memory" {
				value, err := o.AccessState(ctx, "get", "entry/a", nil, nil)
				require.NoError(t, err)
				require.Nil(t, value)
			}
			require.Equal(t, int32(1), h.changes.Load())
		})
	}
}

func TestWorkerStateStoreFixtureVersion(t *testing.T) {
	pkg := source(`return k.plugin{name='ci', api_version=2, state_version=1, required_features={'state_store'},
	 permissions={'state.read'}, views={{id='card',kind='card_badge',label='Card',render=function() return k.state.scan('') end}}}`)
	memory, err := lua.NewMemoryState(map[string]json.RawMessage{"": []byte(`false`)})
	require.NoError(t, err)
	_, _, err = Load(t.Context(), pkg, lua.Options{MemoryState: memory}, []string{"state.read"})
	require.ErrorContains(t, err, "state key")
	memory, err = lua.NewMemoryState(nil)
	require.NoError(t, err)
	o := lua.Options{MemoryState: memory, StateVersion: 2}
	_, err = o.AccessState(t.Context(), "set", "x", []byte(`true`), nil)
	require.NoError(t, err)
	_, _, err = Load(t.Context(), pkg, o, []string{"state.read"})
	require.ErrorContains(t, err, "stored state version 2")
}

func TestWorkerStateStoreGrants(t *testing.T) {
	for _, tc := range []struct {
		op      string
		version int
		grant   string
		allow   bool
	}{
		{"scan", 0, "state.read", false},
		{"batch", 0, "state.write", false},
		{"scan", 1, "state.write", false},
		{"batch", 1, "state.read", false},
		{"scan", 1, "state.read", true},
		{"batch", 1, "state.write", true},
		{"update", 1, "state.write", false},
	} {
		req := stateRequest{Op: tc.op, Data: []byte(`[{"op":"set","key":"x","value":true}]`)}
		data, err := json.Marshal(req)
		require.NoError(t, err)
		o := lua.Options{StateVersion: tc.version, StateDir: t.TempDir()}
		_, err = parentCall(t.Context(), o, map[string]bool{tc.grant: true}, "state", data)
		if tc.allow {
			require.NoError(t, err, tc)
		} else {
			require.ErrorIs(t, err, errDenied, tc)
		}
	}
}
