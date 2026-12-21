package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	const commitSHA = "0123456789abcdef0123456789abcdef01234567"
	const mixedSHA = "fedcba9876543210fedcba9876543210fedcba98"
	const digest = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	commit := &runoutput.Outputs{Commit: runoutput.Commit{SHA: commitSHA, Subject: "Fixture change"}}
	commitJSON := `{"commit":{"sha":"` + commitSHA + `","subject":"Fixture change"}}`
	// Use a literal wire fixture so neither view is checked against its own serializer.
	mixedJSON := fmt.Sprintf(`{
		"commit": {"sha":"%[1]s","subject":"Follow-up change"},
		"pull_request": {"url":"https://github.com/example/fixture/pull/42","base_branch":"main","head_branch":"kontora/fixture","head_sha":"%[1]s"},
		"ci": [
			{"name":"smoke","url":"https://ci.example.test/runs/2","sha":"%[1]s","status":"passed"},
			{"name":"lint","url":"https://ci.example.test/runs/1","sha":"%[1]s","status":"failed"}
		],
		"artifacts": [
			{"name":"package","url":"https://builds.example.test/package.tar.gz","media_type":"application/gzip","sha256":"%[2]s"},
			{"name":"coverage","path":"out/coverage.txt"}
		],
		"documents": [
			{"title":"Runbook","url":"https://docs.example.test/runbook","kind":"operations"},
			{"title":"Changelog","path":"docs/changelog.md"}
		],
		"issues": [
			{"title":"Rollout","url":"https://issues.example.test/42"},
			{"title":"Follow-up","url":"https://issues.example.test/41"}
		],
		"pushes": [
			{"repository":"https://git.example.test/team/fixture","branch":"staging","sha":"%[1]s"},
			{"repository":"https://git.example.test/team/fixture","branch":"main","sha":"%[1]s"}
		],
		"previews": [
			{"url":"https://staging.example.test/preview","sha":"%[1]s","environment":"staging","expires_at":"2030-01-03T03:04:05Z"},
			{"url":"https://qa.example.test/preview","sha":"%[1]s"}
		],
		"deployments": [
			{"environment":"staging","sha":"%[1]s","url":"https://staging.example.test","deployed_at":"2030-01-02T03:04:05Z"},
			{"environment":"production","sha":"%[1]s","url":"https://app.example.test"}
		],
		"releases": [
			{"tag":"v1.2.0","sha":"%[1]s","url":"https://releases.example.test/v1.2.0","version":"1.2.0"},
			{"tag":"v1.1.0","sha":"%[1]s","url":"https://releases.example.test/v1.1.0"}
		]
	}`, mixedSHA, digest)
	mixed := new(runoutput.Outputs)
	require.NoError(t, json.Unmarshal([]byte(mixedJSON), mixed))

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
			outputsByStage := map[string]*runoutput.Outputs{"commit": commit, "open-pr": mixed}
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
			require.Equal(t, mixed, frozen.Outputs)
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
			require.Equal(t, mixed, replayed.History[2].Outputs)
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
			assertWorkflowDeliveryJSON(t, second, finished, commitJSON, "", mixedJSON, "")
		})
	}
}

func TestWorkflowDeliveryOutputsLifecycleDeploymentWait(t *testing.T) {
	for _, mode := range []string{"attached", "detached", "replay detached"} {
		t.Run(mode, func(t *testing.T) { testDeploymentOutput(t, mode) })
	}
}

func testDeploymentOutput(t *testing.T, mode string) {
	const id = "tst-deployment-output"
	const environment = "production"
	h := newHarness(t)
	h.cfg.Pipelines["deployment"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
		Version: 2, Entry: "report", Nodes: []config.WorkflowNode{
			{ID: "report", Type: "agent", Agent: "agent1", Stage: "step1"},
			{ID: "await-deployment", Type: "wait", Mode: "deployment", Environment: environment},
			{ID: "end", Type: "end", Status: "done"},
		}, Edges: []config.WorkflowEdge{
			{From: config.WorkflowPort{Node: "report", Port: "complete"}, To: "await-deployment"},
			{From: config.WorkflowPort{Node: "await-deployment", Port: "released"}, To: "end"},
		},
	}}
	if mode == "detached" {
		// Both outcomes and both loop ports reach the same destination. Retry
		// must check which route this invocation actually took.
		graph := h.cfg.Pipelines["deployment"].Graph
		graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "budget", Type: "loop", Max: 1})
		graph.Edges[0].To = "budget"
		graph.Edges = append(graph.Edges,
			conditionTestEdge("report", "failed", "budget"),
			conditionTestEdge("budget", "repeat", "await-deployment"),
			conditionTestEdge("budget", "exhausted", "await-deployment"))
	}
	deployment := runoutput.Deployment{
		Environment: environment,
		SHA:         eventTestGit(t, h.repoDir, "rev-parse", "HEAD"),
		URL:         "https://app.example.test",
	}
	outputs := &runoutput.Outputs{Deployments: []runoutput.Deployment{deployment}}
	clock := newWorkflowWaitTestClock()
	cfg := loadWorkflowTestConfig(t, h.cfg)
	path := h.writeTicket(id+".md", h.taskMD(id, "todo", "deployment"))
	var checkout string
	runner := WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		require.Empty(t, checkout, "Retry must not repeat the completed stage")
		checkout = p.Dir
		if mode != "attached" {
			eventTestGit(t, checkout, "checkout", "--detach")
		}
		if mode == "replay detached" {
			require.NoError(t, os.Chmod(path, 0o444))
			t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o644)) })
		}
		return workflowWaitTestResult(clock, 0), publishWorkflowWaitTestResult(p, session.Result{
			Outcome: "complete", Summary: "Reported a deployment", Outputs: outputs,
		})
	})
	d := h.newDaemon(cfg, WithWorkflowWaitClock(clock), runner)
	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(t.Context(), id)

	if mode == "replay detached" {
		journal, err := loadExecution(cfg, id)
		require.NoError(t, err)
		require.Equal(t, "transition", journal.Phase)
		require.Nil(t, journal.Transition.GraphState.Wait)
		require.NotNil(t, journal.Transition.GraphState.PendingDeployment)
		require.Equal(t, outputs, journal.Transition.History.Outputs)
		require.NoError(t, os.Chmod(path, 0o644))
		d = h.newDaemon(cfg, WithWorkflowWaitClock(clock), runner)
		require.NoError(t, d.initialScan(h.tasksDir))
	}
	parked := h.readTask(id + ".md")
	require.Len(t, parked.History, 1)
	require.Equal(t, "report", parked.History[0].Stage)
	require.Equal(t, ticket.RunOutcomeComplete, parked.History[0].RunOutcome)
	require.Equal(t, outputs, parked.History[0].Outputs, "the deployment was recorded as delivery metadata")
	require.Equal(t, ticket.StatusPaused, parked.Status)
	require.Equal(t, "await-deployment", parked.Stage)
	require.NotNil(t, parked.GraphState)
	if mode != "attached" {
		require.Empty(t, parked.InvocationID)
		require.Contains(t, parked.LastError, "deployment wait requires an existing worktree")
		require.Nil(t, parked.GraphState.Wait)
		require.NotNil(t, parked.GraphState.PendingDeployment)
		require.Equal(t, parked.History[0].InvocationID, parked.GraphState.PendingDeployment.InvocationID)
		require.NoFileExists(t, executionPath(cfg, id))
		d = h.newDaemon(cfg, WithWorkflowWaitClock(clock), runner)
		require.NoError(t, d.initialScan(h.tasksDir))
		d.reconcileWorkflowWaits(t.Context())
		require.ErrorIs(t, d.RetryTicket(id), web.ErrInvalidState)
		if mode == "detached" {
			t.Run("same branch in another worktree", func(t *testing.T) {
				other := filepath.Join(t.TempDir(), "other")
				eventTestGit(t, h.repoDir, "worktree", "add", other, parked.Branch)
				t.Cleanup(func() { eventTestGit(t, h.repoDir, "worktree", "remove", other) })
				require.ErrorIs(t, d.RetryTicket(id), web.ErrInvalidState)
				require.Equal(t, parked, h.readTask(id+".md"))
			})
		}
		eventTestGit(t, checkout, "checkout", parked.Branch)
		if mode == "detached" {
			checkDeploymentRetryRefusals(t, d, path, parked)
			checkDeploymentReentry(t, h, cfg, path, parked)
		}
		require.ErrorIs(t, d.MoveTicket(id, "todo"), web.ErrInvalidState)
		require.Equal(t, parked, h.readTask(id+".md"))
		require.NoError(t, d.RetryTicket(id))
		retried := h.readTask(id + ".md")
		require.Empty(t, retried.LastError)
		require.Equal(t, ticket.StatusPaused, retried.Status)
		require.Equal(t, parked.History, retried.History)
		require.Equal(t, parked.GraphState.Transitions, retried.GraphState.Transitions)
		require.Equal(t, parked.GraphState.Revision+1, retried.GraphState.Revision)
		require.Empty(t, d.queuedIDs())
		parked = retried
	}
	require.Nil(t, parked.GraphState.PendingDeployment)
	wait := parked.GraphState.Wait
	require.NotNil(t, wait)
	require.Equal(t, "deployment", wait.Kind)
	require.Equal(t, "pending", wait.Phase)
	require.Equal(t, deployment.Environment, wait.Environment)
	require.Equal(t, deployment.SHA, wait.RequiredCommit)
	require.Nil(t, wait.Receipt)
	require.Empty(t, parked.GraphState.WaitHistory)
	if mode == "detached" {
		require.Len(t, parked.GraphState.Transitions, 2)
		require.Equal(t, "repeat", parked.GraphState.Transitions[1].Port)
		require.Equal(t, 1, parked.GraphState.LoopCounts["budget"])
	} else {
		require.Len(t, parked.GraphState.Transitions, 1)
	}
	require.Equal(t, "complete", parked.GraphState.Transitions[0].Port)

	d.reconcileWorkflowEvents()
	stillParked := h.readTask(id + ".md")
	require.Equal(t, parked.Status, stillParked.Status)
	require.Equal(t, parked.GraphState, stillParked.GraphState, "reconciliation cannot turn metadata into release evidence")
	require.NoDirExists(t, d.workflowEventsDir(), "no receipt journal was created by the report")

	// The same environment and commit do release this wait when explicitly
	// accepted as an event. The report alone must not have that authority.
	receipt, err := d.DeploymentRelease(web.DeploymentReleaseRequest{
		Repository: h.repoDir, Environment: deployment.Environment, Commit: deployment.SHA, EventID: "explicit-deployment",
	})
	require.NoError(t, err)
	require.NotNil(t, receipt)
	released := h.readTask(id + ".md")
	require.Equal(t, ticket.StatusDone, released.Status)
	require.NotNil(t, released.GraphState)
	require.Nil(t, released.GraphState.Wait)
	require.Len(t, released.GraphState.WaitHistory, 1)
	require.Equal(t, wait.ID, released.GraphState.WaitHistory[0].ID)
	require.Equal(t, receipt, released.GraphState.WaitHistory[0].Receipt)
}

func TestWorkflowDeliveryOutputsStayOutOfTicketEventStream(t *testing.T) {
	const id = "tst-large-history"
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	path := h.writeTicket(id+".md", h.taskMD(id, "open", "one-stage"))
	tk := h.readTask(id + ".md")
	legacy := runoutput.Outputs{
		Commit: runoutput.Commit{SHA: "0123456789abcdef0123456789abcdef01234567", Subject: "Fixture change"},
		PullRequest: runoutput.PullRequest{URL: "https://github.com/example/fixture/pull/42", BaseBranch: "main",
			HeadBranch: "fixture", HeadSHA: "0123456789abcdef0123456789abcdef01234567"},
	}
	history := make([]ticket.HistoryEntry, 40)
	for i := range history {
		history[i] = ticket.HistoryEntry{Stage: "step1", RunOutcome: ticket.RunOutcomeComplete, Outputs: &runoutput.Outputs{
			Documents: []runoutput.Document{{Title: fmt.Sprintf("Report %d", i), URL: "https://docs.example.test/" + strings.Repeat("x", 28*1024)}},
		}}
	}
	history[0].Outputs.Commit, history[0].Outputs.PullRequest = legacy.Commit, legacy.PullRequest
	require.NoError(t, tk.SetField("history", history))
	saved, err := tk.Marshal()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, saved, 0o644))
	require.NoError(t, d.initialScan(h.tasksDir))

	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, d.tmuxSession, testLogger(t))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.Background())) })
	client := remote.New("http://"+srv.Addr(), "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events := client.Subscribe(ctx)
	next := func() web.TicketEvent {
		t.Helper()
		select {
		case event, ok := <-events:
			require.True(t, ok, "event stream closed")
			return event
		case <-ctx.Done():
			t.Fatalf("waiting for stream event: %v", ctx.Err())
			return web.TicketEvent{}
		}
	}
	require.Equal(t, remote.SSEConnected, next().Type)
	d.broadcastTicketUpdateLocking(id)
	event := next()
	require.Equal(t, "ticket_updated", event.Type, "the large history must not cause a reconnect")
	require.Equal(t, id, event.Ticket.ID)
	require.Len(t, event.Ticket.History, len(history))
	require.Equal(t, &legacy, event.Ticket.History[0].Outputs)
	for _, row := range event.Ticket.History[1:] {
		require.Nil(t, row.Outputs, "even the latest run keeps large lists out of the stream")
	}

	detail, err := client.GetTicket(id)
	require.NoError(t, err)
	require.NotEmpty(t, detail.OutputsRevision)
	require.Equal(t, detail.OutputsRevision, event.Ticket.OutputsRevision)
	raw, err := json.Marshal(detail)
	require.NoError(t, err)
	require.Greater(t, len(raw), 1024*1024, "full detail must exceed the remote SSE line limit")
	require.Len(t, detail.History, len(history))
	for i, row := range detail.History {
		require.Equal(t, history[i].Outputs, row.Outputs, "detail history row %d", i)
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
					// Ignore object key order, but require every list in its original order.
					require.JSONEq(t, want, string(row.Outputs), "row %d", i)
				} else {
					require.Empty(t, row.Outputs, "row %d must omit outputs (including null)", i)
				}
			}
		})
	}
}
