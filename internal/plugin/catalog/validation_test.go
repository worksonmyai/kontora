package catalog

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const pluginConfig = `
agents: {claude: {binary: claude}}
plugins:
  github: {with: {gh: gh}}
  slack: {}
notifications:
  channels:
    team: {type: slack/message, secret_env: BOT_TOKEN, with: {room: ops, thread: true}}
pipelines:
  work:
    version: 2
    entry: ci
    nodes:
      - {id: ci, type: wait, mode: github/checks, timeout: 1h, with: {no_checks: wait, ignore: [codecov], attempts: 2, interval: 3s, '<<': text}}
      - {id: end, type: end, status: done}
    edges:
      - {from: {node: ci, port: pass}, to: end}
      - {from: {node: ci, port: fail}, to: end}
      - {from: {node: ci, port: timeout}, to: end}
`

func TestValidatePluginConfig(t *testing.T) {
	resolve := config.WithCatalogResolver(Resolver(t.Context(), func(_ context.Context, name, _ string) (pluginwire.Descriptor, error) {
		if name == "slack" {
			return pluginwire.Descriptor{ChannelTypes: []pluginwire.ChannelTypeDescriptor{
				{Type: "message", Secret: true, Fields: []pluginwire.Field{
					{Name: "room", Type: "string", Required: true}, {Name: "thread", Type: "bool"},
				}},
			}}, nil
		}
		return pluginwire.Descriptor{
			Settings: []pluginwire.Field{{Name: "gh", Type: "string", Required: true}},
			WaitModes: []pluginwire.WaitModeDescriptor{{Mode: "checks", DefaultPoll: "2m", MinPoll: "30s", Ports: []string{"pass", "fail"}, Fields: []pluginwire.Field{
				{Name: "ignore", Type: "string_list"}, {Name: "no_checks", Type: "string", Enum: []string{"wait", "pass", "fail"}},
				{Name: "attempts", Type: "int"}, {Name: "interval", Type: "duration"}, {Name: "<<", Type: "string"},
			}}},
		}, nil
	}))
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"default poll", "", "", ""},
		{"explicit poll", "timeout: 1h", "timeout: 1h, poll: 30s", ""},
		{"unknown channel", "slack/message", "slack/thread", `"slack/thread" (available: slack/message)`},
		{"unknown wait", "github/checks", "github/merge", `"github/merge" (available: github/checks)`},
		{"undeclared alias", "github/checks", "other/checks", `plugin "other" is not configured`},
		{"invalid type syntax", "slack/message", "slack/message/foo", "expected <plugin-key>/<type>"},
		{"missing plugin setting", "with: {gh: gh}", "with: {}", `plugin "github": with.gh is required`},
		{"plugin setting type", "gh: gh", "gh: false", `plugin "github": with.gh must have type string`},
		{"missing channel setting", "room: ops, ", "", `notifications.channels "team": with.room is required`},
		{"channel setting type", "thread: true", "thread: 'true'", "with.thread must have type bool"},
		{"channel setting unknown", "thread: true", "threads: true", `unknown with field "threads"`},
		{"channel needs secret", ", secret_env: BOT_TOKEN", "", "slack/message needs a credential"},
		{"mutually exclusive secrets", "secret_env: BOT_TOKEN", "secret_env: BOT_TOKEN, secret_file: /token", "set secret_env or secret_file, not both"},
		{"channel builtin field", "type: slack/message", "type: slack/message, url: ''", "field url not found"},
		{"channel inline secret", "type: slack/message", "type: slack/message, secret: ''", "field secret not found"},
		{"wait builtin field", "timeout: 1h", "timeout: 1h, environment: ''", `field "environment" is not supported`},
		{"missing timeout", ", timeout: 1h", "", "timeout is required for plugin wait modes"},
		{"negative timeout", "timeout: 1h", "timeout: -1s", "timeout must be positive"},
		{"poll below minimum", "timeout: 1h", "timeout: 1h, poll: 29s", "poll must be at least 30s"},
		{"explicit zero poll", "timeout: 1h", "timeout: 1h, poll: 0s", "poll must be at least 30s"},
		{"null poll", "timeout: 1h", "timeout: 1h, poll: null", "poll must be a duration"},
		{"wait setting type", "ignore: [codecov]", "ignore: codecov", `node "ci": with.ignore must have type string_list`},
		{"list item type", "ignore: [codecov]", "ignore: [2]", "with.ignore must have type string_list"},
		{"float is not an int", "attempts: 2", "attempts: 2.0", "with.attempts must have type int"},
		{"duration syntax", "interval: 3s", "interval: later", "with.interval must have type duration"},
		{"enum", "no_checks: wait", "no_checks: never", `with.no_checks must be one of "wait", "pass", "fail"`},
		{"missing pass edge", "      - {from: {node: ci, port: pass}, to: end}\n", "", `port "pass": missing destination`},
		{"missing timeout edge", "      - {from: {node: ci, port: timeout}, to: end}\n", "", `port "timeout": missing destination`},
		{"unknown port", "port: pass", "port: released", `unknown port "released"`},
		{"duplicate port", "port: pass", "port: fail", `port "fail": duplicate edge`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.LoadReader(strings.NewReader(strings.Replace(pluginConfig, tc.old, tc.replacement, 1)), resolve)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			require.Equal(t, config.DefaultPluginsDir, cfg.PluginsDir)
			graph := cfg.Pipelines["work"].Graph
			if tc.name == "default poll" {
				require.Nil(t, graph.Nodes[0].Poll)
			} else {
				require.Equal(t, "30s", graph.Nodes[0].Poll.String())
			}
			require.Equal(t, `{"\u003c\u003c":"text","attempts":2,"ignore":["codecov"],"interval":"3s","no_checks":"wait"}`, string(graph.Nodes[0].With))
			raw, err := json.Marshal(graph)
			require.NoError(t, err)
			var decoded config.WorkflowGraph
			require.NoError(t, json.Unmarshal(raw, &decoded))
			require.Equal(t, *graph, decoded)
			data, err := yaml.Marshal(cfg)
			require.NoError(t, err)
			reloaded, err := config.LoadReader(strings.NewReader(string(data)), resolve)
			require.NoError(t, err)
			require.Equal(t, cfg.Pipelines, reloaded.Pipelines)
			require.Equal(t, cfg.Notifications.Channels, reloaded.Notifications.Channels)
		})
	}
}
