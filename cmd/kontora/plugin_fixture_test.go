package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDocumentedPluginEventFixture(t *testing.T) {
	dir := filepath.Join("..", "..", "docs", "examples", "plugins")
	stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "call", filepath.Join(dir, "status-note.lua"), "event", "--fixture", filepath.Join(dir, "status-note.json"))
	require.NoError(t, err, stderr)
	require.JSONEq(t, `{}`, stdout)
}

func TestBundledPluginFixtureIgnoresConfiguredAlias(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(config, []byte(pluginTestAgent+"plugins: {github: {path: /invalid.lua}}\n"), 0o600))
	file := filepath.Join(dir, "doctor.json")
	require.NoError(t, os.WriteFile(file, []byte(`{
  "version": 1,
  "input": {},
  "plugin_with": {"gh": "synthetic-gh"},
  "expect": [
    {"op":"exec", "request":{
      "cmd":["synthetic-gh","--version"], "dir":"", "stdin":"", "timeout":"0s", "stdout_tail":0,
      "env":{"GH_PROMPT_DISABLED":"1","GH_REPO":"","CLICOLOR_FORCE":"0","NO_COLOR":"1"}
    }, "result":{"code":1,"stdout":"","stderr":"fixture version failure"}}
  ]
}`), 0o600))
	stdout, stderr, err := runCLISeparated(t, []string{"KONTORA_CONFIG=" + config}, nil, "plugin", "call", "--fixture", file, "github", "doctor")
	require.NoError(t, err, stderr)
	require.JSONEq(t, `[{"level":"fail","name":"gh executable","detail":"gh --version exited with code 1: fixture version failure"}]`, stdout)
}

func TestPluginFixtureCalls(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.lua")
	config := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(config, []byte(pluginTestAgent+"plugins: {configured: {path: /invalid.lua}}\n"), 0o600))
	const script = `local k = require('kontora')
assert(os.getenv('KONTORA_FIXTURE_LIVE') == nil)
assert(os.getenv('KN_TEST_VALUE') == 'synthetic')
assert(os.getenv('KN_TEST_EMPTY') == nil)
local function check(plugin)
  assert(plugin.api_version == 1 and plugin.name == 'ci')
  assert(plugin.settings.required == 'example')
  assert(plugin.settings.optional == 'default')
end
return k.plugin {
  name = 'ci', api_version = 1,
  settings = {
    {name = 'required', type = 'string', required = true, default = 'unused'},
    {name = 'optional', type = 'string', default = 'default'},
  },
  waits = {{mode = 'build', default_poll = '1m', ports = {'pass'},
    settings = {
      {name = 'attempts', type = 'int', default = 3},
      {name = 'policy', type = 'string', enum = {'pass', 'fail'}},
      {name = 'delay', type = 'duration'},
    },
    probe = function(input)
      check(input.plugin)
      assert(input.settings.attempts == 3)
      return {port = 'pass', summary = input.commit or string.format('%.0f', input.poll_count)}
    end}},
  actions = {{name = 'report', ports = {'done'}, run = function(input)
    check(input.plugin)
    assert(k.state.get('present') == k.json.null)
    assert(k.state.get('absent') == nil)
    k.state.set('new', 3)
    assert(k.state.get('new') == 3)
    if input.visit_id == 'fail' then error(k.permanent('action failed')) end
    return {port = 'done'}
  end}},
  channels = {{type = 'send', secret = true, deliver = function(channel, e)
    check(channel.plugin)
    assert(channel.secret == '$DO_NOT_RESOLVE' and e.text == 'notification')
  end}},
  doctor = function(plugin)
    check(plugin)
    return {{level = 'ok', name = 'environment', detail = os.getenv('KN_TEST_VALUE')}}
  end,
  on = {status_changed = function(e)
    check(e.plugin)
    assert(e.id == 'event-1' and e.ticket_id == 'demo-1' and e.at == '2026-01-15T12:00:00Z')
    assert(e.via_plugin == false)
    return nil, 'ignored'
  end},
}`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
	fixtureFile := filepath.Join(dir, "fixture.json")
	env := []string{"KONTORA_CONFIG=" + config, "KONTORA_URL=http://127.0.0.1:1", "KONTORA_TOKEN=unused", "KONTORA_FIXTURE_LIVE=hidden", "DO_NOT_RESOLVE=hidden"}
	const eventInput = `"input":{"id":"event-1","ticket_id":"demo-1","kind":"status_changed","at":"2026-01-15T12:00:00Z"`
	const pollRangeError = "fixture input.poll_count must be an integer in [-9007199254740991, 9007199254740991]"
	const viaPluginError = "fixture input.via_plugin must be false if set"
	for _, tc := range []struct {
		name, method, fields, want, wantError string
		callbackError                         bool
	}{
		{name: "probe default", method: "probe", fields: `"input":{"commit":"abc"}`, want: `{"port":"pass","summary":"abc"}`},
		{name: "lowest safe poll count", method: "probe", fields: `"input":{"poll_count":-9007199254740991}`, want: `{"port":"pass","summary":"-9007199254740991"}`},
		{name: "highest safe poll count", method: "probe", fields: `"input":{"poll_count":9007199254740991}`, want: `{"port":"pass","summary":"9007199254740991"}`},
		{name: "poll count below range", method: "probe", fields: `"input":{"poll_count":-9007199254740992}`, wantError: pollRangeError},
		{name: "poll count above range", method: "probe", fields: `"input":{"poll_count":9007199254740992}`, wantError: pollRangeError},
		{name: "poll count error before unused expectation", method: "probe", fields: `"input":{"poll_count":9007199254740992},"expect":[{"op":"tickets.get","request":{"id":"demo-1"},"result":{}}]`, wantError: pollRangeError},
		{name: "action state", method: "action", fields: `"input":{},"state":{"present":null}`, want: `{"port":"done"}`},
		{name: "matched callback error", method: "action", fields: `"input":{"visit_id":"fail"},"state":{"present":null}`, want: `"permanent": true`, wantError: "action failed", callbackError: true},
		{name: "literal secret", method: "deliver", fields: `"input":{"channel":{"secret":"$DO_NOT_RESOLVE"},"event":{"text":"notification"}}`, want: `{}`},
		{name: "doctor", method: "doctor", fields: `"input":{}`, want: `[{"level":"ok","name":"environment","detail":"synthetic"}]`},
		{name: "event", method: "event", fields: eventInput + `}`, want: `{}`},
		{name: "event with via_plugin false", method: "event", fields: eventInput + `,"via_plugin": false }`, want: `{}`},
		{name: "missing secret", method: "deliver", fields: `"input":{"channel":{},"event":{}}`, wantError: "channel.secret must be nonempty"},
		{name: "null secret", method: "deliver", fields: `"input":{"channel":{"secret":null},"event":{}}`, wantError: "channel.secret must be a string"},
		{name: "credential reference", method: "deliver", fields: `"input":{"channel":{"secret_env":"LIVE"},"event":{}}`, wantError: "secret_env"},
		{name: "credential file", method: "deliver", fields: `"input":{"channel":{"secret_file":"/do-not-open"},"event":{}}`, wantError: "secret_file"},
		{name: "missing delivery object", method: "deliver", fields: `"input":{"channel":{}}`, wantError: "input.event must be a JSON object"},
		{name: "event needs ID", method: "event", fields: `"input":{"ticket_id":"demo-1","kind":"status_changed","at":"2026-01-15T12:00:00Z"}`, wantError: "requires id, ticket_id, and at"},
		{name: "event needs timestamp", method: "event", fields: `"input":{"id":"event-1","ticket_id":"demo-1","kind":"status_changed"}`, wantError: "requires id, ticket_id, and at"},
		{name: "non-UTC event", method: "event", fields: `"input":{"id":"event-1","ticket_id":"demo-1","kind":"status_changed","at":"2026-01-15T12:00:00-03:00"}`, wantError: "must be a UTC timestamp"},
		{name: "unsubscribed event", method: "event", fields: `"input":{"id":"event-1","ticket_id":"demo-1","kind":"ticket_created","at":"2026-01-15T12:00:00Z"}`, wantError: "does not subscribe to event"},
		{name: "plugin-sourced event", method: "event", fields: eventInput + `,"via_plugin":true}`, wantError: viaPluginError},
		{name: "event with via_plugin null", method: "event", fields: eventInput + `,"via_plugin":null}`, wantError: viaPluginError},
		{name: "event with via_plugin string", method: "event", fields: eventInput + `,"via_plugin":"false"}`, wantError: viaPluginError},
		{name: "event with via_plugin number", method: "event", fields: eventInput + `,"via_plugin":0}`, wantError: viaPluginError},
		{name: "event with via_plugin array", method: "event", fields: eventInput + `,"via_plugin":[]}`, wantError: viaPluginError},
		{name: "event with via_plugin object", method: "event", fields: eventInput + `,"via_plugin":{}}`, wantError: viaPluginError},
		{name: "event with settings", method: "event", fields: eventInput + `},"with":{}`, wantError: "with is not allowed for event"},
		{name: "settings in event input", method: "event", fields: eventInput + `,"settings":{}}`, wantError: "input.settings is not allowed; set plugin_with at the fixture root"},
		{name: "plugin context in event input", method: "event", fields: eventInput + `,"plugin":{}}`, wantError: "input.plugin is not allowed; set plugin_with at the fixture root"},
		{name: "doctor nonempty input", method: "doctor", fields: `"input":{"ticket_id":"demo-1"}`, wantError: "ticket_id"},
		{name: "settings in input", method: "action", fields: `"input":{"settings":null}`, wantError: "input.settings is not allowed"},
		{name: "plugin context in input", method: "probe", fields: `"input":{"plugin":{}}`, wantError: "input.plugin is not allowed"},
		{name: "undefined mode", method: "probe", fields: `"input":{"mode":"missing"}`, wantError: "is not declared"},
		{name: "unknown field", method: "probe", fields: `"input":{},"with":{"unknown":true}`, wantError: `unknown with field "unknown"`},
		{name: "wrong type", method: "probe", fields: `"input":{},"with":{"attempts":"3"}`, wantError: "must have type int"},
		{name: "enum", method: "probe", fields: `"input":{},"with":{"policy":"retry"}`, wantError: "must be one of"},
		{name: "duration", method: "probe", fields: `"input":{},"with":{"delay":"someday"}`, wantError: "must have type duration"},
		{name: "unsafe int", method: "probe", fields: `"input":{},"with":{"attempts":9007199254740992}`, wantError: "must be an integer in"},
		{name: "required with default", method: "probe", fields: `"input":{}`, wantError: "with.required is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pluginWith := `,"plugin_with":{"required":"example"}`
			if tc.name == "required with default" {
				pluginWith = ""
			}
			body := fmt.Sprintf(`{"version":1,"env":{"KN_TEST_VALUE":"synthetic","KN_TEST_EMPTY":""},%s%s}`, tc.fields, pluginWith)
			require.NoError(t, os.WriteFile(fixtureFile, []byte(body), 0o600))
			stdout, stderr, err := runCLISeparated(t, env, nil, "plugin", "call", path, tc.method, "--fixture", fixtureFile)
			switch {
			case tc.callbackError:
				requirePluginExit1(t, err, stdout+stderr)
				require.Contains(t, stdout, tc.want)
				require.Contains(t, stdout, tc.wantError)
			case tc.wantError != "":
				requirePluginExit1(t, err, stdout+stderr)
				require.Empty(t, stdout)
				require.Contains(t, stderr, tc.wantError)
				require.NotContains(t, stderr, "fixture expectation")
			default:
				require.NoError(t, err, stderr)
				require.JSONEq(t, tc.want, stdout)
			}
		})
	}
	stdout, stderr, err := runCLISeparated(t, env, nil, "plugin", "call", "configured", "doctor", "--fixture", fixtureFile)
	requirePluginExit1(t, err, stdout+stderr)
	require.Empty(t, stdout)
	require.Contains(t, stderr, `unknown bundled plugin "configured"`)
	require.NoFileExists(t, filepath.Join(dir, "state.json"))
}

func TestPluginFixtureRejectsInvalidInvocation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.json")
	script := filepath.Join(dir, "check.lua")
	require.NoError(t, os.WriteFile(script, []byte(`local k = require('kontora')
return k.plugin {name = 'check', doctor = function()
  return {{level = 'ok', name = 'baseline', detail = ''}}
end}`), 0o600))
	const valid = `{"version":1,"input":{}}`
	for _, tc := range []struct {
		name, fixture, flag, wantError string
	}{
		{name: "baseline", fixture: valid},
		{name: "empty flag", fixture: valid, flag: "--fixture=", wantError: "--fixture requires a file path"},
		{name: "empty config", fixture: valid, flag: "--config=", wantError: "--fixture cannot be combined with --config"},
		{name: "empty input", fixture: valid, flag: "--input=", wantError: "--fixture cannot be combined with --input"},
		{name: "empty with", fixture: valid, flag: "--with=", wantError: "--fixture cannot be combined with --with"},
		{name: "empty plugin with", fixture: valid, flag: "--plugin-with=", wantError: "--fixture cannot be combined with --plugin-with"},
		{name: "empty state dir", fixture: valid, flag: "--state-dir=", wantError: "--fixture cannot be combined with --state-dir"},
		{name: "missing version", fixture: `{"input":{}}`, wantError: "fixture"},
		{name: "unsupported version", fixture: `{"version":2,"input":{}}`, wantError: "fixture"},
		{name: "missing input", fixture: `{"version":1}`, wantError: "fixture"},
		{name: "null input", fixture: `{"version":1,"input":null}`, wantError: "fixture"},
		{name: "unknown member", fixture: `{"version":1,"input":{},"unexpected":true}`, wantError: "fixture"},
		{name: "duplicate member", fixture: `{"version":1,"input":{},"input":{}}`, wantError: "fixture"},
		{name: "duplicate nested member", fixture: `{"version":1,"input":{"secret":"x","secret":"y"}}`, wantError: "fixture"},
		{name: "trailing value", fixture: valid + ` {}`, wantError: "fixture"},
		{name: "invalid UTF-8", fixture: `{"version":1,"input":{"text":"` + "\xff" + `"}}`, wantError: "fixture"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, []byte(tc.fixture), 0o600))
			args := []string{"plugin", "call", script, "doctor"}
			if tc.flag != "--fixture=" {
				args = append(args, "--fixture", path)
			}
			if tc.flag != "" {
				args = append(args, tc.flag)
			}
			stdout, stderr, err := runCLISeparated(t, nil, nil, args...)
			if tc.wantError == "" {
				require.NoError(t, err, stdout+stderr)
				require.JSONEq(t, `[{"level":"ok","name":"baseline","detail":""}]`, stdout)
				require.Empty(t, stderr)
				return
			}
			requirePluginExit1(t, err, stdout+stderr)
			require.Empty(t, stdout)
			require.Contains(t, stderr, tc.wantError)
		})
	}
	stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "call", "github", "event")
	requirePluginExit1(t, err, stdout+stderr)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "event requires --fixture")
}

func TestPluginFixtureCaughtMismatchDoesNotRunExec(t *testing.T) {
	dir := t.TempDir()
	path, file := filepath.Join(dir, "try.lua"), filepath.Join(dir, "fixture.json")
	marker := filepath.Join(dir, "unexpected-file")
	source := fmt.Sprintf(`local k = require('kontora')
return k.plugin {name = 'try', doctor = function()
  pcall(k.exec, {cmd = {'/usr/bin/touch', %q}, stdin = 'private-input'})
  return {}
end}`, marker)
	require.NoError(t, os.WriteFile(path, []byte(source), 0o600))
	require.NoError(t, os.WriteFile(file, []byte(`{"version":1,"input":{}}`), 0o600))
	stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "call", path, "doctor", "--fixture", file)
	requirePluginExit1(t, err, stdout+stderr)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "expectation 1")
	require.NotContains(t, stderr, "private-input")
	require.NotContains(t, stderr, marker)
	require.NoFileExists(t, marker)
}
