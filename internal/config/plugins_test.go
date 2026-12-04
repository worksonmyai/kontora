package config

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestPluginIntegerSettings(t *testing.T) {
	const rangeError = "with.attempts must be an integer in [-9007199254740991, 9007199254740991]"
	for _, tc := range []struct{ value, wantErr string }{
		{"-9007199254740991", ""},
		{"9007199254740991", ""},
		{"-9007199254740992", rangeError},
		{"9007199254740992", rangeError},
		{"9223372036854775808", rangeError},
		{"2.0", "with.attempts must have type int"},
		{`"2"`, "with.attempts must have type int"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			fields := []PluginField{{Name: "attempts", Type: "int", Sensitive: true}}
			err := validateSettings(json.RawMessage(`{"attempts":`+tc.value+`}`), fields)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.wantErr)
			}
		})
	}
}

func TestPluginConfigYAML(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, wantErr string
	}{
		{"settings", "plugins_dir: /p\nplugins:\n  bundled: {}\n  custom: {path: my-ci.lua, with: {z: [one, two], a: true, n: 2}}\n", ""},
		{"run", "plugins: {custom: {run: script}}", "field run not found"},
		{"environment", "plugins: {custom: {environment: {TOKEN: value}}}", "field environment not found"},
		{"not a mapping", "plugins: {custom: {with: []}}", "with must be a mapping"},
		{"null", "plugins: {custom: {with: null}}", "with must be a mapping"},
		{"numeric key", "plugins: {custom: {with: {9: value}}}", "with must be a mapping with string keys"},
		{"timestamp", "plugins: {custom: {with: {day: 2026-12-04}}}", "use JSON-compatible values"},
		{"binary", "plugins: {custom: {with: {payload: !!binary c2V0dGluZw==}}}", "remove any explicit YAML tag and quote the value"},
		{"empty path", `plugins: {bundled: {path: ""}}`, "path must be a non-empty string"},
		{"null path", `plugins: {bundled: {path: null}}`, "path must be a non-empty string"},
		{"inherited empty path", "plugins:\n  bundled:\n    <<: {path: ''}", "path must be a non-empty string"},
		{"unknown block field line", "plugins:\n  custom:\n    environment:\n      TOKEN: value", "line 3: field environment not found"},
		{"plugin with line", "plugins:\n  custom:\n    with: []", "line 3: with must be a mapping"},
		{"channel with line", "notifications:\n  channels:\n    a: {type: custom/message}\n    b:\n      type: custom/message\n      with: []", `plugin channel "custom/message" on line 6: with must be a mapping`},
		{"plugin merge with numeric key", "plugins: {custom: {with: {name: value, <<: {9: other}}}}", "with does not support YAML merge keys"},
		{"channel merge with overridden timestamp", "notifications: {channels: {custom: {type: custom/message, with: {day: text, <<: {day: 2026-12-04}}}}}", "with does not support YAML merge keys"},
		{"duplicate key", "plugins:\n  custom:\n    with:\n      token: first-secret\n      token: second-secret", `line 5: duplicate with key "token" (first defined on line 4)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dec := yaml.NewDecoder(strings.NewReader(tc.yaml))
			dec.KnownFields(true)
			var cfg Config
			err := dec.Decode(&cfg)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.NotContains(t, err.Error(), "first-secret")
				require.NotContains(t, err.Error(), "second-secret")
				return
			}
			require.NoError(t, err)
			require.Equal(t, "/p", cfg.PluginsDir)
			require.Empty(t, cfg.Plugins["bundled"].Path)
			require.Nil(t, cfg.Plugins["bundled"].With)
			require.Equal(t, "my-ci.lua", cfg.Plugins["custom"].Path)
			require.Equal(t, `{"a":true,"n":2,"z":["one","two"]}`, string(cfg.Plugins["custom"].With))
			data, err := yaml.Marshal(&cfg)
			require.NoError(t, err)
			var again Config
			require.NoError(t, yaml.Unmarshal(data, &again))
			require.Equal(t, cfg.Plugins, again.Plugins)
		})
	}
}
