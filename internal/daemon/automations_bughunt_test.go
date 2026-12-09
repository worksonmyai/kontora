package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"gopkg.in/yaml.v3"
)

func TestBugHuntReloadWithBlockedAutomationStore(t *testing.T) {
	_, d, def, _ := automationFixture(t)
	require.NotNil(t, d.automationEventRoutes.Load())
	files, err := filepath.Glob(filepath.Join(d.automationRoot, "*", "state.json"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.NoError(t, os.Rename(files[0], files[0]+".backup"))
	_, err = d.GetAutomation(def.ID)
	require.ErrorIs(t, err, automation.ErrUnavailable)

	for _, limit := range []int{6, 8} {
		cfg := *d.config()
		cfg.MaxConcurrentAgents = limit
		data, err := yaml.Marshal(&cfg)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(d.configPath, data, 0600))
		prior := d.config()
		require.NoError(t, d.reloadConfig())
		require.Equal(t, limit, d.config().MaxConcurrentAgents)
		require.Greater(t, d.config().RuntimeRevision, prior.RuntimeRevision)
		require.Nil(t, d.automationEventRoutes.Load())
		_, err = d.RunAutomation(def.ID, "unavailable", nil)
		require.ErrorIs(t, err, automation.ErrUnavailable)
	}
}

func TestBugHuntDeleteAutomationWithStoreLostDuringReload(t *testing.T) {
	_, d, def, _ := automationFixture(t)
	run, err := d.RunAutomation(def.ID, "unfinished", nil)
	require.NoError(t, err)
	require.Equal(t, "queued", run.Phase)
	files, err := filepath.Glob(filepath.Join(d.automationRoot, "*", "state.json"))
	require.NoError(t, err)
	require.Len(t, files, 1)

	// Both pre-save validation and reload apply overrides. Lose the store
	// only after writing the YAML but before automation reconciliation.
	d.configOverride = func(next *config.Config) {
		require.NotContains(t, next.Automations, def.Key)
		saved, err := config.Load(d.configPath)
		require.NoError(t, err)
		if _, present := saved.Automations[def.Key]; !present {
			require.NoError(t, os.Rename(files[0], files[0]+".backup"))
		}
	}
	err = d.DeleteAutomation(def.ID, def.Revision)
	require.ErrorIs(t, err, automation.ErrUnavailable)
	require.ErrorContains(t, err, "automation removed from config, but could not confirm stopping unfinished runs")
	saved, err := config.Load(d.configPath)
	require.NoError(t, err)
	require.NotContains(t, saved.Automations, def.Key)
	require.NotContains(t, d.config().Automations, def.Key)
	require.Nil(t, d.automationEventRoutes.Load())
}

func TestBugHuntFreshAutomationStoreKeepsArtifactsAndBranches(t *testing.T) {
	for _, source := range []string{"directory", "log-only", "branch-only"} {
		t.Run(source, func(t *testing.T) {
			h, old, def, cfg := frozenAutomationFixture(t, "worktree")
			parent := filepath.Join(cfg.LogsDir, "automations", def.Key)
			var existing string
			branch := fmt.Sprintf("auto/%s-7", def.Key)
			switch source {
			case "directory":
				require.NoError(t, os.MkdirAll(filepath.Join(parent, "7"), 0700))
				existing = filepath.Join(parent, "7", "capture.log")
			case "log-only":
				require.NoError(t, os.MkdirAll(parent, 0700))
				existing = filepath.Join(parent, "7.log")
			case "branch-only":
				_, err := automationGit(t.Context(), h.repoDir, "branch", branch)
				require.NoError(t, err)
			}
			if existing != "" {
				require.NoError(t, os.WriteFile(existing, []byte("previous run"), 0600))
			}
			automationClose(t, old)
			d := h.newDaemon(cfg, WithConfigPath(old.configPath), WithAutomationRoot(t.TempDir()), WithRunner(
				func(_ context.Context, p RunnerParams) (process.Result, error) {
					return process.Result{Termination: process.TerminationProcessGroupGone}, os.WriteFile(p.Env["KONTORA_RESULT_FILE"], []byte(`{"outcome":"complete","summary":"new run"}`), 0600)
				},
			))
			t.Cleanup(d.startAutomations(h.tasksDir))
			rows, err := d.ListAutomations()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.NotEqual(t, def.ID, rows[0].ID)
			run, err := d.RunAutomation(rows[0].ID, "after-store-change", nil)
			require.NoError(t, err)
			require.EqualValues(t, 8, run.N)
			require.True(t, automationTakeJob(t, d).run(t.Context()))
			replayed, err := d.RunAutomation(rows[0].ID, "after-store-change", nil)
			require.NoError(t, err)
			require.Equal(t, run.InvocationID, replayed.InvocationID)
			require.Equal(t, "complete", replayed.Outcome)
			if existing != "" {
				data, err := os.ReadFile(existing)
				require.NoError(t, err)
				require.Equal(t, "previous run", string(data))
			} else {
				_, err := automationGit(t.Context(), h.repoDir, "show-ref", "--verify", "refs/heads/"+branch)
				require.NoError(t, err)
			}
		})
	}
}

func TestBugHuntDaemonPluginAutomationCaller(t *testing.T) {
	_, d, def, _ := automationFixture(t)
	input := json.RawMessage(`{"kind":"sync"}`)
	options := json.RawMessage(`{"request_id":"sync","input":{"kind":"sync"}}`)
	manual, err := d.RunAutomation(def.ID, "sync", input)
	require.NoError(t, err)
	call := func(name string) automation.Run {
		t.Helper()
		result, err := d.pluginHost(name).RunAutomation(t.Context(), def.Key, options)
		require.NoError(t, err)
		var run automation.Run
		require.NoError(t, json.Unmarshal(result, &run))
		require.Equal(t, "plugin", run.Trigger)
		return run
	}
	alpha, beta := call("alpha"), call("beta")
	require.NotEqual(t, manual.N, alpha.N)
	require.NotEqual(t, manual.N, beta.N)
	require.NotEqual(t, alpha.N, beta.N)
	require.Equal(t, alpha.InvocationID, call("alpha").InvocationID)
	require.Equal(t, beta.InvocationID, call("beta").InvocationID)
	_, err = d.pluginHost("").RunAutomation(t.Context(), def.Key, options)
	require.ErrorIs(t, err, automation.ErrValidation)
}
