package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestLoadValid(t *testing.T) {
	cfg, err := Load("testdata/valid.yaml")
	require.NoError(t, err)

	assert.Equal(t, "~/org/tickets", cfg.TicketsDir)
	assert.Equal(t, "~/kontora/worktrees", cfg.WorktreesDir)
	assert.Equal(t, 3, cfg.MaxConcurrentAgents)

	// Branch prefix
	assert.Equal(t, "myprefix", cfg.BranchPrefix)

	// Environment
	assert.Equal(t, map[string]string{
		"CLAUDE_CODE_MAX_TURNS": "50",
		"MY_CUSTOM_VAR":         "hello",
	}, cfg.Environment)

	// Agents
	assert.Len(t, cfg.Agents, 2)
	sonnet := cfg.Agents["claude-sonnet"]
	assert.Equal(t, "claude", sonnet.Binary)

	// Stages: 4 user-defined plus the built-in "rework" stage.
	assert.Len(t, cfg.Stages, 5)
	plan := cfg.Stages["plan"]
	assert.Equal(t, 10*time.Minute, plan.Timeout.Duration)

	// Pipelines
	pipeline := cfg.Pipelines["default"].Legacy
	assert.Len(t, pipeline, 4)
	assert.Equal(t, 2, pipeline[1].MaxRetries)
}

func TestLoadMinimalDefaults(t *testing.T) {
	cfg, err := Load("testdata/minimal.yaml")
	require.NoError(t, err)

	assert.Equal(t, "~/.kontora/worktrees", cfg.WorktreesDir)
	assert.Equal(t, new(2048), cfg.MinFreeDiskMiB)
	assert.Equal(t, 3, cfg.MaxConcurrentAgents)
	assert.Equal(t, 4, cfg.MaxConcurrentEpicSupervisors)
	assert.Equal(t, BranchNaming{Mode: BranchNamingModeSlug}, cfg.BranchNaming)
	require.NotNil(t, cfg.AutoPickUp)
	assert.True(t, *cfg.AutoPickUp, "auto_pick_up should default to true")
}

func TestMinFreeDiskMiB(t *testing.T) {
	for _, value := range []int{0, 4096, -1} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(fmt.Sprintf("agents:\n  claude:\n    binary: claude\nmin_free_disk_mib: %d\n", value)))
			if value < 0 {
				require.ErrorContains(t, err, "min_free_disk_mib must not be negative")
				return
			}
			require.NoError(t, err)
			require.Equal(t, &value, cfg.MinFreeDiskMiB)
		})
	}
}

func TestConcurrencyLimits(t *testing.T) {
	for _, field := range []struct {
		name         string
		defaultValue int
		limit        func(*Config) *int
	}{
		{"max_concurrent_agents", 3, func(c *Config) *int { return &c.MaxConcurrentAgents }},
		{"max_concurrent_epic_supervisors", 4, func(c *Config) *int { return &c.MaxConcurrentEpicSupervisors }},
	} {
		t.Run(field.name, func(t *testing.T) {
			for _, value := range []int{0, 1, 8, -1} {
				t.Run(fmt.Sprint(value), func(t *testing.T) {
					cfg, err := LoadReader(strings.NewReader(fmt.Sprintf("tickets_dir: /tmp/tickets\nagents:\n  claude:\n    binary: claude\n%s: %d\n", field.name, value)))
					if value < 0 {
						require.ErrorContains(t, err, field.name+" must not be negative")
						return
					}
					require.NoError(t, err)
					want := value
					if value == 0 {
						want = field.defaultValue
					}
					assert.Equal(t, want, *field.limit(cfg))
					data, err := yaml.Marshal(cfg)
					require.NoError(t, err)
					assert.Contains(t, string(data), fmt.Sprintf("%s: %d", field.name, want))
				})
			}
			cfg := &Config{}
			*field.limit(cfg) = -1
			require.ErrorContains(t, cfg.Validate(), field.name)
		})
	}
}

func TestApplyEnvOverridesTicketsDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	cases := []struct {
		name       string
		kontoraEnv string
		legacyEnv  string
		cfgDir     string
		wantDir    string
		wantSource string
	}{
		{"both blank keeps the file", "", "", "/from/file", "/from/file", ""},
		{"kontora var alone", "/from/kontora", "", "/from/file", "/from/kontora", TicketsDirEnvVar},
		{"legacy var alone", "", "/from/legacy", "/from/file", "/from/legacy", LegacyTicketsDirEnvVar},
		{"kontora beats legacy", "/from/kontora", "/from/legacy", "/from/file", "/from/kontora", TicketsDirEnvVar},
		{"blank kontora falls through", "   ", "/from/legacy", "/from/file", "/from/legacy", LegacyTicketsDirEnvVar},
		{"tilde is expanded", "~/store", "", "/from/file", filepath.Join(home, "store"), TicketsDirEnvVar},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Both are always set, so an exported value cannot leak in.
			t.Setenv(TicketsDirEnvVar, tc.kontoraEnv)
			t.Setenv(LegacyTicketsDirEnvVar, tc.legacyEnv)

			cfg := &Config{TicketsDir: tc.cfgDir}
			got := cfg.ApplyEnvOverrides()

			assert.Equal(t, tc.wantSource, got)
			assert.Equal(t, tc.wantDir, cfg.TicketsDir)
		})
	}
}

func TestSetTicketsDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	cases := []struct {
		name string
		dir  string
		want string
	}{
		{"empty leaves the config alone", "", "/from/file"},
		{"whitespace leaves the config alone", "  ", "/from/file"},
		{"a path wins", "/from/flag", "/from/flag"},
		{"tilde is expanded", "~/store", filepath.Join(home, "store")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{TicketsDir: "/from/file"}
			cfg.SetTicketsDir(tc.dir)
			assert.Equal(t, tc.want, cfg.TicketsDir)
		})
	}
}

func TestAutoPickUpExplicitFalse(t *testing.T) {
	input := `
auto_pick_up: false
agents:
  claude:
    binary: claude
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: claude
      on_success: done
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	require.NotNil(t, cfg.AutoPickUp)
	assert.False(t, *cfg.AutoPickUp)
}

func TestInstanceNameDefault(t *testing.T) {
	orig := osHostname
	t.Cleanup(func() { osHostname = orig })

	tests := []struct {
		name          string
		explicit      string
		hostname      func() (string, error)
		want          string
		wantSynthetic bool
	}{
		{
			name:     "defaults to hostname",
			hostname: func() (string, error) { return "alpha", nil },
			want:     "alpha",
		},
		{
			name:     "explicit value preserved",
			explicit: "alpha",
			hostname: func() (string, error) { return "beta", nil },
			want:     "alpha",
		},
		{
			name:          "hostname lookup fails",
			hostname:      func() (string, error) { return "", errors.New("no hostname") },
			want:          "default",
			wantSynthetic: true,
		},
		{
			name:     "explicit default is a real name",
			explicit: "default",
			hostname: func() (string, error) { return "", errors.New("no hostname") },
			want:     "default",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			osHostname = tt.hostname
			cfg := &Config{InstanceName: tt.explicit}
			cfg.applyDefaults()
			assert.Equal(t, tt.want, cfg.InstanceName)
			assert.Equal(t, tt.wantSynthetic, cfg.InstanceNameSynthetic)
		})
	}
}

func TestInstanceColor(t *testing.T) {
	for _, color := range []string{"", "indigo", "cyan", "amber", "green", "rose", "mauve", "blue", "none"} {
		t.Run(color, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(fmt.Sprintf("instance_color: %q\nagents:\n  claude:\n    binary: claude\n", color)))
			if color == "blue" || color == "none" {
				require.ErrorContains(t, err, "instance_color")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, color, cfg.InstanceColor)
		})
	}
}

func TestAuthorDefault(t *testing.T) {
	orig := osUsername
	t.Cleanup(func() { osUsername = orig })

	tests := []struct {
		name     string
		explicit string
		username func() (string, error)
		want     string
	}{
		{
			name:     "defaults to the OS user",
			username: func() (string, error) { return "alexander", nil },
			want:     "alexander",
		},
		{
			name:     "explicit value preserved",
			explicit: "kontora-bot",
			username: func() (string, error) { return "alexander", nil },
			want:     "kontora-bot",
		},
		{
			name:     "lookup failure leaves it empty",
			username: func() (string, error) { return "", errors.New("no user") },
			want:     "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			osUsername = tt.username
			cfg := &Config{Author: tt.explicit}
			cfg.applyDefaults()
			assert.Equal(t, tt.want, cfg.Author)
		})
	}
}

// TestAuthorRoundTrip covers the `kontora config` output: it is re-encoded from
// the loaded config and must load again through the strict decoder.
func TestAuthorRoundTrip(t *testing.T) {
	const src = `tickets_dir: ~/org/tickets
author: alexander
agents:
  claude:
    binary: claude
`
	cfg, err := LoadReader(strings.NewReader(src))
	require.NoError(t, err)
	assert.Equal(t, "alexander", cfg.Author)

	out, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	again, err := LoadReader(bytes.NewReader(out))
	require.NoError(t, err)
	assert.Equal(t, "alexander", again.Author)
}

func TestLoadUnknownStage(t *testing.T) {
	_, err := Load("testdata/unknown_stage.yaml")
	require.ErrorContains(t, err, "unknown stage")
}

func TestLoadUnknownAgent(t *testing.T) {
	_, err := Load("testdata/unknown_agent.yaml")
	require.ErrorContains(t, err, "unknown agent")
}

func TestLoadBackOnFirstStage(t *testing.T) {
	_, err := Load("testdata/back_on_first.yaml")
	require.ErrorContains(t, err, "back")
}

func TestLoadInvalidOnSuccess(t *testing.T) {
	_, err := Load("testdata/invalid_on_success.yaml")
	require.ErrorContains(t, err, "invalid on_success")
}

func TestLoadInvalidOnFailure(t *testing.T) {
	_, err := Load("testdata/invalid_on_failure.yaml")
	require.ErrorContains(t, err, "invalid on_failure")
}

// Load applies the default and nothing else. That it passes with TICKETS_DIR
// exported is the point: the environment overlay is an explicit ApplyEnvOverrides
// call at the entry points, never a side effect of loading.
func TestLoadMissingTicketsDir(t *testing.T) {
	cfg, err := Load("testdata/missing_tickets_dir.yaml")
	require.NoError(t, err)
	assert.Equal(t, "~/.kontora/tickets", cfg.TicketsDir)
}

func TestLoadMissingAgentBinary(t *testing.T) {
	_, err := Load("testdata/missing_agent_binary.yaml")
	require.ErrorContains(t, err, "binary")
}

func TestDefaultFailurePatternsApplied(t *testing.T) {
	base := `
agents:
  claude:
    binary: claude%s
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: claude
      on_success: done
      on_failure: pause
`
	tests := []struct {
		name      string
		agentYAML string
		want      []string
	}{
		{
			name:      "unset gets defaults",
			agentYAML: "",
			want:      DefaultFailurePatterns,
		},
		{
			name:      "explicit list overrides defaults",
			agentYAML: "\n    failure_patterns:\n      - custom",
			want:      []string{"custom"},
		},
		{
			name:      "empty list disables detection",
			agentYAML: "\n    failure_patterns: []",
			want:      []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(fmt.Sprintf(base, tt.agentYAML)))
			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.Agents["claude"].FailurePatterns)
		})
	}
}

func TestCheckpointCompactionTokens(t *testing.T) {
	base := `
agents:
  pi:
    binary: pi%s
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: pi
      on_success: done
      on_failure: pause
`
	tests := []struct {
		name      string
		agentYAML string
		want      int
	}{
		{
			name:      "unset is disabled",
			agentYAML: "",
			want:      0,
		},
		{
			name:      "zero is disabled",
			agentYAML: "\n    checkpoint_compaction_tokens: 0",
			want:      0,
		},
		{
			name:      "positive value",
			agentYAML: "\n    checkpoint_compaction_tokens: 50000",
			want:      50000,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(fmt.Sprintf(base, tt.agentYAML)))
			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.Agents["pi"].CheckpointCompactionTokens)
		})
	}
}

func TestCheckpointCompactionTokensSupportedAgents(t *testing.T) {
	const base = `
agents:
  agent:
%s
    checkpoint_compaction_tokens: %d
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: agent
      on_success: done
      on_failure: pause
`
	tests := []struct {
		name      string
		agentYAML string
		tokens    int
	}{
		{
			name:      "wrapped pi",
			agentYAML: "    binary: nono\n    args: [\"run\", \"--\", \"pi\"]",
			tokens:    25000,
		},
		{
			name:      "claude",
			agentYAML: "    binary: claude",
			tokens:    120000,
		},
		{
			name:      "wrapped claude",
			agentYAML: "    binary: nono\n    args: [\"run\", \"--\", \"claude\"]",
			tokens:    120000,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(fmt.Sprintf(base, tt.agentYAML, tt.tokens)))
			require.NoError(t, err)
			assert.Equal(t, tt.tokens, cfg.Agents["agent"].CheckpointCompactionTokens)
		})
	}
}

func TestCheckpointCompactionTokensNonPiOtherBinary(t *testing.T) {
	input := `
agents:
  programmator:
    binary: programmator
    checkpoint_compaction_tokens: 10000
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: programmator
      on_success: done
      on_failure: pause
`
	_, err := LoadReader(strings.NewReader(input))
	require.Error(t, err)
	assert.ErrorContains(t, err, `agent "programmator"`)
	assert.ErrorContains(t, err, "checkpoint_compaction_tokens")
	assert.ErrorContains(t, err, "only pi and claude")
}

func TestLoadResumeSettings(t *testing.T) {
	base := `%s
agents:
  claude:
    binary: claude%s
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: claude
      on_success: done
      on_failure: pause
`
	tests := []struct {
		name           string
		topYAML        string
		agentYAML      string
		wantResume     *bool
		wantPrompt     string
		wantAnnotation string
		wantSystem     string
	}{
		{name: "both unset"},
		{
			name:       "resume disabled for the agent",
			agentYAML:  "\n    resume: false",
			wantResume: new(false),
		},
		{
			name:       "resume enabled for the agent",
			agentYAML:  "\n    resume: true",
			wantResume: new(true),
		},
		{
			name:       "custom resume prompt",
			topYAML:    "resume_prompt: Continue the interrupted work",
			wantPrompt: "Continue the interrupted work",
		},
		{
			name:           "custom annotation prompt",
			topYAML:        "annotation_prompt: Rewrite the ticket",
			wantAnnotation: "Rewrite the ticket",
		},
		{
			name:       "custom stage brief",
			topYAML:    "system_prompt: The pipeline owns the status",
			wantSystem: "The pipeline owns the status",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(fmt.Sprintf(base, tt.topYAML, tt.agentYAML)))
			require.NoError(t, err)
			assert.Equal(t, tt.wantResume, cfg.Agents["claude"].Resume)
			assert.Equal(t, tt.wantPrompt, cfg.ResumePrompt)
			assert.Equal(t, tt.wantAnnotation, cfg.AnnotationPrompt)
			assert.Equal(t, tt.wantSystem, cfg.SystemPrompt)
		})
	}
}

func TestDefaultFailurePatternsCompile(t *testing.T) {
	for _, p := range DefaultFailurePatterns {
		_, err := regexp.Compile(p)
		assert.NoErrorf(t, err, "default pattern %q must compile", p)
	}
}

func TestLoadFailurePatterns(t *testing.T) {
	tmpl := `
agents:
  claude:
    binary: claude
    failure_patterns:
      - %q
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: claude
      on_success: done
      on_failure: pause
`
	tests := []struct {
		name    string
		pattern string
		wantErr string
	}{
		{name: "valid regex", pattern: `usage limit reached`},
		{name: "valid anchored regex", pattern: `^API Error:`},
		{name: "invalid regex", pattern: `[unterminated`, wantErr: "invalid failure_pattern"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := fmt.Sprintf(tmpl, tt.pattern)
			cfg, err := LoadReader(strings.NewReader(input))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []string{tt.pattern}, cfg.Agents["claude"].FailurePatterns)
		})
	}
}

func TestDurationParsing(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    time.Duration
		wantErr bool
	}{
		{name: "minutes", input: "10m", want: 10 * time.Minute},
		{name: "seconds", input: "30s", want: 30 * time.Second},
		{name: "mixed", input: "1h30m", want: 90 * time.Minute},
		{name: "invalid", input: "not-a-duration", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var d Duration
			node := &yaml.Node{Kind: yaml.ScalarNode, Value: tt.input}
			err := d.UnmarshalYAML(node)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, d.Duration)
		})
	}
}

func TestAgentKindDetection(t *testing.T) {
	tests := []struct {
		name       string
		agent      Agent
		wantPi     bool
		wantClaude bool
		wantKind   string
	}{
		{name: "bare pi", agent: Agent{Binary: "pi"}, wantPi: true, wantKind: AgentKindPi},
		{name: "bare claude", agent: Agent{Binary: "claude"}, wantClaude: true, wantKind: AgentKindClaude},
		{name: "absolute path pi", agent: Agent{Binary: "/opt/homebrew/bin/pi"}, wantPi: true, wantKind: AgentKindPi},
		{name: "absolute path claude", agent: Agent{Binary: "/opt/homebrew/bin/claude"}, wantClaude: true, wantKind: AgentKindClaude},
		{name: "other binary", agent: Agent{Binary: "programmator", Args: []string{"start"}}},
		{
			name:     "nono wrapped pi",
			agent:    Agent{Binary: "nono", Args: []string{"run", "-s", "--profile", "pi", "--", "pi", "--model", "acme-gateway/claude-fable-5"}},
			wantPi:   true,
			wantKind: AgentKindPi,
		},
		{
			name:       "nono wrapped claude",
			agent:      Agent{Binary: "nono", Args: []string{"run", "--profile", "claude", "--", "claude", "--dangerously-skip-permissions"}},
			wantClaude: true,
			wantKind:   AgentKindClaude,
		},
		{
			name:     "op wrapped pi",
			agent:    Agent{Binary: "op", Args: []string{"run", "--", "pi"}},
			wantPi:   true,
			wantKind: AgentKindPi,
		},
		{
			name:     "nono wrapped pi with path",
			agent:    Agent{Binary: "nono", Args: []string{"run", "--", "/opt/homebrew/bin/pi"}},
			wantPi:   true,
			wantKind: AgentKindPi,
		},
		{name: "nono without separator", agent: Agent{Binary: "nono", Args: []string{"run", "pi"}}},
		{name: "nono with trailing separator", agent: Agent{Binary: "nono", Args: []string{"run", "--"}}},
		{name: "pi flag value is not the wrapped binary", agent: Agent{Binary: "nono", Args: []string{"run", "--profile", "pi", "--", "claude"}}, wantClaude: true, wantKind: AgentKindClaude},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantPi, tt.agent.IsPi())
			assert.Equal(t, tt.wantClaude, tt.agent.IsClaude())
			assert.Equal(t, tt.wantKind, tt.agent.Kind())
		})
	}
}

func TestPerAgentUnmarshalYAML(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    PerAgent
		wantErr string
	}{
		{name: "scalar", input: "haiku", want: PerAgent{Any: "haiku"}},
		{name: "empty", input: "", want: PerAgent{}},
		{
			name:  "mapping",
			input: "{claude: haiku, pi: anthropic/claude-haiku-4-5}",
			want:  PerAgent{ByAgent: map[string]string{"claude": "haiku", "pi": "anthropic/claude-haiku-4-5"}},
		},
		{name: "sequence", input: "[haiku, sonnet]", wantErr: "invalid value"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out struct {
				Value PerAgent `yaml:"model"`
			}
			err := yaml.Unmarshal([]byte("model: "+tt.input+"\n"), &out)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, out.Value)
		})
	}
}

// TestPerAgentRoundTrip covers the `kontora config` output: it is re-encoded
// from the loaded config and must load again through the strict decoder.
func TestPerAgentRoundTrip(t *testing.T) {
	const src = `tickets_dir: ~/org/tickets
summary_model:
  claude: haiku
summary_effort: low
agents:
  claude:
    binary: claude
    effort: high
stages:
  commit:
    prompt: Commit.
    model: haiku
  review:
    prompt: Review.
    model:
      claude: sonnet
    effort:
      claude: xhigh
  implement:
    prompt: Implement.
pipelines:
  default:
    - stage: commit
      agent: claude
      on_success: done
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(src))
	require.NoError(t, err)

	out, err := yaml.Marshal(cfg)
	require.NoError(t, err)

	again, err := LoadReader(bytes.NewReader(out))
	require.NoError(t, err)

	assert.Equal(t, PerAgent{Any: "haiku"}, again.Stages["commit"].Model)
	assert.Equal(t, PerAgent{ByAgent: map[string]string{"claude": "sonnet"}}, again.Stages["review"].Model)
	assert.Equal(t, PerAgent{ByAgent: map[string]string{"claude": "haiku"}}, again.SummaryModel)
	assert.Equal(t, PerAgent{ByAgent: map[string]string{"claude": "xhigh"}}, again.Stages["review"].Effort)
	assert.Equal(t, PerAgent{Any: "low"}, again.SummaryEffort)
	assert.Equal(t, "high", again.Agents["claude"].Effort)
	// A stage with no model prints `model: null`, which the strict decoder has
	// to read back as no model at all: every stage in a real config has one.
	assert.Equal(t, PerAgent{}, again.Stages["implement"].Model)
	assert.Equal(t, PerAgent{}, again.Stages["implement"].Effort)
}

func TestCheckpointCompactionTokensRoundTrip(t *testing.T) {
	const src = `tickets_dir: ~/org/tickets
agents:
  pi:
    binary: pi
    checkpoint_compaction_tokens: 40000
stages:
  code:
    prompt: Write code.
pipelines:
  default:
    - stage: code
      agent: pi
      on_success: done
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(src))
	require.NoError(t, err)
	assert.Equal(t, 40000, cfg.Agents["pi"].CheckpointCompactionTokens)

	out, err := yaml.Marshal(cfg)
	require.NoError(t, err)

	again, err := LoadReader(bytes.NewReader(out))
	require.NoError(t, err)
	assert.Equal(t, 40000, again.Agents["pi"].CheckpointCompactionTokens)
}

func TestPerAgentFor(t *testing.T) {
	claudeAgent := Agent{Binary: "claude"}
	piAgent := Agent{Binary: "nono", Args: []string{"run", "--", "pi"}}
	otherAgent := Agent{Binary: "programmator"}

	tests := []struct {
		name      string
		model     PerAgent
		agentName string
		agent     Agent
		want      string
	}{
		{name: "unset", agentName: "claude", agent: claudeAgent},
		{name: "scalar applies to every agent", model: PerAgent{Any: "haiku"}, agentName: "pi-grafana-opus-5", agent: piAgent, want: "haiku"},
		{
			name:      "agent name",
			model:     PerAgent{ByAgent: map[string]string{"pi-grafana-opus-5": "anthropic/claude-haiku-4-5"}},
			agentName: "pi-grafana-opus-5", agent: piAgent, want: "anthropic/claude-haiku-4-5",
		},
		{
			name:      "agent kind",
			model:     PerAgent{ByAgent: map[string]string{"pi": "anthropic/claude-haiku-4-5"}},
			agentName: "pi-grafana-opus-5", agent: piAgent, want: "anthropic/claude-haiku-4-5",
		},
		{
			name:      "agent name beats the kind it collides with",
			model:     PerAgent{ByAgent: map[string]string{"claude": "haiku", "pi": "anthropic/claude-haiku-4-5"}},
			agentName: "claude", agent: piAgent, want: "haiku",
		},
		{
			name:      "map without a matching key falls back to nothing",
			model:     PerAgent{ByAgent: map[string]string{"claude": "haiku"}},
			agentName: "pi-grafana-opus-5", agent: piAgent,
		},
		{
			name:      "map and scalar together",
			model:     PerAgent{Any: "haiku", ByAgent: map[string]string{"pi": "anthropic/claude-haiku-4-5"}},
			agentName: "claude", agent: claudeAgent, want: "haiku",
		},
		{
			name:      "an agent with no kind takes only its name or the scalar",
			model:     PerAgent{ByAgent: map[string]string{"": "haiku"}},
			agentName: "programmator", agent: otherAgent,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.model.For(tt.agentName, tt.agent))
		})
	}
}

// TestPiThinkingLevel covers the two ways a pi run picks up a thinking level:
// the effort flag, and the `:<level>` suffix of a model pattern. Both at once
// is a config error; either one alone loads.
func TestPiThinkingLevel(t *testing.T) {
	const src = `tickets_dir: ~/org/tickets
default_agent: pi
agents:
  pi:
    binary: pi
    args: [%s]
    effort: %s
stages:
  commit:
    prompt: Commit.
    model: %s
    effort: %s
pipelines:
  default:
    - stage: commit
      agent: pi
      on_success: done
      on_failure: pause
`
	cases := []struct {
		name        string
		args        string
		agentEffort string
		stageModel  string
		stageEffort string
		wantErr     []string
	}{
		{
			name: "a model suffix alone loads",
			args: `"--model", "anthropic/claude-opus-5:high"`,
		},
		{
			name:        "an effort alone loads",
			args:        `"--model", "anthropic/claude-opus-5"`,
			agentEffort: "high",
		},
		{
			name:        "a stage effort against a stage model suffix",
			stageModel:  "anthropic/claude-opus-5:high",
			stageEffort: "xhigh",
			wantErr:     []string{`effort "xhigh"`, `model "anthropic/claude-opus-5:high"`, `both set pi's thinking level ("high")`},
		},
		{
			name:        "an agent effort against the suffix in the agent's own arguments",
			args:        `"--model", "anthropic/claude-opus-5:high"`,
			agentEffort: "high",
			wantErr:     []string{`pipeline "default" stage 0`, `effort "high"`, `model "anthropic/claude-opus-5:high"`},
		},
		{
			name:        "a stage model without a suffix replaces the one that has it",
			args:        `"--model", "anthropic/claude-opus-5:high"`,
			stageModel:  "anthropic/claude-haiku-4-5",
			stageEffort: "xhigh",
		},
		{
			name:        "a stage model replaces the suffix an agent effort would clash with",
			args:        `"--model", "anthropic/claude-opus-5:high"`,
			agentEffort: "low",
			stageModel:  "anthropic/claude-haiku-4-5",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())

			in := fmt.Sprintf(src, tc.args, tc.agentEffort, tc.stageModel, tc.stageEffort)
			cfg, err := LoadReader(strings.NewReader(in))
			if len(tc.wantErr) > 0 {
				require.Error(t, err)
				for _, want := range tc.wantErr {
					assert.ErrorContains(t, err, want)
				}
				return
			}
			require.NoError(t, err)

			agent := cfg.Agents["pi"]
			args := agent.ArgsWith(cfg.Stages["commit"].Model.For("pi", agent), cfg.Stages["commit"].Effort.For("pi", agent))
			assert.Equal(t, 1, strings.Count(strings.Join(args, " "), "--model"), "one model flag: %v", args)
		})
	}
}

func TestAgentArgsWith(t *testing.T) {
	tests := []struct {
		name          string
		agent         Agent
		model         string
		effort        string
		want          []string
		wantEffModel  string
		wantEffEffort string
	}{
		{
			name:         "nothing to select leaves the arguments alone",
			agent:        Agent{Binary: "pi", Args: []string{"--model", "anthropic/claude-opus-5"}},
			want:         []string{"--model", "anthropic/claude-opus-5"},
			wantEffModel: "anthropic/claude-opus-5",
		},
		{
			name:         "plain binary without a configured model",
			agent:        Agent{Binary: "claude", Args: []string{"--dangerously-skip-permissions"}},
			model:        "haiku",
			want:         []string{"--dangerously-skip-permissions", "--model", "haiku"},
			wantEffModel: "haiku",
		},
		{
			name:         "replaces the configured model",
			agent:        Agent{Binary: "pi", Args: []string{"--model", "anthropic/claude-opus-5", "--yolo"}},
			model:        "anthropic/claude-haiku-4-5",
			want:         []string{"--yolo", "--model", "anthropic/claude-haiku-4-5"},
			wantEffModel: "anthropic/claude-haiku-4-5",
		},
		{
			name:         "replaces the joined form",
			agent:        Agent{Binary: "claude", Args: []string{"--model=opus", "--verbose"}},
			model:        "haiku",
			want:         []string{"--verbose", "--model", "haiku"},
			wantEffModel: "haiku",
		},
		{
			name:         "wrapper keeps its own arguments",
			agent:        Agent{Binary: "nono", Args: []string{"run", "--profile", "agent", "--", "pi", "--model", "anthropic/claude-opus-5"}},
			model:        "anthropic/claude-haiku-4-5",
			want:         []string{"run", "--profile", "agent", "--", "pi", "--model", "anthropic/claude-haiku-4-5"},
			wantEffModel: "anthropic/claude-haiku-4-5",
		},
		{
			name:         "a wrapper resolves the model from the arguments after the separator",
			agent:        Agent{Binary: "nono", Args: []string{"run", "--profile", "agent", "--", "pi", "--model", "anthropic/claude-opus-5"}},
			want:         []string{"run", "--profile", "agent", "--", "pi", "--model", "anthropic/claude-opus-5"},
			wantEffModel: "anthropic/claude-opus-5",
		},
		{
			name:         "a cycling list is left alone",
			agent:        Agent{Binary: "pi", Args: []string{"--models", "sonnet,haiku"}},
			model:        "haiku",
			want:         []string{"--models", "sonnet,haiku", "--model", "haiku"},
			wantEffModel: "haiku",
		},
		{
			name:         "no arguments at all",
			agent:        Agent{Binary: "claude"},
			model:        "haiku",
			want:         []string{"--model", "haiku"},
			wantEffModel: "haiku",
		},
		{
			name:         "a trailing model flag takes no value with it",
			agent:        Agent{Binary: "claude", Args: []string{"--verbose", "--model"}},
			model:        "haiku",
			want:         []string{"--verbose", "--model", "haiku"},
			wantEffModel: "haiku",
		},
		{
			name:          "the agent's own effort applies with nothing else set",
			agent:         Agent{Binary: "claude", Args: []string{"--verbose"}, Effort: "high"},
			want:          []string{"--verbose", "--effort", "high"},
			wantEffEffort: "high",
		},
		{
			name:          "pi takes its own flag",
			agent:         Agent{Binary: "pi", Effort: "high"},
			want:          []string{"--thinking", "high"},
			wantEffEffort: "high",
		},
		{
			name:          "the stage effort beats the agent's own",
			agent:         Agent{Binary: "claude", Effort: "high"},
			effort:        "xhigh",
			want:          []string{"--effort", "xhigh"},
			wantEffEffort: "xhigh",
		},
		{
			name:          "replaces a configured effort rather than repeating it",
			agent:         Agent{Binary: "claude", Args: []string{"--effort", "low", "--verbose"}},
			effort:        "high",
			want:          []string{"--verbose", "--effort", "high"},
			wantEffEffort: "high",
		},
		{
			name:          "replaces the joined form of the effort flag",
			agent:         Agent{Binary: "pi", Args: []string{"--thinking=off", "--yolo"}, Effort: "high"},
			want:          []string{"--yolo", "--thinking", "high"},
			wantEffEffort: "high",
		},
		{
			name:          "a wrapper keeps its own arguments around the effort",
			agent:         Agent{Binary: "nono", Args: []string{"run", "--profile", "agent", "--", "pi", "--thinking", "off"}},
			effort:        "high",
			want:          []string{"run", "--profile", "agent", "--", "pi", "--thinking", "high"},
			wantEffEffort: "high",
		},
		{
			name:          "model and effort together",
			agent:         Agent{Binary: "claude", Args: []string{"--model", "opus", "--effort", "low"}},
			model:         "haiku",
			effort:        "high",
			want:          []string{"--model", "haiku", "--effort", "high"},
			wantEffModel:  "haiku",
			wantEffEffort: "high",
		},
		{
			name:  "an agent with no effort flag drops it, having been rejected by Validate",
			agent: Agent{Binary: "programmator", Args: []string{"--go"}, Effort: "high"},
			want:  []string{"--go"},
		},
		{
			// The effort the CLI receives is the one in the arguments, so that
			// is what the run is recorded as having used. The arguments keep
			// their order: nothing is selected, so nothing is rewritten.
			name:          "resolves the effort from the arguments when nothing overrides it",
			agent:         Agent{Binary: "claude", Args: []string{"--model", "opus", "--effort", "low"}},
			want:          []string{"--model", "opus", "--effort", "low"},
			wantEffModel:  "opus",
			wantEffEffort: "low",
		},
		{
			name:          "a wrapper resolves the joined effort form after the separator",
			agent:         Agent{Binary: "nono", Args: []string{"run", "--", "pi", "--thinking=high"}},
			want:          []string{"run", "--", "pi", "--thinking=high"},
			wantEffEffort: "high",
		},
		{
			name:          "the agent's own effort beats the one in its arguments",
			agent:         Agent{Binary: "claude", Args: []string{"--effort", "low"}, Effort: "high"},
			want:          []string{"--effort", "high"},
			wantEffEffort: "high",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configured := slices.Clone(tt.agent.Args)
			got := tt.agent.ArgsWith(tt.model, tt.effort)
			assert.Equal(t, tt.want, got)

			effModel, effEffort := tt.agent.Effective(tt.model, tt.effort)
			assert.Equal(t, tt.wantEffModel, effModel, "effective model")
			assert.Equal(t, tt.wantEffEffort, effEffort, "effective effort")
			// A shared backing array would let one stage's override rewrite the
			// arguments every later run of that agent is spawned with.
			assert.Equal(t, configured, tt.agent.Args, "configured args must not be mutated")
		})
	}
}

func TestLoadFileNotFound(t *testing.T) {
	_, err := Load("testdata/does_not_exist.yaml")
	require.ErrorIs(t, err, ErrNotFound)
	assert.Contains(t, err.Error(), "does_not_exist.yaml")
}

func TestLoadMalformedYAML(t *testing.T) {
	_, err := Load("testdata/malformed.yaml")
	require.Error(t, err)
}

func TestLoadLastStageNotDone(t *testing.T) {
	_, err := Load("testdata/last_stage_next.yaml")
	require.ErrorContains(t, err, "last stage must not have on_success=next")
}

func TestLoadDuplicateStageInPipeline(t *testing.T) {
	_, err := Load("testdata/duplicate_stage.yaml")
	require.ErrorContains(t, err, "duplicate stage")
}

func TestLoadUnknownDefaultAgent(t *testing.T) {
	input := `
tickets_dir: /tmp/tasks
default_agent: nonexistent
agents:
  a:
    binary: agent-bin
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: pause
`
	_, err := LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, `default_agent "nonexistent": not found in agents`)
}

func TestDefaultAgentDefault(t *testing.T) {
	cfg, err := Load("testdata/minimal.yaml")
	require.NoError(t, err)
	assert.Equal(t, "claude", cfg.DefaultAgent)
}

func TestDefaultAgentSingleInference(t *testing.T) {
	input := `
agents:
  my-agent:
    binary: my-agent-bin
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: my-agent
      on_success: done
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, "my-agent", cfg.DefaultAgent)
}

func TestDefaultAgentMultipleNoClaudeError(t *testing.T) {
	input := `
agents:
  agent-a:
    binary: a-bin
  agent-b:
    binary: b-bin
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: agent-a
      on_success: done
      on_failure: pause
`
	_, err := LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "could not infer")
}

func TestLoadMinimalDefaultsBranchPrefix(t *testing.T) {
	cfg, err := Load("testdata/minimal.yaml")
	require.NoError(t, err)
	assert.Equal(t, "kontora", cfg.BranchPrefix)
}

func TestLoadBranchNaming(t *testing.T) {
	cfg, err := Load("testdata/branch_naming.yaml")
	require.NoError(t, err)
	assert.Equal(t, BranchNaming{Mode: BranchNamingModeSlug}, cfg.BranchNaming)
	assert.Equal(t, BranchNaming{Mode: BranchNamingModeOff}, cfg.Projects["legacy"].BranchNaming)

	tests := []struct {
		name    string
		fixture string
		mode    string
	}{
		{name: "llm mode", fixture: "branch_naming_llm.yaml", mode: "llm"},
		{name: "unknown project mode", fixture: "project_branch_naming_unknown.yaml", mode: "automatic"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(filepath.Join("testdata", tt.fixture))
			require.Error(t, err)
			assert.ErrorContains(t, err, "branch_naming.mode")
			assert.ErrorContains(t, err, tt.mode)
		})
	}
}

func TestLoadMinimalDefaultsTmuxSession(t *testing.T) {
	cfg, err := Load("testdata/minimal.yaml")
	require.NoError(t, err)
	assert.Equal(t, "kontora", cfg.TmuxSession)
	assert.Equal(t, "kontora", cfg.TmuxSessionName())

	// Configs built in memory skip applyDefaults, so TmuxSessionName has to
	// carry the fallback as well. The daemon, CLI, TUI, and web all read it.
	assert.Equal(t, "kontora", (&Config{}).TmuxSessionName())
}

// A tmux session name reaches both a JSON string literal and a shell command
// through the wait-for channel the daemon writes into the agent's hook
// settings, so anything outside [A-Za-z0-9_-] has to be rejected at load. A
// leading "-" goes too: it makes the channel name look like a tmux flag.
func TestValidateTmuxSession(t *testing.T) {
	cases := []struct {
		name    string
		session string
		wantErr bool
	}{
		{name: "default", session: "kontora"},
		{name: "hyphen", session: "kontora-work"},
		{name: "underscore and digit", session: "k_1"},
		{name: "64 characters", session: strings.Repeat("a", 64)},
		{name: "empty", session: "", wantErr: true},
		{name: "leading hyphen", session: "-x", wantErr: true},
		{name: "dot", session: "a.b", wantErr: true},
		{name: "colon", session: "a:b", wantErr: true},
		{name: "space", session: "a b", wantErr: true},
		{name: "double quote", session: `a"b`, wantErr: true},
		{name: "backtick", session: "a`b", wantErr: true},
		{name: "command substitution", session: "$(x)", wantErr: true},
		{name: "65 characters", session: strings.Repeat("a", 65), wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				DefaultAgent: "a",
				TmuxSession:  tc.session,
				Agents:       map[string]Agent{"a": {Binary: "agent-bin"}},
			}
			err := cfg.Validate()
			if !tc.wantErr {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), "tmux_session")
			assert.Contains(t, err.Error(), "[A-Za-z0-9_-]")
		})
	}
}

func TestLoadWebConfig(t *testing.T) {
	input := `
tickets_dir: /tmp/tasks
default_agent: a
web:
  enabled: true
  host: 0.0.0.0
  port: 9090
agents:
  a:
    binary: agent-bin
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	require.NotNil(t, cfg.Web.Enabled)
	assert.True(t, *cfg.Web.Enabled)
	assert.Equal(t, "0.0.0.0", cfg.Web.Host)
	assert.Equal(t, 9090, cfg.Web.Port)
}

func TestLoadWebConfigDefaults(t *testing.T) {
	cfg, err := Load("testdata/minimal.yaml")
	require.NoError(t, err)
	require.NotNil(t, cfg.Web.Enabled)
	assert.True(t, *cfg.Web.Enabled)
	assert.Equal(t, "127.0.0.1", cfg.Web.Host)
	assert.Equal(t, 8080, cfg.Web.Port)
}

func TestLoadWebTheme(t *testing.T) {
	base := "agents:\n  claude:\n    binary: claude\n"
	for _, tc := range []struct{ name, input, want string }{
		{name: "absent web", want: "system"},
		{name: "absent theme", input: "web: {enabled: false}\n", want: "system"},
		{name: "system", input: "web: {theme: system}\n", want: "system"},
		{name: "light", input: "web: {theme: light}\n", want: "light"},
		{name: "dark", input: "web: {theme: dark}\n", want: "dark"},
		{name: "invalid mode", input: "web: {theme: auto}\n"},
		{name: "uppercase", input: "web: {theme: Dark}\n"},
		{name: "whitespace", input: "web: {theme: ' dark '}\n"},
		{name: "empty string", input: "web: {theme: ''}\n"},
		{name: "null", input: "web: {theme: null}\n"},
		{name: "boolean", input: "web: {theme: false}\n"},
		{name: "sequence", input: "web: {theme: [dark]}\n"},
		{name: "merge", input: "web: {<<: {theme: dark}}\n", want: "dark"},
		{name: "merge with null", input: "web: {<<: {theme: null}}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(base + tc.input))
			if tc.want == "" {
				require.ErrorContains(t, err, "web.theme")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Web.Theme)
			assert.Equal(t, tc.want, cfg.Web.ThemePreference())
		})
	}
}

func TestLoadPocketIDConfigPath(t *testing.T) {
	base := "agents:\n  claude:\n    binary: claude\n"
	for _, tc := range []struct {
		name, input, want string
		invalid           bool
	}{
		{name: "omitted"},
		{name: "relative", input: "pocket_id: ./pocket-id/pocket-id.yaml\n", want: "./pocket-id/pocket-id.yaml"},
		{name: "absolute", input: "pocket_id: /config/pocket-id.yaml\n", want: "/config/pocket-id.yaml"},
		{name: "null", input: "pocket_id:\n", invalid: true},
		{name: "blank", input: "pocket_id: ' '\n", invalid: true},
		{name: "boolean", input: "pocket_id: false\n", invalid: true},
		{name: "mapping", input: "pocket_id: {client_secret: private}\n", invalid: true},
		{name: "merged null", input: "<<: {pocket_id: null}\n", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(base + tc.input))
			if tc.invalid {
				require.EqualError(t, err, "pocket_id must be a nonempty path to a private Pocket ID YAML file")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.PocketIDConfigPath)
		})
	}
}

func TestLoadMetrics(t *testing.T) {
	base := `
tickets_dir: /tmp/tasks
default_agent: a
agents:
  a:
    binary: agent-bin
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: pause
`
	tests := []struct {
		name    string
		metrics string
		wantErr string
		check   func(t *testing.T, m Metrics)
	}{
		{
			name: "absent section defaults to off with a 60s interval",
			check: func(t *testing.T, m Metrics) {
				require.NotNil(t, m.Enabled)
				assert.False(t, *m.Enabled)
				assert.Equal(t, 60*time.Second, m.Interval.Duration)
				assert.Empty(t, m.Endpoint)
			},
		},
		{
			name: "enabled without an endpoint is valid",
			metrics: `
metrics:
  enabled: true
`,
			check: func(t *testing.T, m Metrics) {
				require.NotNil(t, m.Enabled)
				assert.True(t, *m.Enabled)
				assert.Empty(t, m.Endpoint, "an empty endpoint leaves the address to OTEL_EXPORTER_OTLP_*")
				assert.Equal(t, 60*time.Second, m.Interval.Duration)
			},
		},
		{
			name: "full section round-trips",
			metrics: `
metrics:
  enabled: true
  endpoint: localhost:4318
  insecure: true
  interval: 10s
  headers:
    authorization: Bearer tok
`,
			check: func(t *testing.T, m Metrics) {
				assert.Equal(t, "localhost:4318", m.Endpoint)
				assert.Equal(t, 10*time.Second, m.Interval.Duration)
				assert.Equal(t, map[string]string{"authorization": "Bearer tok"}, m.Headers)
				insecure, conflict := m.ResolveInsecure()
				assert.True(t, insecure)
				assert.False(t, conflict)
			},
		},
		{
			name: "an http endpoint overrides insecure",
			metrics: `
metrics:
  enabled: true
  endpoint: http://collector:4318
`,
			check: func(t *testing.T, m Metrics) {
				assert.Equal(t, "http", m.EndpointScheme())
				insecure, conflict := m.ResolveInsecure()
				assert.True(t, insecure, "the scheme decides, not the unset insecure field")
				assert.False(t, conflict)
			},
		},
		{
			name: "an https endpoint with insecure true conflicts",
			metrics: `
metrics:
  enabled: true
  endpoint: https://collector:4318
  insecure: true
`,
			check: func(t *testing.T, m Metrics) {
				insecure, conflict := m.ResolveInsecure()
				assert.False(t, insecure, "the scheme wins")
				assert.True(t, conflict)
			},
		},
		{
			name: "a zero interval reads as unset and takes the default",
			metrics: `
metrics:
  enabled: true
  interval: 0s
`,
			check: func(t *testing.T, m Metrics) {
				assert.Equal(t, 60*time.Second, m.Interval.Duration)
			},
		},
		{
			name: "a negative interval is rejected when enabled",
			metrics: `
metrics:
  enabled: true
  interval: -5s
`,
			wantErr: "metrics.interval",
		},
		{
			name: "a non-positive interval is ignored while disabled",
			metrics: `
metrics:
  enabled: false
  interval: -5s
`,
			check: func(t *testing.T, m Metrics) {
				assert.Equal(t, -5*time.Second, m.Interval.Duration)
			},
		},
		{
			name: "an unsupported endpoint scheme is rejected",
			metrics: `
metrics:
  enabled: true
  endpoint: grpc://collector:4317
`,
			wantErr: `scheme "grpc" is not supported`,
		},
		{
			name: "an unknown metrics field is rejected",
			metrics: `
metrics:
  enabled: true
  compression: gzip
`,
			wantErr: "field compression not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(base + tt.metrics))
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			tt.check(t, cfg.Metrics)
		})
	}
}

// TestValidateMetricsInterval covers the zero interval a YAML load can never
// produce, because applyDefaults fills it in. A config assembled in memory
// (the daemon's own tests, the TUI) skips defaults and reaches Validate raw.
func TestValidateMetricsInterval(t *testing.T) {
	cfg := &Config{
		DefaultAgent: "a",
		TmuxSession:  "kontora",
		BranchNaming: BranchNaming{Mode: BranchNamingModeSlug},
		Agents:       map[string]Agent{"a": {Binary: "agent-bin"}},
		Metrics:      Metrics{Enabled: new(true)},
	}
	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "metrics.interval")
}

func TestAgentEnvironment(t *testing.T) {
	input := `
agents:
  claude:
    binary: claude
    environment:
      CLAUDE_CONFIG_DIR: /custom/config
      MY_VAR: hello
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: claude
      on_success: done
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"CLAUDE_CONFIG_DIR": "/custom/config",
		"MY_VAR":            "hello",
	}, cfg.Agents["claude"].Environment)
}

func TestPipelineRunningStatus(t *testing.T) {
	for _, tc := range []struct {
		name, value, declared string
		wantErr               bool
	}{
		{"omitted", "", "awaiting_data", false},
		{"explicit default", "in_progress", "awaiting_data", false},
		{"custom", "awaiting_data", "awaiting_data", false},
		{"undeclared", "awaiting_data", "review", true},
		{"open", "open", "review", true},
		{"todo", "todo", "review", true},
		{"paused", "paused", "review", true},
		{"human review", "human_review", "review", true},
		{"done", "done", "review", true},
		{"cancelled", "cancelled", "review", true},
		{"archived", "archived", "review", true},
		{"legacy closed", "closed", "closed", true},
		{"reserved next", "next", "review", true},
		{"reserved retry", "retry", "review", true},
		{"reserved back", "back", "review", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := fmt.Sprintf("agents:\n  a:\n    binary: bin\nstatuses: [%s]\nstages:\n  s:\n    prompt: x\npipelines:\n  p:\n    - stage: s\n      agent: a\n      on_success: done\n      on_failure: pause\n", tc.declared)
			if tc.value != "" {
				input += "      running_status: " + tc.value + "\n"
			}
			cfg, err := LoadReader(strings.NewReader(input))
			if tc.wantErr {
				require.ErrorContains(t, err, "invalid running_status")
				assert.ErrorContains(t, err, "(use in_progress or a declared custom status other than closed)")
				return
			}
			require.NoError(t, err)
			want := tc.value
			if want == "" {
				want = "in_progress"
			}
			assert.Equal(t, want, cfg.Pipelines["p"].Legacy[0].EffectiveRunningStatus())
			data, err := yaml.Marshal(cfg)
			require.NoError(t, err)
			reloaded, err := LoadReader(bytes.NewReader(data))
			require.NoError(t, err)
			assert.Equal(t, want, reloaded.Pipelines["p"].Legacy[0].EffectiveRunningStatus())
		})
	}
	assert.Equal(t, "in_progress", (PipelineStep{}).EffectiveRunningStatus())
}

func TestLoadCustomStatuses(t *testing.T) {
	cfg, err := Load("testdata/custom_statuses.yaml")
	require.NoError(t, err)
	assert.Equal(t, []string{"review", "qa"}, cfg.Statuses)
	assert.True(t, cfg.IsCustomStatus("review"))
	assert.True(t, cfg.IsCustomStatus("qa"))
	assert.False(t, cfg.IsCustomStatus("done"))
}

func TestHumanReviewFirstClass(t *testing.T) {
	// human_review works in on_success/on_failure without being declared
	// under statuses, and IsCustomStatus returns false for it (it's built-in).
	input := `
agents:
  a:
    binary: bin
stages:
  s:
    prompt: x
pipelines:
  p:
    - stage: s
      agent: a
      on_success: human_review
      on_failure: human_review
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.False(t, cfg.IsCustomStatus("human_review"))
	assert.Empty(t, cfg.Statuses)
}

func TestHumanReviewDeclaredStatusDropped(t *testing.T) {
	// Old configs listing human_review under statuses should keep loading.
	input := `
agents:
  a:
    binary: bin
statuses: [human_review, review]
stages:
  s:
    prompt: x
pipelines:
  p:
    - stage: s
      agent: a
      on_success: human_review
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, []string{"review"}, cfg.Statuses)
}

func TestCustomStatusClashBuiltin(t *testing.T) {
	input := `
agents:
  a:
    binary: bin
statuses: [done]
stages:
  s:
    prompt: x
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: pause
`
	_, err := LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "clashes with built-in status")
}

func TestCustomStatusClashArchived(t *testing.T) {
	input := `
agents:
  a:
    binary: bin
statuses: [archived]
stages:
  s:
    prompt: x
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: pause
`
	_, err := LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "clashes with built-in status")
}

func TestCustomStatusClashReserved(t *testing.T) {
	input := `
agents:
  a:
    binary: bin
statuses: [next]
stages:
  s:
    prompt: x
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: pause
`
	_, err := LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "clashes with reserved keyword")
}

func TestCustomStatusDuplicate(t *testing.T) {
	input := `
agents:
  a:
    binary: bin
statuses: [review, review]
stages:
  s:
    prompt: x
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: pause
`
	_, err := LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "duplicate")
}

func TestCustomStatusInvalidFormat(t *testing.T) {
	input := `
agents:
  a:
    binary: bin
statuses: [Review]
stages:
  s:
    prompt: x
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: pause
`
	_, err := LoadReader(strings.NewReader(input))
	require.ErrorContains(t, err, "must match")
}

func TestCustomStatusOnSuccessReference(t *testing.T) {
	input := `
agents:
  a:
    binary: bin
statuses: [review]
stages:
  s:
    prompt: x
pipelines:
  p:
    - stage: s
      agent: a
      on_success: review
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, "review", cfg.Pipelines["p"].Legacy[0].OnSuccess)
}

func TestCustomStatusOnFailureReference(t *testing.T) {
	input := `
agents:
  a:
    binary: bin
statuses: [needs_fix]
stages:
  s:
    prompt: x
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: needs_fix
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, "needs_fix", cfg.Pipelines["p"].Legacy[0].OnFailure)
}

func TestCustomStatusLastStageNotNext(t *testing.T) {
	input := `
agents:
  a:
    binary: bin
statuses: [review]
stages:
  s:
    prompt: x
pipelines:
  p:
    - stage: s
      agent: a
      on_success: review
      on_failure: pause
`
	_, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
}

func TestPlannotatorDefaults(t *testing.T) {
	cfg, err := Load("testdata/minimal.yaml")
	require.NoError(t, err)

	assert.Equal(t, "plannotator", cfg.Plannotator.Binary)
	assert.Equal(t, 30*time.Minute, cfg.Plannotator.Timeout.Duration)
	assert.Equal(t, "~/.kontora/plannotator-reviews", cfg.Plannotator.ReviewsDir)
}

func TestPlannotatorOverride(t *testing.T) {
	input := `
plannotator:
  binary: /usr/local/bin/plannotator
  timeout: 10m
  reviews_dir: /tmp/reviews
agents:
  claude:
    binary: claude
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: claude
      on_success: done
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, "/usr/local/bin/plannotator", cfg.Plannotator.Binary)
	assert.Equal(t, 10*time.Minute, cfg.Plannotator.Timeout.Duration)
	assert.Equal(t, "/tmp/reviews", cfg.Plannotator.ReviewsDir)
}

func TestDefaultReworkStageMerged(t *testing.T) {
	cfg, err := Load("testdata/minimal.yaml")
	require.NoError(t, err)

	rework, ok := cfg.Stages["rework"]
	require.True(t, ok, "built-in rework stage should be merged when absent")
	assert.Contains(t, rework.Prompt, "plannotatorReview")
	assert.Equal(t, 30*time.Minute, rework.Timeout.Duration)
	assert.True(t, cfg.ReworkIsBuiltin)
}

func TestUserReworkStageWins(t *testing.T) {
	input := `
agents:
  claude:
    binary: claude
stages:
  s:
    prompt: do stuff
  rework:
    prompt: "custom rework prompt"
    timeout: 5m
pipelines:
  p:
    - stage: s
      agent: claude
      on_success: done
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, "custom rework prompt", cfg.Stages["rework"].Prompt)
	assert.Equal(t, 5*time.Minute, cfg.Stages["rework"].Timeout.Duration)
	assert.False(t, cfg.ReworkIsBuiltin, "user-provided rework should not be marked as built-in")
}

func TestLoadReaderValid(t *testing.T) {
	const input = `
tickets_dir: /tmp/tasks
default_agent: a
agents:
  a:
    binary: agent-bin
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: pause
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, "/tmp/tasks", cfg.TicketsDir)
	for _, suffix := range []string{"---\ntickets_dir: /tmp/ignored\n", "---\n"} {
		_, err := LoadReader(strings.NewReader(input + suffix))
		require.ErrorContains(t, err, "expected one YAML document")
		connection, err := ReadDaemonConnection(strings.NewReader(input + suffix))
		require.NoError(t, err)
		assert.Equal(t, cfg.TicketsDir, connection.TicketsDir)
	}
}

func TestLoadSummaryPrompt(t *testing.T) {
	for _, tc := range []struct{ name, global, graph, want, wantErr string }{
		{name: "unset"},
		{name: "global", global: "Write three bullets.", want: "Write three bullets."},
		{name: "whitespace is unset", global: " \n\t"},
		{name: "graph override", global: "Global", graph: "Graph", want: "Graph"},
		{name: "blank graph inherits", global: "Global", graph: " \n\t", want: "Global"},
		{name: "template rejected", global: "{{ .Ticket.Title }}", wantErr: "summary_prompt is plain text"},
		{name: "global NUL rejected even with override", global: "Before\x00after", graph: "Override", wantErr: "summary_prompt contains NUL"},
		{name: "graph NUL rejected", global: "Global", graph: "Before\x00after", wantErr: `pipeline "work": summary_prompt contains NUL`},
		{name: "limit accepted", global: strings.Repeat("é", 2048), want: strings.Repeat("é", 2048)},
		{name: "oversized rejected", global: strings.Repeat("é", 2049), wantErr: "summary_prompt must not exceed 4 KiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := fmt.Sprintf("summary_prompt: %q\n", tc.global) + strings.Replace(workflowConfig,
				"version: 2", fmt.Sprintf("version: 2\n    summary_prompt: %q", tc.graph), 1)
			cfg, err := LoadReader(strings.NewReader(input))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.SummaryPromptFor("work"))
		})
	}
}

func TestLoadProjects(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg, err := Load("testdata/projects.yaml")
	require.NoError(t, err)

	cases := []struct {
		name              string
		want              Project
		wantPipeline      string
		wantChildPipeline string
	}{
		{
			name: "kontora",
			want: Project{
				Path: "~/projects/kontora", Pipeline: "implement", EpicChildPipeline: "epic-child",
				Agent: "claude", BranchPrefix: "feature", ReviewEvidence: true,
			},
			wantPipeline:      "implement",
			wantChildPipeline: "epic-child",
		},
		{
			name: "widget-api",
			want: Project{Path: "~/projects/widget-api"},
		},
		{
			name:              "epic-only",
			want:              Project{Path: "~/projects/epic-only", EpicChildPipeline: "epic-child"},
			wantChildPipeline: "epic-child",
		},
	}

	require.Len(t, cfg.Projects, len(cases))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, cfg.Projects[tc.name])
			repoPath := filepath.Join(home, "projects", tc.name)
			name, p, ok := cfg.ProjectFor(repoPath)
			require.True(t, ok)
			assert.Equal(t, tc.name, name)
			assert.Equal(t, tc.want, p)

			for _, epicChild := range []bool{false, true} {
				wantPipeline := tc.wantPipeline
				if epicChild {
					wantPipeline = tc.wantChildPipeline
				}
				pipeline, agent := cfg.ResolveTicketDefaults(repoPath, "", "", epicChild)
				assert.Equal(t, wantPipeline, pipeline, "epicChild=%t", epicChild)
				assert.Equal(t, tc.want.Agent, agent, "epicChild=%t", epicChild)
			}
		})
	}
}

func TestLoadProjectsRejected(t *testing.T) {
	cases := []struct {
		name    string
		fixture string
		wantErr []string
	}{
		{
			name:    "missing path",
			fixture: "project_missing_path.yaml",
			wantErr: []string{`project "kontora"`, "path is required"},
		},
		{
			name:    "unknown pipeline",
			fixture: "project_unknown_pipeline.yaml",
			wantErr: []string{`project "kontora"`, `unknown pipeline "missing-pipeline"`},
		},
		{
			name:    "unknown epic child pipeline",
			fixture: "project_unknown_epic_child_pipeline.yaml",
			wantErr: []string{`project "kontora"`, "epic_child_pipeline", `unknown pipeline "missing-pipeline"`},
		},
		{
			name:    "epic child pipeline cannot opt out",
			fixture: "project_none_epic_child_pipeline.yaml",
			wantErr: []string{`project "kontora"`, "epic_child_pipeline", `must name a pipeline, not "none"`},
		},
		{
			name:    "unknown agent",
			fixture: "project_unknown_agent.yaml",
			wantErr: []string{`project "kontora"`, `unknown agent "missing-agent"`},
		},
		{
			name:    "duplicate normalized path",
			fixture: "project_duplicate_path.yaml",
			wantErr: []string{`project "second"`, "projects/foo", `duplicates project "first"`},
		},
		{
			name:    "reserved pipeline name",
			fixture: "reserved_pipeline_name.yaml",
			wantErr: []string{`pipeline "none"`, "reserved"},
		},
		{
			name:    "reserved agent name",
			fixture: "reserved_agent_name.yaml",
			wantErr: []string{`agent "none"`, "reserved"},
		},
		{
			name:    "stage model is a sequence",
			fixture: "stage_model_sequence.yaml",
			wantErr: []string{"invalid value", "one value or a map of agent name or agent kind to a value"},
		},
		{
			name:    "stage model names an unknown agent",
			fixture: "stage_model_unknown_agent.yaml",
			wantErr: []string{`stage "commit"`, `model "unknown-agent"`, "neither a configured agent nor an agent kind"},
		},
		{
			name:    "summary model names an unknown agent",
			fixture: "summary_model_unknown_agent.yaml",
			wantErr: []string{"summary_model", `model "unknown-agent"`, "neither a configured agent nor an agent kind"},
		},
		{
			name:    "stage model on an agent that takes no model flag",
			fixture: "stage_model_unsupported_agent.yaml",
			wantErr: []string{`stage "commit"`, `model "haiku"`, `agent "programmator"`},
		},
		{
			name:    "agent effort on an agent that takes no effort flag",
			fixture: "agent_effort_unsupported.yaml",
			wantErr: []string{`agent "programmator"`, `effort "high"`, "programmator takes no flag for"},
		},
		{
			name:    "stage effort names an unknown agent",
			fixture: "stage_effort_unknown_agent.yaml",
			wantErr: []string{`stage "commit"`, `effort "unknown-agent"`, "neither a configured agent nor an agent kind"},
		},
		{
			name:    "stage effort on an agent that takes no effort flag",
			fixture: "stage_effort_unsupported_agent.yaml",
			wantErr: []string{`pipeline "default" stage 0`, `stage "commit"`, `effort "high"`, `agent "programmator"`},
		},
		{
			name:    "checkpoint compaction tokens negative",
			fixture: "checkpoint_compaction_negative.yaml",
			wantErr: []string{`agent "pi"`, "checkpoint_compaction_tokens", "must not be negative"},
		},
		{
			name:    "checkpoint compaction tokens on an unsupported agent",
			fixture: "checkpoint_compaction_unsupported_agent.yaml",
			wantErr: []string{`agent "codex"`, "checkpoint_compaction_tokens", "only pi and claude"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())

			_, err := Load(filepath.Join("testdata", tc.fixture))
			require.Error(t, err)
			for _, want := range tc.wantErr {
				assert.ErrorContains(t, err, want)
			}
		})
	}
}

func TestProjectFor(t *testing.T) {
	home := t.TempDir()
	abs := filepath.Join(home, "projects", "kontora")

	configured := &Config{Projects: map[string]Project{
		"kontora": {Path: "~/projects/kontora", Pipeline: "implement", Agent: "claude"},
	}}

	cases := []struct {
		name     string
		cfg      *Config
		lookup   string
		wantName string
	}{
		{name: "tilde form", cfg: configured, lookup: "~/projects/kontora", wantName: "kontora"},
		{name: "absolute form", cfg: configured, lookup: abs, wantName: "kontora"},
		{name: "trailing slash", cfg: configured, lookup: abs + "/", wantName: "kontora"},
		{name: "subdirectory does not match", cfg: configured, lookup: filepath.Join(abs, "internal")},
		{name: "parent does not match", cfg: configured, lookup: filepath.Dir(abs)},
		{name: "empty lookup", cfg: configured, lookup: ""},
		{name: "no projects configured", cfg: &Config{}, lookup: abs},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", home)

			name, p, ok := tc.cfg.ProjectFor(tc.lookup)
			if tc.wantName == "" {
				assert.False(t, ok)
				assert.Empty(t, name)
				assert.Equal(t, Project{}, p)
				return
			}
			require.True(t, ok)
			assert.Equal(t, tc.wantName, name)
			assert.Equal(t, "implement", p.Pipeline)
			assert.Equal(t, "claude", p.Agent)
		})
	}
}

func TestResolveTicketDefaults(t *testing.T) {
	home := t.TempDir()
	inProject := filepath.Join(home, "projects", "kontora")
	unlisted := filepath.Join(home, "projects", "elsewhere")

	cases := []struct {
		name              string
		projectPipeline   string
		epicChildPipeline string
		defaultPipeline   string
		repoPath          string
		pipeline          string
		agent             string
		epicChild         bool
		wantPipeline      string
		wantAgent         string
	}{
		{
			name:            "explicit value outranks the project",
			projectPipeline: "implement",
			repoPath:        inProject,
			pipeline:        "review",
			wantPipeline:    "review",
			wantAgent:       "claude",
		},
		{
			name:            "the project outranks the default",
			projectPipeline: "implement",
			defaultPipeline: "fallback",
			repoPath:        inProject,
			wantPipeline:    "implement",
			wantAgent:       "claude",
		},
		{
			name:            "the default applies when no project matches",
			defaultPipeline: "fallback",
			repoPath:        unlisted,
			wantPipeline:    "fallback",
		},
		{
			name:            "an explicit value outranks the default with no project",
			defaultPipeline: "fallback",
			repoPath:        unlisted,
			pipeline:        "review",
			wantPipeline:    "review",
		},
		{
			name:            "none opts out of the project and the default",
			projectPipeline: "implement",
			defaultPipeline: "fallback",
			repoPath:        inProject,
			pipeline:        NoneSentinel,
			wantAgent:       "claude",
		},
		{
			name:            "none opts out of the default with no project",
			defaultPipeline: "fallback",
			repoPath:        unlisted,
			pipeline:        NoneSentinel,
		},
		{
			name:         "an unset default leaves the pipeline blank",
			repoPath:     unlisted,
			wantPipeline: "",
		},
		{
			name:            "an agent opt-out still takes the default pipeline",
			projectPipeline: "implement",
			defaultPipeline: "fallback",
			repoPath:        inProject,
			agent:           NoneSentinel,
			wantPipeline:    "implement",
		},
		{
			name:              "an epic child takes the specialized pipeline before other defaults",
			projectPipeline:   "implement",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          inProject,
			epicChild:         true,
			wantPipeline:      "child-implement",
			wantAgent:         "claude",
		},
		{
			name:              "an ordinary ticket ignores the specialized pipeline",
			projectPipeline:   "implement",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          inProject,
			wantPipeline:      "implement",
			wantAgent:         "claude",
		},
		{
			name:              "an epic child can have only a specialized pipeline",
			epicChildPipeline: "child-implement",
			repoPath:          inProject,
			epicChild:         true,
			wantPipeline:      "child-implement",
			wantAgent:         "claude",
		},
		{
			name:              "a specialized pipeline outranks the global default without an ordinary pipeline",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          inProject,
			epicChild:         true,
			wantPipeline:      "child-implement",
			wantAgent:         "claude",
		},
		{
			name:              "an ordinary ticket uses the global default instead of the specialized pipeline",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          inProject,
			wantPipeline:      "fallback",
			wantAgent:         "claude",
		},
		{
			name:              "an ordinary ticket stays blank with only a specialized pipeline",
			epicChildPipeline: "child-implement",
			repoPath:          inProject,
			wantAgent:         "claude",
		},
		{
			name:            "an epic child falls back to the ordinary project pipeline",
			projectPipeline: "implement",
			defaultPipeline: "fallback",
			repoPath:        inProject,
			epicChild:       true,
			wantPipeline:    "implement",
			wantAgent:       "claude",
		},
		{
			name:            "an epic child falls back to the global default",
			defaultPipeline: "fallback",
			repoPath:        inProject,
			epicChild:       true,
			wantPipeline:    "fallback",
			wantAgent:       "claude",
		},
		{
			name:      "an epic child stays blank without pipeline defaults",
			repoPath:  inProject,
			epicChild: true,
			wantAgent: "claude",
		},
		{
			name:              "an explicit pipeline outranks the specialized pipeline",
			projectPipeline:   "implement",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          inProject,
			pipeline:          "review",
			epicChild:         true,
			wantPipeline:      "review",
			wantAgent:         "claude",
		},
		{
			name:              "pipeline opt-out skips the specialized pipeline and keeps the project agent",
			projectPipeline:   "implement",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          inProject,
			pipeline:          NoneSentinel,
			epicChild:         true,
			wantAgent:         "claude",
		},
		{
			name:              "agent opt-out keeps the specialized pipeline",
			projectPipeline:   "implement",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          inProject,
			agent:             NoneSentinel,
			epicChild:         true,
			wantPipeline:      "child-implement",
		},
		{
			name:              "both opt-outs skip every project and global default",
			projectPipeline:   "implement",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          inProject,
			pipeline:          NoneSentinel,
			agent:             NoneSentinel,
			epicChild:         true,
		},
		{
			name:              "an explicit agent is unchanged for an epic child",
			epicChildPipeline: "child-implement",
			repoPath:          inProject,
			agent:             "pi",
			epicChild:         true,
			wantPipeline:      "child-implement",
			wantAgent:         "pi",
		},
		{
			name:              "an explicit agent is unchanged for an ordinary ticket",
			projectPipeline:   "implement",
			epicChildPipeline: "child-implement",
			repoPath:          inProject,
			agent:             "pi",
			wantPipeline:      "implement",
			wantAgent:         "pi",
		},
		{
			name:              "an unmatched epic child takes only the global default",
			projectPipeline:   "implement",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          unlisted,
			epicChild:         true,
			wantPipeline:      "fallback",
		},
		{
			name:              "an unmatched epic child stays blank without a global default",
			projectPipeline:   "implement",
			epicChildPipeline: "child-implement",
			repoPath:          unlisted,
			epicChild:         true,
		},
		{
			name:              "an unmatched epic child keeps explicit values",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          unlisted,
			pipeline:          "review",
			agent:             "pi",
			epicChild:         true,
			wantPipeline:      "review",
			wantAgent:         "pi",
		},
		{
			name:              "an unmatched epic child can opt out of the global default",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          unlisted,
			pipeline:          NoneSentinel,
			agent:             NoneSentinel,
			epicChild:         true,
		},
		{
			name:              "an empty repository path takes only the global default",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			epicChild:         true,
			wantPipeline:      "fallback",
		},
		{
			name:              "an epic child in a subdirectory does not inherit project defaults",
			epicChildPipeline: "child-implement",
			defaultPipeline:   "fallback",
			repoPath:          filepath.Join(inProject, "internal"),
			epicChild:         true,
			wantPipeline:      "fallback",
		},
		{
			name:              "an epic child matches the normalized project path",
			epicChildPipeline: "child-implement",
			repoPath:          "~/projects/kontora/",
			epicChild:         true,
			wantPipeline:      "child-implement",
			wantAgent:         "claude",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", home)

			cfg := &Config{
				DefaultPipeline: tc.defaultPipeline,
				Projects: map[string]Project{
					"kontora": {
						Path: "~/projects/kontora", Pipeline: tc.projectPipeline,
						EpicChildPipeline: tc.epicChildPipeline, Agent: "claude",
					},
				},
			}
			pipeline, agent := cfg.ResolveTicketDefaults(tc.repoPath, tc.pipeline, tc.agent, tc.epicChild)
			assert.Equal(t, tc.wantPipeline, pipeline)
			assert.Equal(t, tc.wantAgent, agent)
		})
	}
}

func TestLoadDefaultPipeline(t *testing.T) {
	const base = `
tickets_dir: /tmp/tasks
agents:
  a:
    binary: agent-bin
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: a
      on_success: done
      on_failure: pause
`

	cases := []struct {
		name    string
		extra   string
		want    string
		wantErr string
	}{
		{name: "unset stays blank"},
		{name: "a configured name is kept", extra: "default_pipeline: p\n", want: "p"},
		{name: "an unknown name is rejected", extra: "default_pipeline: nope\n", wantErr: `default_pipeline "nope": unknown pipeline`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(base + tc.extra))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.DefaultPipeline)
		})
	}
}

func TestBranchNamingFor(t *testing.T) {
	home := t.TempDir()
	cfg := &Config{
		BranchNaming: BranchNaming{Mode: BranchNamingModeSlug},
		Projects: map[string]Project{
			"api":    {Path: "~/projects/api", BranchNaming: BranchNaming{Mode: BranchNamingModeOff}},
			"worker": {Path: "~/projects/worker"},
		},
	}

	tests := []struct {
		name   string
		lookup string
		want   string
	}{
		{name: "project mode overrides global mode", lookup: "~/projects/api", want: BranchNamingModeOff},
		{name: "project mode by absolute path", lookup: filepath.Join(home, "projects", "api"), want: BranchNamingModeOff},
		{name: "project without mode uses global mode", lookup: "~/projects/worker", want: BranchNamingModeSlug},
		{name: "unmatched project uses global mode", lookup: "~/projects/other", want: BranchNamingModeSlug},
		{name: "empty path uses global mode", lookup: "", want: BranchNamingModeSlug},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", home)
			assert.Equal(t, BranchNaming{Mode: tt.want}, cfg.BranchNamingFor(tt.lookup))
		})
	}

	assert.Equal(t, BranchNaming{Mode: BranchNamingModeSlug}, (&Config{}).BranchNamingFor("/repos/api"))
}

func TestBranchPrefixFor(t *testing.T) {
	home := t.TempDir()
	cfg := &Config{
		BranchPrefix: "kontora",
		Projects: map[string]Project{
			"kontora":    {Path: "~/projects/kontora", BranchPrefix: "feature"},
			"widget-api": {Path: "~/projects/widget-api"},
		},
	}

	cases := []struct {
		name   string
		lookup string
		want   string
	}{
		{name: "project prefix", lookup: "~/projects/kontora", want: "feature"},
		{name: "project prefix by absolute path", lookup: filepath.Join(home, "projects", "kontora"), want: "feature"},
		{name: "project without a prefix falls back", lookup: "~/projects/widget-api", want: "kontora"},
		{name: "unconfigured path falls back", lookup: "~/projects/other", want: "kontora"},
		{name: "no path falls back", lookup: "", want: "kontora"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", home)

			assert.Equal(t, tc.want, cfg.BranchPrefixFor(tc.lookup))
		})
	}
}

func TestTicketPrefixFor(t *testing.T) {
	home := t.TempDir()
	cfg := &Config{
		Projects: map[string]Project{
			"sigil-sdk": {Path: "~/projects/sigil-sdk", Prefix: "ss"},
			"kontora":   {Path: "~/projects/kontora"},
		},
	}

	cases := []struct {
		name   string
		lookup string
		want   string
	}{
		{name: "pinned prefix", lookup: "~/projects/sigil-sdk", want: "ss"},
		{name: "pinned prefix by absolute path", lookup: filepath.Join(home, "projects", "sigil-sdk"), want: "ss"},
		{name: "project pinning none", lookup: "~/projects/kontora", want: ""},
		{name: "unconfigured path", lookup: "~/projects/other", want: ""},
		{name: "no path", lookup: "", want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", home)

			assert.Equal(t, tc.want, cfg.TicketPrefixFor(tc.lookup))
		})
	}
}

func TestValidateTicketPrefix(t *testing.T) {
	cases := []struct {
		name    string
		prefix  string
		wantErr bool
	}{
		{name: "unset", prefix: ""},
		{name: "letters", prefix: "ss"},
		{name: "letters and digits", prefix: "h1hss"},
		{name: "uppercase", prefix: "Sig", wantErr: true},
		{name: "hyphen", prefix: "sig-sdk", wantErr: true},
		{name: "path separator", prefix: "a/b", wantErr: true},
		{name: "dot", prefix: "..", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{Projects: map[string]Project{
				"proj": {Path: "~/projects/proj", Prefix: tc.prefix},
			}}

			err := cfg.validateProjects()
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), `project "proj"`)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestLoadHooks(t *testing.T) {
	cfg, err := Load("testdata/hooks_valid.yaml")
	require.NoError(t, err)

	global := cfg.Hooks[HookWorktreeCreated]
	require.Len(t, global, 1)
	assert.Equal(t, "copy claude settings", global[0].Name)
	assert.Equal(t, 5*time.Minute, global[0].Timeout.Duration)
	assert.Equal(t, HookOnFailurePause, global[0].OnFailure)

	project := cfg.Projects["kontora"].Hooks
	require.Len(t, project[HookWorktreeCreated], 1)
	assert.Equal(t, 30*time.Second, project[HookWorktreeCreated][0].Timeout.Duration)
	assert.Equal(t, HookOnFailurePause, project[HookWorktreeCreated][0].OnFailure)

	require.Len(t, project[HookStageEnd], 1)
	assert.Equal(t, 5*time.Minute, project[HookStageEnd][0].Timeout.Duration)
	assert.Equal(t, HookOnFailureWarn, project[HookStageEnd][0].OnFailure)
}

func TestLoadInvalidHooks(t *testing.T) {
	tests := []struct {
		name    string
		fixture string
		wantErr []string
	}{
		{
			name:    "unknown event",
			fixture: "hooks_unknown_event.yaml",
			wantErr: []string{`hooks: unknown event "worktree_destroyed"`, "stage_start"},
		},
		{
			name:    "blank run",
			fixture: "hooks_missing_run.yaml",
			wantErr: []string{"hooks stage_start[1]", "run is required"},
		},
		{
			name:    "unsupported on_failure",
			fixture: "hooks_bad_on_failure.yaml",
			wantErr: []string{`project "kontora" hooks stage_end[0]`, `on_failure "ignore"`},
		},
		{
			name:    "negative timeout",
			fixture: "hooks_negative_timeout.yaml",
			wantErr: []string{"hooks worktree_created[0]", "must not be negative"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(filepath.Join("testdata", tt.fixture))
			require.Error(t, err)
			for _, want := range tt.wantErr {
				assert.ErrorContains(t, err, want)
			}
		})
	}
}

func TestAsyncHookFailurePolicy(t *testing.T) {
	for _, event := range []string{HookTicketCreated, HookStatusChanged, HookWorktreeRemoved} {
		t.Run(event, func(t *testing.T) {
			cfg := &Config{Hooks: Hooks{event: {{Run: "true"}}}}
			cfg.Hooks.applyDefaults()
			require.Equal(t, HookOnFailureWarn, cfg.Hooks[event][0].OnFailure)
			require.NoError(t, cfg.validateHooks())

			cfg.Hooks[event][0].OnFailure = HookOnFailurePause
			require.ErrorContains(t, cfg.validateHooks(), "hooks "+event+"[0]: on_failure must be warn")
			cfg.Projects = map[string]Project{"myrepo": {Hooks: cfg.Hooks}}
			cfg.Hooks = nil
			require.ErrorContains(t, cfg.validateHooks(), `project "myrepo" hooks `+event+"[0]: on_failure must be warn")
		})
	}
}

func TestHooksFor(t *testing.T) {
	home := t.TempDir()
	cfg := &Config{
		Hooks: Hooks{
			HookWorktreeCreated: {{Name: "global", Run: "echo global"}},
			HookStageEnd:        {{Name: "global end", Run: "echo end"}},
		},
		Projects: map[string]Project{
			"kontora": {Path: "~/projects/kontora", Hooks: Hooks{
				HookWorktreeCreated: {{Name: "project", Run: "echo project"}},
			}},
			"widget-api": {Path: "~/projects/widget-api"},
		},
	}

	tests := []struct {
		name     string
		repoPath string
		event    string
		want     []string
	}{
		{
			name:     "global runs before project",
			repoPath: "~/projects/kontora",
			event:    HookWorktreeCreated,
			want:     []string{"global", "project"},
		},
		{
			name:     "project without hooks for the event runs global only",
			repoPath: "~/projects/kontora",
			event:    HookStageEnd,
			want:     []string{"global end"},
		},
		{
			name:     "unmatched repository runs global only",
			repoPath: "~/projects/other",
			event:    HookWorktreeCreated,
			want:     []string{"global"},
		},
		{
			name:     "project without hooks runs global only",
			repoPath: "~/projects/widget-api",
			event:    HookWorktreeCreated,
			want:     []string{"global"},
		},
		{
			name:     "event with no hooks resolves to nothing",
			repoPath: "~/projects/kontora",
			event:    HookStageStart,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", home)

			var names []string
			for _, h := range cfg.HooksFor(tt.repoPath, tt.event) {
				names = append(names, h.Name)
			}
			assert.Equal(t, tt.want, names)
		})
	}
}

func TestLoadAssistant(t *testing.T) {
	base := `
tickets_dir: /tmp/tasks
default_agent: cl
agents:
  cl:
    binary: claude
  p:
    binary: pi
  other:
    binary: aider
stages:
  s:
    prompt: do stuff
pipelines:
  p:
    - stage: s
      agent: cl
      on_success: done
      on_failure: pause
`
	tests := []struct {
		name      string
		assistant string
		wantErr   string
		check     func(t *testing.T, a Assistant)
	}{
		{
			name: "absent section is disabled and still defaulted",
			check: func(t *testing.T, a Assistant) {
				assert.False(t, a.Enabled())
				assert.Equal(t, Companion{Enabled: false, Name: "Kotik"}, a.Companion)
				assert.Equal(t, "/tmp/tasks", a.Workdir)
				assert.Equal(t, AutonomyAsk, a.Autonomy)
				assert.Equal(t, 10*time.Minute, a.Timeout.Duration)
			},
		},
		{
			name: "a claude agent enables it",
			assistant: `
assistant:
  agent: cl
  model: sonnet
  effort: medium
`,
			check: func(t *testing.T, a Assistant) {
				assert.True(t, a.Enabled())
				assert.Equal(t, "cl", a.Agent)
				assert.Equal(t, "sonnet", a.Model)
			},
		},
		{
			name: "an explicit workdir, timeout and autonomy survive the defaults",
			assistant: `
assistant:
  agent: p
  workdir: ~/code
  timeout: 3m
  autonomy: read
`,
			check: func(t *testing.T, a Assistant) {
				assert.Equal(t, "~/code", a.Workdir, "the tilde stays literal")
				assert.Equal(t, 3*time.Minute, a.Timeout.Duration)
				assert.Equal(t, AutonomyRead, a.Autonomy)
			},
		},
		{
			name: "an agent absent from agents is rejected",
			assistant: `
assistant:
  agent: nope
`,
			wantErr: `assistant.agent "nope": not found in agents`,
		},
		{
			name: "an agent with no known kind is rejected by name",
			assistant: `
assistant:
  agent: other
`,
			wantErr: "only supports claude and pi",
		},
		{
			name: "an autonomy outside the three is rejected",
			assistant: `
assistant:
  agent: cl
  autonomy: yolo
`,
			wantErr: `assistant.autonomy "yolo"`,
		},
		{
			name: "an effort the agent takes no flag for is rejected",
			assistant: `
assistant:
  agent: other
  effort: high
`,
			wantErr: "only supports claude and pi",
		},
		{
			name: "a pi effort against a model that already sets thinking is rejected",
			assistant: `
assistant:
  agent: p
  model: anthropic/sonnet:high
  effort: low
`,
			wantErr: "both set pi's thinking level",
		},
		{
			name: "a non-positive timeout is rejected",
			assistant: `
assistant:
  agent: cl
  timeout: -1s
`,
			wantErr: "assistant.timeout",
		},
		{
			name: "an unknown assistant field is rejected",
			assistant: `
assistant:
  agent: cl
  temperature: 0.2
`,
			wantErr: "field temperature not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(base + tt.assistant))
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			tt.check(t, cfg.Assistant)
		})
	}
}

func TestLoadCompanion(t *testing.T) {
	const base = "agents:\n  claude:\n    binary: claude\n"
	tests := []struct {
		name      string
		companion string
		want      Companion
		wantErr   string
	}{
		{name: "absent", want: Companion{Name: "Kotik"}},
		{name: "empty section", companion: "{}", want: Companion{Name: "Kotik"}},
		{name: "enabled without model", companion: "{enabled: true}", want: Companion{Enabled: true, Name: "Kotik"}},
		{name: "explicitly disabled", companion: "{enabled: false, name: Cat}", want: Companion{Name: "Cat"}},
		{name: "custom name", companion: "{enabled: true, name: Котик}", want: Companion{Enabled: true, Name: "Котик"}},
		{name: "empty name defaults", companion: `{name: ""}`, want: Companion{Name: "Kotik"}},
		{name: "unknown field", companion: "{enabeld: true}", wantErr: "field enabeld not found"},
		{name: "invalid enabled type", companion: "{enabled: sometimes}", wantErr: "cannot unmarshal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := base
			if tt.companion != "" {
				input += "assistant:\n  companion: " + tt.companion + "\n"
			}
			cfg, err := LoadReader(strings.NewReader(input))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.False(t, cfg.Assistant.Enabled(), "observation does not enable model turns")
			assert.Equal(t, tt.want, cfg.Assistant.Companion)

			out, err := yaml.Marshal(cfg)
			require.NoError(t, err)
			again, err := LoadReader(bytes.NewReader(out))
			require.NoError(t, err)
			assert.Equal(t, tt.want, again.Assistant.Companion)
		})
	}
}

func TestLoadCompanionNameValidation(t *testing.T) {
	const base = "agents:\n  claude:\n    binary: claude\n"
	tests := []struct {
		name    string
		value   string
		wantErr string
	}{
		{name: "one character", value: "K"},
		{name: "64 characters", value: strings.Repeat("k", 64)},
		{name: "64 Unicode characters", value: strings.Repeat("猫", 64)},
		{name: "spaces within name", value: "Kotik the cat"},
		{name: "65 characters", value: strings.Repeat("k", 65), wantErr: "1-64 characters"},
		{name: "65 Unicode characters", value: strings.Repeat("猫", 65), wantErr: "1-64 characters"},
		{name: "blank", value: "   ", wantErr: "not blank"},
		{name: "Unicode whitespace", value: "\u2003", wantErr: "not blank"},
		{name: "newline", value: "Ko\ntik", wantErr: "control characters"},
		{name: "carriage return", value: "Ko\rtik", wantErr: "control characters"},
		{name: "tab", value: "Ko\ttik", wantErr: "control characters"},
		{name: "null", value: "Ko\x00tik", wantErr: "control characters"},
		{name: "escape", value: "Ko\x1btik", wantErr: "control characters"},
		{name: "delete", value: "Ko\x7ftik", wantErr: "control characters"},
		{name: "Unicode control", value: "Ko\u0085tik", wantErr: "control characters"},
	}
	for _, agent := range []string{"", "claude"} {
		for _, enabled := range []bool{false, true} {
			for _, tt := range tests {
				t.Run(fmt.Sprintf("agent=%s/enabled=%t/%s", agent, enabled, tt.name), func(t *testing.T) {
					input := base + fmt.Sprintf("assistant:\n  agent: %q\n  companion:\n    enabled: %t\n    name: %q\n", agent, enabled, tt.value)
					cfg, err := LoadReader(strings.NewReader(input))
					if tt.wantErr != "" {
						require.ErrorContains(t, err, "assistant.companion.name")
						assert.ErrorContains(t, err, tt.wantErr)
						return
					}
					require.NoError(t, err)
					assert.Equal(t, Companion{Enabled: enabled, Name: tt.value}, cfg.Assistant.Companion)
				})
			}
		}
	}
}

func TestNotifyChannelSecretSourceNamesTheSourceNotTheValue(t *testing.T) {
	tests := []struct {
		name    string
		channel NotifyChannel
		want    string
	}{
		{name: "environment", channel: NotifyChannel{SecretEnv: "TOK"}, want: "$TOK"},
		{name: "file", channel: NotifyChannel{SecretFile: "~/.tok"}, want: "~/.tok"},
		{name: "neither", want: "none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.channel.SecretSource())
		})
	}
}

func TestLoadNotificationsValid(t *testing.T) {
	cfg, err := Load("testdata/notifications_valid.yaml")
	require.NoError(t, err)

	n := cfg.Notifications
	require.NotNil(t, n.Enabled)
	assert.True(t, *n.Enabled, "notifications are on unless switched off")
	assert.True(t, n.AllChanges)
	assert.Equal(t, []string{"tg"}, n.Default)
	assert.Equal(t, OptionalStatusList{"paused", "human_review", "waiting"}, n.DefaultStatuses)
	require.NotNil(t, n.Attempts)
	assert.Equal(t, 2, *n.Attempts, "an explicit attempts survives the default")
	assert.Equal(t, 10*time.Second, n.Timeout.Duration)
	assert.Equal(t, time.Second, n.Backoff.Duration)

	assert.Equal(t, NotifyChannel{
		Type: NotifyTelegram, SecretEnv: "KONTORA_TELEGRAM_TOKEN", ChatID: "123456789",
	}, n.Channels["tg"])
	assert.Equal(t, NotifyChannel{
		Type: NotifyMattermost, SecretFile: "~/.config/kontora/mattermost-webhook", Channel: "town-square",
	}, n.Channels["mm"])
	assert.Equal(t, NotifyChannel{
		Type: NotifyTelegram, SecretEnv: "KONTORA_TELEGRAM_TOKEN", ChatID: "-100123",
		Review: &TelegramReview{AllowedUserIDs: []string{"123456", "7"}},
	}, n.Channels["reviews"])
	assert.Equal(t, http.MethodPost, n.Channels["hook"].Method, "a webhook without a method defaults to POST")
	assert.Equal(t, http.MethodPut, n.Channels["put"].Method, "a method is uppercased, because http sends it as written")
	assert.Equal(t, []string{"mm"}, cfg.Projects["work-repo"].NotifyChannels)
	assert.Equal(t, OptionalStatusList{"human_review", "done", "waiting"}, cfg.Projects["work-repo"].Notify)
}

func TestLoadRejectsNotifications(t *testing.T) {
	tests := []struct {
		name    string
		fixture string
		wantErr []string
	}{
		{
			name:    "a channel named none",
			fixture: "notifications_reserved_name.yaml",
			wantErr: []string{`notifications.channels "none"`, "reserved for the opt-out"},
		},
		{
			name:    "unknown type",
			fixture: "notifications_unknown_type.yaml",
			wantErr: []string{`notifications.channels "tg"`, `unknown type "signal"`},
		},
		{
			name:    "type missing",
			fixture: "notifications_missing_type.yaml",
			wantErr: []string{`notifications.channels "hook"`, "type is required"},
		},
		{
			name:    "literal secret",
			fixture: "notifications_literal_secret.yaml",
			wantErr: []string{`notifications.channels "tg"`, "secret_env", "secret_file"},
		},
		{
			name:    "both secret sources",
			fixture: "notifications_both_secret_sources.yaml",
			wantErr: []string{`notifications.channels "tg"`, "not both"},
		},
		{
			name:    "telegram without a secret",
			fixture: "notifications_telegram_no_secret.yaml",
			wantErr: []string{`notifications.channels "tg"`, "bot token"},
		},
		{
			name:    "telegram without chat_id",
			fixture: "notifications_telegram_no_chat_id.yaml",
			wantErr: []string{`notifications.channels "tg"`, "chat_id"},
		},
		{
			name:    "mattermost without a secret",
			fixture: "notifications_mattermost_no_secret.yaml",
			wantErr: []string{`notifications.channels "mm"`, "incoming-webhook URL"},
		},
		{
			name:    "webhook without a url",
			fixture: "notifications_webhook_no_url.yaml",
			wantErr: []string{`notifications.channels "hook"`, "needs url"},
		},
		{
			name:    "webhook with an unsupported scheme",
			fixture: "notifications_webhook_bad_scheme.yaml",
			wantErr: []string{`notifications.channels "hook"`, `scheme "ftp"`},
		},
		{
			name:    "attempts out of range",
			fixture: "notifications_attempts_out_of_range.yaml",
			wantErr: []string{"notifications.attempts 11", "between 1 and 10"},
		},
		{
			name:    "negative timeout",
			fixture: "notifications_negative_timeout.yaml",
			wantErr: []string{"notifications.timeout", "must be positive"},
		},
		{
			name:    "negative backoff",
			fixture: "notifications_negative_backoff.yaml",
			wantErr: []string{"notifications.backoff", "must be positive"},
		},
		{
			name:    "default names an unknown channel",
			fixture: "notifications_unknown_default.yaml",
			wantErr: []string{"notifications.default", `unknown channel "nope"`},
		},
		{
			name:    "project names an unknown channel",
			fixture: "notifications_project_unknown_channel.yaml",
			wantErr: []string{`project "work-repo" notify_channels`, `unknown channel "nope"`},
		},
		{
			name:    "project names an unknown notify status",
			fixture: "notifications_project_notify_unknown.yaml",
			wantErr: []string{`project "work-repo" notify`, `no ticket ever reaches status "unknown_status"`},
		},
		{
			name:    "project cannot use none as a notify status",
			fixture: "notifications_project_notify_none.yaml",
			wantErr: []string{`project "work-repo" notify`, `"none"`, "notify_channels: [none]"},
		},
		{
			// It reads as "send to tg and to nowhere", which is neither.
			name:    "the default combines none with a channel",
			fixture: "notifications_none_in_a_list.yaml",
			wantErr: []string{"notifications.default", `"none" silences the list`},
		},
		{
			name:    "a project combines none with a channel",
			fixture: "notifications_project_none_in_a_list.yaml",
			wantErr: []string{`project "work-repo" notify_channels`, `"none" silences the list`},
		},
		{
			// Somebody writing 0 means "do not retry", which is 1. It used to
			// be indistinguishable from unset and became the default 3.
			name:    "attempts of zero",
			fixture: "notifications_zero_attempts.yaml",
			wantErr: []string{"notifications.attempts 0", "1 sends once"},
		},
		{
			name:    "a webhook method nothing carries a body with",
			fixture: "notifications_webhook_bad_method.yaml",
			wantErr: []string{`notifications.channels "hook"`, `method "DELETE" is not supported`},
		},
		{
			name:    "two headers that differ only in case",
			fixture: "notifications_webhook_header_case.yaml",
			wantErr: []string{`notifications.channels "hook"`, "are the same header"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(filepath.Join("testdata", tt.fixture))
			require.Error(t, err)
			for _, want := range tt.wantErr {
				assert.ErrorContains(t, err, want)
			}
		})
	}
}

func TestTelegramReviewConfig(t *testing.T) {
	const users = `allowed_user_ids: ["123456"]`
	for _, tt := range []struct {
		name, channel, review, wantErr string
	}{
		{name: "null is the same as no review", review: "null"},
		{name: "empty block", review: "{}", wantErr: "allowed_user_ids must list at least one"},
		{name: "empty list", review: "{allowed_user_ids: []}", wantErr: "allowed_user_ids must list at least one"},
		{name: "username", review: `{allowed_user_ids: ["@alex"]}`, wantErr: `"@alex" must be a positive numeric user ID`},
		{name: "negative user", review: `{allowed_user_ids: ["-5"]}`, wantErr: "must be a positive numeric user ID"},
		{name: "zero user", review: `{allowed_user_ids: ["0"]}`, wantErr: "must be a positive numeric user ID"},
		{name: "padded user", review: `{allowed_user_ids: ["007"]}`, wantErr: "must be a positive numeric user ID"},
		{name: "duplicate user", review: `{allowed_user_ids: ["5", 5]}`, wantErr: `"5" is listed twice`},
		{name: "unknown key", review: "{" + users + ", users: [1]}", wantErr: "field users not found"},
		{name: "channel name instead of a chat ID", channel: `type: telegram, secret_env: T, chat_id: "@reviews"`, review: "{" + users + "}", wantErr: `chat_id "@reviews" must be a numeric chat ID`},
		{name: "mattermost", channel: "type: mattermost, secret_env: T", review: "{" + users + "}", wantErr: "review requires type telegram"},
		{name: "webhook", channel: "type: webhook, url: https://example.invalid", review: "{" + users + "}", wantErr: "review requires type telegram"},
		{name: "plugin channel", channel: "type: slack/message, secret_env: T", review: "{" + users + "}", wantErr: "field review not found in type plugin channel"},
		{name: "malformed handler", review: "{" + users + ", handler: outcome}", wantErr: `expected plugin/handler, got "outcome"`},
		{name: "handler of an unknown plugin", review: "{" + users + ", handler: reviews/outcome}", wantErr: `plugin "reviews" is not configured`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			channel := cmp.Or(tt.channel, `type: telegram, secret_env: T, chat_id: "5"`)
			cfg, err := LoadReader(strings.NewReader("agents: {claude: {binary: claude}}\nnotifications: {channels: {tg: {" + channel + ", review: " + tt.review + "}}}\n"))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Nil(t, cfg.Notifications.Channels["tg"].Review)
		})
	}
}

func TestNotifyChannelsFor(t *testing.T) {
	cfg := &Config{
		Notifications: Notifications{
			Channels: map[string]NotifyChannel{"tg": {}, "mm": {}},
			Default:  []string{"tg"},
		},
		Projects: map[string]Project{
			"work":   {Path: "/repos/work", Notify: []string{"human_review", "done"}, NotifyChannels: []string{"mm"}},
			"quiet":  {Path: "/repos/quiet", NotifyChannels: []string{NoneSentinel}},
			"plain":  {Path: "/repos/plain"},
			"nodefs": {Path: "/repos/nodefs", NotifyChannels: []string{"mm", "tg"}},
		},
	}

	tests := []struct {
		name           string
		repoPath       string
		ticketChannels []string
		want           []string
		wantNotify     []string
	}{
		{name: "the global default", repoPath: "/repos/plain", want: []string{"tg"}},
		{name: "an unmatched repo falls to the default", repoPath: "/repos/elsewhere", want: []string{"tg"}},
		{name: "no repo path at all", want: []string{"tg"}},
		{name: "a project overrides the default", repoPath: "/repos/work", want: []string{"mm"}, wantNotify: []string{"human_review", "done"}},
		{name: "a normalized repo matches", repoPath: "/repos/work/", want: []string{"mm"}, wantNotify: []string{"human_review", "done"}},
		{name: "a subdirectory does not inherit", repoPath: "/repos/work/subdir", want: []string{"tg"}},
		{name: "a project may name several", repoPath: "/repos/nodefs", want: []string{"mm", "tg"}},
		{
			name:           "a ticket overrides its project",
			repoPath:       "/repos/work",
			ticketChannels: []string{"tg"},
			want:           []string{"tg"},
			wantNotify:     []string{"human_review", "done"},
		},
		{
			name:           "none on the ticket silences it",
			repoPath:       "/repos/work",
			ticketChannels: []string{NoneSentinel},
			wantNotify:     []string{"human_review", "done"},
		},
		{name: "none on the project silences it", repoPath: "/repos/quiet"},
		{
			// The config refuses this combination; a ticket is never validated,
			// so the opt-out has to win here rather than be ignored.
			name:           "none beside a channel on a ticket still silences it",
			repoPath:       "/repos/work",
			ticketChannels: []string{"tg", NoneSentinel},
			wantNotify:     []string{"human_review", "done"},
		},
		{
			name:           "a ticket overrides a silenced project",
			repoPath:       "/repos/quiet",
			ticketChannels: []string{"tg"},
			want:           []string{"tg"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, cfg.NotifyChannelsFor(tt.repoPath, tt.ticketChannels))
			got := cfg.NotifyDefaultFor(tt.repoPath)
			assert.Equal(t, tt.wantNotify, got)
			if len(got) > 0 {
				got[0] = "changed"
				assert.Equal(t, tt.wantNotify, cfg.NotifyDefaultFor(tt.repoPath), "the default must be cloned")
			}
		})
	}
}

func TestNotifyChannelsForWithoutADefault(t *testing.T) {
	cfg := &Config{}
	assert.Empty(t, cfg.NotifyChannelsFor("/repos/plain", nil))
	assert.Nil(t, cfg.NotifyDefaultFor("/repos/plain"))
	assert.False(t, cfg.Notifications.AllChanges, "requested and observed changes are opt-in")
}

func TestValidateNotifyFields(t *testing.T) {
	cfg := &Config{
		Statuses:      []string{"deployed", NoneSentinel},
		Notifications: Notifications{Channels: map[string]NotifyChannel{"tg": {}}},
	}
	tests := []struct {
		name     string
		statuses []string
		channels []string
		wantErr  string
	}{
		{name: "absent lists"},
		{name: "empty lists", statuses: []string{}, channels: []string{}},
		{name: "known statuses", statuses: []string{"done", "human_review", "deployed", "waiting"}},
		{name: "configured channel", channels: []string{"tg"}},
		{name: "channel opt-out", channels: []string{NoneSentinel}},
		{name: "unknown status", statuses: []string{"unknown_status"}, wantErr: `no ticket ever reaches status "unknown_status"`},
		{name: "none is not a notification status", statuses: []string{NoneSentinel}, wantErr: `"none" cannot be used in notification status lists; use [] to disable subscriptions`},
		{name: "unknown channel", channels: []string{"ghost"}, wantErr: `no channel named "ghost" is configured`},
		{name: "mixed opt-out", channels: []string{"tg", NoneSentinel}, wantErr: `"none" silences the list and cannot be combined with a channel`},
		{name: "mixed opt-out first", channels: []string{NoneSentinel, "tg"}, wantErr: `"none" silences the list and cannot be combined with a channel`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := cfg.ValidateNotifyFields(tt.statuses, tt.channels)
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tt.wantErr)
			}
		})
	}
}

func TestProjectNotifyStatuses(t *testing.T) {
	for _, tt := range []struct {
		name     string
		notify   []string
		statuses []string
		wantErr  string
	}{
		{name: "built-in custom and waiting", notify: []string{"done", "deployed", "waiting"}, statuses: []string{"deployed"}},
		{name: "none is refused even as a custom status", notify: []string{NoneSentinel}, statuses: []string{NoneSentinel}, wantErr: `project "work" notify: "none" is not a status`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{Statuses: tt.statuses, Projects: map[string]Project{
				"work": {Path: "/repos/work", Notify: tt.notify},
			}}
			err := cfg.validateProjects()
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}
