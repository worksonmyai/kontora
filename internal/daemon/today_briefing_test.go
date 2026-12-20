package daemon

import (
	"context"
	"errors"
	"io"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/headless"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

const todayBriefingTestResponse = `{"headline":"A quiet day so far", "lede":"No activity is recorded yet.", "sections":["Nothing shipped.","Nothing is waiting.","Nothing is in flight.","No failures.","Nothing is scheduled."]}`

func todayBriefingTestDaemon(t *testing.T, run headless.RunnerFunc) *Daemon {
	t.Helper()
	cfg := &config.Config{
		TicketsDir: t.TempDir(), LogsDir: t.TempDir(), WorktreesDir: t.TempDir(),
		Assistant: config.Assistant{Agent: "writer", Model: "sonnet", Effort: "low", Timeout: config.Duration{Duration: 10 * time.Second}},
		Agents:    map[string]config.Agent{"writer": {Binary: "claude", Environment: map[string]string{"ANTHROPIC_API_KEY": "fake-key"}}},
		Projects:  map[string]config.Project{"alpha": {Path: t.TempDir()}, "beta": {Path: t.TempDir()}},
	}
	return New(cfg, WithAutomationRoot(t.TempDir()), WithTodayBriefingRunner(run), WithAgentLookup(func(binary string) (string, error) {
		return filepath.Join(cfg.WorktreesDir, binary), nil // Never look up or execute a real binary.
	}))
}

func TestTodayBriefingOnlyRewritesExplicitly(t *testing.T) {
	calls := 0
	var runErr error
	d := todayBriefingTestDaemon(t, func(_ context.Context, in headless.Invocation) (headless.ProcessResult, error) {
		calls++
		if runErr != nil {
			return headless.ProcessResult{}, runErr
		}
		_, err := io.WriteString(in.Stdout, todayBriefingTestResponse)
		return headless.ProcessResult{}, err
	})

	for range 2 {
		info, err := d.GetToday("alpha")
		require.NoError(t, err)
		assert.True(t, info.BriefingEnabled)
		assert.Nil(t, info.Briefing, "don't imply the assistant has written anything yet")
	}
	require.Zero(t, calls)
	_, err := d.RewriteToday(t.Context(), "not-a-project")
	require.ErrorIs(t, err, web.ErrTodayProject)
	require.Zero(t, calls)

	first, err := d.RewriteToday(t.Context(), "alpha")
	require.NoError(t, err)
	assert.Equal(t, "A quiet day so far", first.Headline)
	assert.NotZero(t, first.WrittenAt)
	require.Len(t, first.Sections, 5)
	original := first.Sections[0]
	first.Sections[0] = "caller-local mutation"

	info, err := d.GetToday("alpha")
	require.NoError(t, err)
	require.NotNil(t, info.Briefing)
	assert.Equal(t, first.WrittenAt, info.Briefing.WrittenAt)
	assert.Equal(t, original, info.Briefing.Sections[0])
	info.Briefing.Sections[0] = "another caller-local mutation"
	other, err := d.GetToday("beta")
	require.NoError(t, err)
	assert.Nil(t, other.Briefing)
	_, all := d.todayBriefing("", info.Start)
	assert.Nil(t, all)
	require.Equal(t, 1, calls, "GET must not spawn on a hit or a miss")

	runErr = errors.New("sensitive runtime failure")
	_, err = d.RewriteToday(t.Context(), "alpha")
	require.ErrorIs(t, err, errTodayBriefingRun)
	assert.NotContains(t, err.Error(), runErr.Error())
	_, cached := d.todayBriefing("alpha", info.Start)
	require.NotNil(t, cached)
	assert.Equal(t, first.WrittenAt, cached.WrittenAt)
	assert.Equal(t, original, cached.Sections[0])

	runErr = nil
	second, err := d.RewriteToday(t.Context(), "alpha")
	require.NoError(t, err, "explicit rewrites retry even with a cached result")
	_, cached = d.todayBriefing("alpha", info.Start)
	require.NotNil(t, cached)
	assert.Equal(t, second, *cached)
	assert.Equal(t, 3, calls)

	cfg := *d.config()
	cfg.Assistant.Model = "haiku"
	d.cfg.Store(&cfg)
	available, cached := d.todayBriefing("alpha", info.Start)
	assert.True(t, available)
	assert.Nil(t, cached, "changing the model invalidates the old answer")
	assert.Equal(t, 3, calls)
}

func TestTodayBriefingUsesProjectScopedCounts(t *testing.T) {
	d := todayBriefingTestDaemon(t, func(_ context.Context, in headless.Invocation) (headless.ProcessResult, error) {
		input, err := io.ReadAll(in.Stdin)
		require.NoError(t, err)
		assert.Contains(t, string(input), `"review":1`)
		assert.NotContains(t, string(input), "alpha")
		assert.NotContains(t, string(input), "test-review")
		_, err = io.WriteString(in.Stdout, todayBriefingTestResponse)
		return headless.ProcessResult{}, err
	})
	for _, project := range []string{"alpha", "beta"} {
		id := "test-review-" + project
		d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{
			ID: id, Path: d.config().Projects[project].Path, Status: ticket.StatusHumanReview,
		}})
	}
	_, err := d.RewriteToday(t.Context(), "alpha")
	require.NoError(t, err)
}

func TestTodayBriefingSingleFlightAndCancellation(t *testing.T) {
	started := make(chan struct{})
	calls := 0
	d := todayBriefingTestDaemon(t, func(ctx context.Context, in headless.Invocation) (headless.ProcessResult, error) {
		calls++
		if calls == 1 {
			close(started)
			<-ctx.Done()
			// Simulate a runner returning text concurrently with cancellation.
		}
		_, err := io.WriteString(in.Stdout, todayBriefingTestResponse)
		return headless.ProcessResult{}, err
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := d.RewriteToday(ctx, "alpha")
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("rewrite returned before spawning: %v", err)
	case <-ctx.Done():
		t.Fatal("rewrite did not enter the runner")
	}
	for _, project := range []string{"alpha", "beta"} {
		_, err := d.RewriteToday(t.Context(), project)
		require.ErrorIs(t, err, web.ErrTodayBriefingBusy)
	}
	info, err := d.GetToday("alpha")
	require.NoError(t, err)
	assert.Nil(t, info.Briefing, "GET does not wait on a billable turn")
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	_, cached := d.todayBriefing("alpha", info.Start)
	assert.Nil(t, cached)
	_, err = d.RewriteToday(t.Context(), "alpha")
	require.NoError(t, err, "cancellation releases the single-flight slot")
	assert.Equal(t, 2, calls)
}

func TestTodayBriefingDiscardsResultAfterConfigReload(t *testing.T) {
	var d *Daemon
	d = todayBriefingTestDaemon(t, func(_ context.Context, in headless.Invocation) (headless.ProcessResult, error) {
		cfg := *d.config()
		cfg.Assistant.Model = "new-model"
		d.cfg.Store(&cfg)
		_, err := io.WriteString(in.Stdout, todayBriefingTestResponse)
		return headless.ProcessResult{}, err
	})
	_, err := d.RewriteToday(t.Context(), "alpha")
	require.ErrorIs(t, err, errTodayBriefingSuperseded)
	info, err := d.GetToday("alpha")
	require.NoError(t, err)
	assert.Nil(t, info.Briefing)
}

func TestTodayBriefingPrunesOldDays(t *testing.T) {
	var c todayBriefingCache
	brief, err := parseTodayBriefing([]byte(todayBriefingTestResponse))
	require.NoError(t, err)
	start := time.Date(2026, 12, 9, 0, 0, 0, 0, time.Local)
	today, tomorrow := todayBriefingKey{start: start.UTC()}, todayBriefingKey{start: start.AddDate(0, 0, 1).UTC()}
	c.store("alpha", today, brief)
	c.store("beta", today, brief)
	assert.NotNil(t, c.get("alpha", today))
	assert.Nil(t, c.get("beta", tomorrow))
	assert.Empty(t, c.entries)
	c.store("alpha", tomorrow, brief)
	assert.Nil(t, c.get("alpha", today), "an older poll can't read or evict tomorrow's answer")
	assert.NotNil(t, c.get("alpha", tomorrow))
}

func TestTodayBriefingRestrictedRuntime(t *testing.T) {
	for _, kind := range []string{"claude", "pi"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("NODE_OPTIONS", "--require=untrusted.js")
			t.Setenv("KONTORA_TOKEN", "live-board-token")
			t.Setenv("ANTHROPIC_API_KEY", "inherited-key")
			const untrusted = "untrusted project instructions"
			var privateDir string
			d := todayBriefingTestDaemon(t, func(ctx context.Context, in headless.Invocation) (headless.ProcessResult, error) {
				privateDir = in.Dir
				assert.True(t, filepath.IsAbs(in.Binary))
				assert.Equal(t, kind, filepath.Base(in.Binary))
				assert.Contains(t, in.Env, "HOME="+in.Dir)
				assert.Contains(t, in.Env, "ANTHROPIC_API_KEY=agent-stub-key")
				assert.Contains(t, in.Args, todayBriefingSystemPrompt)
				assert.Contains(t, strings.Join(in.Args, " "), "--model chosen-model")
				assert.Equal(t, 10*time.Second, in.Timeout)
				_, ok := ctx.Deadline()
				assert.True(t, ok)
				if kind == "claude" {
					for _, flag := range []string{"--bare", "--strict-mcp-config", "--disable-slash-commands", "--no-chrome", "--no-session-persistence"} {
						assert.Contains(t, in.Args, flag)
					}
					for _, pair := range []string{`--tools  --strict-mcp-config`, `--mcp-config {"mcpServers":{}}`, `--settings {"disableAllHooks":true}`, `--effort low`} {
						assert.Contains(t, strings.Join(in.Args, " "), pair)
					}
					assert.Contains(t, in.Env, "CLAUDE_CONFIG_DIR="+in.Dir)
				} else {
					for _, flag := range []string{"--no-tools", "--no-extensions", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-context-files", "--no-session", "--no-approve", "--offline"} {
						assert.Contains(t, in.Args, flag)
					}
					assert.NotContains(t, in.Args, "--no-mcp", "Pi 0.84.4 does not accept this flag")
					assert.Contains(t, in.Env, "PI_CODING_AGENT_DIR="+in.Dir)
					assert.Contains(t, strings.Join(in.Args, " "), "--provider anthropic --print")
					assert.Contains(t, strings.Join(in.Args, " "), "--thinking low")
				}
				assert.NotContains(t, strings.Join(in.Env, "\n"), "NODE_OPTIONS=")
				assert.NotContains(t, strings.Join(in.Env, "\n"), "KONTORA_TOKEN=")
				assert.NotContains(t, strings.Join(in.Env, "\n"), "inherited-key")
				assert.NotContains(t, strings.Join(in.Args, "\n"), untrusted)
				assert.NotContains(t, in.Args, "--dangerously-skip-permissions")
				assert.NotContains(t, in.Args, "--resume")
				assert.NotContains(t, in.Args, "--extension")
				assert.NotContains(t, in.Args, "--add-dir")
				stdin, err := io.ReadAll(in.Stdin)
				require.NoError(t, err)
				assert.NotContains(t, string(stdin), untrusted)
				assert.JSONEq(t, `{"shipped":3,"unmerged":2,"questions":1,"review":0,"blocked":0,"running":0,"slots":0,"queued":0,"failed_runs":0,"failed_automations":1,"scheduled_tickets":0,"scheduled_automations":0,"stage_runs":6,"automation_runs":0,"automations_available":true}`, string(stdin))
				_, err = io.WriteString(in.Stdout, todayBriefingTestResponse)
				return headless.ProcessResult{}, err
			})
			cfg := *d.config()
			cfg.Assistant.Model = "chosen-model"
			cfg.Assistant.Workdir = cfg.Projects["alpha"].Path
			cfg.Assistant.Prompt = untrusted
			cfg.Environment = map[string]string{"KONTORA_TOKEN": "top-config-value", "ANTHROPIC_API_KEY": "top-config-key"}
			cfg.Agents = map[string]config.Agent{"writer": {
				Binary: kind, Args: []string{"--model=ignored-model", "--provider=anthropic", "--dangerously-skip-permissions", "--add-dir", untrusted, "--resume", untrusted, "--extension", untrusted},
				Environment: map[string]string{"ANTHROPIC_API_KEY": "agent-stub-key", "NODE_OPTIONS": "--require=untrusted.js"},
			}}
			profile, ok := todayProfile(&cfg)
			require.True(t, ok)
			_, err := d.runTodayBriefing(t.Context(), profile, web.TodayInfo{
				Shipped: 3, Unmerged: 2, Questions: 1, StageRuns: 6, AutomationsAvailable: true, FailedAutomations: 1,
				FailedAutomationID: untrusted,
				Projects:           []web.TodayProject{{Name: untrusted}}, Hours: []web.TodayHour{{Label: untrusted}},
			})
			require.NoError(t, err)
			assert.NotEqual(t, cfg.Assistant.Workdir, privateDir)
			assert.NoDirExists(t, privateDir, "private model directory is not retained")
		})
	}
}

func TestTodayBriefingUnsupportedConfigDoesNotSpawn(t *testing.T) {
	d := todayBriefingTestDaemon(t, func(context.Context, headless.Invocation) (headless.ProcessResult, error) {
		t.Fatal("unsupported assistant configuration spawned a runtime")
		return headless.ProcessResult{}, nil
	})
	original := d.config()
	for _, test := range []struct {
		name   string
		change func(*config.Config)
	}{
		{"disabled", func(c *config.Config) { c.Assistant.Agent = "" }},
		{"unsupported runtime", func(c *config.Config) { c.Agents["writer"] = config.Agent{Binary: "shell"} }},
		{"wrapper", func(c *config.Config) {
			c.Agents["writer"] = config.Agent{Binary: "op", Args: []string{"run", "--", "claude"}}
		}},
		{"subscription-only Claude", func(c *config.Config) {
			c.Agents["writer"] = config.Agent{Binary: "claude", Environment: map[string]string{"ANTHROPIC_API_KEY": "", "ANTHROPIC_AUTH_TOKEN": "not-enough"}}
		}},
		{"flag injection", func(c *config.Config) { c.Assistant.Model = "--mcp-config" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := *original
			cfg.Agents = maps.Clone(cfg.Agents)
			test.change(&cfg)
			d.cfg.Store(&cfg)
			enabled, brief := d.todayBriefing("alpha", time.Now())
			assert.False(t, enabled)
			assert.Nil(t, brief)
			_, err := d.RewriteToday(t.Context(), "alpha")
			require.ErrorIs(t, err, web.ErrTodayBriefingUnavailable)
		})
	}
}

func TestTodayBriefingOutputValidation(t *testing.T) {
	brief, err := parseTodayBriefing([]byte(" \n" + todayBriefingTestResponse + "\n"))
	require.NoError(t, err)
	assert.Len(t, brief.Sections, 5)
	assert.Zero(t, brief.WrittenAt, "the timestamp is server-owned")
	for name, text := range map[string]string{
		"missing field":   `{"headline":"Hello", "sections":["1", "2", "3", "4", "5"]}`,
		"duplicate field": strings.Replace(todayBriefingTestResponse, `"lede":`, `"lede":"First", "lede":`, 1),
		"extra field":     strings.Replace(todayBriefingTestResponse, `"lede":`, `"written_at":"yesterday", "lede":`, 1),
		"markdown":        "```json\n" + todayBriefingTestResponse + "\n```",
		"trailing text":   todayBriefingTestResponse + "{}",
		"empty headline":  strings.Replace(todayBriefingTestResponse, "A quiet day so far", "  ", 1),
		"long headline":   strings.Replace(todayBriefingTestResponse, "A quiet day so far", strings.Repeat("é", 141), 1),
		"long lede":       strings.Replace(todayBriefingTestResponse, "No activity is recorded yet.", strings.Repeat("a", 401), 1),
		"long section":    strings.Replace(todayBriefingTestResponse, "Nothing shipped.", strings.Repeat("a", 301), 1),
		"control":         strings.Replace(todayBriefingTestResponse, "Nothing shipped.", `Not\u0000hing shipped.`, 1),
		"four sections":   strings.Replace(todayBriefingTestResponse, `"Nothing shipped.",`, "", 1),
		"six sections":    strings.Replace(todayBriefingTestResponse, `"Nothing shipped.",`, `"1", "2",`, 1),
		"non-string":      strings.Replace(todayBriefingTestResponse, `"Nothing shipped."`, `12`, 1),
		"null section":    strings.Replace(todayBriefingTestResponse, `"Nothing shipped."`, `null`, 1),
		"invalid UTF-8":   strings.Replace(todayBriefingTestResponse, "Nothing shipped.", string([]byte{0xff}), 1),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseTodayBriefing([]byte(text))
			require.ErrorIs(t, err, errTodayBriefingOutput)
		})
	}
}

func TestTodayBriefingBoundsRuntimeOutput(t *testing.T) {
	d := todayBriefingTestDaemon(t, func(ctx context.Context, in headless.Invocation) (headless.ProcessResult, error) {
		_, err := io.WriteString(in.Stdout, strings.Repeat("X", todayBriefingMaxBody+1))
		assert.ErrorIs(t, err, errTodayBriefingOutput)
		assert.ErrorIs(t, ctx.Err(), context.Canceled)
		return headless.ProcessResult{}, err
	})
	_, err := d.RewriteToday(t.Context(), "")
	require.ErrorIs(t, err, errTodayBriefingOutput)
	info, err := d.GetToday("")
	require.NoError(t, err)
	assert.Nil(t, info.Briefing)
}
