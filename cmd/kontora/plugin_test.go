package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/configload"
)

const pluginTestAgent = "agents: {claude: {binary: 'true'}}\n"

func TestPluginAuthorCommands(t *testing.T) {
	dir := t.TempDir()
	const wait = `local k = require('kontora')
return k.plugin {
  name = 'ci', version = '1',
  waits = {{mode = 'build', default_poll = '1m', min_poll = '5s', ports = {'pass'},
    probe = function(input)
      if input.commit == 'bad' then error(k.permanent('build unavailable')) end
      return {port = 'pass', summary = input.settings.job .. ':' .. input.commit}
    end}},
  doctor = function(plugin) return {{level='ok', name='ci', detail=plugin.name}} end,
}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ci.lua"), []byte(wait), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "invalid.lua"), []byte(strings.Replace(wait, "{'pass'}", "{'timeout'}", 1)), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.lua"), []byte("local = 1"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "unsupported.lua"), []byte(strings.Replace(wait, "version = '1'", "version = '1', api_version = 2", 1)), 0o600))
	cfgPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, fmt.Appendf(nil, pluginTestAgent+"plugins_dir: %q\nplugins: {configured-ci: {path: ci.lua}, broken: {path: broken.lua}}\n", dir), 0o600))
	for _, tc := range []struct {
		name string
		args []string
		want []string
		fail bool
	}{
		{"describe a file", []string{"describe", "ci.lua"}, []string{`"name": "ci"`, `"mode": "build"`}, false},
		{"describe configured name", []string{"describe", "configured-ci", "--config", cfgPath}, []string{`"name": "ci"`}, false},
		{"check warning", []string{"check", "ci.lua"}, []string{"Warning:", "min_poll 5s", "OK:"}, false},
		{"check invalid port", []string{"check", "invalid.lua"}, []string{"build", "timeout"}, true},
		{"check syntax error", []string{"check", "broken.lua"}, []string{"broken.lua:1:"}, true},
		{"check unsupported API version", []string{"check", "unsupported.lua"}, []string{"api_version must be the Lua number 1"}, true},
		{"probe", []string{"call", "ci.lua", "probe", "--with", `{"job":"build"}`, "--input", `{"commit":"abc"}`}, []string{`"port": "pass"`, `"summary": "build:abc"`}, false},
		{"probe error", []string{"call", "ci.lua", "probe", "--input", `{"commit":"bad"}`}, []string{`"error":`, "build unavailable", `"permanent": true`}, true},
		{"probe rejects bad input", []string{"call", "ci.lua", "probe", "--input", `{"comit":"abc"}`}, []string{`unknown field "comit"`}, true},
		{"doctor configured name", []string{"call", "configured-ci", "doctor", "--config", cfgPath}, []string{`"detail": "configured-ci"`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runCLIInDir(t, dir, nil, nil, append([]string{"plugin"}, tc.args...)...)
			if tc.fail {
				requirePluginExit1(t, err, out)
			} else {
				require.NoError(t, err, out)
			}
			for _, text := range tc.want {
				require.Contains(t, out, text)
			}
		})
	}
}

func TestPluginWaitDeclarationLoaders(t *testing.T) {
	const script = `return require('kontora').plugin{name='ci', api_version=%d,
  waits={{mode='checks', default_poll='1m', ports={'pass'}, %s,
    probe=function() return {port='pass'} end}}}`
	const guidance = `wait mode "checks": API 2 does not support needs; declare inputs and bind them on the node`
	fixture := filepath.Join(t.TempDir(), "steps.json")
	require.NoError(t, os.WriteFile(fixture, []byte(`{"version":2,"steps":[{"method":"probe","result":{"port":"pass"}}]}`), 0o600))
	for _, tc := range []struct {
		name, declaration, wantErr string
		api                        int
	}{
		{"supported inputs", `inputs={'commit','delivery.commit'}`, "", 2},
		{"legacy needs in package", `needs={'commit'}`, guidance, 2},
		{"mixed declarations", `inputs={'commit'}, needs={'worktree'}`, guidance, 2},
		{"legacy script", `needs={'commit','worktree'}`, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "plugin.lua")
			require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, script, tc.api, tc.declaration), 0o600))
			target, source := path, "path"
			commands := []string{"check", "describe"}
			if tc.api == 2 {
				target, source = dir, "package"
				commands = append(commands, "schema", "test")
			}
			for _, command := range commands {
				t.Run(command, func(t *testing.T) {
					args := []string{"plugin", command, target}
					if command == "test" {
						args = append(args, fixture)
					}
					out, stderr, err := runCLISeparated(t, nil, nil, args...)
					if tc.wantErr != "" {
						requirePluginExit1(t, err, stderr)
						require.Contains(t, stderr, tc.wantErr)
						require.Empty(t, out)
						return
					}
					require.NoError(t, err, stderr)
					if command == "describe" || command == "schema" {
						require.Contains(t, out, `"mode": "checks"`)
					} else {
						require.Contains(t, out, "OK:")
					}
				})
			}
			t.Run("config", func(t *testing.T) {
				text := fmt.Sprintf(pluginTestAgent+"plugins: {ci: {%s: %q}}\n", source, target)
				cfg, err := configload.LoadReader(strings.NewReader(text))
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
					return
				}
				require.NoError(t, err)
				wait, err := cfg.PluginCatalog().WaitMode("ci/checks")
				require.NoError(t, err)
				if tc.api == 2 {
					require.Equal(t, []string{"commit", "delivery.commit"}, wait.Inputs)
				} else {
					require.Equal(t, []string{"commit", "worktree"}, wait.Needs)
				}
			})
		})
	}
}

func TestDocumentedPluginExample(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "examples", "plugins", "build-status.lua")
	const invalidURL = "api_url must be an absolute HTTP or HTTPS URL without a query or fragment"
	for _, tc := range []struct {
		name, base, requestPath, body, want, wantError string
		status                                         int
		permanent                                      bool
	}{
		{name: "passed", base: "$server", requestPath: "/builds/linux/abc123", status: http.StatusOK,
			body: `{"state":"passed"}`, want: `{"port":"pass","summary":"Build passed"}`},
		{name: "failed", base: "$server/ci/", requestPath: "/ci/builds/linux/abc123", status: http.StatusOK,
			body: `{"state":"failed","detail":"unit tests failed"}`,
			want: `{"port":"fail","summary":"Build failed","output":"unit tests failed"}`},
		{name: "not found", base: "$server", requestPath: "/builds/linux/abc123", status: http.StatusNotFound,
			wantError: "Build API returned HTTP 404"},
		{name: "query", base: "$server/api?format=json", wantError: invalidURL, permanent: true},
		{name: "fragment", base: "$server/api#status", wantError: invalidURL, permanent: true},
		{name: "relative URL", base: "/ci", wantError: invalidURL, permanent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.status == 0 || r.Method != http.MethodGet || r.URL.RequestURI() != tc.requestPath {
					t.Errorf("unexpected build request: %s %s", r.Method, r.URL.RequestURI())
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			base := strings.Replace(tc.base, "$server", srv.URL, 1)
			stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "call", path, "probe",
				"--plugin-with", fmt.Sprintf(`{"api_url":%q}`, base),
				"--with", `{"job":"linux"}`, "--input", `{"commit":"abc123"}`)
			if tc.wantError != "" {
				requirePluginExit1(t, err, stderr+stdout)
				var result struct {
					Error     string `json:"error"`
					Permanent bool   `json:"permanent"`
				}
				require.NoError(t, json.Unmarshal([]byte(stdout), &result))
				require.Contains(t, result.Error, tc.wantError)
				require.Equal(t, tc.permanent, result.Permanent)
				return
			}
			require.NoError(t, err, stderr)
			require.JSONEq(t, tc.want, stdout)
		})
	}
}

func TestPluginTemplates(t *testing.T) {
	for _, tc := range []struct {
		name, flag, method, input, want string
	}{
		{"wait", "--wait", "probe", "", `{"port":"pass","summary":"example check passed"}`},
		{"default", "", "probe", "", `{"port":"pass","summary":"example check passed"}`},
		{"channel", "--channel", "deliver", `{"event":{"text":"hello from the template"}}`, `{}`},
		{"action", "--action", "action", "", `{"port":"done","summary":"example action completed"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "script.lua")
			args := []string{"plugin", "new", path}
			if tc.flag != "" {
				args = append(args, tc.flag)
			}
			out, err := runCLI(t, nil, args...)
			require.NoError(t, err, out)
			out, err = runCLI(t, nil, "plugin", "check", path)
			require.NoError(t, err, out)
			require.Contains(t, out, "OK:")
			stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "call", path, tc.method, "--input", tc.input)
			require.NoError(t, err, stderr)
			require.JSONEq(t, tc.want, stdout)
			if tc.method == "deliver" {
				require.Contains(t, stderr, "hello from the template")
			}
		})
	}
	t.Run("no clobber", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "existing.lua")
		require.NoError(t, os.WriteFile(path, []byte("-- keep this file\n"), 0o600))
		out, err := runCLI(t, nil, "plugin", "new", "--channel", path)
		requirePluginExit1(t, err, out)
		require.Contains(t, out, "file exists")
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "-- keep this file\n", string(data))
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, 1, "failed publication should remove staging files")
	})
	for _, flags := range [][]string{{"--wait", "--channel"}, {"--action", "--wait"}, {"--channel", "--action"}} {
		t.Run("conflicting flags "+fmt.Sprint(flags), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "conflict.lua")
			out, err := runCLI(t, nil, append([]string{"plugin", "new", path}, flags...)...)
			requirePluginExit1(t, err, out)
			require.Contains(t, out, "use only one of --wait, --channel, or --action")
			require.NoFileExists(t, path)
		})
	}
}

func TestPluginLocalTargetResolution(t *testing.T) {
	dir := t.TempDir()
	const script = `local k = require('kontora')
return k.plugin {name=%q, doctor=function(plugin)
  return {{level='ok', name='identity', detail=plugin.name}}
end}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ci.lua"), fmt.Appendf(nil, script, "disk-ci"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "configured.lua"), fmt.Appendf(nil, script, "configured-ci"), 0o600))
	cfgPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, fmt.Appendf(nil, pluginTestAgent+"plugins_dir: %q\nplugins: {ci.lua: {path: configured.lua}}\n", dir), 0o600))
	invalidCfg := filepath.Join(dir, "invalid.yaml")
	require.NoError(t, os.WriteFile(invalidCfg, []byte("["), 0o600))
	for _, tc := range []struct {
		name, target, config, descriptor, identity string
	}{
		{"configured key wins", "ci.lua", cfgPath, "configured-ci", "ci.lua"},
		{"explicit relative path bypasses config", "./ci.lua", invalidCfg, "disk-ci", "disk-ci"},
		{"absolute path bypasses config", filepath.Join(dir, "ci.lua"), cfgPath, "disk-ci", "disk-ci"},
		{"bare filename fallback", "ci.lua", filepath.Join(dir, "missing.yaml"), "disk-ci", "disk-ci"},
		{"bare filename not configured", "configured.lua", cfgPath, "configured-ci", "configured-ci"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runCLIInDir(t, dir, nil, nil, "plugin", "describe", tc.target, "--config", tc.config)
			require.NoError(t, err, out)
			require.Contains(t, out, `"name": "`+tc.descriptor+`"`)
			out, err = runCLIInDir(t, dir, nil, nil, "plugin", "call", tc.target, "doctor", "--config", tc.config)
			require.NoError(t, err, out)
			require.JSONEq(t, fmt.Sprintf(`[{"level":"ok","name":"identity","detail":%q}]`, tc.identity), out)
		})
	}
	out, err := runCLIInDir(t, dir, nil, nil, "plugin", "describe", "ci.lua", "--config", invalidCfg)
	requirePluginExit1(t, err, out)
	require.Contains(t, out, "parsing config")
}

func TestPluginCallSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "script.lua")
	const script = `local k = require('kontora')
local function detail(settings) return settings.shared .. ':' .. (settings.extra or '-') end
return k.plugin {
  name = 'settings',
  settings = {{name='shared', type='string', default='plugin-default'}},
  waits = {{mode='wait', ports={'pass'}, default_poll='1m',
    settings={{name='shared', type='string', default='wait-default'}},
    probe=function(input)
      assert(input.plugin.api_version == nil)
      print('probe print', detail(input.plugin.settings))
      k.log.debug('probe debug', {settings=detail(input.settings)})
      if input.commit == 'fail' then error(k.retry_after('5s', 'try again')) end
      return {port='pass', summary=detail(input.plugin.settings) .. '/' .. detail(input.settings)}
    end}},
  channels = {{type='send',
    settings={{name='shared', type='string', default='channel-default'}},
    deliver=function(channel)
      assert(channel.plugin.api_version == nil)
      k.log.info('delivery settings', {plugin=detail(channel.plugin.settings), channel=detail(channel.settings)})
    end}},
  doctor=function(plugin)
    assert(plugin.api_version == nil)
    return {{level='ok', name='settings', detail=detail(plugin.settings)}}
  end,
}`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
	cfgPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, fmt.Appendf(nil, pluginTestAgent+"plugins_dir: %q\nplugins: {ci: {path: script.lua, with: {shared: configured, extra: from-config}}}\n", dir), 0o600))
	for _, tc := range []struct {
		name, target, method string
		flags                []string
		stdout               string
		stderr               []string
	}{
		{"probe defaults and input settings", path, "probe", []string{"--input", `{"settings":{"extra":"from-input"},"plugin":{"settings":{"shared":"ignored"}}}`},
			`{"port":"pass","summary":"plugin-default:-/wait-default:from-input"}`, []string{"probe print", "probe debug", "level=DEBUG"}},
		{"probe separate settings", path, "probe", []string{"--plugin-with", `{"shared":"plugin"}`, "--with", `{"shared":"wait"}`, "--input", `{"settings":{"extra":"ignored"}}`},
			`{"port":"pass","summary":"plugin:-/wait:-"}`, nil},
		{"deliver separate settings", path, "deliver", []string{"--with", `{"shared":"channel"}`, "--plugin-with", `{"shared":"plugin"}`},
			`{}`, []string{"delivery settings", "channel=channel:-", "plugin=plugin:-"}},
		{"configured settings", "ci", "probe", nil,
			`{"port":"pass","summary":"configured:from-config/wait-default:-"}`, nil},
		{"empty object replaces configured settings", "ci", "probe", []string{"--plugin-with", `{}`},
			`{"port":"pass","summary":"plugin-default:-/wait-default:-"}`, nil},
		{"doctor plugin-with", "ci", "doctor", []string{"--plugin-with", `{"shared":"explicit"}`},
			`[{"level":"ok","name":"settings","detail":"explicit:-"}]`, nil},
		{"doctor with alias", "ci", "doctor", []string{"--with", `{"shared":"legacy"}`},
			`[{"level":"ok","name":"settings","detail":"legacy:-"}]`, nil},
		{"empty legacy with is omitted", "ci", "doctor", []string{"--with", ""},
			`[{"level":"ok","name":"settings","detail":"configured:from-config"}]`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"plugin", "call", tc.target, tc.method, "--config", cfgPath}, tc.flags...)
			stdout, stderr, err := runCLISeparated(t, nil, nil, args...)
			require.NoError(t, err, stderr)
			require.JSONEq(t, tc.stdout, stdout)
			for _, want := range tc.stderr {
				require.Contains(t, stderr, want)
			}
		})
	}
	for _, tc := range []struct {
		name, method string
		flags        []string
		want         string
	}{
		{"doctor rejects both flags", "doctor", []string{"--with", `{}`, "--plugin-with", `{}`}, "either --plugin-with or --with, not both"},
		{"doctor rejects reverse order", "doctor", []string{"--plugin-with", `{}`, "--with", `{}`}, "either --plugin-with or --with, not both"},
		{"doctor rejects both even if with is empty", "doctor", []string{"--with", "", "--plugin-with", `{}`}, "either --plugin-with or --with, not both"},
		{"doctor rejects input", "doctor", []string{"--input", `{}`}, "not --input"},
		{"plugin-with rejects null", "probe", []string{"--plugin-with", `null`}, "--plugin-with must be a JSON object"},
		{"plugin-with rejects empty flag", "deliver", []string{"--plugin-with", ""}, "--plugin-with must be a JSON object"},
		{"with still rejects arrays", "probe", []string{"--with", `[]`}, "--with must be a JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := runCLISeparated(t, nil, nil, append([]string{"plugin", "call", path, tc.method}, tc.flags...)...)
			requirePluginExit1(t, err, stderr)
			require.Empty(t, stdout)
			require.Contains(t, stderr, tc.want)
		})
	}
	t.Run("callback failure keeps stdout JSON", func(t *testing.T) {
		stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "call", path, "probe", "--input", `{"commit":"fail"}`)
		requirePluginExit1(t, err, stdout+stderr)
		var result map[string]string
		require.NoError(t, json.Unmarshal([]byte(stdout), &result), stdout)
		require.Contains(t, result["error"], "try again")
		require.Equal(t, "5s", result["retry_after"])
		require.Contains(t, stderr, "probe print")
		require.Contains(t, stderr, "probe debug")
	})
}

func TestPluginCallInputSettingsShape(t *testing.T) {
	const script = `local k = require('kontora')
local fields = {{name='required_in_config', type='string', required=true}%s}
return k.plugin {
  name='ci',
  waits={{mode='build', ports={'pass'}, default_poll='1m', settings=fields,
    probe=function(input) k.log.info('callback ran'); return {port='pass'} end}},
  channels={{type='send', settings=fields,
    deliver=function(channel) k.log.info('callback ran') end}},
}`
	for _, descriptor := range []struct{ name, fields string }{
		{"without defaults", ""},
		{"with defaults", `, {name='value', type='string', default='default'}`},
	} {
		t.Run(descriptor.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "script.lua")
			require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, script, descriptor.fields), 0o600))
			for _, call := range []struct{ method, input, field, want string }{
				{"probe", `{"settings":%s}`, "settings", `{"port":"pass"}`},
				{"deliver", `{"channel":{"settings":%s}}`, "channel.settings", `{}`},
			} {
				for _, tc := range []struct {
					name, value string
					override    bool
					invalid     bool
				}{
					{"omitted", "", false, false},
					{"empty object", `{}`, false, false},
					{"descriptor checks are config-only", `{"required_in_config":true,"extra":"value"}`, false, false},
					{"null", `null`, false, true},
					{"array", `[]`, false, true},
					{"scalar", `"text"`, false, true},
					{"overridden array", `[]`, true, false},
				} {
					if descriptor.fields != "" && tc.value != `null` && !tc.override {
						continue
					}
					t.Run(call.method+"/"+tc.name, func(t *testing.T) {
						args := []string{"plugin", "call", path, call.method}
						if tc.value != "" {
							args = append(args, "--input", fmt.Sprintf(call.input, tc.value))
						}
						if tc.override {
							args = append(args, "--with", `{}`)
						}
						stdout, stderr, err := runCLISeparated(t, nil, nil, args...)
						if tc.invalid {
							requirePluginExit1(t, err, stdout+stderr)
							require.Empty(t, stdout)
							require.Contains(t, stderr, "--input "+call.field+" must be a JSON object")
							require.NotContains(t, stderr, "callback ran")
							return
						}
						require.NoError(t, err, stderr)
						require.JSONEq(t, call.want, stdout)
						require.Contains(t, stderr, "callback ran")
					})
				}
			}
		})
	}
}

func TestPluginCallDoctorRows(t *testing.T) {
	for _, tc := range []struct{ name, row, want, wantErr string }{
		{"valid failure", `{level='fail', name='Health', detail=''}`, `[{"level":"fail","name":"Health","detail":""}]`, ""},
		{"incomplete row", `{level='ok', name='Health'}`, "", "doctor row 1: detail must be a string"},
		{"unknown level", `{level='info', name='Health', detail=''}`, "", `unknown level "info"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "script.lua")
			script := `return require('kontora').plugin {name='ci', doctor=function() return {` + tc.row + `} end}`
			require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
			stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "call", path, "doctor")
			if tc.wantErr != "" {
				requirePluginExit1(t, err, stdout+stderr)
				var result map[string]string
				require.NoError(t, json.Unmarshal([]byte(stdout), &result), stdout)
				require.Contains(t, result["error"], tc.wantErr)
				return
			}
			require.NoError(t, err, stderr)
			require.JSONEq(t, tc.want, stdout)
		})
	}
}

func TestPluginCallSelectors(t *testing.T) {
	dir := t.TempDir()
	noTypes := filepath.Join(dir, "no-types.lua")
	require.NoError(t, os.WriteFile(noTypes, []byte(`return require('kontora').plugin {name='empty'}`), 0o600))
	multiple := filepath.Join(dir, "multiple.lua")
	const script = `local k = require('kontora')
local function wait(mode)
  return {mode=mode, ports={'pass'}, default_poll='1m',
    probe=function(input) return {port='pass', summary=input.plugin.name .. ':' .. mode} end}
end
return k.plugin {
  name='org/ci', waits={wait('first'), wait('second')}, channels={
    {type='one', deliver=function() k.log.info('one called') end},
    {type='two', deliver=function() k.log.info('two called') end},
  },
  settings={{name='prefix', type='string', default='unset'}},
  actions={
    {name='report', ports={'done'}, settings={{name='label', type='string', default='default'}},
      run=function(i)
        return {port='done', summary=i.plugin.settings.prefix .. i.settings.label, output=i.mode .. ':' .. i.invocation_id}
      end},
    {name='broken', ports={'done'}, run=function() return {port='unknown'} end},
  },
  doctor=function(plugin) return {{level='ok', name='identity', detail=plugin.name}} end,
}`
	require.NoError(t, os.WriteFile(multiple, []byte(script), 0o600))
	out, err := runCLI(t, nil, "plugin", "check", multiple)
	require.NoError(t, err, out)
	for _, tc := range []struct {
		name, path, method, input, stderr string
	}{
		{"zero wait modes", noTypes, "probe", "", "defines no wait modes; cannot run probe"},
		{"zero channel types", noTypes, "deliver", `{"channel":{"type":"missing"}}`, "defines no channel types; cannot run deliver"},
		{"ambiguous wait mode", multiple, "probe", "", "set mode in --input"},
		{"ambiguous channel type", multiple, "deliver", "", "set channel.type in --input"},
		{"zero actions", noTypes, "action", "", "defines no actions; cannot run action"},
		{"ambiguous action", multiple, "action", "", "set mode in --input"},
		{"unknown action input field", multiple, "action", `{"mode":"report","poll_count":1}`, `unknown field "poll_count"`},
		{"action wrong namespace", multiple, "action", `{"mode":"other/report"}`, `must select a type of plugin "org/ci"`},
		{"wrong namespace", multiple, "deliver", `{"channel":{"type":"other/two"}}`, `must select a type of plugin "org/ci"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "call", tc.path, tc.method, "--input", tc.input)
			requirePluginExit1(t, err, stderr)
			require.Empty(t, stdout)
			require.Contains(t, stderr, tc.stderr)
		})
	}
	stdout, stderr, err := runCLISeparated(t, nil, nil, "plugin", "call", multiple, "probe", "--input", `{"mode":"second"}`)
	require.NoError(t, err, stderr)
	require.JSONEq(t, `{"port":"pass","summary":"org/ci:second"}`, stdout)
	stdout, stderr, err = runCLISeparated(t, nil, nil, "plugin", "call", multiple, "deliver", "--input", `{"channel":{"type":"org/ci/two"}}`)
	require.NoError(t, err, stderr)
	require.JSONEq(t, `{}`, stdout)
	require.Contains(t, stderr, "two called")
	stdout, stderr, err = runCLISeparated(t, nil, nil, "plugin", "call", multiple, "action",
		"--input", `{"mode":"org/ci/report","invocation_id":"local-1","settings":{"label":"ignored"}}`,
		"--plugin-with", `{"prefix":"test "}`, "--with", `{"label":"report"}`)
	require.NoError(t, err, stderr)
	require.JSONEq(t, `{"port":"done","summary":"test report","output":"org/ci/report:local-1"}`, stdout)
	stdout, stderr, err = runCLISeparated(t, nil, nil, "plugin", "call", multiple, "action", "--input", `{"mode":"broken"}`)
	requirePluginExit1(t, err, stdout+stderr)
	require.Empty(t, stderr)
	require.Contains(t, stdout, `"error":`)
	require.Contains(t, stdout, `returned undeclared port \"unknown\"`)
	stdout, stderr, err = runCLISeparated(t, nil, nil, "plugin", "call", multiple, "doctor")
	require.NoError(t, err, stderr)
	require.JSONEq(t, `[{"level":"ok","name":"identity","detail":"org/ci"}]`, stdout)
}

func requirePluginExit1(t *testing.T, err error, output string) {
	t.Helper()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, output)
	require.Equal(t, 1, exit.ExitCode(), output)
}

func TestPluginCallState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.lua")
	script := `local k = require('kontora')
return k.plugin {name='ci', version='1', doctor=function()
  local count = (k.state.get('count') or 0) + 1
  k.state.set('count', count)
  return {{level='ok', name='count', detail=tostring(count)}}
end}`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
	stateDir := filepath.Join(dir, "state")
	for _, tc := range []struct{ dir, count string }{{"", "1"}, {"", "1"}, {stateDir, "1"}, {stateDir, "2"}} {
		out, err := runCLI(t, nil, "plugin", "call", path, "doctor", "--state-dir", tc.dir)
		require.NoError(t, err, out)
		require.Contains(t, out, `"detail": "`+tc.count+`"`)
	}
}

func TestPluginDaemonCommandsWithBrokenScript(t *testing.T) {
	dir := t.TempDir()
	var reloaded atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/config":
			fmt.Fprintf(w, `{"tickets_dir":%q}`, dir)
		case "GET /api/plugins":
			fmt.Fprint(w, `[{"name":"my ci","status":"error","last_error":"ci.lua:1: syntax error","calls":3}]`)
		case "POST /api/plugins/my ci/reload":
			reloaded.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := filepath.Join(dir, "config.yaml")
	host, port, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	config := fmt.Sprintf(pluginTestAgent+"tickets_dir: %q\nweb: {host: %q, port: %s}\nplugins_dir: %q\nplugins: {'my ci': {path: ci.lua}}\n", dir, host, port, dir)
	require.NoError(t, os.WriteFile(cfgPath, []byte(config), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ci.lua"), []byte("local = 1"), 0o600))
	out, err := runCLI(t, nil, "plugin", "list", "--config", cfgPath)
	require.NoError(t, err, out)
	require.Contains(t, out, `"status": "error"`)
	require.Contains(t, out, `"calls": 3`)
	out, err = runCLI(t, nil, "plugin", "reload", "my ci", "--config", cfgPath)
	require.NoError(t, err, out)
	require.True(t, reloaded.Load())
}
