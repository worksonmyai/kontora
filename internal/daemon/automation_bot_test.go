package daemon

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/web"
	"gopkg.in/yaml.v3"
)

func TestAutomationBotRunUsesFrozenContextAndScopedEnv(t *testing.T) {
	_, d, def, cfg := frozenAutomationFixture(t, "repo")
	cfg.Bots = map[string]config.BotProfile{"review": {Name: "Reviewer", Brief: "private original brief"}}
	const webToken = "web-token-not-for-bots"
	cfg.Web.Enabled = new(true)
	cfg.Web.Token.File = filepath.Join(t.TempDir(), "web-token")
	require.NoError(t, os.WriteFile(cfg.Web.Token.File, []byte(webToken+"\n"), 0o600))
	cfg.Environment = map[string]string{"LEGACY_TOKEN_ALIAS": webToken}
	_, err := d.prepareStartup(cfg)
	require.NoError(t, err)
	d.webAddr.Store(new("127.0.0.1:8943"))
	d.agentLookup = func(string) (string, error) { return "/bin/true", nil }
	spec := def.Spec
	spec.BotID = "review"
	cfg.Automations[def.Key] = spec
	require.NoError(t, d.automationStore.Reconcile(cfg.Automations, time.Now()))
	memory, err := d.bots().WriteMemory("review", 0, "private original memory", bot.Source{})
	require.NoError(t, err)
	run, err := d.RunAutomation(def.ID, "request", nil)
	require.NoError(t, err)
	require.Equal(t, &automation.BotContext{ID: "review", Name: "Reviewer", Brief: "private original brief", MemoryRevision: memory.Revision, Memory: memory.Text}, run.Bot)
	launch, err := os.ReadFile(filepath.Join(filepath.Dir(run.ResultPath), "launch.json"))
	require.NoError(t, err)
	require.NotContains(t, string(launch), "private original")
	require.NotContains(t, string(launch), webToken)

	_, err = d.bots().WriteMemory("review", memory.Revision, "edited memory", bot.Source{})
	require.NoError(t, err)
	next := *cfg
	next.Bots = maps.Clone(cfg.Bots)
	next.Bots["review"] = config.BotProfile{Name: "Edited", Brief: "edited brief"}
	d.cfg.Store(&next)
	replay, err := d.RunAutomation(def.ID, "request", nil)
	require.NoError(t, err)
	require.Equal(t, run, replay)

	var token string
	d.runner = func(ctx context.Context, p RunnerParams) (process.Result, error) {
		token = p.Env["KONTORA_BOT_TOKEN"]
		require.NotEmpty(t, token)
		require.True(t, d.CheckBotToken(token))
		require.Equal(t, "http://127.0.0.1:8943", p.Env["KONTORA_BOT_URL"])
		require.Equal(t, run.InvocationID, p.Env["KONTORA_INVOCATION_ID"])
		require.Empty(t, p.Env["KONTORA_CONFIG"])
		require.Empty(t, p.Env["LEGACY_TOKEN_ALIAS"])
		prompt := readAutomationPromptForTest(t, run)
		for _, part := range []string{"private original brief", "private original memory", "read-only", "kontora bot-tool", "question.submit"} {
			require.Contains(t, prompt, part)
			require.NotContains(t, strings.Join(p.Args, " "), part)
		}
		require.NotContains(t, prompt, "edited memory")
		require.NotContains(t, prompt, "edited brief")
		read, err := d.UseBotTool(ctx, token, web.BotToolRequest{Name: "memory.read", RequestID: "read", Arguments: `{}`})
		require.NoError(t, err)
		require.Equal(t, bot.Revision{Revision: memory.Revision, Text: memory.Text}, read)
		_, err = d.UseBotTool(ctx, token, web.BotToolRequest{Name: "memory.write", RequestID: "write", Arguments: `{"expected":1,"text":"no"}`})
		require.ErrorIs(t, err, web.ErrBotActionDenied)
		_, err = d.UseBotTool(ctx, token, web.BotToolRequest{Name: "question.submit", RequestID: "question", Arguments: `{"text":"What next?"}`})
		require.NoError(t, err)
		return process.Result{Termination: process.TerminationProcessGroupGone}, os.WriteFile(p.Env["KONTORA_RESULT_FILE"], []byte(`{"outcome":"complete","summary":"finished"}`), 0600)
	}
	require.True(t, automationTakeJob(t, d).run(t.Context()))
	require.NotEmpty(t, token)
	require.False(t, d.CheckBotToken(token))
	runs, err := d.botRuns("review")
	require.NoError(t, err)
	require.Len(t, runs, 1)
	require.Equal(t, "complete", runs[0].Outcome)
	require.Equal(t, run.Bot, runs[0].Bot)
	state, err := d.bots().Load("review")
	require.NoError(t, err)
	question, ok := state.Question(bot.RunRef{AutomationID: run.AutomationID, Run: run.N})
	require.True(t, ok)
	require.Equal(t, "What next?", question.Text)
	require.NoError(t, d.automationStore.Reconcile(nil, time.Now()))
	retained, err := d.botRuns("review")
	require.NoError(t, err)
	require.Equal(t, runs, retained)
}

func TestAutomationFailedPreparationDoesNotReplaceWork(t *testing.T) {
	for _, failure := range []string{"launch", "bot snapshot", "bot listener", "bot with trusted loopback"} {
		t.Run(failure, func(t *testing.T) {
			_, d, def, cfg := frozenAutomationFixture(t, "repo")
			spec := def.Spec
			spec.Overlap = "queue"
			cfg.Automations[def.Key] = spec
			require.NoError(t, d.automationStore.Reconcile(cfg.Automations, time.Now()))
			first, err := d.RunAutomation(def.ID, "active", nil)
			require.NoError(t, err)
			first, err = d.automationStore.UpdateRun(def.ID, first.N, func(r *automation.Run) error {
				r.Phase, r.StartedAt = "running", time.Now()
				return nil
			})
			require.NoError(t, err)
			second, err := d.RunAutomation(def.ID, "pending", nil)
			require.NoError(t, err)
			require.Equal(t, "queued", second.Phase)
			spec.Overlap = "replace"
			want := "frozen launch lookup failed"
			switch failure {
			case "bot snapshot":
				spec.BotID = "missing"
				want = "could not freeze automation bot context"
			case "bot listener":
				cfg.Bots = map[string]config.BotProfile{"scout": {Name: "Scout"}}
				spec.BotID = "scout"
				want = "bot tools require a running web listener"
			case "bot with trusted loopback":
				cfg.Bots = map[string]config.BotProfile{"scout": {Name: "Scout"}}
				cfg.Web.TrustLoopback = true
				d.webToken = "web-token-not-for-bots"
				d.webAddr.Store(new("127.0.0.1:8943"))
				spec.BotID = "scout"
				want = "bots cannot run with web.trust_loopback"
			default:
				d.agentLookup = func(string) (string, error) { return "", errors.New(want) }
			}
			cfg.Automations[def.Key] = spec
			require.NoError(t, d.automationStore.Reconcile(cfg.Automations, time.Now()))
			failed, err := d.RunAutomation(def.ID, "failed replacement", nil)
			require.NoError(t, err)
			require.Equal(t, "terminal", failed.Phase)
			require.Equal(t, "failed", failed.Outcome)
			require.Contains(t, failed.Result, want)
			require.NoError(t, d.automationExecutions[def.ID].ctx.Err())
			for _, earlier := range []automation.Run{first, second} {
				saved, err := d.automationStore.GetRun(def.ID, earlier.N)
				require.NoError(t, err)
				require.Equal(t, earlier, saved)
			}
		})
	}
}

func TestAutomationUpdateClearsGrantWhenChangingAttachment(t *testing.T) {
	for _, tc := range []struct {
		name, nextBot string
		granted       bool
	}{
		{"detach", "", true},
		{"switch granted bot", "second", true},
		{"switch ungranted bot", "second", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, d, def, cfg := frozenAutomationFixture(t, "repo")
			cfg.Agents["bot-agent"] = config.Agent{Binary: "pi"}
			cfg.Bots = map[string]config.BotProfile{
				"first":  {Name: "First", Agent: "bot-agent"},
				"second": {Name: "Second", Agent: "bot-agent"},
			}
			spec := def.Spec
			spec.BotID, spec.Unattended = "first", tc.granted
			cfg.Automations[def.Key] = spec
			before, err := os.ReadFile(d.configPath)
			require.NoError(t, err)
			draft, err := yaml.Marshal(cfg)
			require.NoError(t, err)
			require.NoError(t, d.PutRawConfigIf(string(draft), string(before)))
			active, err := d.GetAutomation(def.ID)
			require.NoError(t, err)
			require.Equal(t, tc.granted, active.Unattended)
			input := active.Spec
			input.BotID, input.Unattended = tc.nextBot, true
			if tc.nextBot != "" {
				// A direct YAML change must also fail closed, without publishing a new revision.
				onDisk, err := os.ReadFile(d.configPath)
				require.NoError(t, err)
				invalid, err := automationYAML(onDisk, active.Key, &input)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(d.configPath, invalid, 0o600))
				require.ErrorIs(t, d.reloadConfig(), automation.ErrValidation)
				unchanged, err := d.GetAutomation(def.ID)
				require.NoError(t, err)
				require.Equal(t, active.Revision, unchanged.Revision)
				require.Equal(t, active.BotID, unchanged.BotID)
				require.Equal(t, active.Unattended, unchanged.Unattended)
				require.NoError(t, os.WriteFile(d.configPath, onDisk, 0o600))
			}
			updated, err := d.UpdateAutomation(def.ID, active.Revision, input)
			require.NoError(t, err)
			require.Equal(t, tc.nextBot, updated.BotID)
			require.False(t, updated.Unattended)
			if tc.nextBot != "" {
				granted, err := d.UpdateAutomation(def.ID, updated.Revision, input)
				require.NoError(t, err)
				require.True(t, granted.Unattended)
			}
		})
	}
}
