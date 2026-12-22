package fixture_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/plugin/fixture"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/plugin/worker"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestFixturePackageResources(t *testing.T) {
	f := loadFixture(t, `{"version":1,"input":{},"expect":[
		{"op":"tickets.get","request":{"id":"a"},"result":{"id":"a"}},
		{"op":"tickets.list","request":{"options":{}},"result":[]},
		{"op":"tickets.query","request":{"limit":1},"result":{"tickets":[{"id":"a"}]}},
		{"op":"tickets.create","request":{"title":"Draft","path":"/repo"},"result":{"id":"draft"}},
		{"op":"tickets.create","request":{"title":"Draft","path":"/repo","request_id":"r1"},"result":{"id":"b","source":"primary","revision":"7"}},
		{"op":"tickets.note","request":{"id":"b","source":"primary","revision":"7","text":"ready","request_id":"r2"},"result":{"revision":"8"}},
		{"op":"tickets.note","request":{"id":"b","source":"primary","revision":"7","request_id":"stale","body":"old"},"error":{"code":"conflict","message":"revision changed"}},
		{"op":"tickets.run","request":{"id":"b","source":"primary","revision":"7","request_id":"r3"},"error":{"code":"conflict","message":"revision changed"}},
		{"op":"automations.run","request":{"id":"check","source":"primary","revision":"3","request_id":"r4","input":[{},null]},"result":{"n":1}},
		{"op":"runs.outputs","request":{"id":"a","invocation_id":"run-1"},"error":{"code":"busy","message":"retry later","retry_after":"5s"}},
		{"op":"projects.list","request":{},"result":[]},
		{"op":"projects.list","request":{},"result":[{"name":"demo","github_repo":"team/demo","review_evidence":true},{"name":"disabled","review_evidence":false}]}
	]}`)
	const script = `local k = require('kontora')
		return k.plugin{name='offline', api_version=2,
			permissions={'tickets.read','tickets.write','tickets.run','runs.read','automations.run','config.read','workflows.release'},
			doctor=function()
				assert(k.tickets.get('a').id == 'a' and #k.tickets.list() == 0)
				assert(k.tickets.query{limit=1}.tickets[1].id == 'a')
				assert(k.tickets.create{title='Draft',path='/repo'}.id == 'draft')
				local t = k.tickets.create{title='Draft',path='/repo',request_id='r1'}
				assert(k.tickets.note{id=t.id,source=t.source,revision=t.revision,text='ready',request_id='r2'}.revision == '8')
				local noted, failure = pcall(k.tickets.note, {id=t.id,source=t.source,revision=t.revision,request_id='stale',body='old'})
				assert(not noted and failure.code == 'conflict')
				local ok, err = pcall(k.tickets.run, {id=t.id,source=t.source,revision=t.revision,request_id='r3'})
				assert(not ok and err.code == 'conflict' and err.message == 'revision changed')
				local run = k.automations.run{id='check',source='primary',revision='3',request_id='r4',input={{},k.json.null}}
				assert(run.n == 1)
				ok, err = pcall(k.runs.outputs, {id='a',invocation_id='run-1'})
				assert(not ok and err.code == 'busy' and err.retry_after == '5s')
				ok, err = pcall(k.workflows.release, {id='b',source='primary',revision='8',request_id='denied'})
				assert(not ok and err.code == 'denied')
				assert(k.json.encode(k.projects.list{}) == '[]')
				local projects = k.projects.list{}
				assert(projects[1].review_evidence == true and projects[1].github_repo == 'team/demo')
				assert(projects[2].review_evidence == false)
				return {}
			end}`
	snapshot := packagefs.Snapshot{Files: map[string][]byte{"plugin.lua": []byte(script)}}
	grants := []string{"tickets.read", "tickets.write", "tickets.run", "runs.read", "automations.run", "config.read"}
	p, _, err := worker.Load(t.Context(), snapshot, f.Options(), grants)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Close(context.Background())) })
	_, err = p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.NoError(t, f.Check())
}

func TestFixturePackageHTTPBodyError(t *testing.T) {
	f := loadFixture(t, `{"version":1,"input":{},"expect":[
		{"op":"http.request","request":{"method":"POST","url":"https://example.invalid","host":"example.invalid","headers":{},"body":""},
		 "result":{"status":202,"headers":{},"body":"part","body_error":"network timeout"}}
	]}`)
	const script = `local k = require('kontora')
		return k.plugin{name='offline',api_version=2,permissions={'http:https://example.invalid'},doctor=function()
			local r = k.http.request{method='POST',url='https://example.invalid'}
			assert(r.status == 202 and r.body == 'part' and r.body_error == 'network timeout')
			return {}
		end}`
	snapshot := packagefs.Snapshot{Files: map[string][]byte{"plugin.lua": []byte(script)}}
	p, _, err := worker.Load(t.Context(), snapshot, f.Options(), []string{"http:https://example.invalid"})
	require.NoError(t, err)
	defer p.Close(t.Context())
	_, err = p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.NoError(t, f.Check())
}

func TestFixtureSequenceProviders(t *testing.T) {
	seq, err := fixture.LoadSequence(writeFixture(t, `{"version":2,"grants":["provider.http:ci","provider.exec:inspect"],"steps":[
		{"method":"doctor","expect":[
			{"op":"http.request","request":{"method":"GET","provider":"ci","path":"/checks","headers":{},"body":""},"result":{"status":200,"headers":{},"body":"ready"}},
			{"op":"http.request","request":{"method":"POST","provider":"ci","path":"/checks","headers":{},"body":"data\u0000"},"result":{"status":202,"headers":{},"body":""}},
			{"op":"exec","request":{"profile":"inspect","args":["--version"]},"result":{"code":0,"stdout":"v1","stderr":""}}
		]}
	]}`))
	require.NoError(t, err)
	const script = `local k = require('kontora')
		return k.plugin{name='offline',api_version=2,required_features={'providers'},permissions={'provider.http:ci','provider.exec:inspect'},
			doctor=function()
				assert(k.http.request{provider='ci',path='/checks'}.body == 'ready')
				assert(k.http.request{provider='ci',path='/checks',method='POST',body='data'..string.char(0)}.status == 202)
				assert(k.exec{profile='inspect',args={'--version'}}.stdout == 'v1')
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

func TestFixtureSequenceDefaultCreation(t *testing.T) {
	seq, err := fixture.LoadSequence(writeFixture(t, `{"version":2,"grants":["tickets.read","tickets.write"],"steps":[
		{"method":"doctor","expect":[
			{"op":"tickets.list","request":{"include_hidden":true},"result":[]},
			{"op":"tickets.create","request":{"title":"Draft"},"result":{"id":"a"}}
		]},
		{"method":"doctor","expect":[
			{"op":"tickets.list","request":{"include_hidden":true},"result":[]},
			{"op":"tickets.create","request":{"title":"Draft","request_id":"fixture-4"},"result":{"id":"a"}}
		]}
	]}`))
	require.NoError(t, err)
	const script = `local k = require('kontora')
		return k.plugin{name='offline',api_version=2,permissions={'tickets.read','tickets.write'},
			doctor=function()
				assert(#k.tickets.list{include_hidden=true} == 0)
				assert(k.tickets.create{title='Draft'}.id == 'a')
				return {}
			end}`
	snapshot := packagefs.Snapshot{Files: map[string][]byte{"plugin.lua": []byte(script)}}
	p, _, err := worker.Load(t.Context(), snapshot, seq.Options(), seq.Grants)
	require.NoError(t, err)
	defer p.Close(t.Context())
	for _, step := range seq.Steps {
		require.NoError(t, seq.Begin(step))
		_, err := p.Doctor(t.Context(), pluginwire.PluginContext{})
		require.NoError(t, err)
		require.NoError(t, seq.Check())
	}
}

func TestFixtureTicketFieldReads(t *testing.T) {
	const data = `{"version":2,"grants":["tickets.read","tickets.fields.read:ci/ready","tickets.fields.read:ci/count"],"steps":[
		{"method":"doctor","expect":[
			{"op":"tickets.get","request":{"id":"a","fields":["ci/ready"]},"result":{"fields":{"ci/ready":false},"field_revision":"f"}},
			{"op":"tickets.query","request":{"field_sort":{"key":"ci/count"},"field_filters":[{"key":"ci/ready","equals":false}]},"result":{"tickets":[],"schema_revision":"s"}}
		]}]}`
	seq, err := fixture.ParseSequence("reads", []byte(data))
	require.NoError(t, err)
	const script = `local k = require('kontora')
		return k.plugin{name='reader',api_version=2,required_features={'ticket_fields'},
			permissions={'tickets.read','tickets.fields.read:ci/ready','tickets.fields.read:ci/count'},
			doctor=function()
				local row = k.tickets.get{id='a',fields={'ci/ready'}}
				assert(row.fields['ci/ready'] == false and row.field_revision == 'f')
				local page = k.tickets.query{field_sort={key='ci/count'},field_filters={{key='ci/ready',equals=false}}}
				assert(page.schema_revision == 's')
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
	seq.Grants = seq.Grants[:2]
	require.ErrorContains(t, seq.Begin(seq.Steps[0]), "tickets.fields.read:ci/count")
	require.ErrorContains(t, seq.Begin(fixture.Step{Expect: []byte(`[{"op":"tickets.query","request":{},"result":{"tickets":[{"fields":{"ci/count":0}}]}}]`)}), "unselected ticket field")
}

func TestFixtureTicketFieldPatch(t *testing.T) {
	const data = `{"version":2,"grants":["tickets.write","tickets.fields.write:ci/ready","tickets.fields.write:ci/count"],"steps":[
		{"method":"doctor","expect":[{"op":"tickets.patch_fields","request":{
			"id":"a","revision":"1","source":"primary","request_id":"r","field_revision":"f","schema_revision":"s",
			"set":{"ci/ready":false},"unset":["ci/count"]},"result":{"revision":"2"}}]}]}`
	seq, err := fixture.ParseSequence("patch", []byte(data))
	require.NoError(t, err)
	const script = `local k = require('kontora')
		return k.plugin{name='ci',api_version=2,required_features={'ticket_fields'},
			permissions={'tickets.write','tickets.fields.write:ci/ready','tickets.fields.write:ci/count'},
			ticket_fields={{name='ready',type='bool'},{name='count',type='int'}},
			doctor=function()
				local change = k.tickets.patch_fields{id='a',source='primary',revision='1',request_id='r',
					field_revision='f',schema_revision='s',set={['ci/ready']=false},unset={'ci/count'}}
				assert(change.revision == '2')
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
	seq.Grants = seq.Grants[:2]
	require.ErrorContains(t, seq.Begin(seq.Steps[0]), "tickets.fields.write:ci/count")
}

func TestFixtureSequenceResourceShapes(t *testing.T) {
	for _, tc := range []struct{ op, request, want string }{
		{"tickets.create", `{"request":{"title":"Draft"}}`, "unknown field"},
		{"tickets.list", `{"options":{}}`, "unknown field"},
		{"tickets.run", `{"id":"a"}`, "request_id"},
		{"tickets.note", `{"id":"a","body":"test"}`, "request_id"},
		{"tickets.note", `{"id":"a","source":"primary","text":"ok","request_id":"r"}`, "revision"},
		{"tickets.note", `{"id":"a","source":"primary","revision":"1","request_id":"r"}`, "note body"},
		{"tickets.note", `{"id":"a","source":"primary","revision":"1","request_id":"r","body":" "}`, "note body"},
		{"tickets.note", `{"id":"a","source":"primary","revision":"1","request_id":"r","text":"ok","body":""}`, "combined"},
		{"tickets.note", `{"id":"a","source":"primary","revision":"1","request_id":"r","text":"ok","author":"spoof"}`, "unknown"},
		{"tickets.note", `{"id":"a","source":"primary","revision":"1","request_id":"r","text":null}`, "null"},
		{"tickets.patch_fields", `{"id":"a","source":"primary","revision":"1","request_id":"r","set":{"ci/ready":false}}`, "field_revision"},
		{"tickets.patch_fields", `{"id":"a","source":"primary","revision":"1","request_id":"r","field_revision":"f","schema_revision":"s","set":{"ci/ready":null}}`, "boolean"},
		{"tickets.patch_fields", `{"id":"a","source":"primary","revision":"1","request_id":"r","field_revision":"f","schema_revision":"s","set":{"ci/ready":false},"unset":["ci/ready"]}`, "distinct"},
		{"tickets.update", `{"id":"a","revision":"1","request_id":"r"}`, "source"},
		{"tickets.update", `{"source":"primary","revision":"1","request_id":"r"}`, "id"},
		{"tickets.update", `{"id":"../a","source":"primary","revision":"1","request_id":"r"}`, "ticket id"},
		{"tickets.create", `{"title":"draft","source":"other"}`, "read-only"},
		{"tickets.create", `{"id":"a","title":"draft"}`, "id or revision"},
		{"tickets.create", `{"title":"draft","request_id":"bad\nid"}`, "request_id"},
		{"automations.run", `{"key":"check","options":{}}`, "request_id"},
		{"tickets.move", `{"id":"a","status":"review"}`, "supported operation"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			data := fmt.Sprintf(`{"version":2,"steps":[{"expect":[{"op":%q,"request":%s,"result":null}]}]}`, tc.op, tc.request)
			seq, err := fixture.LoadSequence(writeFixture(t, data))
			require.NoError(t, err)
			require.ErrorContains(t, seq.Begin(seq.Steps[0]), tc.want)
		})
	}
}

func TestFixtureResourceMismatch(t *testing.T) {
	f := loadFixture(t, `{"version":1,"input":{},"expect":[
		{"op":"workflows.release","request":{"id":"expected-secret","source":"primary","revision":"1","request_id":"r1"},"result":{}}
	]}`)
	opts := f.Options()
	opts.PackageFiles = map[string][]byte{}
	p, _ := loadScript(t, opts, `local k = require('kontora')
		return k.plugin{name='offline', api_version=2, doctor=function()
			local ok, err = pcall(k.workflows.release, {id='actual-secret',source='primary',revision='1',request_id='r1'})
			assert(not ok and not string.find(tostring(err), 'secret', 1, true))
			return {}
		end}`)
	_, err := p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.EqualError(t, f.Check(), "fixture expectation 1 (workflows.release): request did not match")
}

func TestFixtureValidatesResources(t *testing.T) {
	for _, tc := range []struct{ entry, want string }{
		{`{"op":"runs.delete","request":{},"result":null}`, "supported operation"},
		{`{"op":"runs.list","request":[],"result":[]}`, "JSON object"},
		{`{"op":"tickets.update","request":{"id":"a"},"result":{}}`, "request_id"},
		{`{"op":"tickets.run","request":{"id":"a","request_id":"r1","revision":1},"result":{}}`, "revision"},
		{`{"op":"runs.get","request":{},"result":{"n":9007199254740992}}`, "JSON integers"},
		{`{"op":"runs.list","request":{},"error":{"code":"busy"}}`, "message"},
		{`{"op":"runs.list","request":{},"error":{"code":"busy","message":"try later","retry_after":"-1s"}}`, "retry_after"},
		{`{"op":"runs.list","request":{},"error":{"code":"busy","message":"try later","other":1}}`, "unknown"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			data := fmt.Sprintf(`{"version":1,"input":{},"expect":[%s]}`, tc.entry)
			_, err := fixture.Load(writeFixture(t, data))
			require.ErrorContains(t, err, "fixture expectation 1")
			require.ErrorContains(t, err, tc.want)
		})
	}
}
