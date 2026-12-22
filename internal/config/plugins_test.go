package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/pluginwire"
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

type githubChecksTestCatalog struct{ Catalog }

func (githubChecksTestCatalog) WaitMode(string) (*PluginWaitMode, error) {
	return &PluginWaitMode{
		Ports: []string{"pass", "fail"}, DefaultPoll: 2 * time.Minute, MinPoll: 30 * time.Second,
		Fields: []PluginField{{Name: "repo", Type: "string"}, {Name: "commit_source", Type: "string", Enum: []string{"worktree", "delivery"}}},
	}, nil
}

func TestGitHubChecksDeliverySettings(t *testing.T) {
	const repoError = "delivery requires with.repo in HOST/OWNER/REPO format"
	cfg := &Config{catalog: githubChecksTestCatalog{}}
	for _, tc := range []struct{ name, with, wantErr string }{
		{"default", `{}`, ""},
		{"worktree with host omitted", `{"commit_source":"worktree","repo":"owner/repo"}`, ""},
		{"delivery", `{"commit_source":"delivery","repo":"github.example/owner/repo"}`, ""},
		{"missing repo", `{"commit_source":"delivery"}`, repoError},
		{"missing host", `{"commit_source":"delivery","repo":"owner/repo"}`, repoError},
		{"URL", `{"commit_source":"delivery","repo":"https://github.com/owner/repo"}`, repoError},
		{"invalid host", `{"commit_source":"delivery","repo":"github..example/owner/repo"}`, repoError},
		{"invalid repo", `{"commit_source":"delivery","repo":"github.com/owner/.."}`, repoError},
		{"unknown source", `{"commit_source":"head"}`, `with.commit_source must be one of "worktree", "delivery"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cfg.pluginWaitPorts(WorkflowNode{Mode: "github/checks", With: json.RawMessage(tc.with)})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestPluginPackageYAML(t *testing.T) {
	var cfg Config
	require.NoError(t, yaml.Unmarshal([]byte(`plugins:
  ci:
    package: dev/ci
    grants: [tickets.read, env:TOKEN, credential:KEY, http:https://example.org, exec:/usr/bin/git, "exec:*"]
    with: {name: demo}
  local: {package: /opt/ci.lua, grants: []}
  legacy: {path: old.lua}
`), &cfg))
	require.Equal(t, Plugin{Package: "dev/ci", Grants: []string{
		"tickets.read", "env:TOKEN", "credential:KEY", "http:https://example.org", "exec:/usr/bin/git", "exec:*",
	}, With: json.RawMessage(`{"name":"demo"}`)}, cfg.Plugins["ci"])
	data, err := yaml.Marshal(cfg.Plugins)
	require.NoError(t, err)
	var again map[string]Plugin
	require.NoError(t, yaml.Unmarshal(data, &again))
	require.Equal(t, cfg.Plugins, again)
	legacy, err := yaml.Marshal(cfg.Plugins["legacy"])
	require.NoError(t, err)
	require.Equal(t, "path: \"old.lua\"\n", string(legacy))
}

func TestPluginProviderYAML(t *testing.T) {
	const input = `package: dev/ci
grants: [tickets.read]
providers:
  http:
    ci: {origin: https://ci.example.org, methods: [POST, GET, GET], credential: CI_TOKEN}
  exec:
    checks:
      binary: /usr/bin/check
      args: [[show, "{sha}"], [list], [list]]
      env: {NO_COLOR: "1"}
`
	var plugin Plugin
	require.NoError(t, yaml.Unmarshal([]byte(input), &plugin))
	require.Equal(t, []string{"tickets.read"}, plugin.Grants)
	require.Equal(t, []string{"tickets.read", "provider.http:ci", "provider.exec:checks"}, plugin.RuntimeGrants())
	require.Equal(t, pluginwire.HTTPProvider{
		Origin: "https://ci.example.org", Methods: []string{"GET", "POST"}, Credential: "CI_TOKEN",
	}, plugin.Providers.HTTP["ci"])
	require.Equal(t, pluginwire.ExecProfile{
		Binary: "/usr/bin/check", Args: [][]string{{"list"}, {"show", "{sha}"}}, Env: map[string]string{"NO_COLOR": "1"},
	}, plugin.Providers.Exec["checks"])
	data, err := yaml.Marshal(plugin)
	require.NoError(t, err)
	var again Plugin
	require.NoError(t, yaml.Unmarshal(data, &again))
	require.Equal(t, plugin, again)

	// Existing workflow fingerprints include the JSON representation of action plugins.
	legacy, err := json.Marshal(Plugin{Package: "ci", Grants: []string{"state.read"}})
	require.NoError(t, err)
	require.Equal(t, `{"Path":"","package":"ci","grants":["state.read"]}`, string(legacy))
}

func TestPluginEventYAML(t *testing.T) {
	t.Setenv("BUILD_SECRET", "private-webhook-secret")
	const input = `package: dev/ci
grants: [events.publish:build, events.subscribe:approved, records.write:issues, records.read:builds]
datasets: {issues: work-account}
collection_reads: {builds: runner/builds}
event_routes: {build: [approval/check, log/record]}
webhooks:
  review: {subscription: review, secret_env: BUILD_SECRET, wake_mode: check}
  record: {subscription: record, secret_env: OTHER_SECRET}
with: {project: docs}
`
	var plugin Plugin
	require.NoError(t, yaml.Unmarshal([]byte(input), &plugin))
	require.Equal(t, []string{"approval/check", "log/record"}, plugin.EventRoutes["build"])
	require.Equal(t, PluginWebhook{Subscription: "review", SecretEnv: "BUILD_SECRET", WakeMode: "check"}, plugin.Webhooks["review"])
	require.Empty(t, plugin.Webhooks["record"].WakeMode)
	require.Equal(t, map[string]string{"issues": "work-account"}, plugin.Datasets)
	require.Equal(t, map[string]string{"builds": "runner/builds"}, plugin.CollectionReads)
	require.JSONEq(t, `{"project":"docs"}`, string(plugin.With))
	require.Equal(t, plugin.Grants, plugin.RuntimeGrants())
	data, err := yaml.Marshal(plugin)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-webhook-secret")
	var again Plugin
	require.NoError(t, yaml.Unmarshal(data, &again))
	require.Equal(t, plugin, again)
	data, err = json.Marshal(plugin)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-webhook-secret")
}

func TestPluginEventYAMLErrors(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"script", "path: ci.lua, event_routes: {}", "require package"},
		{"bundled", "webhooks: {}", "require package"},
		{"null routes", "package: ci, event_routes: null", "event_routes must map"},
		{"scalar route", "package: ci, event_routes: {build: log/record}", "event_routes must map"},
		{"null target", "package: ci, event_routes: {build: [log/record, null]}", "event_routes must map"},
		{"reserved topic", "package: ci, event_routes: {wait_released: [log/record]}", "valid topic"},
		{"no grant", "package: ci, event_routes: {build: [log/record]}", "requires grant events.publish:build"},
		{"no route", "package: ci, grants: [events.publish:build]", "no event_routes entry"},
		{"no targets", "package: ci, grants: [events.publish:build], event_routes: {build: []}", "at least one subscription"},
		{"duplicate", "package: ci, grants: [events.publish:build], event_routes: {build: [log/record, log/record]}", "duplicate value"},
		{"local target", "package: ci, grants: [events.publish:build], event_routes: {build: [record]}", "plugin/subscription"},
		{"nested target", "package: ci, grants: [events.publish:build], event_routes: {build: [log/record/one]}", "plugin/subscription"},
		{"null webhooks", "package: ci, webhooks: null", "webhooks must map"},
		{"bad endpoint", "package: ci, webhooks: {ci/test: {subscription: record, secret_env: KEY}}", "endpoint ID"},
		{"bad subscription", "package: ci, webhooks: {test: {subscription: log/record, secret_env: KEY}}", "local subscription ID"},
		{"bad wait", "package: ci, webhooks: {test: {subscription: record, secret_env: KEY, wake_mode: ci/check}}", "local wait mode"},
		{"missing secret", "package: ci, webhooks: {test: {subscription: record}}", "secret_env"},
		{"inline secret", "package: ci, webhooks: {test: {subscription: record, secret: private-value}}", "field secret not found"},
		{"bad name", "package: ci, webhooks: {test: {subscription: record, secret_env: private-value}}", "secret_env"},
		{"secret array", "package: ci, webhooks: {test: {subscription: record, secret_env: [private-value]}}", "webhooks must map"},
		{"boolean secret", "package: ci, webhooks: {test: {subscription: record, secret_env: true}}", "webhooks must map"},
		{"duplicate secret", "package: ci, webhooks: {test: {subscription: record, secret_env: KEY, secret_env: private-value}}", "webhooks must map"},
		{"duplicate endpoint", "package: ci, webhooks: {test: {subscription: record, secret_env: KEY}, test: {subscription: record, secret_env: OTHER}}", "webhooks must map"},
		{"script datasets", "path: ci.lua, datasets: {}", "require package"},
		{"script reads", "path: ci.lua, collection_reads: {}", "require package"},
		{"null dataset", "package: ci, datasets: {issues: null}", "datasets must map"},
		{"numeric dataset", "package: ci, datasets: {issues: 7}", "datasets must map"},
		{"dataset path", "package: ci, datasets: {issues: ../work}", "dataset name"},
		{"duplicate dataset", "package: ci, datasets: {issues: one, issues: two}", "datasets must map"},
		{"duplicate alias", "package: ci, grants: ['records.read:a'], collection_reads: {a: x/one, a: y/one}", "collection_reads must map"},
		{"local owner", "package: ci, grants: ['records.read:a'], collection_reads: {a: issues}", "exact plugin/collection"},
		{"wildcard owner", "package: ci, grants: ['records.read:a'], collection_reads: {a: tracker/*}", "exact plugin/collection"},
		{"ungranted alias", "package: ci, grants: [state.read, tickets.read], collection_reads: {a: tracker/issues}", "requires grant records.read:a"},
		{"ambiguous name", "package: ci, grants: ['records.read:a'], datasets: {a: work}, collection_reads: {a: tracker/issues}", "bound under datasets"},
		{"write without dataset", "package: ci, grants: ['records.write:issues']", "requires a datasets entry"},
		{"write through alias", "package: ci, grants: ['records.read:a', 'records.write:a'], collection_reads: {a: tracker/issues}", "requires a datasets entry"},
		{"read without binding", "package: ci, grants: ['records.read:issues']", "datasets or collection_reads entry"},
		{"wildcard grant", "package: ci, grants: ['records.read:*']", "unsupported value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var plugin Plugin
			err := yaml.Unmarshal([]byte("{"+tc.input+"}"), &plugin)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "private-value")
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
		{"empty package", `plugins: {ci: {package: ""}}`, "package must be a non-empty string"},
		{"null package", `plugins: {ci: {package: null}}`, "package must be a non-empty string"},
		{"numeric package", `plugins: {ci: {package: 42}}`, "package must be a non-empty string"},
		{"traversal", `plugins: {ci: {package: ../ci}}`, "parent traversal"},
		{"mixed sources", `plugins: {ci: {path: ci.lua, package: ci}}`, "path and package are mutually exclusive"},
		{"inherited path", `plugins: {ci: {<<: {path: ci.lua}, package: ci}}`, "path and package are mutually exclusive"},
		{"bundled grants", `plugins: {ci: {grants: [tickets.read]}}`, "grants require package"},
		{"legacy grants", `plugins: {ci: {path: ci.lua, grants: []}}`, "grants require package"},
		{"scalar grants", `plugins: {ci: {package: ci, grants: tickets.read}}`, "grants must be a list of strings"},
		{"null grants", `plugins: {ci: {package: ci, grants: null}}`, "grants must be a list of strings"},
		{"boolean grant", `plugins: {ci: {package: ci, grants: [true]}}`, "grants must be a list of strings"},
		{"null grant", `plugins: {ci: {package: ci, grants: [null]}}`, "grants must be a list of strings"},
		{"duplicate grants", `plugins: {ci: {package: ci, grants: [state.read, state.read]}}`, "grants: duplicate"},
		{"unknown grant", `plugins: {ci: {package: ci, grants: [tickets.*]}}`, "grants: unsupported"},
		{"unsafe HTTP grant", `plugins: {ci: {package: ci, grants: ["http:https://host/path"]}}`, "grants: unsupported"},
		{"legacy providers", `plugins: {ci: {path: x.lua, providers: {}}}`, "providers require package"},
		{"bundled providers", `plugins: {ci: {providers: {http: {}}}}`, "providers require package"},
		{"explicit HTTP grant", `plugins: {ci: {package: ci, grants: [provider.http:ci]}}`, "bind named providers"},
		{"explicit exec grant", `plugins: {ci: {package: ci, grants: [provider.exec:checks]}}`, "bind named providers"},
		{"null providers", `plugins: {ci: {package: ci, providers: null}}`, "providers must map"},
		{"unknown provider kind", `plugins: {ci: {package: ci, providers: {https: {}}}}`, "field https not found"},
		{"unknown HTTP field", `plugins: {ci: {package: ci, providers: {http: {ci: {token: first-secret}}}}}`, "field token not found"},
		{"unknown exec field", `plugins: {ci: {package: ci, providers: {exec: {check: {shell: first-secret}}}}}`, "field shell not found"},
		{"origin with userinfo", `plugins: {ci: {package: ci, providers: {http: {ci: {origin: "https://first-secret@host", methods: [GET]}}}}}`, "providers.http.ci"},
		{"malformed credential", `plugins: {ci: {package: ci, providers: {http: {ci: {origin: https://host, methods: [GET], credential: [first-secret]}}}}}`, "providers: invalid"},
		{"missing argument", `plugins: {ci: {package: ci, providers: {exec: {check: {binary: /bin/check, args: [[show, null]]}}}}}`, "providers must map"},
		{"numeric env", `plugins: {ci: {package: ci, providers: {exec: {check: {binary: /bin/check, args: [[]], env: {A: 1}}}}}}`, "providers must map"},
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
