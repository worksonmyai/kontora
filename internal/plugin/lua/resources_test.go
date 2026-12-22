package lua

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type resourceProbeHost struct{ fakeLuaHost }

func (h *resourceProbeHost) Resource(ctx context.Context, op string, input json.RawMessage) (json.RawMessage, error) {
	return h.record(ctx, luaHostCall{method: op, data: input})
}

func loadResourceProbe(t *testing.T, body string) *Plugin {
	t.Helper()
	source := `local k = require('kontora')
		assert(not pcall(k.tickets.query, {}))
		assert(k.tickets.move == nil)
		return k.plugin {name='host-test', api_version=2, waits={{
			mode='check', ports={'pass'}, default_poll='30s', probe=function()
				` + body + `
			end,
		}}}`
	p, _, err := Load(t.Context(), scriptFS("plugin.lua", source), "plugin.lua", Options{PackageFiles: map[string][]byte{}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Close(context.Background())) })
	return p
}

func TestResourceOperations(t *testing.T) {
	for _, d := range pluginwire.ResourceDefinitions() {
		t.Run(d.Name, func(t *testing.T) {
			method := d.Name
			args := `{
				id='target', source='primary', revision='9007199254740992', request_id='r1',
				input={k.json.null, {}, k.json.array({})}
			}`
			want := `{"id":"target","source":"primary","revision":"9007199254740992","request_id":"r1","input":[null,{},[]]}`
			switch method {
			case "tickets.get":
				method, args, want = "get", `('target')`, ""
			case "tickets.list":
				method, args, want = "list", `()`, `{}`
			}
			p := loadResourceProbe(t, `local reply = k.`+d.Name+args+`
			return {output=k.json.encode(reply)}`)
			h := new(resourceProbeHost)
			h.result = json.RawMessage(`{"values":[null,{},[],false]}`)
			p.SetHost(h)
			result, err := runHostProbe(t, p)
			require.NoError(t, err)
			require.JSONEq(t, string(h.result), result.Output)
			require.Len(t, h.calls, 1)
			require.Equal(t, method, h.calls[0].method)
			require.Equal(t, hostProbeTicket, h.calls[0].ticket)
			if want == "" {
				require.Equal(t, "target", h.calls[0].first)
			} else {
				require.JSONEq(t, want, string(h.calls[0].data))
			}
		})
	}
}

func TestResourceArguments(t *testing.T) {
	p := loadResourceProbe(t, `
		local function invalid(...)
			local ok, err = pcall(k.automations.run, ...)
			assert(not ok and err.code == 'invalid' and err.message ~= '' and err.retry_after == nil)
		end
		invalid()
		invalid('name', {})
		invalid({}, nil)
		invalid(k.json.array({}))
		invalid({1, 2})
		invalid({[false]='value'})
		invalid({})
		invalid({request_id=' '})
		invalid({request_id=42})
		invalid({request_id='r1', revision=7})
		local ok, err = pcall(k.tickets.patch_fields, {request_id='patch', field_revision=7})
		assert(not ok and err.code == 'invalid')
		invalid({request_id='r1', input=9007199254740992})
		local t = {}; t.input = t; invalid(t)
	`)
	h := new(resourceProbeHost)
	p.SetHost(h)
	_, err := runHostProbe(t, p)
	require.NoError(t, err)
	require.Empty(t, h.calls)
}

func TestResourceErrors(t *testing.T) {
	p := loadResourceProbe(t, `
		local ok, err = pcall(k.runs.list, {})
		assert(not ok and err.code == 'busy' and err.message == 'retry later')
		assert(tostring(err) == 'busy: retry later' and err.retry_after == '250ms')
		error(err)
	`)
	h := new(resourceProbeHost)
	h.err = fmt.Errorf("host: %w", &pluginwire.ResourceError{Code: "busy", Message: "retry later", RetryAfter: 250 * time.Millisecond})
	p.SetHost(h)
	_, err := runHostProbe(t, p)
	require.ErrorContains(t, err, "busy: retry later")
	var call *CallError
	require.ErrorAs(t, err, &call)
	require.Equal(t, 250*time.Millisecond, call.RetryAfter)
}

func TestResourceNoLegacyFallback(t *testing.T) {
	p := loadResourceProbe(t, `k.tickets.create{request_id='r1',title='test'}`)
	h := new(fakeLuaHost)
	p.SetHost(h)
	_, err := runHostProbe(t, p)
	require.ErrorContains(t, err, "unavailable")
	require.Empty(t, h.calls)

	legacy := loadDaemonHostProbe(t, Options{Host: new(resourceProbeHost)}, `
		assert(k.tickets.query == nil and k.tickets.update == nil and k.tickets.patch_fields == nil and k.automations.stop == nil)
		assert(k.runs == nil and k.workflows == nil and k.projects == nil and k.pipelines == nil and k.agents == nil)
	`)
	_, err = runHostProbe(t, legacy)
	require.NoError(t, err)
}
