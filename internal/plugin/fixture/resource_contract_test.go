package fixture_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/fixture"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/plugin/worker"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestResourceFixtureShapes(t *testing.T) {
	for _, tc := range []struct{ op, request, result, want string }{
		{"tickets.get", `{}`, `{}`, "missing field"},
		{"tickets.list", `{"include_hidden":null}`, `[]`, "null"},
		{"tickets.query", `{"limit":"1"}`, `{}`, "request"},
		{"tickets.update", `{"id":"demo","source":"primary","revision":"1","request_id":"r","status":"todo"}`, `{}`, "unknown field"},
		{"tickets.note", `{"id":"demo","source":"primary","revision":"1","request_id":"r","text":"ok"}`, `{"revision":1}`, "result"},
		{"runs.outputs", `{"id":"demo"}`, `null`, "invocation_id"},
		{"runs.outputs", `{"id":"demo","invocation_id":"run"}`, `{"commit":{"sha":3}}`, "result"},
		{"runs.list", `{"id":"demo"}`, `{}`, "result"},
		{"workflows.waits", `{"id":"demo"}`, `{"wait":{"command":"hidden"}}`, "result"},
		{"workflows.release", `{"id":"demo","source":"primary","revision":"1","request_id":"r"}`, `{}`, "execution_id"},
		{"agents.list", `{}`, `[{"environment":{}}]`, "result"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			data := fmt.Sprintf(`{"version":2,"steps":[{"method":"doctor","expect":[{"op":%q,"request":%s,"result":%s}]}]}`, tc.op, tc.request, tc.result)
			seq, err := fixture.LoadSequence(writeFixture(t, data))
			require.NoError(t, err)
			require.ErrorContains(t, seq.Begin(seq.Steps[0]), tc.want)
		})
	}
}

func TestResourceFixtureNullAndMissingFields(t *testing.T) {
	seq, err := fixture.LoadSequence(writeFixture(t, `{"version":2,"grants":["runs.read","workflows.read","tickets.note"],"steps":[
		{"method":"doctor","expect":[
			{"op":"runs.outputs","request":{"id":"a","stage":"test","run":0},"result":null},
			{"op":"workflows.waits","request":{"id":"a"},"result":{"wait":null}},
			{"op":"workflows.waits","request":{"id":"b"},"result":{}},
			{"op":"tickets.note","request":{"id":"a","source":"primary","revision":"r1","request_id":"note","text":"ok"},"result":{"revision":"r2"}}
		]}
	]}`))
	require.NoError(t, err)
	const script = `local k = require('kontora')
		return k.plugin{name='offline',api_version=2,permissions={'runs.read','workflows.read','tickets.note'},doctor=function()
			assert(k.runs.outputs{id='a',stage='test',run=0} == k.json.null)
			assert(k.workflows.waits{id='a'}.wait == k.json.null)
			assert(k.workflows.waits{id='b'}.wait == nil)
			assert(k.tickets.note{id='a',source='primary',revision='r1',request_id='note',text='ok'}.revision == 'r2')
			return {}
		end}`
	snapshot := packagefs.Snapshot{Files: map[string][]byte{"plugin.lua": []byte(script)}}
	p, _, err := worker.Load(t.Context(), snapshot, seq.Options(), seq.Grants)
	require.NoError(t, err)
	defer p.Close(t.Context())
	require.NoError(t, seq.Begin(seq.Steps[0]))
	_, err = p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.NoError(t, seq.Check())
}
