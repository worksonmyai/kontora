package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestShowConfigNotificationStatusIntent(t *testing.T) {
	for _, tc := range []struct {
		name string
		list []string
	}{
		{name: "unset"},
		{name: "off", list: []string{}},
		{name: "statuses", list: []string{"paused", "waiting"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.LoadReader(strings.NewReader("agents:\n  claude:\n    binary: claude\nprojects:\n  work:\n    path: /repos/work\n"))
			require.NoError(t, err)
			cfg.Notifications.DefaultStatuses = tc.list
			project := cfg.Projects["work"]
			project.Notify = tc.list
			cfg.Projects["work"] = project
			var out strings.Builder
			require.NoError(t, ShowConfig(cfg, &out))
			reloaded, err := config.LoadReader(strings.NewReader(out.String()))
			require.NoError(t, err)
			assert.Equal(t, tc.list, []string(reloaded.Notifications.DefaultStatuses))
			assert.Equal(t, tc.list, []string(reloaded.Projects["work"].Notify))
			assert.Equal(t, tc.list, []string(cfg.Notifications.DefaultStatuses))
			assert.Equal(t, tc.list, []string(cfg.Projects["work"].Notify))
			if tc.list == nil {
				assert.NotContains(t, out.String(), "default_statuses:")
				assert.NotContains(t, out.String(), "notify:")
			} else if len(tc.list) == 0 {
				assert.Contains(t, out.String(), "default_statuses: []")
				assert.Contains(t, out.String(), "notify: []")
			}
		})
	}
}

func TestShowConfigPluginSettings(t *testing.T) {
	const input = `
agents: {claude: {binary: claude}}
plugins:
  probe: {with: {private: plugin-secret, public: "plugin\Nlabel\x7f"}}
notifications:
  channels:
    ci: {type: probe/notify, with: {private: channel-secret, public: "channel\Nlabel\x7f"}}
pipelines:
  work:
    version: 2
    entry: check
    nodes:
      - {id: check, type: wait, mode: probe/status, timeout: 1h, with: {private: wait-secret, public: "wait\Nlabel\x7f"}}
      - {id: publish, type: action, mode: probe/publish, with: {private: action-secret, public: "action\Nlabel\x7f"}}
      - {id: end, type: end, status: done}
    edges:
      - {from: {node: check, port: timeout}, to: publish}
      - {from: {node: publish, port: success}, to: end}
`
	fields := []pluginwire.Field{{Name: "private", Type: "string", Sensitive: true}, {Name: "public", Type: "string"}}
	describe := func(context.Context, string, string) (pluginwire.Descriptor, error) {
		return pluginwire.Descriptor{
			Settings:     fields,
			ChannelTypes: []pluginwire.ChannelTypeDescriptor{{Type: "notify", Fields: fields}},
			WaitModes:    []pluginwire.WaitModeDescriptor{{Mode: "status", DefaultPoll: "1m", MinPoll: "30s", Fields: fields}},
			Actions:      []pluginwire.ActionDescriptor{{Name: "publish", Ports: []string{"success"}, Fields: fields}},
		}, nil
	}
	resolver := config.WithCatalogResolver(catalog.Resolver(t.Context(), describe))
	cfg, err := config.LoadReader(strings.NewReader(input), resolver)
	require.NoError(t, err)
	var out strings.Builder
	require.NoError(t, ShowConfig(cfg, &out))
	reloaded, err := config.LoadReader(strings.NewReader(out.String()), resolver)
	require.NoError(t, err)
	for scope, raw := range map[string][]byte{
		"plugin": reloaded.Plugins["probe"].With, "channel": reloaded.Notifications.Channels["ci"].With,
		"wait": reloaded.Pipelines["work"].Graph.Nodes[0].With, "action": reloaded.Pipelines["work"].Graph.Nodes[1].With,
	} {
		require.NotContains(t, out.String(), scope+"-secret")
		require.Contains(t, string(raw), scope+"\u0085label\u007f")
	}
	require.Equal(t, 4, strings.Count(out.String(), RedactedToken))
	require.Contains(t, string(cfg.Plugins["probe"].With), "plugin-secret")
	require.Contains(t, string(cfg.Notifications.Channels["ci"].With), "channel-secret")
	require.Contains(t, string(cfg.Pipelines["work"].Graph.Nodes[0].With), "wait-secret")
	require.Contains(t, string(cfg.Pipelines["work"].Graph.Nodes[1].With), "action-secret")
}

func TestPluginProviderConfigAndDoctor(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TEST_CI_CREDENTIAL", "test-bearer-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET /status", r.Method+" "+r.RequestURI)
		assert.Equal(t, "Bearer test-bearer-token", r.Header.Get("Authorization"))
		fmt.Fprint(w, "server ready")
	}))
	t.Cleanup(server.Close)
	const script = `local k = require('kontora')
return k.plugin{name='demo', api_version=2, permissions={'provider.http:ci','provider.exec:checks'},
  doctor=function()
    local response=k.http.request{provider='ci',path='/status'}
    return {{level='ok',name='Checks',detail=response.body}}
  end}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ci.lua"), []byte(script), 0o600))
	path := filepath.Join(dir, "config.yaml")
	binary := filepath.Join(dir, "missing-checks")
	data := fmt.Appendf(nil, `agents: {claude: {binary: claude}}
plugins_dir: %q
plugins:
  forge:
    package: ci.lua
    providers:
      http: {ci: {origin: %q, methods: [GET], credential: TEST_CI_CREDENTIAL}}
      exec: {checks: {binary: %q, args: [[private-arg]], env: {MODE: private-env}}}
`, dir, server.URL, binary)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	cfg, err := configload.LoadPluginConfig(path)
	require.NoError(t, err)
	var out strings.Builder
	require.NoError(t, ShowConfig(cfg, &out))
	require.Contains(t, out.String(), server.URL)
	require.Contains(t, out.String(), binary)
	require.Equal(t, 3, strings.Count(out.String(), RedactedToken))
	for _, secret := range []string{"private-arg", "private-env", "TEST_CI_CREDENTIAL", "test-bearer-token"} {
		require.NotContains(t, out.String(), secret)
	}
	require.Equal(t, "private-env", cfg.Plugins["forge"].Providers.Exec["checks"].Env["MODE"])
	out.Reset()
	check := func(level, name, detail string) { fmt.Fprintln(&out, level, name, detail) }
	_, callbacks, err := resolveDoctorPlugins(t.Context(), cfg, true, t.TempDir(), check)
	require.NoError(t, err)
	checkDoctorCallbacks(t.Context(), "", "dev", callbacks, check)
	require.Contains(t, out.String(), `OK Plugin "forge": Checks server ready`)
	require.Contains(t, out.String(), `OK Plugin "forge" provider.http:ci allowed methods: GET`)
	require.Contains(t, out.String(), `WARN Plugin "forge" provider.exec:checks configured binary is missing or not executable`)
	require.NotContains(t, out.String(), "test-bearer-token")
	require.NotContains(t, out.String(), "private-")
	out.Reset()
	failed, err := CallPlugin(t.Context(), &out, io.Discard, path, "forge", "doctor", PluginCallOptions{})
	require.NoError(t, err)
	require.False(t, failed, out.String())
	require.Contains(t, out.String(), "server ready")
	out.Reset()
	t.Setenv("TEST_CI_CREDENTIAL", "")
	checkPluginProviders("forge", cfg.Plugins["forge"].Providers, check)
	require.Contains(t, out.String(), "WARN forge provider.http:ci configured credential is missing or empty")
	require.NotContains(t, out.String(), "TEST_CI_CREDENTIAL")
}

func TestShowConfig(t *testing.T) {
	cfg := &config.Config{
		TicketsDir: "~/org/tickets",
		Web:        config.Web{Token: config.WebTokenSource{Literal: "web-token-value"}},
		Notifications: config.Notifications{
			Channels: map[string]config.NotifyChannel{
				"tg": {Type: config.NotifyTelegram, SecretEnv: "KONTORA_TELEGRAM_TOKEN", ChatID: "42"},
				"hook": {
					Type:    config.NotifyWebhook,
					URL:     "https://hooks.example.com/services/T000/B111/xoxb-url-secret",
					Headers: map[string]string{"Authorization": "Bearer header-secret", "X-Team": "platform"},
				},
			},
			Default: []string{"tg"},
		},
	}

	var out strings.Builder
	require.NoError(t, ShowConfig(cfg, &out))
	got := out.String()

	assert.Contains(t, got, RedactedToken)
	assert.NotContains(t, got, "web-token-value")

	// A channel names where its credential lives; the value is resolved by the
	// daemon and never enters the struct this prints.
	assert.Contains(t, got, "KONTORA_TELEGRAM_TOKEN")
	assert.NotContains(t, got, "secret:", "the rejected-by-name field must not read as one to fill in")

	// A header is where a bearer token or an API key is written, and the path
	// of a webhook URL is the whole credential for a Slack-style hook. This
	// output is what people paste into issues.
	assert.NotContains(t, got, "header-secret")
	assert.NotContains(t, got, "xoxb-url-secret")
	assert.Contains(t, got, "https://hooks.example.com/", "the host says where it posts")
	assert.Contains(t, got, "X-Team", "a header name still shows, only its value is hidden")

	assert.Equal(t, "web-token-value", cfg.Web.Token.Literal, "printing must not mutate the caller's config")
	assert.Equal(t, "Bearer header-secret", cfg.Notifications.Channels["hook"].Headers["Authorization"],
		"printing must not mutate the caller's channels")
}
