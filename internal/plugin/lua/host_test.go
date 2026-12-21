package lua

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const hostProbeTicket = "calling-ticket"

type luaHostCall struct {
	method, first, second, ticket string
	data                          json.RawMessage
}

type fakeLuaHost struct {
	calls  []luaHostCall
	result json.RawMessage
	err    error
}

func (h *fakeLuaHost) record(ctx context.Context, call luaHostCall) (json.RawMessage, error) {
	call.ticket = pluginwire.ScopeFrom(ctx).Ticket
	h.calls = append(h.calls, call)
	return h.result, h.err
}

func (h *fakeLuaHost) GetTicket(ctx context.Context, id string) (json.RawMessage, error) {
	return h.record(ctx, luaHostCall{method: "get", first: id})
}

func (h *fakeLuaHost) ListTickets(ctx context.Context, options json.RawMessage) (json.RawMessage, error) {
	return h.record(ctx, luaHostCall{method: "list", data: options})
}

func (h *fakeLuaHost) CreateTicket(ctx context.Context, request json.RawMessage) (json.RawMessage, error) {
	return h.record(ctx, luaHostCall{method: "create", data: request})
}

func (h *fakeLuaHost) AddNote(ctx context.Context, id, body string) error {
	_, err := h.record(ctx, luaHostCall{method: "note", first: id, second: body})
	return err
}

func (h *fakeLuaHost) MoveTicket(ctx context.Context, id, status string) error {
	_, err := h.record(ctx, luaHostCall{method: "move", first: id, second: status})
	return err
}

func (h *fakeLuaHost) RunTicket(ctx context.Context, id string) error {
	_, err := h.record(ctx, luaHostCall{method: "run", first: id})
	return err
}

func (h *fakeLuaHost) RunAutomation(ctx context.Context, key string, options json.RawMessage) (json.RawMessage, error) {
	return h.record(ctx, luaHostCall{method: "automation", first: key, data: options})
}

func TestLuaHostRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name, expression, response string
		want                       luaHostCall
	}{
		{
			name: "get from coroutine", expression: `coroutine.wrap(function() return k.tickets.get("target") end)()`,
			response: `{"id":"target","labels":[],"custom":{"empty":null}}`,
			want:     luaHostCall{method: "get", first: "target"},
		},
		{
			name: "list", expression: `k.tickets.list { include_hidden = true }`, response: `[{"id":"target"}]`,
			want: luaHostCall{method: "list", data: json.RawMessage(`{"include_hidden":true}`)},
		},
		{
			name: "list defaults", expression: `k.tickets.list()`, response: `[]`,
			want: luaHostCall{method: "list", data: json.RawMessage(`{}`)},
		},
		{
			name: "create", expression: `k.tickets.create { title = "New", path = "/repo", notify = k.json.array({}) }`,
			response: `{"id":"new","title":"New"}`,
			want:     luaHostCall{method: "create", data: json.RawMessage(`{"title":"New","path":"/repo","notify":[]}`)},
		},
		{
			name: "note", expression: `k.tickets.note("target", "first\nsecond")`,
			want: luaHostCall{method: "note", first: "target", second: "first\nsecond"},
		},
		{
			name: "move", expression: `k.tickets.move("target", "done")`,
			want: luaHostCall{method: "move", first: "target", second: "done"},
		},
		{
			name: "run ticket", expression: `k.tickets.run("target")`,
			want: luaHostCall{method: "run", first: "target"},
		},
		{
			name: "run automation", expression: `k.automations.run("report", { request_id = "visit-1", input = { k.json.null, {}, k.json.array({}) } })`,
			response: `{"id":"run-1","trigger":"plugin","input":[null,{},[]]}`,
			want:     luaHostCall{method: "automation", first: "report", data: json.RawMessage(`{"request_id":"visit-1","input":[null,{},[]]}`)},
		},
		{
			name: "run automation with numeric input", expression: `k.automations.run("report", { input = { 9007199254740991, -9007199254740991, 0.125 } })`,
			response: `{"id":"run-1","input":[9007199254740991,-9007199254740991,0.125]}`,
			want:     luaHostCall{method: "automation", first: "report", data: json.RawMessage(`{"input":[9007199254740991,-9007199254740991,0.125]}`)},
		},
		{
			name: "automation defaults", expression: `k.automations.run("report")`, response: `{"id":"run-2"}`,
			want: luaHostCall{method: "automation", first: "report", data: json.RawMessage(`{}`)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &fakeLuaHost{result: json.RawMessage(tc.response)}
			body := `return { output = k.json.encode(` + tc.expression + `) }`
			if tc.response == "" {
				body = `assert(select("#", ` + tc.expression + `) == 0); return nil`
			}
			p := loadDaemonHostProbe(t, Options{Host: host}, body)
			result, err := runHostProbe(t, p)
			require.NoError(t, err)
			if tc.response != "" {
				assert.JSONEq(t, tc.response, result.Output)
			}
			require.Len(t, host.calls, 1)
			want, got := tc.want, host.calls[0]
			if want.data != nil {
				assert.JSONEq(t, string(want.data), string(got.data))
				want.data, got.data = nil, nil
			}
			want.ticket = hostProbeTicket
			assert.Equal(t, want, got)
		})
	}
}

func TestLuaHostCallGuards(t *testing.T) {
	for _, fn := range []string{
		"tickets.get", "tickets.list", "tickets.create", "tickets.note", "tickets.move", "tickets.run", "automations.run",
	} {
		t.Run(fn, func(t *testing.T) {
			// Invalid arguments must not hide the call-only or daemon error.
			expression := "k." + fn + "(false)"
			for _, tc := range []struct {
				name  string
				serve bool
			}{
				{name: "load without host"},
				{name: "load with host", serve: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					host := &fakeLuaHost{}
					var opts Options
					if tc.serve {
						opts.Host = host
					}
					source := `local k = require("kontora"); ` + expression + `; return k.plugin { name = "host-test" }`
					_, _, err := Load(t.Context(), scriptFS("host.lua", source), "host.lua", opts)
					require.ErrorContains(t, err, "k."+fn+" is only available during a call")
					assert.Empty(t, host.calls)
				})
			}
			t.Run("call without host", func(t *testing.T) {
				p := loadDaemonHostProbe(t, Options{}, expression)
				_, err := runHostProbe(t, p)
				require.ErrorContains(t, err, "k."+fn+" is unavailable without a running daemon")
			})
		})
	}
}

func TestLuaHostErrors(t *testing.T) {
	for _, tc := range []struct {
		name, expression, want string
		response               json.RawMessage
		hostErr                error
		calls                  int
	}{
		{name: "numeric id", expression: `k.tickets.get(42)`, want: "string expected"},
		{name: "create requires table", expression: `k.tickets.create()`, want: "table expected"},
		{name: "array options", expression: `k.tickets.list(k.json.array({}))`, want: "not an array"},
		{name: "unknown option", expression: `k.automations.run("report", { requestId = "typo" })`, want: `unknown option "requestId"`},
		{name: "invalid request id", expression: `k.automations.run("report", { request_id = 42 })`, want: "request_id must be a string"},
		{name: "non JSON input", expression: `k.automations.run("report", { input = function() end })`, want: "cannot encode Lua function"},
		{
			name: "automation input integer out of range", expression: `k.automations.run("report", { input = 9007199254740992 })`,
			response: json.RawMessage(`{"id":"run-1","input":9007199254740992}`), want: "JSON integers must be in",
		},
		{
			name: "nested automation input integer out of range", expression: `k.automations.run("report", { input = { values = { -9007199254740992 } } })`,
			response: json.RawMessage(`{"id":"run-1","input":{"values":[-9007199254740992]}}`), want: "JSON integers must be in",
		},
		{name: "host read error", expression: `k.tickets.get("missing")`, want: "ticket not found", hostErr: errors.New("ticket not found"), calls: 1},
		{name: "host write error", expression: `k.tickets.move("calling-ticket", "done")`, want: "cannot move the calling ticket", hostErr: errors.New("cannot move the calling ticket"), calls: 1},
		{name: "invalid host JSON", expression: `k.tickets.list()`, want: "decode daemon response", response: json.RawMessage(`{`), calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &fakeLuaHost{result: tc.response, err: tc.hostErr}
			p := loadDaemonHostProbe(t, Options{Host: host}, tc.expression)
			_, err := runHostProbe(t, p)
			require.ErrorContains(t, err, tc.want)
			assert.Len(t, host.calls, tc.calls)
		})
	}
}

func TestLuaHostActionScope(t *testing.T) {
	source := `local k = require("kontora")
		return k.plugin { name = "host-test", actions = {{
			name = "report", ports = { "done" },
			run = function(input)
				k.tickets.note("target", "Action completed")
				return { port = "done" }
			end,
		}} }`
	host := &fakeLuaHost{}
	p, _, err := Load(t.Context(), scriptFS("host.lua", source), "host.lua", Options{Host: host})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, p.Close(context.Background())) })
	result, err := p.Action(t.Context(), ActionInput{Mode: "host-test/report", TicketID: "action-ticket"})
	require.NoError(t, err)
	assert.Equal(t, "done", result.Port)
	assert.Equal(t, []luaHostCall{{method: "note", first: "target", second: "Action completed", ticket: "action-ticket"}}, host.calls)
}

func TestLuaHostSetAfterLoad(t *testing.T) {
	p := loadDaemonHostProbe(t, Options{StateDir: t.TempDir()}, `
		k.state.set("last", k.tickets.get("target").id)
		return { summary = k.state.get("last") }`)
	var changes int
	host := &stateTestHost{changed: func() { changes++ }}
	host.result = json.RawMessage(`{"id":"target"}`)
	p.SetHost(host)
	result, err := runHostProbe(t, p)
	require.NoError(t, err)
	assert.Equal(t, "target", result.Summary)
	require.Len(t, host.calls, 1)
	assert.Equal(t, 1, changes)
}

func loadDaemonHostProbe(t *testing.T, opts Options, body string) *Plugin {
	t.Helper()
	source := `local k = require("kontora")
		return k.plugin { name = "host-test", waits = {{
			mode = "check", ports = { "pass" }, default_poll = "30s",
			probe = function(input)
				` + body + `
			end,
		}} }`
	p, _, err := Load(t.Context(), scriptFS("host.lua", source), "host.lua", opts)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, p.Close(context.Background())) })
	return p
}

func runHostProbe(t *testing.T, p *Plugin) (ProbeResult, error) {
	t.Helper()
	return p.Probe(t.Context(), ProbeInput{Mode: "host-test/check", TicketID: hostProbeTicket})
}
