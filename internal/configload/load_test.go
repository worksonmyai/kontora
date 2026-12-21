package configload

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const draft = `
agents: {claude: {binary: claude}}
plugins_dir: /edited
plugins: {ci: {path: probe.lua, with: {token: placeholder}}}
notifications:
  channels:
    build: {type: ci/notify, with: {unrecognized: true}}
pipelines:
  work:
    version: 2
    entry: wait
    nodes:
      - {id: wait, type: wait, mode: ci/checks, timeout: 1h, with: {unrecognized: true}}
      - {id: finish, type: end, status: done}
    edges:
      - {from: {node: wait, port: pass}, to: finish}
      - {from: {node: wait, port: timeout}, to: finish}
`

func TestLoadRemoteDraft(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "daemon-only-token")
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"accepts descriptor-dependent settings and port", "", "", ""},
		{"accepts missing daemon token file", "agents:", fmt.Sprintf("web: {token: {file: %q}}\nagents:", missing), ""},
		{"rejects relative token file", "agents:", "web: {token: {file: daemon-only-token}}\nagents:", "web.token"},
		{"rejects unknown YAML field", "with: {token: placeholder}", "environment: {}", "field environment not found"},
		{"rejects unknown alias", "mode: ci/checks", "mode: missing/checks", `plugin "missing" is not configured`},
		{"requires timeout", ", timeout: 1h", "", "timeout is required for plugin wait modes"},
		{"rejects explicit zero timeout", "timeout: 1h", "timeout: 0s", "timeout must be positive for plugin wait modes"},
		{"requires nonnegative poll", "timeout: 1h", "timeout: 1h, poll: -1s", "poll must be nonnegative"},
		{"requires timeout edge", "      - {from: {node: wait, port: timeout}, to: finish}\n", "", `port "timeout": missing destination`},
		{"rejects reserved port", "port: pass", "port: released", `unknown port "released"`},
		{"rejects duplicate port", "port: pass", "port: timeout", "duplicate edge"},
		{"rejects unknown target", "port: pass}, to: finish", "port: pass}, to: missing", `edge target "missing": unknown node`},
		{"still checks reachability", "    edges:", "      - {id: unused, type: end, status: done}\n    edges:", `unreachable node "unused"`},
		{"rejects null-tagged edge", "{from: {node: wait, port: pass}, to: finish}", "!!null {from: {node: wait, port: pass}, to: finish, too: finish}", "a mapping cannot use the null tag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadRemoteDraft(strings.NewReader(strings.Replace(draft, tc.old, tc.replacement, 1)))
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestLoadDaemonConnection(t *testing.T) {
	t.Setenv(config.TicketsDirEnvVar, "")
	t.Setenv(config.LegacyTicketsDirEnvVar, "/legacy-board")
	t.Setenv(config.ServerTokenEnvVar, "server-only")
	t.Setenv("KONTORA_TOKEN", "remote-only")
	path := filepath.Join(t.TempDir(), "config.yaml")
	_, err := LoadDaemonConnection(path)
	require.ErrorIs(t, err, config.ErrNotFound)

	// The daemon must not accept this draft, but the client can use its
	// connection details without decoding pipelines or opening plugin scripts.
	input := `
connection: &connection {host: localhost, token: on-disk, port: 4321}
web:
  <<: [*connection, {port: 1234}]
  allowed_hosts: broken
  theme: [invalid]
  theme: also-invalid
tickets_dir: /file-board
default_agent: missing
default_agent: still-missing
pipelines: [wrong shape]
plugins: {ci: {path: missing.lua}}
`
	require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
	cfg, err := LoadDaemonConnection(path)
	require.NoError(t, err)
	require.Equal(t, "/file-board", cfg.TicketsDir)
	require.Equal(t, config.Web{Enabled: new(true), Host: "localhost", Port: 4321, Token: config.WebTokenSource{Literal: "on-disk"}}, cfg.Web)
	require.Empty(t, cfg.Plugins)
	_, err = Load(path)
	require.Error(t, err)
	_, err = LoadPluginConfig(path)
	require.Error(t, err)

	require.Equal(t, config.LegacyTicketsDirEnvVar, cfg.ApplyEnvOverrides())
	require.Equal(t, "/legacy-board", cfg.TicketsDir)
	t.Setenv(config.TicketsDirEnvVar, " /preferred-board ")
	require.Equal(t, config.TicketsDirEnvVar, cfg.ApplyEnvOverrides())
	require.Equal(t, "/preferred-board", cfg.TicketsDir)
	require.Equal(t, "on-disk", cfg.Web.Token.Literal)
}

func TestLoadDaemonConnectionDefaultsAndValidation(t *testing.T) {
	for _, tc := range []struct{ name, input, wantErr string }{
		{"defaults", "{}", ""},
		{"explicitly disabled", "web: {enabled: false, port: 0}", ""},
		{"root and web merges", "<<: {tickets_dir: /merged-board}\nweb: {<<: {host: localhost, port: 1234}, port: 4321}", ""},
		{"malformed YAML", "web: {port: 23", "parsing daemon connection settings"},
		{"invalid web block", "web: [off]", "parsing daemon connection settings"},
		{"invalid enabled", "web: {enabled: [false]}", "parsing daemon connection settings"},
		{"invalid host", "web: {host: [localhost]}", "parsing daemon connection settings"},
		{"invalid board", "tickets_dir: [board]", "parsing daemon connection settings"},
		{"duplicate web block", "web: {}\nweb: {}", "already defined"},
		{"duplicate web port", "web: {port: 1234, port: 4321}", "already defined"},
		{"duplicate merged token", "web: {<<: {token: first, token: second}}", "already defined"},
		{"recursive web merge", "web: &web {<<: *web}", "contains itself"},
		{"invalid web merge", "web: {<<: false}", "map merge requires map"},
		{"invalid port type", "web: {port: abc}", "parsing daemon connection settings"},
		{"negative port", "web: {port: -1}", "web.port must be between"},
		{"oversized port", "web: {port: 65536}", "web.port must be between"},
		{"invalid token", `web: {token: "secret\nvalue"}`, "web.token contains an invalid HTTP header character"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.input), 0o600))
			cfg, err := LoadDaemonConnection(path)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.NotContains(t, err.Error(), "secret")
				return
			}
			require.NoError(t, err)
			strict, err := LoadReader(strings.NewReader("agents: {claude: {binary: claude}}\n" + strings.TrimSuffix(tc.input, "{}")))
			require.NoError(t, err)
			require.Equal(t, strict.TicketsDir, cfg.TicketsDir)
			require.Equal(t, strict.Web.Enabled, cfg.Web.Enabled)
			require.Equal(t, strict.Web.Host, cfg.Web.Host)
			require.Equal(t, strict.Web.Port, cfg.Web.Port)
		})
	}
}

const validScript = `return require("kontora").plugin {name = "ci", version = "1"}`

func TestLoadScripts(t *testing.T) {
	for _, tc := range []struct{ name, entry, script, wantErr string }{
		{"script", "{path: my-ci.lua}", validScript, ""},
		{"missing", "{path: my-ci.lua}", "", "no such file"},
		{"syntax", "{path: my-ci.lua}", "\nlocal =", "my-ci.lua:2"},
		{"bundled", "{}", "", `unknown bundled plugin "ci"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := filepath.Join(dir, "my-ci.lua")
			if tc.script != "" {
				require.NoError(t, os.WriteFile(script, []byte(tc.script), 0o600))
			}
			path := filepath.Join(dir, "config.yaml")
			input := "agents: {claude: {binary: claude}}\nplugins_dir: " + dir + "\nplugins: {ci: " + tc.entry + "}\n"
			require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
			cfg, plugins, err := (Loader{}).LoadPlugins(t.Context(), path)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, plugins)
				if tc.name == "syntax" {
					require.ErrorContains(t, err, fmt.Sprintf(`loading plugin "ci": %s:2:`, script))
					require.Equal(t, 1, strings.Count(err.Error(), script))
					require.Equal(t, 1, strings.Count(err.Error(), `"ci"`))
					var failure *catalog.ScriptError
					require.ErrorAs(t, err, &failure)
					require.Equal(t, "ci", failure.Name)
					require.Equal(t, script, failure.Path)
				}
				return
			}
			require.NoError(t, err)
			defer plugins.Close()
			_, err = cfg.PluginCatalog().PluginSettings("ci")
			require.NoError(t, err)
			require.Equal(t, script, plugins["ci"].Path)
			require.Equal(t, "ci", plugins["ci"].Descriptor.Name)
			require.NotNil(t, plugins["ci"].Runtime)
		})
	}
}

func TestConfiguredArchiveLease(t *testing.T) {
	dir := t.TempDir()
	plugins := filepath.Join(dir, "plugins")
	source := filepath.Join(dir, "ci.lua")
	archive := filepath.Join(dir, "ci.tar")
	const script = `local k = require('kontora')
return k.plugin{name='ci', api_version=2, permissions={'provider.exec:checks'},
  doctor=function()
    k.exec{profile='checks',args={'inspect'}}
    return {}
  end}`
	require.NoError(t, os.WriteFile(source, []byte(script), 0o600))
	digest, err := packagefs.Pack(source, archive)
	require.NoError(t, err)
	relative, err := packagefs.Install(archive, digest, plugins)
	require.NoError(t, err)
	path := filepath.Join(plugins, relative)
	entry := config.Plugin{Package: relative}
	_, err = LoadConfigured(t.Context(), "ci", path, entry, lua.Options{})
	require.ErrorContains(t, err, "no provider binding")
	require.NoError(t, packagefs.Uninstall(plugins, digest, ""), "failed validation leaked a lease")
	entry.Providers.Exec = map[string]pluginwire.ExecProfile{"checks": {Binary: "/opt/checks", Args: [][]string{{"inspect"}}}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = LoadConfigured(ctx, "ci", path, entry, lua.Options{})
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, packagefs.Uninstall(plugins, digest, ""), "failed worker load leaked a lease")

	started, resume := make(chan struct{}), make(chan struct{})
	plugin, err := LoadConfigured(t.Context(), "ci", path, entry, lua.Options{
		Exec: func(context.Context, lua.ExecRequest) (lua.ExecResult, error) {
			close(started)
			<-resume
			return lua.ExecResult{}, nil
		},
	})
	require.NoError(t, err)
	r := registry.New(t.Context(), "test", "dev", "", nil, nil)
	defer r.Close(context.Background())
	require.True(t, r.Replace(map[string]registry.Spec{"ci": plugin.Spec(entry)}))
	sibling, err := LoadConfigured(t.Context(), "other", path, entry, lua.Options{})
	require.NoError(t, err)
	require.NoError(t, sibling.Runtime.Close(t.Context()))
	require.ErrorIs(t, packagefs.Uninstall(plugins, digest, ""), syscall.EWOULDBLOCK)

	done := make(chan error, 1)
	go func() {
		_, err := r.Doctor(t.Context(), "ci")
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("doctor returned before provider call: %v", err)
	}
	replaced := r.Replace(nil)
	backup := filepath.Join(dir, "backup.tar")
	err = packagefs.Uninstall(plugins, digest, backup)
	close(resume)
	require.True(t, replaced)
	require.ErrorIs(t, err, syscall.EWOULDBLOCK, "retirement must not release a running generation")
	require.NoError(t, r.Close(t.Context()))
	require.NoError(t, packagefs.Uninstall(plugins, digest, backup))
	require.NoFileExists(t, path)
}

func TestConfiguredProviderBindings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.lua")
	const source = `local k = require('kontora')
return k.plugin{name='ci', api_version=2, permissions={'provider.exec:checks'},
  doctor=function()
    local r = k.exec{profile='checks',args={'inspect','owner/repo'}}
    return {{level='ok',name='Checks',detail=r.stdout}}
  end}`
	require.NoError(t, os.WriteFile(path, []byte(source), 0o600))
	const binding = `exec: {checks: {binary: /opt/checks, args: [[inspect, "{repo}"]], env: {MODE: quiet}}}`
	for _, tc := range []struct{ name, policy, wantErr string }{
		{"missing", "", "no provider binding for provider.exec:checks"},
		{"wrong name", strings.Replace(binding, "checks:", "other:", 1), "no provider binding for provider.exec:checks"},
		{"extra", binding + ", http: {ci: {origin: https://ci.example.org, methods: [GET]}}", `unrequested HTTP provider "ci"`},
		{"matching", binding, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := fmt.Sprintf("agents: {claude: {binary: claude}}\nplugins_dir: %q\nplugins: {demo: {package: ci.lua, providers: {%s}}}\n", dir, tc.policy)
			cfg, err := LoadReader(strings.NewReader(input))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				var failure *catalog.ScriptError
				require.ErrorAs(t, err, &failure)
				require.Equal(t, "demo", failure.Name)
				return
			}
			require.NoError(t, err)
			entry := cfg.Plugins["demo"]
			require.Empty(t, entry.Grants)
			plugin, err := LoadConfigured(t.Context(), "demo", path, entry, lua.Options{
				Exec: func(_ context.Context, req lua.ExecRequest) (lua.ExecResult, error) {
					if strings.Join(req.Args, " ") != "/opt/checks inspect owner/repo" || req.Env["MODE"] != "quiet" {
						return lua.ExecResult{}, fmt.Errorf("unexpected executable profile")
					}
					return lua.ExecResult{Stdout: "ready"}, nil
				},
			})
			require.NoError(t, err)
			defer plugin.Runtime.Close(context.Background())
			require.NotEmpty(t, plugin.Descriptor.PackageIdentity)
			require.Equal(t, plugin.Spec(entry).PackageIdentity(), plugin.Descriptor.PackageIdentity)
			entry.Providers.Exec["checks"].Env["MODE"] = "edited"
			replacement, err := LoadConfigured(t.Context(), "demo", path, entry, lua.Options{})
			require.NoError(t, err)
			require.NoError(t, replacement.Runtime.Close(t.Context()))
			require.NotEqual(t, plugin.Descriptor.PackageIdentity, replacement.Descriptor.PackageIdentity)
			require.Equal(t, []string{"provider.exec:checks"}, plugin.Grants)
			require.Equal(t, "quiet", plugin.Providers.Exec["checks"].Env["MODE"])
			rows, err := plugin.Runtime.Doctor(t.Context(), pluginwire.PluginContext{})
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, "ready", rows[0].Detail)
		})
	}
	entry := config.Plugin{Package: path, Grants: []string{"provider.exec:checks"}}
	_, err := LoadConfigured(t.Context(), "demo", path, entry, lua.Options{})
	require.ErrorContains(t, err, "bind named providers")
	local, err := LoadConfigured(t.Context(), "", path, config.Plugin{Package: path}, lua.Options{})
	require.NoError(t, err, "offline author tools can inspect an unbound package")
	require.NoError(t, local.Runtime.Close(t.Context()))
}

func TestLoadPluginWebViews(t *testing.T) {
	dir := t.TempDir()
	const source = `return require('kontora').plugin {
  name = 'script-name', version = '1',
  web_views = {
    {id='review-ci', kind='human_review_queue', label='Review CI'},
    {id='review', kind='human_review_queue', label='Review outcomes'},
  },
}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "review.lua"), []byte(source), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "none.lua"), []byte(validScript), 0o600))
	path := filepath.Join(dir, "config.yaml")
	input := fmt.Sprintf(`agents: {claude: {binary: claude}}
plugins_dir: %q
plugins:
  z-review: {path: review.lua}
  a-review: {path: review.lua}
  b-none: {path: none.lua}
`, dir)
	require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
	cfg, plugins, err := (Loader{}).LoadPlugins(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(plugins.Close)

	const kind = pluginwire.WebViewKindHumanReviewQueue
	want := []config.PluginWebViewInfo{
		{Plugin: "a-review", ID: "review", Kind: kind, Label: "Review outcomes"},
		{Plugin: "a-review", ID: "review-ci", Kind: kind, Label: "Review CI"},
		{Plugin: "z-review", ID: "review", Kind: kind, Label: "Review outcomes"},
		{Plugin: "z-review", ID: "review-ci", Kind: kind, Label: "Review CI"},
	}
	views := cfg.PluginWebViews()
	require.Equal(t, want, views)
	views[0].Label = "Not applied"
	plugins["a-review"].Descriptor.WebViews[1].Label = "Not applied either"
	require.Equal(t, want, cfg.PluginWebViews())

	draft, err := LoadRemoteDraft(strings.NewReader(input))
	require.NoError(t, err)
	require.Equal(t, []config.PluginWebViewInfo{}, draft.PluginWebViews())
}

const stateScript = `local k = require('kontora')
return k.plugin {name = 'ci', waits = {{
	mode = 'test', ports = {'pass'}, default_poll = '1s', min_poll = '1s',
	probe = function(input)
		if input.ticket_id ~= '' then k.state.set('value', input.ticket_id) end
		return {summary = k.state.get('value')}
	end,
}}}`

func TestLoadPluginStateCaseDistinctAcrossReloads(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "probe.lua"), []byte(stateScript), 0o600))
	path := filepath.Join(dir, "config.yaml")
	load := func(t *testing.T, entries string) Plugins {
		t.Helper()
		input := fmt.Sprintf("agents: {claude: {binary: claude}}\nplugins_dir: %q\nplugins: {%s}\n", dir, entries)
		require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
		_, plugins, err := (Loader{}).LoadPlugins(t.Context(), path)
		require.NoError(t, err)
		t.Cleanup(plugins.Close)
		return plugins
	}
	keys := []string{"ci", "CI", "Ci", "café", "cafe\u0301"}
	folded := make(map[string]bool)
	for _, key := range keys {
		stateDir := strings.ToLower(pluginStateDir(dir, key))
		require.NotContains(t, folded, stateDir)
		folded[stateDir] = true
	}
	require.True(t, t.Run("save", func(t *testing.T) {
		var entries []string
		for _, key := range keys {
			entries = append(entries, key+": {path: probe.lua}")
		}
		plugins := load(t, strings.Join(entries, ", "))
		for _, key := range keys {
			_, err := plugins[key].Runtime.Probe(t.Context(), lua.ProbeInput{Mode: "test", TicketID: key})
			require.NoError(t, err)
		}
	}))
	data, err := os.ReadFile(filepath.Join(dir, "ci", "state.json"))
	require.NoError(t, err)
	require.JSONEq(t, `{"value":"ci"}`, string(data))

	for _, key := range keys {
		t.Run("reload/"+key, func(t *testing.T) {
			plugins := load(t, key+": {path: probe.lua}")
			got, err := plugins[key].Runtime.Probe(t.Context(), lua.ProbeInput{Mode: "test"})
			require.NoError(t, err)
			require.Equal(t, key, got.Summary)
		})
	}
}

func TestLoadPluginStatePreservesSymlinkParent(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "actual")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "nested"), 0o700))
	require.NoError(t, os.Symlink("actual/nested", filepath.Join(root, "link")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "probe.lua"), []byte(stateScript), 0o600))
	path := filepath.Join(root, "config.yaml")
	pluginsDir := root + "/link/.."
	input := fmt.Sprintf("agents: {claude: {binary: claude}}\nplugins_dir: %q\nplugins: {ci: {path: probe.lua}}\n", pluginsDir)
	require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
	_, plugins, err := (Loader{}).LoadPlugins(t.Context(), path)
	require.NoError(t, err)
	defer plugins.Close()
	require.Equal(t, pluginsDir+"/probe.lua", plugins["ci"].Path)
	_, err = plugins["ci"].Runtime.Probe(t.Context(), lua.ProbeInput{Mode: "test", TicketID: "actual"})
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(dir, "ci", "state.json"))
	require.NoError(t, err)
	require.JSONEq(t, `{"value":"actual"}`, string(data))
	require.NoDirExists(t, filepath.Join(root, "ci"))
}

func TestWatchScriptPaths(t *testing.T) {
	for _, tc := range []struct{ name, script, wantErr string }{
		{"before any script access", validScript, ""},
		{"script fails to load", "local =", "syntax error"},
		{"descriptor fails config validation", `return require('kontora').plugin {
			name = 'ci', version = '1', settings = {{name = 'token', type = 'string', required = true, default = 'unused'}}
		}`, `plugin "first": with.token is required`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			first, later := filepath.Join(dir, "first.lua"), filepath.Join(dir, "later.lua")
			path := filepath.Join(dir, "config.yaml")
			input := fmt.Sprintf("agents: {claude: {binary: claude}}\nplugins_dir: %q\nplugins: {first: {path: first.lua}, later: {path: later.lua}}\n", dir)
			require.NoError(t, os.WriteFile(path, []byte(input), 0o600))

			var watched []string
			loader := Loader{WatchScripts: func(paths []string) {
				watched = append(watched, paths...)
				require.NoError(t, os.WriteFile(first, []byte(tc.script), 0o600))
				require.NoError(t, os.WriteFile(later, []byte(validScript), 0o600))
			}}
			_, plugins, err := loader.LoadPlugins(t.Context(), path)
			defer plugins.Close()
			require.Equal(t, []string{first, later}, watched)
			if tc.wantErr == "" {
				require.NoError(t, err)
				require.Len(t, plugins, 2)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, plugins)
			}
		})
	}
}

func TestWatchScriptPathWithUnresolvableSibling(t *testing.T) {
	path := filepath.Join(t.TempDir(), "later.lua")
	input := fmt.Sprintf("agents: {claude: {binary: claude}}\nplugins_dir: relative\nplugins: {first: {path: first.lua}, later: {path: %q}}\n", path)
	var watched []string
	loader := Loader{WatchScripts: func(paths []string) { watched = append(watched, paths...) }}
	_, err := loader.LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "plugins_dir must be absolute")
	var candidate *config.PluginCandidateError
	require.ErrorAs(t, err, &candidate)
	require.Equal(t, "first", candidate.Name)
	require.Equal(t, "first.lua", candidate.Path)
	require.Equal(t, []string{path}, watched)
}

func TestLoadDiskScriptFileTypes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create func(*testing.T, string)
		valid  bool
	}{
		{"directory", func(t *testing.T, path string) { require.NoError(t, os.Mkdir(path, 0o700)) }, false},
		{"fifo", func(t *testing.T, path string) { require.NoError(t, syscall.Mkfifo(path, 0o600)) }, false},
		{"symlink to fifo", func(t *testing.T, path string) {
			target := filepath.Join(filepath.Dir(path), "pipe")
			require.NoError(t, syscall.Mkfifo(target, 0o600))
			require.NoError(t, os.Symlink(target, path))
		}, false},
		{"symlink to regular file", func(t *testing.T, path string) {
			target := filepath.Join(filepath.Dir(path), "target.lua")
			require.NoError(t, os.WriteFile(target, []byte(validScript), 0o600))
			require.NoError(t, os.Symlink(target, path))
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ci.lua")
			tc.create(t, path)
			input := fmt.Sprintf("agents: {claude: {binary: claude}}\nplugins: {ci: {path: %q}}\n", path)
			_, err := LoadReader(strings.NewReader(input))
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "plugin script must be a regular file")
			var failure *catalog.ScriptError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, path, failure.Path)
		})
	}
}

func TestLoadWithDescribe(t *testing.T) {
	const input = `agents: {claude: {binary: claude}}
plugins_dir: /edited
plugins: {ci: {path: probe.lua}}
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
	_, err := config.LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "plugin configuration requires a catalog resolver")

	var describedPath string
	var watched []string
	loader := Loader{
		WatchScripts: func(paths []string) { watched = paths },
		PluginsDir:   "/running",
		Describe: func(_ context.Context, _, path string) (pluginwire.Descriptor, error) {
			require.Equal(t, []string{path}, watched)
			describedPath = path
			return pluginwire.Descriptor{}, nil
		},
	}
	cfg, err := loader.Load(path)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(filepath.Dir(path), "lock"), cfg.DaemonLockPath())
	require.Equal(t, "/running/probe.lua", describedPath)
	require.Equal(t, "/edited", cfg.PluginsDir)

	describedPath = ""
	require.NoError(t, loader.Validate(cfg))
	require.Equal(t, "/running/probe.lua", describedPath)

	describedPath, watched = "", nil
	_, err = loader.LoadReader(strings.NewReader(strings.Replace(input, "/edited", "relative", 1)))
	require.ErrorContains(t, err, "plugins_dir must be absolute")
	var candidate *config.PluginCandidateError
	require.ErrorAs(t, err, &candidate)
	require.Equal(t, "ci", candidate.Name)
	require.Equal(t, "probe.lua", candidate.Path)
	require.Empty(t, describedPath)
	require.Equal(t, []string{"/running/probe.lua"}, watched)
}
