package configload

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestLoadPluginEvents(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
		return path
	}
	const topic = `topics={build={version=1, fields={{name='commit', type='string', required=true}}}},`
	write("source.lua", `return require('kontora').plugin{name='source', api_version=2,
		required_features={'plugin_events'}, permissions={'events.publish:build'}, `+topic+`
		commands={{id='send', label='Send', scope='board', run=function() end}}}`)
	const consumer = `return require('kontora').plugin{name='consumer', api_version=2,
		permissions={'events.subscribe:build'}, ` + topic + `
		subscriptions={{id='record', topic='build', durable=true, handle=function() end}},
		waits={{mode='checks', inputs={'delivery.commit'}, ports={'pass'}, default_poll='1m', probe=function() end}}}`
	write("consumer.lua", consumer)
	path := write("config.yaml", fmt.Sprintf(`agents: {claude: {binary: claude}}
plugins_dir: %q
plugins:
  ci:
    package: source.lua
    grants: [events.publish:build]
    event_routes: {build: [gate/record, log/record]}
  gate:
    package: consumer.lua
    grants: [events.subscribe:build]
    webhooks: {push: {subscription: record, secret_env: TEST_HOOK_KEY, wake_mode: checks}}
  log: {package: consumer.lua, grants: [events.subscribe:build]}
  idle: {package: consumer.lua}
`, dir))
	loader := Loader{}
	cfg, plugins, err := loader.LoadPlugins(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(plugins.Close)
	require.Len(t, plugins, 4)
	require.Empty(t, plugins["idle"].Grants)
	require.Nil(t, cfg.Plugins["idle"].Webhooks)
	require.Equal(t, []string{"gate/record", "log/record"}, cfg.Plugins["ci"].EventRoutes["build"])
	require.Equal(t, "TEST_HOOK_KEY", cfg.Plugins["gate"].Webhooks["push"].SecretEnv)
	require.Nil(t, cfg.Plugins["log"].Webhooks)
	require.Equal(t, []string{"events.subscribe:build"}, plugins["gate"].Grants)

	write("consumer.lua", strings.Replace(consumer, "version=1", "version=2", 1))
	require.ErrorContains(t, loader.Validate(cfg), "contract mismatch")
	_, rejected, err := loader.LoadPlugins(t.Context(), path)
	require.ErrorContains(t, err, "contract mismatch")
	require.Nil(t, rejected)
	var candidate *config.PluginCandidateError
	require.ErrorAs(t, err, &candidate)
	require.Equal(t, "ci", candidate.Name)
	require.Equal(t, 1, plugins["gate"].Descriptor.Topics["build"].Version)
}

func TestPluginEventBindings(t *testing.T) {
	const input = `agents: {claude: {binary: claude}}
plugins_dir: /fake
plugins:
  ci: {package: source, grants: [events.publish:build], event_routes: {build: [gate/record]}}
  gate: {package: receiver, grants: [events.subscribe:build]}
`
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"no publish grant", "events.publish:build", "", "requires grant events.publish:build"},
		{"no subscribe grant", "events.subscribe:build", "", "missing grant for events.subscribe:build"},
		{"unrouted", ", event_routes: {build: [gate/record]}", "", "no event_routes entry"},
		{"self", "gate/record", "ci/record", "cannot route events to itself"},
		{"unknown plugin", "gate/record", "other/record", `plugin "other" is not configured`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Replace(input, tc.old, tc.replacement, 1)
			_, err := LoadRemoteDraft(strings.NewReader(text))
			require.ErrorContains(t, err, tc.want)
			_, err = eventLoader(eventDescriptors()).LoadReader(strings.NewReader(text))
			require.ErrorContains(t, err, tc.want)
		})
	}
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"publisher without bindings", ", grants: [events.publish:build], event_routes: {build: [gate/record]}", "", "missing grant for events.publish:build"},
		{"unknown subscriber", "gate/record", "gate/other", `unknown subscription "other"`},
		{"lifecycle handler", "gate/record", "gate/note", "durable topic subscription"},
		{"unrequested grant", "events.subscribe:build", "events.subscribe:build, events.subscribe:other", "did not request events.subscribe:other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadRemoteDraft(strings.NewReader(strings.Replace(input, tc.old, tc.replacement, 1)))
			require.NoError(t, err)
			require.ErrorContains(t, eventLoader(eventDescriptors()).Validate(cfg), tc.want)
		})
	}
	for _, tc := range []struct {
		name, want string
		change     func(pub, sub *pluginwire.Descriptor)
	}{
		{"no publish request", "did not request events.publish:build", func(pub, _ *pluginwire.Descriptor) { pub.Permissions = nil }},
		{"no subscribe request", "requires permission events.subscribe:build", func(_, sub *pluginwire.Descriptor) { sub.Permissions = nil }},
		{"wrong topic", `expects topic "test"`, func(_, sub *pluginwire.Descriptor) {
			sub.Topics["test"] = sub.Topics["build"]
			sub.Permissions = append(sub.Permissions, "events.subscribe:test")
			sub.Subscriptions[0].Topic = "test"
		}},
		{"different fields", "contract mismatch", func(_, sub *pluginwire.Descriptor) { sub.Topics["build"].Fields[0].Required = false }},
		{"private field", "sensitive fields", func(_, sub *pluginwire.Descriptor) { sub.Topics["build"].Fields[0].Sensitive = true }},
		{"undeclared topic", "undeclared topic", func(pub, _ *pluginwire.Descriptor) { delete(pub.Topics, "build") }},
		{"non-durable handler", "durable", func(_, sub *pluginwire.Descriptor) { sub.Subscriptions[0].Durable = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadRemoteDraft(strings.NewReader(input))
			require.NoError(t, err)
			pub, sub := eventDescriptors()
			require.NoError(t, eventLoader(pub, sub).Validate(cfg))
			tc.change(&pub, &sub)
			require.ErrorContains(t, eventLoader(pub, sub).Validate(cfg), tc.want)
		})
	}
}

func TestPluginWebhookBindings(t *testing.T) {
	const input = `agents: {claude: {binary: claude}}
plugins_dir: /fake
plugins:
  gate:
    package: receiver
    grants: [events.subscribe:build]
    webhooks: {push: {subscription: %s, secret_env: TEST_WEBHOOK_KEY%s}}
`
	t.Setenv("TEST_WEBHOOK_KEY", "private-value")
	ungranted := strings.Replace(fmt.Sprintf(input, "record", ""), "events.subscribe:build", "", 1)
	_, err := eventLoader(eventDescriptors()).LoadReader(strings.NewReader(ungranted))
	require.ErrorContains(t, err, "missing grant for events.subscribe:build")
	for _, tc := range []struct{ name, id, wake, field, want string }{
		{"no wake", "record", "", "optional", ""},
		{"commit wake", "record", "checks", "", ""},
		{"lifecycle handler", "note", "", "", "durable topic subscription"},
		{"unknown handler", "unknown", "", "", "unknown subscription"},
		{"unknown wait", "record", "unknown", "", "unknown wake_mode"},
		{"wait without commit input", "record", "time", "", "must support"},
		{"optional commit", "record", "checks", "optional", "required string field"},
		{"wrong type", "record", "checks", "int", "required string field"},
		{"missing commit", "record", "checks", "other", "required string field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pub, sub := eventDescriptors()
			field := &sub.Topics["build"].Fields[0]
			switch tc.field {
			case "optional":
				field.Required = false
			case "int":
				field.Type = "int"
			case "other":
				field.Name = "other"
			}
			wake := ""
			if tc.wake != "" {
				wake = ", wake_mode: " + tc.wake
			}
			_, err := eventLoader(pub, sub).LoadReader(strings.NewReader(fmt.Sprintf(input, tc.id, wake)))
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
				require.NotContains(t, err.Error(), "private-value")
			}
		})
	}
}

func eventDescriptors() (pluginwire.Descriptor, pluginwire.Descriptor) {
	topics := func() map[string]pluginwire.Contract {
		return map[string]pluginwire.Contract{"build": {Version: 1, Fields: []pluginwire.Field{{Name: "commit", Type: "string", Required: true}}}}
	}
	return pluginwire.Descriptor{APIVersion: 2, Topics: topics(), Permissions: []string{"events.publish:build"}}, pluginwire.Descriptor{
		APIVersion: 2, Topics: topics(), Permissions: []string{"events.subscribe:build"},
		Subscriptions: []pluginwire.SubscriptionDescriptor{{ID: "record", Topic: "build", Durable: true}, {ID: "note", Event: "note_added", Durable: true}},
		WaitModes: []pluginwire.WaitModeDescriptor{
			{Mode: "checks", Inputs: []string{"commit"}, DefaultPoll: "1m", MinPoll: "5s"},
			{Mode: "time", DefaultPoll: "1m", MinPoll: "5s"},
		},
	}
}

func eventLoader(pub, sub pluginwire.Descriptor) Loader {
	return Loader{Describe: func(_ context.Context, name, _ string) (pluginwire.Descriptor, error) {
		if name == "gate" {
			return sub, nil
		}
		return pub, nil
	}}
}
