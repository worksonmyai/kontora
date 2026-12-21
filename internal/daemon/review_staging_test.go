package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestReviewStageRefusedResume(t *testing.T) {
	var refused, fresh string
	rd := newResumeDaemon(t, "claude", func(_ context.Context, n int, params RunnerParams) (process.Result, error) {
		path := params.Env["KONTORA_REVIEW_STAGING_FILE"]
		require.True(t, filepath.IsAbs(path))
		require.NoFileExists(t, path)
		info, err := os.Stat(filepath.Dir(path))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
		result := process.Result{StartedAt: time.Now(), ExitedAt: time.Now(), Termination: process.TerminationWindowGone}
		if n == 1 {
			require.Contains(t, params.Args, "--resume")
			refused = path
			require.NoError(t, (session.ReviewStage{Markdown: "discarded.md"}).Write(path))
			result.ExitCode = 1
			return result, errors.New("resume refused")
		}
		require.NotContains(t, params.Args, "--resume")
		require.NoDirExists(t, filepath.Dir(refused))
		fresh = path
		require.NotEqual(t, filepath.Dir(refused), filepath.Dir(fresh))
		return result, (session.ReviewStage{Markdown: "selected.md"}).Write(path)
	})
	rd.cfg.Projects = map[string]config.Project{"pilot": {Path: rd.h.repoDir, ReviewEvidence: true}}
	rd.plantRecord(t, agentKindClaude, nil)
	name := resumeTicketID + ".md"
	file := rd.h.writeTicket(name, rd.h.taskMD(resumeTicketID, "in_progress", "one-stage"))
	log := testLogger(t)
	run, ok := rd.d.spawnAgentRun(t.Context(), rd.h.readTask(name), spawnAgentParams{
		ctx: t.Context(), cfg: rd.cfg, log: log, ticketID: resumeTicketID, filePath: file,
		agentName: "agent1", agentCfg: rd.cfg.Agents["agent1"], wtPath: rd.wtPath,
		stageName: resumeStage, isPipeline: true, pipelineName: "one-stage", run: 1,
	})
	defer cleanupReviewStage(log, run.ReviewStage)
	require.True(t, ok)
	require.Len(t, rd.invocations(t), 2)
	require.Equal(t, fresh, run.ReviewStage)
	out, err := session.ReadReviewStage(run.ReviewStage)
	require.NoError(t, err)
	require.Len(t, out.Documents, 1)
	assert.Equal(t, "selected.md", out.Documents[0].Path)
}

func TestReviewStageMissingEvidence(t *testing.T) {
	rd := newResumeDaemon(t, "claude", nil)
	rd.cfg.Projects = map[string]config.Project{"pilot": {Path: rd.h.repoDir, ReviewEvidence: true}}
	rd.run(t, ticket.StatusDone)
	launched := rd.invocations(t)
	require.Len(t, launched, 1)
	path := launched[0].Env[session.ReviewStagingFileEnvVar]
	require.NotEmpty(t, path)
	assert.NoDirExists(t, filepath.Dir(path))
}

func TestReviewStageEligibility(t *testing.T) {
	t.Setenv(session.ReviewStagingFileEnvVar, "/inherited")
	cfg := &config.Config{TicketsDir: t.TempDir(), Projects: map[string]config.Project{
		"pilot": {Path: "/pilot", ReviewEvidence: true}, "other": {Path: "/other"},
	}}
	for _, tc := range []struct {
		name, repo, result string
		annotation         bool
	}{
		{"not opted in", "/other", "", false},
		{"unmapped", "/unknown", "", false},
		{"result capture", "/pilot", "/result.json", false},
		{"annotation", "/pilot", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := spawnAgentParams{cfg: cfg, log: testLogger(t), annotation: tc.annotation}
			env := agentEnv(cfg, config.Agent{}, "", "", "", "")
			env[session.ResultFileEnvVar] = tc.result
			tk := &ticket.Ticket{ID: "test", Path: tc.repo, Created: new(time.Now())}
			owner, path := prepareLaunchReview(p, tk, env)
			assert.Equal(t, tc.name == "result capture", owner != "")
			defer cleanupReviewStage(p.log, path)
			assert.Empty(t, path)
			assert.Contains(t, env, session.ReviewStagingFileEnvVar)
			assert.Empty(t, env[session.ReviewStagingFileEnvVar])
			assert.Equal(t, tc.result, env[session.ResultFileEnvVar])
		})
	}
}
