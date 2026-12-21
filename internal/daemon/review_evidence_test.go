package daemon

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func reviewTestProject(repo string) map[string]config.Project {
	return map[string]config.Project{"pilot": {Path: repo, ReviewEvidence: true, GitHubRepo: "acme/widget"}}
}

func writeReviewFiles(t *testing.T, dir, markdown string, oversized bool) {
	t.Helper()
	text := "# Review\n"
	if oversized {
		text = strings.Repeat("x", session.MaxReviewMarkdown+1)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, markdown), []byte(text), 0o600))
	var shot bytes.Buffer
	require.NoError(t, png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 1, 1))))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "screen.png"), shot.Bytes(), 0o600))
}

func requirePublishedReview(t *testing.T, entry ticket.HistoryEntry, head string) {
	t.Helper()
	r := entry.Review
	require.NotNil(t, r)
	require.NotEmpty(t, r.ID)
	require.NotEmpty(t, r.RecordedAt)
	require.Equal(t, "pilot", r.Project)
	require.Equal(t, head, r.Head)
	require.Equal(t, &ticket.ReviewReference{Repository: "acme/widget", ReviewID: "42"}, r.External)
	require.Equal(t, "documents-0", r.Markdown)
	require.Equal(t, []string{"artifacts-0"}, r.Images)
	captures := entry.Captures
	if entry.InvocationID == "" {
		require.Empty(t, captures)
		captures = r.Captures
	} else {
		require.Empty(t, r.Captures, "graph evidence must reuse history captures")
	}
	paths := make(map[string]string)
	for _, c := range captures {
		paths[c.ID] = c.Path
	}
	require.Equal(t, map[string]string{r.Markdown: "review.md", r.Images[0]: "screen.png"}, paths)
}

func TestReviewEvidenceGraph(t *testing.T) {
	const id = "tst-review"
	for _, mode := range []string{"accepted", "oversized", "interrupted", "replay", "warning", "replacement", "replay replacement"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Projects = reviewTestProject(h.repoDir)
			h.cfg.Pipelines["capture"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
				Version: 2, Entry: "shoot", Nodes: []config.WorkflowNode{
					{ID: "shoot", Type: "agent", Agent: "agent1", Stage: "step1"},
					{ID: "end", Type: "end", Status: "human_review"},
				}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "shoot", Port: "complete"}, To: "end"}},
			}}
			switch mode {
			case "warning":
				h.cfg.Hooks = config.Hooks{config.HookStageEnd: {{Run: "exit 1", OnFailure: config.HookOnFailureWarn}}}
			case "replacement":
				h.cfg.Hooks = replaceReviewGenerationHook()
			}
			cfg := loadWorkflowTestConfig(t, h.cfg)
			path := h.writeTicket(id+".md", h.taskMD(id, "todo", "capture"))
			var head string
			d := h.newDaemon(cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				head = gitHead(t, p.Dir)
				writeReviewFiles(t, p.Dir, "review.md", mode == "oversized")
				payload := `{"outcome":"complete","summary":"Review PR #99","outputs":{
					"documents":[{"title":"Review","kind":"review","path":"review.md"}],
					"artifacts":[{"name":"Screen","path":"screen.png"}],
					"pull_request":{"url":"https://github.com/acme/widget/pull/42","base_branch":"main","head_branch":"topic","head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}`
				require.NoError(t, cli.ReportResult(id, "", strings.NewReader(payload), io.Discard, func(k string) string { return p.Env[k] }))
				require.NoError(t, os.Remove(filepath.Join(p.Dir, "review.md")))
				result := process.Result{StartedAt: time.Now(), ExitedAt: time.Now(), Termination: process.TerminationProcessGroupGone}
				switch mode {
				case "interrupted":
					result.Interruption = context.DeadlineExceeded
				case "replay", "replay replacement":
					// Allow the journal write, but not the final ticket save.
					require.NoError(t, os.Chmod(path, 0o444))
				}
				return result, nil
			}))
			require.NoError(t, d.initialScan(h.tasksDir))
			d.runTicket(t.Context(), id)
			var frozen *ticket.ReviewEvidence
			if mode == "replacement" {
				require.Empty(t, h.readTask(id+".md").History)
				entries, err := os.ReadDir(reviewRoot(cfg))
				require.NoError(t, err)
				require.Empty(t, entries)
				return
			}
			if strings.HasPrefix(mode, "replay") {
				require.NoError(t, os.Chmod(path, 0o644))
				require.Empty(t, h.readTask(id+".md").History)
				rec, err := loadExecution(cfg, id)
				require.NoError(t, err)
				require.NotNil(t, rec.Transition)
				frozen = rec.Transition.History.Review
				require.NotNil(t, frozen)
				if mode == "replay replacement" {
					replaceReviewGeneration(t, path)
					require.NoError(t, h.newDaemon(cfg).initialScan(h.tasksDir))
					require.Empty(t, h.readTask(id+".md").History)
					require.NoDirExists(t, filepath.Join(reviewRoot(cfg), frozen.ID))
					return
				}
				require.NoError(t, h.newDaemon(cfg).initialScan(h.tasksDir))
				require.NoFileExists(t, executionPath(cfg, id))
			}
			tk := h.readTask(id + ".md")
			require.Len(t, tk.History, 1)
			entry := tk.History[0]
			if mode == "interrupted" {
				require.Equal(t, ticket.StatusPaused, tk.Status)
				require.Nil(t, entry.Review)
				return
			}
			require.Equal(t, ticket.StatusHumanReview, tk.Status)
			require.Equal(t, ticket.RunOutcomeComplete, entry.RunOutcome)
			require.NotEmpty(t, entry.InvocationID)
			require.Len(t, entry.Captures, 2)
			if mode == "oversized" {
				require.Nil(t, entry.Review)
				return
			}
			requirePublishedReview(t, entry, head)
			_, _, err := d.OpenTicketCapture(t.Context(), id, entry.InvocationID, entry.Review.Markdown)
			require.NoError(t, err)
			if frozen != nil {
				require.Equal(t, frozen, entry.Review)
			}
		})
	}
}

func replaceReviewGenerationHook() config.Hooks {
	return config.Hooks{config.HookStageEnd: {{Run: `sed 's/2026-01-01/2026-01-02/' "$KONTORA_TICKET_FILE" > replacement && cp replacement "$KONTORA_TICKET_FILE"`}}}
}

func replaceReviewGeneration(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(data), "2026-01-01")
	require.NoError(t, os.WriteFile(path, bytes.Replace(data, []byte("2026-01-01"), []byte("2026-01-02"), 1), 0600))
}

func TestReviewEvidenceStandaloneRetry(t *testing.T) {
	const id = "tst-standalone"
	h := newHarness(t)
	h.cfg.Projects = reviewTestProject(h.repoDir)
	md := strings.Replace(simpleTaskMD(id, "todo", h.repoDir), "created: 2026-01-01T00:00:00Z\n", "", 1)
	h.writeTicket(id+".md", md)
	var calls int
	d := h.newDaemon(h.cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		calls++
		require.NotEmpty(t, ticketGeneration(h.readTask(id+".md")))
		if calls == 1 {
			writeReviewFiles(t, p.Dir, "review.md", false)
			require.NoError(t, (session.ReviewStage{Markdown: "review.md"}).Write(p.Env[session.ReviewStagingFileEnvVar]))
		}
		return process.Result{StartedAt: time.Now(), ExitedAt: time.Now(), Termination: process.TerminationProcessGroupGone}, nil
	}))
	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(t.Context(), id)
	tk := h.readTask(id + ".md")
	require.Len(t, tk.History, 1)
	require.NotNil(t, tk.History[0].Review)
	require.NoError(t, tk.SetField("status", "todo"))
	data, err := tk.Marshal()
	require.NoError(t, err)
	h.writeTicket(id+".md", string(data))
	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(t.Context(), id)
	tk = h.readTask(id + ".md")
	require.Len(t, tk.History, 2)
	require.Equal(t, 1, tk.History[1].Run)
	require.Nil(t, tk.History[1].Review)
	r := tk.History[0].Review
	_, _, err = d.OpenTicketCapture(t.Context(), id, r.ID, r.Markdown)
	require.NoError(t, err)
}

func TestReviewEvidenceQuota(t *testing.T) {
	h := newHarness(t)
	h.cfg.Projects = reviewTestProject(h.repoDir)
	h.writeTicket("tst-quota.md", h.taskMD("tst-quota", "todo", "one-stage"))
	tk := h.readTask("tst-quota.md")
	stage := filepath.Join(t.TempDir(), "stage")
	writeReviewFiles(t, h.repoDir, "review.md", false)
	require.NoError(t, (session.ReviewStage{Markdown: "review.md"}).Write(stage))
	run := agentRun{ReviewStage: stage}
	first, err := saveReview(h.cfg, tk, h.repoDir, "pilot", run, "review", 0)
	require.NoError(t, err)
	require.NotNil(t, first)
	root := reviewRoot(h.cfg)
	f, err := os.Create(filepath.Join(root, "full"))
	require.NoError(t, err)
	require.NoError(t, f.Truncate(reviewQuota))
	require.NoError(t, f.Close())
	next, err := saveReview(h.cfg, tk, h.repoDir, "pilot", run, "review", 1)
	require.ErrorContains(t, err, "review storage exceeds")
	require.Nil(t, next)
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	_, err = session.CapturePath(filepath.Join(root, first.ID, "result.json"), first.Captures[0])
	require.NoError(t, err)
}

func TestReviewEvidenceLegacy(t *testing.T) {
	for _, mode := range []string{"accepted", "oversized", "interrupted", "refused resume", "fresh missing", "warning", "replacement", "failed write"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fallback := mode == "refused resume" || mode == "fresh missing"
			rd := newResumeDaemon(t, "claude", func(_ context.Context, n int, p RunnerParams) (process.Result, error) {
				result := process.Result{StartedAt: time.Now(), ExitedAt: time.Now(), Termination: process.TerminationWindowGone}
				stage := session.ReviewStage{Markdown: "review.md", Images: []string{"screen.png"},
					External: &session.ReviewExternalRef{Repo: "acme/widget", PR: 42}}
				if fallback && n == 1 {
					require.Contains(t, p.Args, "--resume")
					stage.Markdown, stage.External.PR = "discarded.md", 99
				} else if mode == "fresh missing" {
					return result, nil
				}
				writeReviewFiles(t, p.Dir, stage.Markdown, mode == "oversized")
				require.NoError(t, stage.Write(p.Env[session.ReviewStagingFileEnvVar]))
				if fallback && n == 1 {
					result.ExitCode = 1
					return result, errors.New("resume refused")
				}
				if mode == "interrupted" {
					cancel()
					result.Interruption = context.Canceled
				}
				return result, nil
			})
			rd.cfg.Projects = reviewTestProject(rd.h.repoDir)
			switch mode {
			case "warning":
				rd.cfg.Hooks = config.Hooks{config.HookStageEnd: {{Run: "exit 1", OnFailure: config.HookOnFailureWarn}}}
			case "replacement":
				rd.cfg.Hooks = replaceReviewGenerationHook()
			case "failed write":
				rd.cfg.Hooks = config.Hooks{config.HookStageEnd: {{Run: `chmod 444 "$KONTORA_TICKET_FILE"`}}}
			}
			if fallback {
				rd.plantRecord(t, agentKindClaude, nil)
			}
			head := gitHead(t, rd.wtPath)
			name := resumeTicketID + ".md"
			rd.h.writeTicket(name, rd.h.taskMD(resumeTicketID, "todo", "one-stage"))
			require.NoError(t, rd.d.initialScan(rd.h.tasksDir))
			rd.d.runTicket(ctx, resumeTicketID)
			calls := rd.invocations(t)
			if fallback {
				require.Len(t, calls, 2)
				require.NotContains(t, calls[1].Args, "--resume")
			} else {
				require.Len(t, calls, 1)
			}
			for _, call := range calls {
				require.NoFileExists(t, call.Env[session.ReviewStagingFileEnvVar])
			}
			tk := rd.h.readTask(name)
			if mode == "replacement" || mode == "failed write" {
				require.Empty(t, tk.History)
				entries, err := os.ReadDir(reviewRoot(rd.cfg))
				if mode == "failed write" || !os.IsNotExist(err) {
					require.NoError(t, err)
				}
				require.Empty(t, entries)
				return
			}
			if mode == "interrupted" {
				require.NotEqual(t, ticket.StatusDone, tk.Status)
				require.Empty(t, tk.History)
				return
			}
			require.Equal(t, ticket.StatusDone, tk.Status)
			require.Len(t, tk.History, 1)
			entry := tk.History[0]
			require.Nil(t, entry.Outputs, "staging must not create workflow outputs")
			if mode == "oversized" || mode == "fresh missing" {
				require.Nil(t, entry.Review)
				return
			}
			requirePublishedReview(t, entry, head)
			_, _, err := rd.d.OpenTicketCapture(t.Context(), resumeTicketID, entry.Review.ID, entry.Review.Markdown)
			require.NoError(t, err)
		})
	}
}
