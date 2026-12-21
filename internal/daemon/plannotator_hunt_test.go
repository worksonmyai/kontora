package daemon

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestPlannotatorHuntProcessFailureIsNotADecision(t *testing.T) {
	for _, tc := range []struct {
		name, script, message string
		shutdown              bool
	}{
		{name: "nonzero empty", script: "exit 7", message: "exited with code 7"},
		{name: "nonzero with output", script: "printf 'starting review'; exit 7", message: "exited with code 7"},
		{name: "timeout", script: "printf 'starting review'; exec sleep 15", message: "deadline exceeded"},
		{name: "shutdown", shutdown: true, message: "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "tst-hunt-review-exit"
			h := newPlannotatorHarness(t)
			started := make(chan struct{})
			d := h.newDaemonWithSpawner(WithPlannotatorSpawner(func(ctx context.Context, p PlannotatorParams) (string, error) {
				if tc.shutdown {
					close(started)
					<-ctx.Done()
					return "starting review", nil
				}
				p.Binary, p.Args = "/bin/sh", []string{"-c", tc.script}
				p.Timeout = 400 * time.Millisecond
				return defaultPlannotatorSpawner(ctx, p)
			}))
			h.seedReviewWorktree(id)
			_, stop := startAnnotationDaemon(t, h, d, id, h.reviewTaskMD(id, "human_review", "kontora/"+id))
			defer stop()
			events, unsubscribe := d.Subscribe()
			defer unsubscribe()
			require.NoError(t, d.StartPlannotatorReview(id))
			if tc.shutdown {
				select {
				case <-started:
				case <-time.After(3 * time.Second):
					t.Fatal("review did not start")
				}
				d.killAll()
			}
			event := awaitOutcome(t, events, id)
			assert.Equal(t, web.PlannotatorOutcomeError, event.Outcome)
			assert.Contains(t, event.Message, tc.message)
			waitForPlannotatorDone(t, d, id)
			got := h.readTask(id + ".md")
			assert.Equal(t, ticket.StatusHumanReview, got.Status)
			assert.Equal(t, "step2", got.Stage)
			assert.NoFileExists(t, filepath.Join(h.reviewsDir, id+".md"))
		})
	}
}

func TestPlannotatorHuntReviewDoesNotOverrideStatusChange(t *testing.T) {
	for _, status := range []ticket.Status{ticket.StatusOpen, ticket.StatusDone, ticket.StatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			const id = "tst-hunt-review-status"
			h := newPlannotatorHarness(t)
			h.cfg.AutoPickUp = new(false)
			d := h.newDaemonWithSpawner()
			h.seedReviewWorktree(id)
			_, stop := startAnnotationDaemon(t, h, d, id, h.reviewTaskMD(id, "human_review", "kontora/"+id))
			defer stop()
			file := filepath.Join(h.reviewsDir, id+".md")
			require.NoError(t, os.WriteFile(file, []byte("previous feedback"), 0o644))
			events, unsubscribe := d.Subscribe()
			defer unsubscribe()
			require.NoError(t, d.StartPlannotatorReview(id))
			select {
			case <-h.spawnParams:
			case <-time.After(3 * time.Second):
				t.Fatal("review did not start")
			}
			require.NoError(t, d.MoveTicket(id, string(status)))
			h.stdoutCh <- "late feedback"
			event := awaitOutcome(t, events, id)
			assert.Equal(t, web.PlannotatorOutcomeError, event.Outcome)
			assert.Contains(t, event.Message, string(status))
			waitForPlannotatorDone(t, d, id)
			got := h.readTask(id + ".md")
			assert.Equal(t, status, got.Status)
			assert.Equal(t, "step2", got.Stage)
			assert.Len(t, got.History, 2)
			body, err := os.ReadFile(file)
			require.NoError(t, err)
			assert.Equal(t, "previous feedback", string(body))
		})
	}
}

func TestPlannotatorFeedbackMatchesReviewedTarget(t *testing.T) {
	for _, tc := range []struct{ edit, wantError string }{
		{"status round trip", "review target changed"},
		{"branch selection", "review target changed"},
		{"branch tip", "reviewed diff changed"},
		{"body only", ""},
	} {
		t.Run(tc.edit, func(t *testing.T) {
			const id = "tst-review-target"
			h := newPlannotatorHarness(t)
			h.cfg.AutoPickUp = new(false)
			d := h.newDaemonWithSpawner()
			path := h.seedReviewTicket(id)
			d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
			// Normalize any fields a move would clear before taking the snapshot.
			moveAwayAndBack := func() {
				require.NoError(t, d.MoveTicket(id, "open"))
				require.NoError(t, d.MoveTicket(id, "human_review"))
			}
			moveAwayAndBack()
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			file := filepath.Join(h.reviewsDir, id+".md")
			require.NoError(t, os.WriteFile(file, []byte("previous feedback"), 0o644))
			events, unsubscribe := d.Subscribe()
			defer unsubscribe()
			require.NoError(t, d.StartPlannotatorReview(id))
			t.Cleanup(func() { d.killAll(); waitForPlannotatorDone(t, d, id) })
			select {
			case <-h.spawnParams:
			case <-time.After(3 * time.Second):
				t.Fatal("review did not start")
			}
			switch tc.edit {
			case "status round trip":
				moveAwayAndBack()
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, before, after, "current ticket alone cannot reveal the round trip")
			case "branch selection":
				// An edit not yet observed by the daemon; the other branch has the same tip.
				fresh := h.readTask(id + ".md")
				mustGit(t, h.repoDir, "branch", "other", fresh.Branch)
				require.NoError(t, fresh.SetField("branch", "other"))
				out, err := fresh.Marshal()
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, out, 0o644))
			case "branch tip":
				commitFile(t, filepath.Join(h.wtDir, h.repoName, id), "later.txt", "later work\n", "advance reviewed branch")
			case "body only":
				require.NoError(t, d.UpdateTicket(id, web.UpdateTicketRequest{Description: new("# Edited body")}))
			}
			edited, err := os.ReadFile(path)
			require.NoError(t, err)
			h.stdoutCh <- "late feedback"
			event := awaitOutcome(t, events, id)
			waitForPlannotatorDone(t, d, id)
			body, err := os.ReadFile(file)
			require.NoError(t, err)
			if tc.wantError == "" {
				got := h.readTask(id + ".md")
				assert.Equal(t, web.PlannotatorOutcomeRework, event.Outcome, event.Message)
				assert.Equal(t, ticket.StatusTodo, got.Status)
				assert.Contains(t, got.Body, "Edited body")
				assert.Equal(t, "late feedback", string(body))
				return
			}
			assert.Equal(t, web.PlannotatorOutcomeError, event.Outcome)
			assert.Contains(t, event.Message, tc.wantError)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, edited, after)
			assert.Empty(t, d.queue)
			assert.Equal(t, "previous feedback", string(body))
		})
	}
}

func TestPlannotatorHuntStandaloneReworkRetainsFeedbackUntilSuccessfulRetry(t *testing.T) {
	const id = "tst-hunt-review-standalone"
	const feedback = "Restore the missing test coverage."
	const providerError = "Provider unavailable"
	h := newPlannotatorHarness(t)
	h.cfg.Agents["agent2"] = config.Agent{Binary: "true", FailurePatterns: []string{providerError}}
	mp, collect := h.manualMetrics()
	var runs annotationRun
	d := h.newAnnotationDaemon(func(_ context.Context, p RunnerParams) (process.Result, error) {
		runs.record(p)
		assert.Contains(t, renderedPrompt(p), feedback)
		if len(runs.all()) == 1 {
			require.NoError(t, os.MkdirAll(filepath.Dir(p.LogFile), 0o755))
			require.NoError(t, os.WriteFile(p.LogFile, []byte(providerError+"\n"), 0o600))
		}
		now := time.Now()
		return process.Result{ExitCode: 0, StartedAt: now, ExitedAt: now}, nil
	}, WithMeterProvider(mp))
	h.seedReviewWorktree(id)
	// Use the last history agent rather than the simple-run default.
	md := h.simpleTicketMD(id, "human_review", "branch: kontora/"+id+"\nhistory:\n  - stage: default\n    agent: agent2\n    exit_code: 0\n")
	path, stop := startAnnotationDaemon(t, h, d, id, md)
	stopDaemon := sync.OnceFunc(stop)
	t.Cleanup(stopDaemon)
	require.NoError(t, d.StartPlannotatorReview(id))
	h.stdoutCh <- feedback
	require.Eventually(t, func() bool {
		got, err := ticket.ParseFile(path)
		return err == nil && got.Status == ticket.StatusPaused
	}, 5*time.Second, 20*time.Millisecond)
	waitForAgentsDone(t, d, 5*time.Second)
	got := h.readTask(id + ".md")
	assert.Equal(t, config.ReworkStageName, got.Stage)
	assert.Contains(t, got.LastError, providerError)
	file := filepath.Join(h.reviewsDir, id+".md")
	body, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, feedback, string(body))

	require.NoError(t, d.RetryTicket(id))
	require.Eventually(t, func() bool {
		got, err := ticket.ParseFile(path)
		return err == nil && got.Status == ticket.StatusHumanReview && len(got.History) == 2
	}, 5*time.Second, 20*time.Millisecond)
	waitForAgentsDone(t, d, 5*time.Second)
	got = h.readTask(id + ".md")
	assert.Empty(t, got.Pipeline)
	assert.Empty(t, got.LastError)
	assert.Equal(t, config.ReworkStageName, got.History[1].Stage)
	assert.Equal(t, "agent2", got.History[1].Agent)
	require.Len(t, runs.all(), 2)
	assert.NoFileExists(t, file)
	stopDaemon()
	metrics := collect()
	assert.Equal(t, map[string]int64{"failure": 1, "success": 1}, sumByAttr(t, metrics["kontora.stage.runs"], "outcome"))
	assert.Equal(t, map[string]int64{config.ReworkStageName: 1}, sumByAttr(t, metrics["kontora.agent.errors"], "stage"))
}
