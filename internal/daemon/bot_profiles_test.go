package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBotProfileEditsDeletionAndReload(t *testing.T) {
	h, d, _, _ := automationFixture(t)
	before, err := os.ReadFile(d.configPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(d.configPath, append(before, []byte("bots: {initial: {name: Initial, agent: agent1}}\n")...), 0o640))
	require.ErrorContains(t, d.reloadConfig(), "configured Claude or Pi")
	rows, err := d.ListBots()
	require.NoError(t, err)
	require.Empty(t, rows)
	require.NoError(t, os.WriteFile(d.configPath, []byte(string(before)+"# bot settings below\n"), 0o640))
	cfg, err := config.Load(d.configPath)
	require.NoError(t, err)
	cfg.Agents["agent1"] = config.Agent{Binary: "pi"}
	baseYAML, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(d.configPath, append([]byte("# operator configuration\n"), baseYAML...), 0o640))
	require.NoError(t, d.reloadConfig())
	p := web.BotProfile{ID: "scout", Name: "Scout", Agent: "agent1", Brief: "Review the queue.\n"}
	require.NoError(t, d.PutBot("scout", p, true))
	prior, err := d.GetBotChat("scout")
	require.NoError(t, err)
	_, err = d.bots().WriteMemory("scout", 0, "One rule", bot.Source{Turn: 1})
	require.NoError(t, err)
	p.Name, p.Brief = "Queue Scout", "Review old tasks.\n"
	require.NoError(t, d.PutBot("scout", p, false))
	rows, err = d.ListBots()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, p, rows[0].BotProfile)
	reopened, err := d.GetBotChat("scout")
	require.NoError(t, err)
	require.Equal(t, prior.ID, reopened.ID)
	files, err := os.ReadFile(d.configPath)
	require.NoError(t, err)
	require.Contains(t, string(files), "# operator configuration")
	require.NoError(t, d.DeleteBot("scout"))
	_, err = d.GetBotChat("scout")
	require.ErrorIs(t, err, web.ErrBotNotFound)
	require.ErrorIs(t, d.PutBot("scout", p, true), web.ErrBotConflict)
	require.NoError(t, os.WriteFile(d.configPath, files, 0o640))
	require.ErrorContains(t, d.reloadConfig(), "was deleted")
	rows, err = d.ListBots()
	require.NoError(t, err)
	require.Empty(t, rows)
	fresh := h.newDaemon(d.config())
	require.ErrorContains(t, fresh.reconcileBotProfiles(&config.Config{Bots: map[string]config.BotProfile{"scout": {Name: "Different bot", Agent: "agent1"}}}, false), "was deleted")
}

func TestRejectedReloadDoesNotRetireLiveBot(t *testing.T) {
	_, d, def, _ := automationFixture(t)
	cfg, err := config.Load(d.configPath)
	require.NoError(t, err)
	cfg.Agents["agent1"] = config.Agent{Binary: "pi"}
	cfg.Bots = map[string]config.BotProfile{
		"scout":  {Name: "Scout", Agent: "agent1"},
		"scribe": {Name: "Scribe", Agent: "agent1"},
	}
	spec := def.Spec
	spec.BotID, spec.Unattended = "scout", true
	cfg.Automations[def.Key] = spec
	before := writeBotTestConfig(t, d, cfg)
	require.NoError(t, d.reloadConfig())
	running := d.config()
	registryPath := filepath.Join(d.botDataRoot(), "profiles.json")
	registry, err := os.ReadFile(registryPath)
	require.NoError(t, err)

	// The candidate is valid on its own: only the current automation grant
	// makes this bot transfer invalid. The profile removal must not stick.
	delete(cfg.Bots, "scout")
	spec.BotID = "scribe"
	cfg.Automations[def.Key] = spec
	writeBotTestConfig(t, d, cfg)
	require.ErrorIs(t, d.reloadConfig(), automation.ErrValidation)
	require.Same(t, running, d.config())
	after, err := os.ReadFile(registryPath)
	require.NoError(t, err)
	require.Equal(t, registry, after)

	require.NoError(t, os.WriteFile(d.configPath, before, 0o640))
	require.NoError(t, d.reloadConfig(), "restoring the accepted document must not encounter a tombstone")

	// A successful deletion still retires the ID, and a rejected resurrection
	// must not affect the current automation definition either.
	spec.Unattended = false
	cfg.Automations[def.Key] = spec
	writeBotTestConfig(t, d, cfg)
	require.NoError(t, d.reloadConfig())
	require.NoError(t, os.WriteFile(d.configPath, before, 0o640))
	require.ErrorIs(t, d.reloadConfig(), web.ErrBotConflict)
	current, err := d.GetAutomation(def.ID)
	require.NoError(t, err)
	require.Equal(t, "scribe", current.BotID)
}

func TestBotStateLockOutlivesStartupAndPrecedesReconcile(t *testing.T) {
	h := newHarness(t)
	cfg := h.assistantConfig("pi")
	cfg.Web.Enabled = new(false)
	cfg.Bots = map[string]config.BotProfile{"scout": {Name: "Scout", Agent: "agent1"}}
	owner := h.newDaemon(cfg)
	stop := startDaemon(t, owner)

	contenderCfg := *cfg
	contenderCfg.Bots = nil
	// A different daemon launch lock and an alias for the same logs namespace.
	contenderCfg.LogsDir = filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(cfg.LogsDir, contenderCfg.LogsDir))
	lockPath := WithLockPath(filepath.Join(t.TempDir(), "other-daemon.lock"))
	contender := h.newDaemon(&contenderCfg, lockPath)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorContains(t, contender.Run(ctx), "bot state directory is already owned")
	require.NoError(t, owner.reconcileBotProfiles(cfg, true), "blocked contender must not retire the owner's ID")

	stop()
	replacement := h.newDaemon(&contenderCfg, lockPath)
	startDaemon(t, replacement)()
	require.ErrorIs(t, replacement.reconcileBotProfiles(cfg, true), web.ErrBotConflict)

	// A failure during startup reconciliation must also release the lock.
	failed := h.newDaemon(cfg)
	require.ErrorContains(t, failed.Run(ctx), "was deleted")
	startDaemon(t, h.newDaemon(&contenderCfg, lockPath))()
}

func TestBotCreateOnlyProtectsRunningAndOnDiskProfiles(t *testing.T) {
	for _, tc := range []struct {
		name      string
		published bool
		onDisk    bool
	}{
		{"running and saved", true, true},
		{"running only", true, false},
		{"saved only", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, d, _, _ := automationFixture(t)
			cfg, err := config.Load(d.configPath)
			require.NoError(t, err)
			cfg.Agents["agent1"] = config.Agent{Binary: "pi"}
			profile := config.BotProfile{Name: "Original", Agent: "agent1"}
			if tc.published {
				cfg.Bots = map[string]config.BotProfile{"scout": profile}
				writeBotTestConfig(t, d, cfg)
				require.NoError(t, d.reloadConfig())
			}
			cfg.Bots = nil
			if tc.onDisk {
				cfg.Bots = map[string]config.BotProfile{"scout": profile}
			}
			before := writeBotTestConfig(t, d, cfg)
			require.ErrorIs(t, d.PutBot("scout", web.BotProfile{Name: "Replacement", Agent: "agent1"}, true), web.ErrBotConflict)
			after, err := os.ReadFile(d.configPath)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

func writeBotTestConfig(t *testing.T, d *Daemon, cfg *config.Config) []byte {
	t.Helper()
	data, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(d.configPath, data, 0o640))
	return data
}
