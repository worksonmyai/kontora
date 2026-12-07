package fixture_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/plugin/fixture"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestFixtureLoad(t *testing.T) {
	const envError = "env names must be nonempty and contain no '=' or NUL bytes; values must be strings without NUL bytes"
	tests := []struct {
		name, json, errorText string
	}{
		{"missing version", `{"input":{}}`, "version must be 1"},
		{"unsupported version", `{"version":2,"input":{}}`, "version must be 1"},
		{"missing input", `{"version":1}`, "input must be a JSON object"},
		{"null input", `{"version":1,"input":null}`, "input must be a JSON object"},
		{"array plugin settings", `{"version":1,"input":{},"plugin_with":[]}`, "plugin_with must be a JSON object"},
		{"null with", `{"version":1,"input":{},"with":null}`, "with must be a JSON object"},
		{"unknown field", `{"version":1,"input":{},"extra":true}`, "unknown"},
		{"case sensitive", `{"version":1,"Input":{}}`, "unknown"},
		{"duplicate field", `{"version":1,"input":{},"inpu\u0074":{}}`, "duplicate"},
		{"nested duplicate", `{"version":1,"input":{"foo":{"a":1,"a":2}}}`, "duplicate"},
		{"trailing data", `{"version":1,"input":{}} {}`, "after top-level value"},
		{"invalid UTF-8", "{\"version\":1,\"input\":{\"key\":\"\xff\"}}", "UTF-8"},
		{"non-string env value", `{"version":1,"input":{},"env":{"a":null}}`, envError},
		{"empty env name", `{"version":1,"input":{},"env":{"":"val"}}`, envError},
		{"env name with equals", `{"version":1,"input":{},"env":{"a=b":"val"}}`, envError},
		{"env name with NUL", `{"version":1,"input":{},"env":{"a\u0000":"val"}}`, envError},
		{"env value with NUL", `{"version":1,"input":{},"env":{"a":"val\u0000"}}`, envError},
		{"null state", `{"version":1,"input":{},"state":null}`, "state must be a JSON object"},
		{"unsafe state number", `{"version":1,"input":{},"state":{"a":9007199254740992}}`, "JSON integers"},
		{"null expect", `{"version":1,"input":{},"expect":null}`, "expect must be an array"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := fixture.Load(writeFixture(t, tc.json))
			require.ErrorContains(t, err, tc.errorText)
		})
	}
	f := loadFixture(t, `{"version":1,"input": {"n":1.0},"plugin_with":{"flag":false},"with":{}}`)
	require.JSONEq(t, `{"n":1.0}`, string(f.Input))
	require.Contains(t, string(f.Input), "1.0")
	require.JSONEq(t, `{"flag":false}`, string(f.PluginWith))
	require.JSONEq(t, `{}`, string(f.With))
	require.NoError(t, f.Check())
}

func TestFixtureFileTypeAndLimit(t *testing.T) {
	_, err := fixture.Load(t.TempDir())
	require.ErrorContains(t, err, "regular file")
	const input = `{"version":1,"input":{}}`
	f, err := fixture.Load(writeFixture(t, input+strings.Repeat(" ", (4<<20)-len(input))))
	require.NoError(t, err)
	require.NoError(t, f.Check())
	_, err = fixture.Load(writeFixture(t, input+strings.Repeat(" ", (4<<20)-len(input)+1)))
	require.ErrorContains(t, err, "exceeds 4 MiB")
}

func TestFixtureValidatesExpectations(t *testing.T) {
	tests := []struct {
		name, entry, errorText string
	}{
		{"unknown op", `{"op":"guess","request":{},"result":null}`, "supported operation"},
		{"unknown field", `{"op":"tickets.run","request":{"id":"a"},"result":null,"extra":false}`, "unknown"},
		{"missing outcome", `{"op":"tickets.run","request":{"id":"a"}}`, "exactly one"},
		{"both outcomes", `{"op":"tickets.run","request":{"id":"a"},"result":null,"error":"not available"}`, "exactly one"},
		{"null error", `{"op":"tickets.run","request":{"id":"a"},"error":null}`, "nonempty string"},
		{"null request", `{"op":"tickets.run","request":null,"result":null}`, "must be a JSON object"},
		{"null string", `{"op":"tickets.run","request":{"id":null},"result":null}`, `invalid field "id"`},
		{"unknown request field", `{"op":"tickets.run","request":{"id":"a","other":1},"result":null}`, "unknown field"},
		{"nonnull void result", `{"op":"tickets.run","request":{"id":"a"},"result":{}}`, "must be null"},
		{"null ticket result", `{"op":"tickets.get","request":{"id":"a"},"result":null}`, "must be an object"},
		{"unsafe number in result", `{"op":"tickets.get","request":{"id":"a"},"result":{"n":9007199254740992}}`, "JSON integers"},
		{"wrong list result", `{"op":"tickets.list","request":{"options":{}},"result":[null]}`, "array of objects"},
		{"bad create request shape", `{"op":"tickets.create","request":{"request":[]},"result":{}}`, `invalid field "request"`},
		{"unknown automation option", `{"op":"automations.run","request":{"key":"a","options":{"other":false}},"result":{}}`, `invalid field "options"`},
		{"wrong exec tail", `{"op":"exec","request":{"cmd":["test"],"dir":"","env":{},"stdin":"","timeout":"0s","stdout_tail":0.0},"result":{}}`, `invalid field "stdout_tail"`},
		{"wrong exec output", `{"op":"exec","request":{"cmd":["test"],"dir":"","env":{},"stdin":"","timeout":"0s","stdout_tail":0},"result":{"code":1,"stdout":null,"stderr":""}}`, `invalid field "stdout"`},
		{"wrong HTTP headers", `{"op":"http.request","request":{"method":"GET","url":"https://example.invalid","host":"example.invalid","headers":{"Accept":"*"},"body":""},"result":{}}`, `invalid field "headers"`},
		{"wrong HTTP result", `{"op":"http.request","request":{"method":"GET","url":"https://example.invalid","host":"example.invalid","headers":{},"body":""},"result":{"status":200,"headers":{},"body":"","extra":false}}`, "unknown field"},
		{"unknown HTTP error", `{"op":"http.request","request":{"method":"GET","url":"https://example.invalid","host":"example.invalid","headers":{},"body":""},"error":"other"}`, "supported transport failure"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := fixture.Load(writeFixture(t, fmt.Sprintf(`{"version":1,"input":{},"expect":[%s]}`, tc.entry)))
			require.ErrorContains(t, err, "fixture expectation 1")
			require.ErrorContains(t, err, tc.errorText)
		})
	}
}

func TestFixtureTicketAndAutomationHosts(t *testing.T) {
	f := loadFixture(t, `{"version":1,"input":{},"expect":[
		{"op":"tickets.get","request":{"id":"demo-1"},"result":{"id":"demo-1"}},
		{"op":"tickets.list","request":{"options":{}},"result":[]},
		{"op":"tickets.list","request":{"options":{"include_hidden":true}},"result":[{"id":"demo-1"}]},
		{"op":"tickets.create","request":{"request":{"title":"Test","synthetic":false}},"result":{"id":"demo-2"}},
		{"op":"tickets.note","request":{"id":"demo-2","body":"Added"},"result":null},
		{"op":"tickets.move","request":{"id":"demo-2","status":"review"},"result":null},
		{"op":"tickets.run","request":{"id":"demo-2"},"result":null},
		{"op":"automations.run","request":{"key":"check","options":{"input":{"z":[2,1],"a":null},"request_id":"event-1"}},"result":{"id":"run-1"}},
		{"op":"tickets.get","request":{"id":"missing"},"error":"ticket not found"}
	]}`)
	p := loadPlugin(t, f.Options(), `
		assert(k.tickets.get('demo-1').id == 'demo-1')
		assert(k.json.encode(k.tickets.list()) == '[]')
		assert(k.tickets.list({include_hidden=true})[1].id == 'demo-1')
		local id = k.tickets.create({synthetic=false, title='Test'}).id
		assert(id == 'demo-2')
		assert(select('#', k.tickets.note(id, 'Added')) == 0)
		k.tickets.move(id, 'review')
		k.tickets.run(id)
		local run = k.automations.run('check', {request_id='event-1', input={a=k.json.null, z={2,1}}})
		assert(run.id == 'run-1')
		local ok, err = pcall(k.tickets.get, 'missing')
		assert(not ok and string.find(err, 'ticket not found', 1, true))
		return {}
	`)
	_, err := p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.NoError(t, f.Check())
}

func TestFixtureHTTPTransport(t *testing.T) {
	f := loadFixture(t, `{"version":1,"input":{},"expect":[
		{"op":"http.request","request":{"method":"POST","url":"https://user:pass@example.invalid:8443/path?q=1","host":"override.invalid:9443","headers":{"X-Trace":["trace"],"Authorization":["Basic dXNlcjpwYXNz"]},"body":"payload"},"result":{"status":302,"headers":{"Location":["https://%zz"],"set-cookie":["a=1","b=2"],"x-tag":["first","second"]},"body":"partial","body_error":"network timeout"}},
		{"op":"http.request","request":{"method":"GET","url":"https://example.invalid:8443/path","host":"example.invalid:8443","headers":{},"body":""},"error":"connection refused"}
	]}`)
	p := loadPlugin(t, f.Options(), `
		local r = k.http.request{
			method='POST', url='https://user:pass@example.invalid:8443/path?q=1',
			headers={host='override.invalid:9443', ['x-trace']='trace'}, body='payload'
		}
		assert(r.status == 302 and r.body == 'partial' and r.body_error == 'network timeout')
		assert(r.headers.Location == 'https://%zz' and r.headers['X-Tag'] == 'first, second')
		assert(r.headers['Set-Cookie'][1] == 'a=1' and r.headers['Set-Cookie'][2] == 'b=2')
		local ok, err = pcall(k.http.request, {url='https://example.invalid:8443/path', headers={Host=''}})
		assert(not ok and string.find(err, 'before response headers: connection refused', 1, true))
		return {}
	`)
	_, err := p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.NoError(t, f.Check())
}

func TestFixtureExecOptions(t *testing.T) {
	f := loadFixture(t, `{"version":1,"input":{},"expect":[
		{"op":"exec","request":{"cmd":["never-an-executable","flag"],"dir":"/test-only-dir","env":{"PWD":"explicit","PATH":"ignored"},"stdin":"hello\n","timeout":"2m0s","stdout_tail":5},"result":{"code":7,"stdout":"hello","stderr":"warning"}},
		{"op":"exec","request":{"cmd":["also-not-an-executable"],"dir":"","env":{},"stdin":"","timeout":"0s","stdout_tail":0},"error":"scripted failure"}
	]}`)
	p := loadPlugin(t, f.Options(), `
		assert(not pcall(k.exec, {cmd={'test'}, timeout='0s'}))
		local r = k.exec{
			cmd={'never-an-executable', 'flag'}, dir='/test-only-dir', env={PATH='ignored', PWD='explicit'},
			stdin='hello\n', timeout='120s', stdout_tail=5
		}
		assert(r.code == 7 and r.stdout == 'hello' and r.stderr == 'warning')
		local ok, err = pcall(k.exec, {cmd={'also-not-an-executable'}})
		assert(not ok and string.find(err, 'scripted failure', 1, true))
		return {}
	`)
	// Doctor's deadline is shorter than the requested exec timeout.
	_, err := p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.NoError(t, f.Check())
}

func TestFixtureStickyMismatch(t *testing.T) {
	tests := []struct {
		name, expect, call, failure string
	}{
		{"wrong operation", `{"op":"tickets.get","request":{"id":"expected-secret"},"result":{}}`,
			`k.tickets.run, 'request-secret'`, "expectation 1 (tickets.get): got tickets.run"},
		{"number spelling", `{"op":"tickets.create","request":{"request":{"value":1.0}},"result":{}}`,
			`k.tickets.create, {value=1}`, "expectation 1 (tickets.create): request did not match"},
		{"array order", `{"op":"tickets.create","request":{"request":{"items":["expected-secret","request-secret"]}},"result":{}}`,
			`k.tickets.create, {items={'request-secret','expected-secret'}}`, "expectation 1 (tickets.create): request did not match"},
		{"HTTP request mismatch", `{"op":"http.request","request":{"method":"GET","url":"https://example.invalid","host":"example.invalid","headers":{"Authorization":["expected-secret"]},"body":""},"error":"transport failed"}`,
			`k.http.request, {url='https://example.invalid',headers={Authorization='request-secret'}}`, "expectation 1 (http.request): request did not match"},
		{"exec request mismatch", `{"op":"exec","request":{"cmd":["expected-secret"],"dir":"","env":{},"stdin":"","timeout":"0s","stdout_tail":0},"error":"cannot start"}`,
			`k.exec, {cmd={'request-secret'}}`, "expectation 1 (exec): request did not match"},
		{"unexpected call", ``, `k.tickets.get, 'request-secret'`, "expectation 1: unexpected tickets.get"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := loadFixture(t, fmt.Sprintf(`{"version":1,"input":{},"expect":[%s]}`, tc.expect))
			p := loadPlugin(t, f.Options(), fmt.Sprintf(`
				local ok, err = pcall(%s)
				assert(not ok and not string.find(err, 'request-secret', 1, true))
				assert(not string.find(err, 'expected-secret', 1, true))
				assert(not pcall(k.tickets.get, 'expected-secret'))
				return {}
			`, tc.call))
			_, err := p.Doctor(t.Context(), pluginwire.PluginContext{})
			require.NoError(t, err)
			err = f.Check()
			require.ErrorContains(t, err, tc.failure)
			require.NotContains(t, err.Error(), "secret")
		})
	}
}

func TestFixtureUnusedExpectation(t *testing.T) {
	f := loadFixture(t, `{"version":1,"input":{},"expect":[
		{"op":"tickets.get","request":{"id":"a"},"result":{}},
		{"op":"tickets.note","request":{"id":"a","body":"not used"},"result":null}
	]}`)
	p := loadPlugin(t, f.Options(), `k.tickets.get('a'); return {}`)
	_, err := p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.ErrorContains(t, f.Check(), "expectation 2 (tickets.note): not used (1 remaining)")
}

func TestFixtureSurvivesRuntimeReset(t *testing.T) {
	t.Setenv("LIVE_FIXTURE_CHECK", "live")
	t.Setenv("FIXTURE_EMPTY", "live")
	f := loadFixture(t, `{"version":1,"input":{},"env":{"OPENAI_API_KEY":"synthetic","FIXTURE_EMPTY":""},
		"state":{"explicit_null":null,"initial":{"ready":false}},"expect":[
			{"op":"tickets.get","request":{"id":"before"},"result":{"id":"before"}},
			{"op":"exec","request":{"cmd":["cancel"],"dir":"","env":{},"stdin":"","timeout":"0s","stdout_tail":0},"result":{"code":0,"stdout":"","stderr":""}},
			{"op":"tickets.get","request":{"id":"after"},"result":{"id":"after"}}
		]}`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := f.Options()
	dir := t.TempDir()
	opts.StateDir = dir
	scripted := opts.Exec
	opts.Exec = func(ctx context.Context, req lua.ExecRequest) (lua.ExecResult, error) {
		result, err := scripted(ctx, req)
		cancel()
		return result, err
	}
	p, desc := loadScript(t, opts, `
		local k = require('kontora')
		assert(os.getenv('OPENAI_API_KEY') == 'synthetic')
		assert(os.getenv('LIVE_FIXTURE_CHECK') == nil and os.getenv('FIXTURE_EMPTY') == nil)
		local calls = 0
		return k.plugin{name='offline', doctor=function()
			calls = calls + 1
			assert(calls == 1)
			assert(k.state.get('missing') == nil and k.state.get('explicit_null') == k.json.null)
			if k.state.get('count') == nil then
				assert(k.state.get('initial').ready == false)
				k.state.delete('initial')
				k.state.update('count', function(old) assert(old == nil); return 1 end)
				k.state.set('new_null', k.json.null)
				assert(k.tickets.get('before').id == 'before')
				k.exec{cmd={'cancel'}}
			else
				assert(k.state.get('initial') == nil and k.state.get('new_null') == k.json.null)
				assert(k.tickets.get('after').id == 'after')
				k.state.update('new_null', function(old) assert(old == k.json.null); return nil end)
				assert(k.state.get('new_null') == k.json.null)
			end
			return {}
		end}
	`)
	r := registry.New(t.Context(), "", "", "", nil, nil)
	t.Cleanup(func() { require.NoError(t, r.Close(context.Background())) })
	r.Replace(map[string]registry.Spec{"offline": {Descriptor: desc, Runtime: p}})
	_, err := r.Doctor(ctx, "offline")
	require.ErrorIs(t, err, context.Canceled)
	_, err = r.Doctor(t.Context(), "offline")
	require.NoError(t, err)
	require.NoError(t, f.Check())
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, files)
}

func TestFixtureWithNoEnvironmentDoesNotReadLiveEnvironment(t *testing.T) {
	t.Setenv("LIVE_FIXTURE_CHECK", "live")
	f := loadFixture(t, `{"version":1,"input":{}}`)
	p := loadPlugin(t, f.Options(), `assert(os.getenv('LIVE_FIXTURE_CHECK') == nil); return {}`)
	_, err := p.Doctor(t.Context(), pluginwire.PluginContext{})
	require.NoError(t, err)
	require.NoError(t, f.Check())
}

func writeFixture(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.json")
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
	return path
}

func loadFixture(t *testing.T, data string) *fixture.Fixture {
	t.Helper()
	f, err := fixture.Load(writeFixture(t, data))
	require.NoError(t, err)
	return f
}

func loadPlugin(t *testing.T, opts lua.Options, callback string) *lua.Plugin {
	t.Helper()
	p, _ := loadScript(t, opts, "local k = require('kontora'); return k.plugin{name='offline', doctor=function()\n"+callback+"\nend}")
	return p
}

func loadScript(t *testing.T, opts lua.Options, source string) (*lua.Plugin, pluginwire.Descriptor) {
	t.Helper()
	p, desc, err := lua.Load(t.Context(), fstest.MapFS{"offline.lua": {Data: []byte(source)}}, "offline.lua", opts)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Close(context.Background())) })
	return p, desc
}
