package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestWorkflowDeliveryOutputsLifecycle(t *testing.T) {
	const id = "tst-delivery-outputs"
	const sha = "0123456789abcdef0123456789abcdef01234567"
	commit := &runoutput.Outputs{Commit: runoutput.Commit{SHA: sha, Subject: "Fixture change"}}
	pr := &runoutput.Outputs{PullRequest: runoutput.PullRequest{
		URL: "https://github.com/example/fixture/pull/42", BaseBranch: "main", HeadBranch: "kontora/fixture", HeadSHA: sha,
	}}
	commitJSON := `{"commit":{"sha":"` + sha + `","subject":"Fixture change"}}`
	prJSON := `{"pull_request":{"url":"https://github.com/example/fixture/pull/42","base_branch":"main","head_branch":"kontora/fixture","head_sha":"` + sha + `"}}`
	for _, tc := range []struct {
		name        string
		interrupted bool
	}{
		{name: "failed hook then retry and replay"},
		{name: "interrupted after reporting", interrupted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Pipelines["delivery"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
				Version: 2, Entry: "commit", Nodes: []config.WorkflowNode{
					{ID: "commit", Type: "agent", Agent: "agent1", Stage: "step1"},
					{ID: "open-pr", Type: "agent", Agent: "agent1", Stage: "step1"},
					{ID: "later", Type: "agent", Agent: "agent1", Stage: "step1", FinalOutcome: true},
					{ID: "end", Type: "end", Status: "human_review"},
				}, Edges: []config.WorkflowEdge{
					{From: config.WorkflowPort{Node: "commit", Port: "complete"}, To: "open-pr"},
					{From: config.WorkflowPort{Node: "open-pr", Port: "complete"}, To: "later"},
					{From: config.WorkflowPort{Node: "later", Port: "complete"}, To: "end"},
				},
			}}
			hookRuns := filepath.Join(t.TempDir(), "hook-runs")
			if !tc.interrupted {
				// Fail the first PR finalization; on retry allow finalization to save
				// its journal but not the ticket, as in the other replay fixtures.
				h.cfg.Hooks = config.Hooks{config.HookStageEnd: {{OnFailure: "pause", Run: fmt.Sprintf(
					`[ "$KONTORA_STAGE" = open-pr ] || exit 0; `+
						`[ "$KONTORA_RUN_OUTCOME" = complete ] || exit 8; `+
						`if [ ! -f %[1]s ]; then echo first > %[1]s; exit 7; fi; `+
						`echo retry >> %[1]s; chmod 444 "$KONTORA_TICKET_FILE"`, shellQuote(hookRuns))}}}
			}
			cfg := loadWorkflowTestConfig(t, h.cfg)
			var launches []string
			outputsByStage := map[string]*runoutput.Outputs{"commit": commit, "open-pr": pr}
			// The runner publishes fixture metadata only. It never invokes Git or GitHub.
			runner := func(_ context.Context, p RunnerParams) (process.Result, error) {
				stage := p.Env[session.ResultStageEnvVar]
				launches = append(launches, stage)
				require.NoError(t, publishWorkflowWaitTestResult(p, session.Result{
					Outcome: "complete", Summary: stage + " reported complete", Outputs: outputsByStage[stage],
				}))
				now := time.Now()
				result := process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}
				if tc.interrupted && stage == "open-pr" {
					result.Interruption = context.DeadlineExceeded
				}
				return result, nil
			}
			first := h.newDaemon(cfg, WithRunner(runner))
			path := h.writeTicket(id+".md", h.taskMD(id, "todo", "delivery"))
			t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o644)) })
			require.NoError(t, first.initialScan(h.tasksDir))
			first.runTicket(t.Context(), id) // commit
			first.runTicket(t.Context(), id) // first PR attempt

			paused := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusPaused, paused.Status)
			require.Equal(t, "open-pr", paused.Stage)
			require.Len(t, paused.GraphState.Transitions, 1, "only the commit took an edge")
			require.Equal(t, []string{"commit", "open-pr"}, launches)
			require.Len(t, paused.History, 2)
			require.Equal(t, "commit", paused.History[0].Stage)
			require.Equal(t, ticket.RunOutcomeComplete, paused.History[0].RunOutcome)
			require.Equal(t, commit, paused.History[0].Outputs)
			require.Equal(t, "open-pr", paused.History[1].Stage)
			require.Equal(t, ticket.RunOutcomeFailed, paused.History[1].RunOutcome)
			require.Nil(t, paused.History[1].Outputs)
			if tc.interrupted {
				require.Contains(t, paused.LastError, "timed out")
				assertWorkflowDeliveryJSON(t, first, paused, commitJSON, "")
				return
			}
			require.Contains(t, paused.LastError, "stage_end")
			require.Contains(t, paused.LastError, "exited with code 7", "the hook saw a classified complete report")
			require.NoError(t, first.RetryTicket(id))
			first.runTicket(t.Context(), id)

			journal, err := loadExecution(cfg, id)
			require.NoError(t, err)
			require.Equal(t, "transition", journal.Phase)
			require.NotNil(t, journal.Transition)
			frozen := journal.Transition.History
			require.Equal(t, "open-pr", frozen.Stage)
			require.Equal(t, ticket.RunOutcomeComplete, frozen.RunOutcome)
			require.Equal(t, pr, frozen.Outputs)
			require.Equal(t, paused.History[1].NodeVisitID, frozen.NodeVisitID)
			require.NotEqual(t, paused.History[1].InvocationID, frozen.InvocationID)
			require.Equal(t, paused.History, h.readTask(id+".md").History, "uncommitted outputs are not in ticket history")

			// Startup must replay frozen output metadata without depending on the
			// original report file, running the producer, or running its hook again.
			require.NoError(t, os.Remove(journal.Invocation.ResultPath))
			require.NoError(t, os.Chmod(path, 0o644))
			second := h.newDaemon(cfg, WithRunner(runner))
			require.NoError(t, second.initialScan(h.tasksDir))
			replayed := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusTodo, replayed.Status)
			require.Equal(t, "later", replayed.Stage)
			require.Len(t, replayed.History, 3)
			require.Equal(t, paused.History, replayed.History[:2])
			require.Equal(t, frozen.Stage, replayed.History[2].Stage)
			require.Equal(t, frozen.RunOutcome, replayed.History[2].RunOutcome)
			require.Equal(t, frozen.InvocationID, replayed.History[2].InvocationID)
			require.Equal(t, pr, replayed.History[2].Outputs)
			require.NoFileExists(t, executionPath(cfg, id))
			hooks, err := os.ReadFile(hookRuns)
			require.NoError(t, err)
			require.Equal(t, "first\nretry\n", string(hooks))

			second.runTicket(t.Context(), id)
			finished := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusHumanReview, finished.Status)
			require.Equal(t, []string{"commit", "open-pr", "open-pr", "later"}, launches)
			require.Len(t, finished.History, 4)
			require.Equal(t, replayed.History, finished.History[:3])
			require.Equal(t, "later", finished.History[3].Stage)
			require.Equal(t, ticket.RunOutcomeComplete, finished.History[3].RunOutcome)
			require.Nil(t, finished.History[3].Outputs, "a later node must not inherit delivery outputs")
			assertWorkflowDeliveryJSON(t, second, finished, commitJSON, "", prJSON, "")
		})
	}
}

func assertWorkflowDeliveryJSON(t *testing.T, d *Daemon, tk *ticket.Ticket, wantOutputs ...string) {
	t.Helper()
	var local bytes.Buffer
	require.NoError(t, cli.ViewJSON(d.config(), tk.ID, &local))

	// Exercise the real HTTP handler and the same decode/re-encode path as
	// remote `kontora view --json`, without shelling out to the CLI binary.
	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, d.tmuxSession, testLogger(t))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.Background())) })
	info, err := remote.New("http://"+srv.Addr(), "").GetTicket(tk.ID)
	require.NoError(t, err)
	remoteJSON, err := json.Marshal(info)
	require.NoError(t, err)

	for _, view := range []struct {
		name string
		data []byte
	}{{"local", local.Bytes()}, {"remote", remoteJSON}} {
		t.Run(view.name+" view JSON", func(t *testing.T) {
			var detail struct {
				History []struct {
					Stage        string          `json:"stage"`
					InvocationID string          `json:"invocation_id"`
					Outputs      json.RawMessage `json:"outputs"`
				} `json:"history"`
			}
			require.NoError(t, json.Unmarshal(view.data, &detail))
			require.Len(t, detail.History, len(wantOutputs))
			for i, row := range detail.History {
				require.Equal(t, tk.History[i].Stage, row.Stage)
				require.Equal(t, tk.History[i].InvocationID, row.InvocationID)
				if want := wantOutputs[i]; want != "" {
					require.JSONEq(t, want, string(row.Outputs), "row %d", i)
				} else {
					require.Empty(t, row.Outputs, "row %d must omit outputs (including null)", i)
				}
			}
		})
	}
}
