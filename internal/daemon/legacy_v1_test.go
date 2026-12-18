package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// Both fingerprints come from b3640de3. A different hash disarms saved waits even when the operator keeps the same config.
func TestLegacyV1ActionGraphFingerprint(t *testing.T) {
	dir, err := filepath.Abs("../configload/testdata")
	require.NoError(t, err)
	cfg, err := (configload.Loader{PluginsDir: dir}).Load(filepath.Join(dir, "legacy_v1.yaml"))
	require.NoError(t, err)
	got, err := workflowFingerprint(cfg, &ticket.Ticket{}, cfg.Pipelines["build"].Graph)
	require.NoError(t, err)
	require.Equal(t, "e713edc7d6474c9b0eac3b3adf556febbedf1fe9cd69220d3f2f63d48cdcac7a", got)
}

func TestLegacyV1ParkedGitHubWait(t *testing.T) {
	data, err := os.ReadFile("testdata/legacy_v1_parked.md")
	require.NoError(t, err)
	t.Run("delivery marker", func(t *testing.T) {
		checkLegacyV1ParkedWait(t, string(data))
	})
	t.Run("delivery source only in config", func(t *testing.T) {
		checkLegacyV1ParkedWait(t, strings.Replace(string(data), "    delivery_commit_required: true\n", "", 1))
	})
}

func checkLegacyV1ParkedWait(t *testing.T, saved string) {
	t.Helper()
	h := newHarness(t)
	cfg, err := configload.Load("testdata/legacy_v1_github.yaml")
	require.NoError(t, err)
	cfg.TicketsDir, cfg.WorktreesDir, cfg.LogsDir = h.tasksDir, h.wtDir, h.logsDir
	cfg.TmuxSession = h.tmuxSession
	repository, commit, err := worktree.DeploymentEvidence(h.repoDir, h.repoDir)
	require.NoError(t, err)
	mustGit(t, h.repoDir, "commit", "--allow-empty", "-m", "Work after the reported delivery")

	body := strings.NewReplacer("$CHECKOUT", h.repoDir, "$REPOSITORY", repository, "$COMMIT", commit).Replace(saved)
	const file = "tst-legacy.md"
	h.writeTicket(file, body)
	before := h.readTask(file)
	fingerprint, err := workflowFingerprint(cfg, before, cfg.Pipelines[before.Pipeline].Graph)
	require.NoError(t, err)
	require.Equal(t, before.GraphState.DefinitionFingerprint, fingerprint)

	clock := newWorkflowWaitTestClock()
	var probes []pluginwire.ProbeInput
	plugins := &fakePluginRegistry{probe: func(_ context.Context, input pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
		probes = append(probes, input)
		return pluginwire.ProbeResult{Summary: "Running"}, nil
	}}
	d := h.newDaemon(cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(plugins))
	require.NoError(t, d.initialScan(h.tasksDir))
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	require.Empty(t, probes)
	require.Equal(t, before.GraphState, h.readTask(file).GraphState)

	clock.Advance(before.GraphState.Wait.NextPoll.Sub(clock.Now()))
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	got := h.readTask(file)
	require.Empty(t, got.LastError)
	require.Len(t, probes, 1)
	deadline := time.Date(2030, 1, 2, 4, 3, 5, 0, time.UTC)
	require.Equal(t, deadline, probes[0].Deadline)
	require.Equal(t, commit, probes[0].Commit)
	require.Equal(t, 1, probes[0].PollCount)
	require.Equal(t, ticket.StatusPaused, got.Status)
	require.Equal(t, fingerprint, got.GraphState.DefinitionFingerprint)
	wait := workflowWait(got)
	require.NotNil(t, wait)
	require.False(t, wait.Disarmed)
	require.Equal(t, before.GraphState.Wait.ID, wait.ID)
	require.Equal(t, deadline, wait.Deadline)
	require.Equal(t, commit, wait.RequiredCommit)
	require.Equal(t, 2, wait.PollCount)
}
