package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/tmux"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"gopkg.in/yaml.v3"
)

func workflowTestGraph() *config.WorkflowGraph {
	return &config.WorkflowGraph{Version: 2, Entry: "implement", Nodes: []config.WorkflowNode{
		{ID: "implement", Type: "agent", Stage: "step1", Agent: "agent1"},
		{ID: "review", Type: "agent", Stage: "step1", Agent: "agent2", Verdicts: []string{"approve", "changes"}},
		{ID: "approved", Type: "condition", When: &config.WorkflowCondition{Field: "verdict", Equals: "approve"}},
		{ID: "revise", Type: "loop", Max: 3},
		{ID: "accept", Type: "end", Status: "human_review"},
		{ID: "stop", Type: "end", Status: "paused"},
	}, Edges: []config.WorkflowEdge{
		{From: config.WorkflowPort{Node: "implement", Port: "complete"}, To: "review"},
		{From: config.WorkflowPort{Node: "implement", Port: "failed"}, To: "stop"},
		{From: config.WorkflowPort{Node: "review", Port: "complete"}, To: "approved"},
		{From: config.WorkflowPort{Node: "review", Port: "failed"}, To: "stop"},
		{From: config.WorkflowPort{Node: "approved", Port: "true"}, To: "accept"},
		{From: config.WorkflowPort{Node: "approved", Port: "false"}, To: "revise"},
		{From: config.WorkflowPort{Node: "revise", Port: "repeat"}, To: "implement"},
		{From: config.WorkflowPort{Node: "revise", Port: "exhausted"}, To: "stop"},
	}}
}

func loadWorkflowTestConfig(t *testing.T, cfg *config.Config) *config.Config {
	t.Helper()
	fixture := *cfg
	fixture.TmuxSession = "kontora-test-" + newSessionID()
	fixture.Web.Enabled = new(false)
	data, err := yaml.Marshal(&fixture)
	require.NoError(t, err)
	loaded, err := config.LoadReader(strings.NewReader(string(data)))
	require.NoError(t, err)
	require.Equal(t, new(false), loaded.Web.Enabled)
	return loaded
}

func assertWorkflowFinalSummary(t *testing.T, h *testHarness, cfg *config.Config, exit *ticket.Ticket, spawns *summarySpawns, flagged bool, want string, stop func()) {
	t.Helper()
	if flagged || (exit.Status != ticket.StatusDone && exit.Status != ticket.StatusHumanReview) {
		stop()
		require.Equal(t, want, exit.FinalSummary)
		require.Empty(t, spawns.all())
		return
	}
	h.waitForFinalSummary(exit.ID+".md", "workflow summary", 5*time.Second)
	stop()
	call := spawns.only(t)
	if graphPrompt := cfg.Pipelines[exit.Pipeline].Graph.SummaryPrompt; graphPrompt != "" {
		require.Contains(t, call.prompt(), graphPrompt)
		require.NotContains(t, call.prompt(), cfg.SummaryPrompt)
	}
}

func assertWorkflowExitReason(t *testing.T, exit *ticket.Ticket, reason, outcome string, hookPaused bool) {
	t.Helper()
	if hookPaused {
		require.Contains(t, exit.LastError, "stage_end")
		return
	}
	if reason != "" && outcome != "" {
		reason += ": " + exit.History[len(exit.History)-1].OutcomeReason
	}
	require.Equal(t, reason, exit.LastError)
}

func assertWorkflowHandoff(t *testing.T, args string, history []ticket.HistoryEntry, i int, repairHandoff, routeBlocked bool) {
	t.Helper()
	switch {
	case routeBlocked && i == 1:
		require.Contains(t, args, fmt.Sprintf("Producer invocation: %q", history[0].InvocationID))
		require.Contains(t, args, `Validated summary: "need more evidence"`)
		require.Contains(t, args, `Validated next step: "inspect worktree"`)
	case repairHandoff && i > 0 && i%2 == 0:
		require.Contains(t, args, fmt.Sprintf("Producer invocation: %q", history[i-1].InvocationID))
		require.Contains(t, args, `Validated summary: "node finished"`)
		require.Contains(t, args, `Validated verdict: "changes"`)
	default:
		require.NotContains(t, args, "Workflow predecessor evidence")
	}
}

func assertWorkflowBlockedRouting(t *testing.T, got *ticket.Ticket, blockedNode string, blockedExit int, reviewBlockedEdge bool) {
	t.Helper()
	switch {
	case blockedNode == "implement":
		require.Equal(t, "accept", got.Stage)
		transition := got.GraphState.Transitions[0]
		require.Equal(t, [3]string{"implement", "blocked", "review"}, [3]string{transition.From, transition.Port, transition.To})
		row := got.History[0]
		require.Equal(t, ticket.RunOutcome("blocked"), row.RunOutcome)
		require.Equal(t, blockedExit, row.ExitCode)
		require.Equal(t, "need more evidence Next step: inspect worktree", row.OutcomeReason)
		require.Equal(t, "inspect worktree", row.NextStep)
	case reviewBlockedEdge || blockedNode == "review":
		require.Equal(t, "review", got.Stage)
		require.Equal(t, got.History[1].NodeVisitID, got.GraphState.VisitID)
		require.Len(t, got.GraphState.Transitions, 1, "only the implement completion took an edge")
		if !reviewBlockedEdge {
			require.Equal(t, "executable blocked: need more evidence Next step: inspect worktree", got.LastError)
		}
	}
}

func addWorkflowBlockedEdges(graph *config.WorkflowGraph, implement, review bool) {
	if implement {
		graph.Edges = append(graph.Edges, config.WorkflowEdge{From: config.WorkflowPort{Node: "implement", Port: "blocked"}, To: "review"})
		graph.Nodes[1].Handoff = config.WorkflowHandoffPrevious
	}
	if review {
		graph.Edges = append(graph.Edges, config.WorkflowEdge{From: config.WorkflowPort{Node: "review", Port: "blocked"}, To: "accept"})
	}
}

func TestWorkflowExecution(t *testing.T) {
	for _, tc := range []struct {
		name          string
		approveAt     int
		status        ticket.Status
		runs          int
		loops         int
		badVerdict    bool
		missingReport bool
		handoff       bool
		blockedNode   string
		blockedExit   int
		runnerErr     error
		endStatus     string
		dirty         bool
		finalOutcome  bool
		wantFinal     string
		recordSummary bool
		hookPauses    bool
		customPrompt  bool
		reason        string
		outcome       string
	}{
		{name: "approval", approveAt: 1, status: ticket.StatusHumanReview, runs: 2},
		{name: "done cleans worktree", approveAt: 1, endStatus: "done", status: ticket.StatusDone, runs: 2},
		{name: "done preserves dirty worktree", approveAt: 1, endStatus: "done", status: ticket.StatusDone, runs: 2, dirty: true},
		{name: "three repairs then approval", approveAt: 4, status: ticket.StatusHumanReview, runs: 8, loops: 3, handoff: true, customPrompt: true},
		{name: "flagged approval uses recorded summary", approveAt: 1, status: ticket.StatusHumanReview, runs: 2, finalOutcome: true, recordSummary: true, wantFinal: "review summary"},
		{name: "flagged approval after three repairs uses report summary", approveAt: 4, status: ticket.StatusHumanReview, runs: 8, loops: 3, finalOutcome: true, wantFinal: "review 4 result"},
		{name: "exhaustion", status: ticket.StatusPaused, runs: 8, loops: 3, reason: "loop revise exhausted", finalOutcome: true},
		{name: "hook pauses flagged review", approveAt: 1, status: ticket.StatusPaused, runs: 2, finalOutcome: true, hookPauses: true, outcome: "failure"},
		{name: "invalid end status", approveAt: 1, endStatus: "todo", status: ticket.StatusPaused, runs: 2, reason: "invalid end status"},
		{name: "undeclared verdict with blocked edge", status: ticket.StatusPaused, runs: 2, badVerdict: true, reason: "executable protocol error", outcome: "protocol_error"},
		{name: "missing report with blocked edge", status: ticket.StatusPaused, runs: 2, missingReport: true, reason: "executable protocol error", outcome: "protocol_error"},
		{name: "blocked review without edge", status: ticket.StatusPaused, runs: 2, blockedNode: "review", reason: "executable blocked", outcome: "blocked"},
		{name: "runner error with blocked report and edge", status: ticket.StatusPaused, runs: 2, blockedNode: "review", runnerErr: errors.New("runner unavailable"), reason: "executable infrastructure error", outcome: "blocked"},
		{name: "blocked implement with edge", status: ticket.StatusHumanReview, runs: 2, blockedNode: "implement", approveAt: 1, outcome: "blocked"},
		{name: "blocked implement with edge and nonzero exit", status: ticket.StatusHumanReview, runs: 2, blockedNode: "implement", blockedExit: 7, approveAt: 1, outcome: "blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := h.cfg
			graph := workflowTestGraph()
			if tc.handoff {
				graph.Nodes[0].Handoff = config.WorkflowHandoffPrevious
			}
			routeBlocked := tc.blockedNode == "implement"
			reviewBlockedEdge := tc.badVerdict || tc.missingReport || tc.runnerErr != nil
			addWorkflowBlockedEdges(graph, routeBlocked, reviewBlockedEdge)
			graph.Nodes[1].FinalOutcome = tc.finalOutcome
			if tc.customPrompt {
				cfg.SystemPrompt = "Custom stage brief."
				cfg.SummaryPrompt = "Global summary instructions."
				graph.SummaryPrompt = "List the changes after review."
			}
			if tc.hookPauses {
				cfg.Hooks = config.Hooks{config.HookStageEnd: {{Run: `test "$KONTORA_STAGE" != review`, OnFailure: "pause"}}}
			}
			cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			cfg.Agents["agent1"] = config.Agent{Binary: "claude"}
			cfg.Agents["agent2"] = config.Agent{Binary: "claude"}
			cfg = loadWorkflowTestConfig(t, cfg)
			if tc.endStatus != "" {
				cfg.Pipelines["graph"].Graph.Nodes[4].Status = tc.endStatus
			}
			var spawns summarySpawns
			var mu sync.Mutex
			var launches []RunnerParams
			var settings [][]byte
			reviews := 0
			runner := func(_ context.Context, p RunnerParams) (process.Result, error) {
				mu.Lock()
				launches = append(launches, p)
				data, settingsErr := readClaudeSettings(p)
				settings = append(settings, data)
				verdict := ""
				if p.Env[session.ResultStageEnvVar] == "review" {
					reviews++
					verdict = "changes"
					if reviews == tc.approveAt {
						verdict = "approve"
					}
					if tc.badVerdict {
						verdict = "unknown"
					}
				}
				reviewNumber := reviews
				mu.Unlock()
				if settingsErr != nil {
					return process.Result{Termination: process.TerminationNotStarted}, settingsErr
				}
				inv, err := session.InvocationFromEnv(func(key string) string { return p.Env[key] })
				if err != nil {
					return process.Result{}, err
				}
				current := h.readTask("tst-graph.md")
				require.Empty(t, current.FinalSummary, "the workflow has not ended")
				report := session.Result{Outcome: "complete", Summary: "node finished", Verdict: verdict}
				if tc.finalOutcome && verdict != "" {
					report.Summary = fmt.Sprintf("review %d result", reviewNumber)
				}
				if tc.recordSummary && verdict != "" {
					require.NoError(t, current.SetField("summary", "review summary"))
					data, err := current.Marshal()
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(filepath.Join(h.tasksDir, "tst-graph.md"), data, 0o644))
				}
				exitCode := 0
				if p.Env[session.ResultStageEnvVar] == tc.blockedNode {
					report = session.Result{Outcome: "blocked", Summary: "need more evidence", NextStep: "inspect worktree"}
					exitCode = tc.blockedExit
				}
				if !tc.missingReport || verdict == "" {
					_, err = session.PublishResult(inv.ResultPath, report, 2)
				}
				if tc.dirty {
					require.NoError(t, os.WriteFile(filepath.Join(p.Dir, "keep.txt"), []byte("work"), 0o600))
				}
				if verdict != "" {
					err = errors.Join(err, tc.runnerErr)
				}
				now := time.Now()
				return process.Result{ExitCode: exitCode, StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}, err
			}
			d, collect := h.newMetricsDaemon(cfg, WithRunner(runner), WithFinalSummarySpawner(spawns.spawner("workflow summary")))
			h.writeTicket("tst-graph.md", h.taskMD("tst-graph", "todo", "graph"))
			ctx, cancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			stop := sync.OnceFunc(func() { cancel(); require.NoError(t, <-errCh) })
			t.Cleanup(stop)
			got := h.waitForStatus("tst-graph.md", tc.status, 15*time.Second)
			require.Len(t, got.History, tc.runs)
			require.Equal(t, tc.loops, got.GraphState.LoopCounts["revise"])
			assertWorkflowExitReason(t, got, tc.reason, tc.outcome, tc.hookPauses)
			assertWorkflowBlockedRouting(t, got, tc.blockedNode, tc.blockedExit, reviewBlockedEdge)
			wtPath := filepath.Join(h.wtDir, h.repoName, "tst-graph")
			if tc.status == ticket.StatusDone && !tc.dirty {
				require.Eventually(t, func() bool { _, err := os.Stat(wtPath); return os.IsNotExist(err) }, 5*time.Second, 10*time.Millisecond)
			} else {
				require.DirExists(t, wtPath)
			}
			visits := make(map[string]bool)
			for _, row := range got.History {
				require.Equal(t, "step1", row.Template)
				require.NotEmpty(t, row.InvocationID)
				require.NotEmpty(t, row.NodeVisitID)
				require.False(t, visits[row.NodeVisitID])
				visits[row.NodeVisitID] = true
			}
			waitForAgentsDone(t, d, 5*time.Second)
			assertWorkflowFinalSummary(t, h, cfg, got, &spawns, tc.finalOutcome, tc.wantFinal, stop)
			outcomes := map[string]int64{"success": int64(tc.runs)}
			if tc.outcome != "" {
				outcomes["success"]--
				outcomes[tc.outcome] = 1
			}
			requireWorkflowRunMetrics(t, collect(), outcomes,
				map[string]int64{"implement": int64(tc.runs / 2), "review": int64(tc.runs / 2)},
				map[string]int64{"agent1": int64(tc.runs / 2), "agent2": int64(tc.runs / 2)})
			mu.Lock()
			defer mu.Unlock()
			require.Len(t, launches, tc.runs)
			logs, idleChannels := make(map[string]bool), make(map[string]bool)
			for i, launch := range launches {
				requireClaudeHookChannels(t, settings[i], launch, false)
				require.False(t, idleChannels[launch.IdleChannel], "revisiting a workflow node must use a new channel")
				idleChannels[launch.IdleChannel] = true
				args := strings.Join(launch.Args, "\n")
				require.Contains(t, renderedPrompt(launch), "The user usually cannot fix the obstacle from a paused ticket.")
				require.Contains(t, renderedPrompt(launch), "Wait for the reply in the same invocation, within the stage deadline.")
				require.Contains(t, renderedPrompt(launch), "If no live reply is possible or the obstacle remains, report blocked")
				if tc.customPrompt {
					require.Contains(t, args, "Custom stage brief.\n\n## Delivery outputs")
				}
				require.Equal(t, tc.finalOutcome && i%2 == 1, strings.Contains(args, "## Final outcome"))
				assertWorkflowHandoff(t, args, got.History, i, tc.handoff, routeBlocked)
				require.Equal(t, "2", launch.Env[session.ResultVersionEnvVar])
				require.NotContains(t, fmt.Sprint(launch.Args), "Supervised local delivery")
				require.False(t, logs[launch.LogFile])
				logs[launch.LogFile] = true
			}
		})
	}
}

func TestWorkflowAndLegacyExecution(t *testing.T) {
	for _, tc := range []struct {
		pipeline string
		stages   []string
		exits    []int
	}{
		{pipeline: "two-stage", stages: []string{"step1", "step2"}, exits: []int{0, 0}},
		{pipeline: "retry-stage", stages: []string{"step1", "step1"}, exits: []int{1, 0}},
	} {
		t.Run(tc.pipeline, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: workflowTestGraph()}
			h.cfg.Agents["agent1"] = config.Agent{Binary: "claude"}
			h.cfg.Agents["agent2"] = config.Agent{Binary: "claude"}
			cfg := loadWorkflowTestConfig(t, h.cfg)
			var spawns summarySpawns
			var mu sync.Mutex
			legacyCalls := 0
			d := h.newDaemon(cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				now := time.Now()
				result := process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}
				if p.Env[session.ResultVersionEnvVar] == "2" {
					verdict := ""
					if p.Env[session.ResultStageEnvVar] == "review" {
						verdict = "approve"
					}
					_, err := session.PublishResult(p.Env[session.ResultFileEnvVar], session.Result{Outcome: "complete", Summary: "node finished", Verdict: verdict}, 2)
					return result, err
				}
				mu.Lock()
				defer mu.Unlock()
				require.Less(t, legacyCalls, len(tc.exits))
				result.ExitCode = tc.exits[legacyCalls]
				legacyCalls++
				return result, nil
			}), WithFinalSummarySpawner(spawns.spawner("workflow summary")))
			h.writeTicket("tst-graph.md", h.taskMD("tst-graph", "todo", "graph"))
			h.writeTicket("tst-legacy.md", h.taskMD("tst-legacy", "todo", tc.pipeline))
			ctx, cancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			stop := sync.OnceFunc(func() { cancel(); require.NoError(t, <-errCh) })
			t.Cleanup(stop)
			graph := h.waitForStatus("tst-graph.md", ticket.StatusHumanReview, 15*time.Second)
			legacy := h.waitForStatus("tst-legacy.md", ticket.StatusDone, 15*time.Second)
			h.waitForFinalSummary("tst-graph.md", "workflow summary", 5*time.Second)
			require.Len(t, spawns.all(), 1)
			waitForAgentsDone(t, d, 5*time.Second)
			stop()
			require.Len(t, graph.History, 2)
			require.Equal(t, "implement", graph.History[0].Stage)
			require.Equal(t, "review", graph.History[1].Stage)
			require.Empty(t, graph.GraphState.LoopCounts)
			require.Nil(t, legacy.GraphState)
			require.Len(t, legacy.History, len(tc.stages))
			for i, row := range legacy.History {
				require.Equal(t, tc.stages[i], row.Stage)
				require.Equal(t, tc.exits[i], row.ExitCode)
			}
			mu.Lock()
			defer mu.Unlock()
			require.Equal(t, len(tc.exits), legacyCalls)
		})
	}
}

func TestWorkflowCheck(t *testing.T) {
	for _, tc := range []struct {
		name         string
		exit         int
		interruption error
		runnerErr    error
		status       ticket.Status
		endStatus    string
		dirty        bool
	}{
		{name: "pass", status: ticket.StatusHumanReview},
		{name: "done cleans worktree", status: ticket.StatusDone, endStatus: "done"},
		{name: "done preserves dirty worktree", status: ticket.StatusDone, endStatus: "done", dirty: true},
		{name: "nonzero", exit: 9, status: ticket.StatusPaused},
		{name: "interrupted zero", interruption: context.DeadlineExceeded, status: ticket.StatusPaused},
		{name: "launch failure", runnerErr: fmt.Errorf("launch failed"), status: ticket.StatusPaused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := h.cfg
			cfg.Agents["override"] = config.Agent{Binary: "must-not-run", Args: []string{"must-not-use"}, Environment: map[string]string{"AGENT_ONLY": "yes"}}
			endStatus := "human_review"
			if tc.endStatus != "" {
				endStatus = tc.endStatus
			}
			cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "test", Nodes: []config.WorkflowNode{
				{ID: "test", Type: "check", Command: "exit 0", Timeout: config.Duration{Duration: time.Minute}},
				{ID: "pass", Type: "end", Status: endStatus}, {ID: "fail", Type: "end", Status: "paused"},
			}, Edges: []config.WorkflowEdge{
				{From: config.WorkflowPort{Node: "test", Port: "pass"}, To: "pass"},
				{From: config.WorkflowPort{Node: "test", Port: "fail"}, To: "fail"},
			}}}
			cfg = loadWorkflowTestConfig(t, cfg)
			calls := make(chan RunnerParams, 1)
			d, collect := h.newMetricsDaemon(cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				calls <- p
				if tc.dirty {
					require.NoError(t, os.WriteFile(filepath.Join(p.Dir, "keep.txt"), []byte("work"), 0o600))
				}
				now := time.Now()
				if tc.runnerErr != nil {
					return process.Result{ExitCode: -1, ExitedAt: now, Termination: process.TerminationNotStarted}, tc.runnerErr
				}
				return process.Result{ExitCode: tc.exit, StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone, Interruption: tc.interruption}, nil
			}))
			path := h.writeTicket("tst-check.md", h.taskMD("tst-check", "todo", "graph"))
			stored := h.readTask("tst-check.md")
			require.NoError(t, stored.SetField("agent", "override"))
			require.NoError(t, d.writeTicket(stored, path, notify.OriginDaemon))
			ctx, cancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			stop := sync.OnceFunc(func() { cancel(); require.NoError(t, <-errCh) })
			t.Cleanup(stop)
			got := h.waitForStatus("tst-check.md", tc.status, 10*time.Second)
			require.Len(t, got.History, 1)
			launch := <-calls
			require.Equal(t, "/bin/sh", launch.Binary)
			require.Equal(t, []string{"-c", "exit 0"}, launch.Args)
			require.Equal(t, time.Minute, launch.Timeout)
			require.NotContains(t, launch.Env, "AGENT_ONLY")
			require.False(t, launch.Interactive)
			require.Empty(t, launch.SessionID)
			wtRoot, err := filepath.EvalSymlinks(h.wtDir)
			require.NoError(t, err)
			expectedDir := filepath.Join(wtRoot, h.repoName, "tst-check")
			require.Equal(t, expectedDir, launch.Dir)
			if tc.status == ticket.StatusDone && !tc.dirty {
				require.Eventually(t, func() bool { _, err := os.Stat(expectedDir); return os.IsNotExist(err) }, 5*time.Second, 10*time.Millisecond)
			} else {
				require.DirExists(t, expectedDir)
			}
			if tc.interruption != nil || tc.runnerErr != nil {
				require.Empty(t, got.GraphState.Transitions)
				require.Equal(t, "test", got.Stage)
			}
			waitForAgentsDone(t, d, 5*time.Second)
			stop()
			measured := collect()
			outcome := "success"
			if tc.exit != 0 || tc.runnerErr != nil || tc.interruption != nil {
				outcome = "failure"
			}
			requireWorkflowRunMetrics(t, measured, map[string]int64{outcome: 1},
				map[string]int64{"test": 1}, map[string]int64{"": 1})
			require.Zero(t, histogramPoint(t, measured["kontora.stage.duration"]).Sum)
		})
	}
}

func TestWorkflowCheckHandoffRetryWakeAndLoop(t *testing.T) {
	h := newHarness(t)
	h.cfg.Agents["agent1"] = config.Agent{Binary: "claude"}
	edge := func(from, port, to string) config.WorkflowEdge {
		return config.WorkflowEdge{From: config.WorkflowPort{Node: from, Port: port}, To: to}
	}
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "tests", Nodes: []config.WorkflowNode{
		{ID: "tests", Type: "check", Command: "true", Timeout: config.Duration{Duration: time.Minute}},
		{ID: "retry_budget", Type: "loop", Max: 2},
		{ID: "repair", Type: "agent", Stage: "step1", Agent: "agent1", Handoff: config.WorkflowHandoffPrevious, Wake: &config.WorkflowWake{Max: 1}},
		{ID: "stop", Type: "end", Status: "paused"},
	}, Edges: []config.WorkflowEdge{
		edge("tests", "fail", "retry_budget"), edge("tests", "pass", "stop"),
		edge("retry_budget", "repeat", "repair"), edge("retry_budget", "exhausted", "stop"),
		edge("repair", "complete", "tests"), edge("repair", "failed", "stop"),
	}}}
	h.cfg = loadWorkflowTestConfig(t, h.cfg)
	clock := newWorkflowWaitTestClock()
	var checks []RunnerParams
	var repairs []RunnerParams
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		if p.Env[session.ResultStageEnvVar] == "tests" {
			checks = append(checks, p)
			require.NoError(t, os.WriteFile(p.LogFile, fmt.Appendf(nil, "diagnostic-from-check-%d", len(checks)), 0o600))
			return workflowWaitTestResult(clock, 1), nil
		}
		repairs = append(repairs, p)
		report := session.Result{Outcome: "complete", Summary: "repaired"}
		switch len(repairs) {
		case 1:
			report = session.Result{Outcome: "blocked", Summary: "need operator", NextStep: "retry"}
		case 2:
			report = session.Result{Outcome: "waiting", Summary: "waiting on a timer", NextStep: "continue repair", Wait: &session.WaitRequest{Kind: "timer", Until: clock.Now().Add(time.Hour)}}
		}
		return workflowWaitTestResult(clock, 0), publishWorkflowWaitTestResult(p, report)
	}))
	const id = "tst-handoff"
	name := id + ".md"
	path := h.writeTicket(name, h.taskMD(id, "todo", "graph"))
	d.installTicketLocked(id, newTicketState(h.readTask(name), path))
	ctx := context.Background()
	d.runTicket(ctx, id)
	queued := h.readTask(name)
	require.Equal(t, "repair", queued.Stage)
	first := queued.GraphState.Handoff
	require.NotNil(t, first)
	require.Equal(t, queued.GraphState.VisitID, first.DestinationVisitID)
	require.Equal(t, queued.History[0].InvocationID, first.InvocationID)
	require.Equal(t, checks[0].LogFile, first.Check.LogPath)
	for _, detail := range []bool{false, true} {
		api, err := json.Marshal(app.BuildView(h.cfg, queued, detail))
		require.NoError(t, err)
		require.NotContains(t, string(api), first.Check.Output)
	}
	require.NoError(t, os.Remove(checks[0].LogFile))
	// Retry must reuse the frozen input even after the source log is deleted.
	d.runTicket(ctx, id)
	blocked := h.readTask(name)
	require.Equal(t, ticket.StatusPaused, blocked.Status)
	require.Equal(t, first, blocked.GraphState.Handoff)
	require.NoError(t, d.RetryTicket(id))
	d.runTicket(ctx, id)
	parked := h.readTask(name)
	require.NotNil(t, parked.GraphState.Wait)
	require.Equal(t, first, parked.GraphState.Handoff)
	clock.Advance(time.Hour)
	d.reconcileWorkflowWaits(ctx)
	require.Equal(t, first, h.readTask(name).GraphState.Handoff)
	d.runTicket(ctx, id) // wake and complete
	require.Nil(t, h.readTask(name).GraphState.Handoff, "new non-opted-in visit must clear live evidence")
	d.runTicket(ctx, id)
	second := h.readTask(name).GraphState.Handoff
	require.NotNil(t, second)
	require.NotEqual(t, first.InvocationID, second.InvocationID)
	require.NotEqual(t, first.DestinationVisitID, second.DestinationVisitID)
	d.runTicket(ctx, id) // visit repair again
	require.Len(t, repairs, 4)
	for _, p := range repairs[:3] {
		require.Equal(t, first.DestinationVisitID, p.Env[session.NodeVisitIDEnvVar])
		require.Contains(t, strings.Join(p.Args, "\n"), `Output excerpt: "diagnostic-from-check-1"`)
	}
	require.Contains(t, strings.Join(repairs[2].Args, "\n"), "Workflow wake handoff")
	require.Contains(t, strings.Join(repairs[3].Args, "\n"), `Output excerpt: "diagnostic-from-check-2"`)
	require.NotContains(t, strings.Join(repairs[3].Args, "\n"), first.Check.Output)
	history, err := json.Marshal(h.readTask(name).History)
	require.NoError(t, err)
	require.NotContains(t, string(history), "diagnostic-from-check")
}

func TestWorkflowCheckHandoffAfterStageEnd(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hookExit   int
		captureErr error
	}{
		{name: "freeze original bytes before hook"},
		{name: "warn and route with original evidence", hookExit: 1},
		{name: "incomplete capture is unavailable", captureErr: errors.New("sink did not reach EOF")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			const id = "tst-hook-handoff"
			logDir := filepath.Join(h.cfg.LogsDir, id)
			cwd, err := os.Getwd()
			require.NoError(t, err)
			h.cfg.LogsDir, err = filepath.Rel(cwd, h.cfg.LogsDir)
			require.NoError(t, err)
			h.cfg.Hooks = config.Hooks{config.HookStageEnd: {{
				Run:       fmt.Sprintf(`for path in %q/tests.*.*.log; do echo replaced > "$path"; done; exit %d`, logDir, tc.hookExit),
				OnFailure: config.HookOnFailureWarn,
			}}}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "tests", Nodes: []config.WorkflowNode{
				{ID: "tests", Type: "check", Command: "true", Timeout: config.Duration{Duration: time.Minute}},
				{ID: "repair", Type: "agent", Stage: "step1", Agent: "agent1", Handoff: config.WorkflowHandoffPrevious},
				{ID: "stop", Type: "end", Status: "paused"},
			}, Edges: []config.WorkflowEdge{
				{From: config.WorkflowPort{Node: "tests", Port: "pass"}, To: "stop"},
				{From: config.WorkflowPort{Node: "tests", Port: "fail"}, To: "repair"},
				{From: config.WorkflowPort{Node: "repair", Port: "complete"}, To: "stop"},
				{From: config.WorkflowPort{Node: "repair", Port: "failed"}, To: "stop"},
			}}}
			h.cfg = loadWorkflowTestConfig(t, h.cfg)
			var logPath string
			d := h.newDaemon(h.cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				require.True(t, p.WaitForLog)
				logPath = p.LogFile
				require.NoError(t, os.WriteFile(logPath, []byte("original test output"), 0o600))
				result := workflowWaitTestResult(newWorkflowWaitTestClock(), 1)
				result.LogCaptureError = tc.captureErr
				return result, nil
			}))
			name := id + ".md"
			path := h.writeTicket(name, h.taskMD(id, "todo", "graph"))
			d.installTicketLocked(id, newTicketState(h.readTask(name), path))
			d.runTicket(t.Context(), id)
			saved := h.readTask(name)
			require.Equal(t, ticket.StatusTodo, saved.Status)
			require.Equal(t, "repair", saved.Stage)
			data, err := os.ReadFile(logPath)
			require.NoError(t, err)
			require.Equal(t, "replaced\n", string(data))
			require.NotNil(t, saved.GraphState.Handoff)
			if tc.hookExit != 0 {
				require.Equal(t, []string{"stage_end[0]"}, saved.GraphState.Handoff.HookWarnings)
			} else {
				require.Empty(t, saved.GraphState.Handoff.HookWarnings)
			}
			capture := saved.GraphState.Handoff.Check
			require.NotNil(t, capture)
			require.Equal(t, 1, capture.ExitCode)
			require.True(t, filepath.IsAbs(capture.LogPath))
			require.Equal(t, filepath.Join(logDir, filepath.Base(logPath)), capture.LogPath)
			if tc.captureErr != nil {
				require.False(t, capture.OutputAvailable)
				require.Empty(t, capture.Output)
			} else {
				require.True(t, capture.OutputAvailable)
				require.Equal(t, "original test output", capture.Output)
			}
		})
	}
}

func TestWorkflowHandoffOutputBoundedUTF8(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invocation.log")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	out, available, truncated := readGraphHandoffOutput(path)
	require.Empty(t, out)
	require.True(t, available)
	require.False(t, truncated)

	prefix := "\xff" + strings.Repeat("a", graphHandoffOutputLimit-3)
	require.NoError(t, os.WriteFile(path, []byte(prefix+"雪 after limit"), 0o600))
	out, available, truncated = readGraphHandoffOutput(path)
	require.True(t, available)
	require.True(t, truncated)
	require.True(t, utf8.ValidString(out))
	require.Equal(t, strings.ToValidUTF8(prefix, "�"), out)
	require.Len(t, out, graphHandoffOutputLimit)

	// Invalid bytes may collapse to one replacement rune, but that must not
	// let bytes beyond the raw limit into the excerpt.
	invalid := strings.Repeat("\xff", graphHandoffOutputLimit-1)
	require.NoError(t, os.WriteFile(path, []byte(invalid+"ab"), 0o600))
	out, available, truncated = readGraphHandoffOutput(path)
	require.True(t, available)
	require.True(t, truncated)
	require.Equal(t, "�a", out)
}

func requireWorkflowRunMetrics(t *testing.T, measured map[string]metricdata.Metrics, outcomes, stages, agents map[string]int64) {
	t.Helper()
	runs, ok := measured["kontora.stage.runs"]
	require.True(t, ok, "committed workflow invocations must record stage runs")
	require.Equal(t, outcomes, sumByAttr(t, runs, "outcome"))
	require.Equal(t, stages, sumByAttr(t, runs, "stage"))
	require.Equal(t, agents, sumByAttr(t, runs, "agent"))
	require.Equal(t, map[string]int64{"graph": total(outcomes)}, sumByAttr(t, runs, "pipeline"))
	duration, ok := measured["kontora.stage.duration"]
	require.True(t, ok, "committed workflow invocations must record stage duration")
	hist, ok := duration.Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	var count uint64
	for _, point := range hist.DataPoints {
		count += point.Count
	}
	require.Equal(t, uint64(total(outcomes)), count)
}

func TestWorkflowHookPairing(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failure   string
		wantStart bool
		wantEnd   bool
	}{
		{name: "preparation save failure", failure: "prepare"},
		{name: "stage start failure", failure: "start"},
		{name: "argument conflict", failure: "args", wantStart: true, wantEnd: true},
		{name: "settings creation failure", failure: "settings", wantStart: true, wantEnd: true},
		{name: "binary lookup failure", failure: "lookup", wantStart: true, wantEnd: true},
		{name: "prompt rendering failure", failure: "prompt", wantStart: true, wantEnd: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Agents["agent1"] = config.Agent{Binary: "claude"}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: workflowTestGraph()}
			markerDir := t.TempDir()
			start, end := filepath.Join(markerDir, "start"), filepath.Join(markerDir, "end")
			h.cfg.Hooks = config.Hooks{
				config.HookStageStart: {{Run: fmt.Sprintf("pwd > %q", start)}},
				config.HookStageEnd:   {{Run: fmt.Sprintf("pwd > %q", end)}},
			}
			path := h.writeTicket("tst-hooks.md", h.taskMD("tst-hooks", "todo", "graph"))
			switch tc.failure {
			case "prepare":
				h.cfg.Hooks[config.HookWorktreeCreated] = []config.Hook{{Run: fmt.Sprintf("chmod 444 %q", path)}}
				t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o644)) })
			case "start":
				h.cfg.Hooks[config.HookStageStart] = []config.Hook{{Run: "exit 1", OnFailure: "pause"}}
			case "args":
				h.cfg.Agents["override"] = config.Agent{Binary: "pi", Args: []string{"--model", "provider/model:high"}}
				h.cfg.Stages["step1"] = config.Stage{Prompt: "work", Effort: config.PerAgent{Any: "high"}}
				stored := h.readTask("tst-hooks.md")
				require.NoError(t, stored.SetField("agent", "override"))
				data, err := stored.Marshal()
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, data, 0o644))
			case "settings":
				t.Setenv("TMPDIR", filepath.Join(markerDir, "missing"))
			case "prompt":
				h.cfg.Stages["step1"] = config.Stage{Prompt: "{{"}
			}
			calls := 0
			d := h.newDaemon(h.cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
				calls++
				return process.Result{}, nil
			}))
			if tc.failure == "lookup" {
				d.agentLookup = func(string) (string, error) { return "", fmt.Errorf("agent unavailable") }
			}
			d.installTicketLocked("tst-hooks", newTicketState(h.readTask("tst-hooks.md"), path))
			d.runTicket(context.Background(), "tst-hooks")
			require.Zero(t, calls)
			for _, marker := range []struct {
				path string
				want bool
			}{{start, tc.wantStart}, {end, tc.wantEnd}} {
				if !marker.want {
					require.NoFileExists(t, marker.path)
					continue
				}
				data, err := os.ReadFile(marker.path)
				require.NoError(t, err)
				wtPath, err := filepath.EvalSymlinks(filepath.Join(h.wtDir, h.repoName, "tst-hooks"))
				require.NoError(t, err)
				require.Equal(t, wtPath, strings.TrimSpace(string(data)))
			}
			if tc.failure != "prepare" {
				require.Equal(t, ticket.StatusPaused, h.readTask("tst-hooks.md").Status)
			}
		})
	}
}

func TestWorkflowRunAfterOperatorMove(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        ticket.Status
		beforeRelease bool
		wantAction    string
	}{
		{name: "open before release", status: ticket.StatusOpen, beforeRelease: true, wantAction: "Run"},
		{name: "open after ready", status: ticket.StatusOpen, wantAction: "Run"},
		{name: "human review", status: ticket.StatusHumanReview, wantAction: "Retry"},
		{name: "done", status: ticket.StatusDone},
		{name: "cancelled", status: ticket.StatusCancelled},
		{name: "pause", status: ticket.StatusPaused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Agents["agent1"] = config.Agent{Binary: "true"}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: workflowAdmissionGraph()}
			cfg := loadWorkflowTestConfig(t, h.cfg)
			const id = "tst-moved"
			const file = id + ".md"
			path := h.writeTicket(file, h.taskMD(id, "todo", "graph"))
			window := tmux.WindowIdentity{SocketPath: "/tmp/workflow-move-test", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
			var d *Daemon
			var invocations []string
			d = h.newDaemon(cfg, WithRunner(func(ctx context.Context, p RunnerParams) (process.Result, error) {
				current := h.readTask(file)
				require.Equal(t, "work", current.Stage)
				require.NotEmpty(t, current.InvocationID)
				invocations = append(invocations, current.InvocationID)
				require.NoError(t, p.OnWindowCreated(window))
				now := time.Now()
				result := process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationWindowGone}
				if len(invocations) == 1 {
					if !tc.beforeRelease {
						require.NoError(t, p.BeforeRelease())
						p.OnReady()
					}
					if tc.status == ticket.StatusPaused {
						require.NoError(t, d.PauseTicket(id))
					} else {
						require.NoError(t, d.MoveTicket(id, string(tc.status)))
					}
					require.ErrorIs(t, ctx.Err(), context.Canceled)
					result.ExitCode = -1
					if tc.beforeRelease {
						err := p.BeforeRelease()
						require.ErrorIs(t, err, errExecutionChanged)
						return result, err
					}
					result.Interruption = ctx.Err()
					return result, nil
				}
				require.NoError(t, p.BeforeRelease())
				p.OnReady()
				return result, publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "continued"})
			}))
			d.journalRunner = true
			d.installTicketLocked(id, newTicketState(h.readTask(file), path))
			d.runTicket(t.Context(), id)

			got := h.readTask(file)
			require.Len(t, invocations, 1)
			require.Equal(t, tc.status, got.Status)
			require.Equal(t, invocations[0], got.InvocationID)
			if tc.wantAction == "" {
				require.Empty(t, got.LastError)
			} else {
				require.Contains(t, got.LastError, `node "work"`)
				require.Contains(t, got.LastError, "moved to "+string(tc.status))
				require.Contains(t, got.LastError, tc.wantAction+" checks that it stopped")
			}
			if tc.status == ticket.StatusOpen {
				require.NoError(t, d.RunTicket(id))
			} else {
				require.NoError(t, d.RetryTicket(id))
			}
			queued := h.readTask(file)
			require.Equal(t, ticket.StatusTodo, queued.Status)
			require.Empty(t, queued.InvocationID)
			require.NoFileExists(t, executionPath(cfg, id))
			d.runTicket(t.Context(), id)
			require.Len(t, invocations, 2)
			require.NotEqual(t, invocations[0], invocations[1])
		})
	}
}

func TestWorkflowRunAfterPreparationPause(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		// setup saves the ticket and returns a function that removes the obstacle.
		setup func(t *testing.T, h *testHarness) func()
	}{
		{name: "branch checked out elsewhere", reason: "outside this ticket's worktree", setup: func(t *testing.T, h *testHarness) func() {
			configureBranchLaunch(h, "graph")
			addBranchOrigin(t, h.repoDir)
			storeBranchLaunch(t, h, "graph")
			other := filepath.Join(t.TempDir(), "other")
			mustGit(t, h.repoDir, "worktree", "add", other, testInputBranch)
			return func() { mustGit(t, h.repoDir, "worktree", "remove", other) }
		}},
		{name: "worktree_created hook failure", reason: "worktree_created[0]: exited with code 1", setup: func(_ *testing.T, h *testHarness) func() {
			h.cfg.Hooks = config.Hooks{config.HookWorktreeCreated: {{Run: "exit 1"}}}
			h.writeTicket(branchLaunchID+".md", h.taskMD(branchLaunchID, "todo", "graph"))
			return func() { h.cfg.Hooks = nil }
		}},
	} {
		for _, action := range []string{"retry", "restart"} {
			t.Run(tc.name+"/"+action, func(t *testing.T) {
				h := newHarness(t)
				h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: workflowTestGraph()}
				fix := tc.setup(t, h)
				calls := 0
				d := h.newDaemon(h.cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
					calls++
					return process.Result{}, nil
				}))
				d.installTicketLocked(branchLaunchID, newTicketState(h.readTask(branchLaunchID+".md"), filepath.Join(h.tasksDir, branchLaunchID+".md")))
				d.runTicket(context.Background(), branchLaunchID)
				paused := h.readTask(branchLaunchID + ".md")
				require.Equal(t, ticket.StatusPaused, paused.Status)
				require.Contains(t, paused.LastError, tc.reason)
				require.Zero(t, calls)

				fix()
				if action == "retry" {
					require.NoError(t, d.RetryTicket(branchLaunchID))
				} else {
					require.NoError(t, d.WorkflowRestart(branchLaunchID))
				}
				got := h.readTask(branchLaunchID + ".md")
				require.Equal(t, ticket.StatusTodo, got.Status)
				require.Empty(t, got.InvocationID)
				require.NoFileExists(t, executionPath(h.cfg, got.ID))
			})
		}
	}
}

func TestWorkflowFinalizationMetrics(t *testing.T) {
	for _, kind := range []string{"agent", "check"} {
		for _, mode := range []string{"replay", "hook failure replay", "shutdown replay", "stale exit"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				h := newHarness(t)
				node := config.WorkflowNode{ID: "work", Type: kind}
				port, agent := "pass", ""
				if kind == "agent" {
					node.Stage, node.Agent = "step1", "agent1"
					port, agent = "complete", "agent1"
					h.cfg.Agents[agent] = config.Agent{Binary: "claude"}
				} else {
					node.Command = "exit 0"
					node.Timeout = config.Duration{Duration: time.Minute}
				}
				h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
					Version: 2, Entry: node.ID,
					Nodes: []config.WorkflowNode{node, {ID: "end", Type: "end", Status: "human_review"}},
					Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: node.ID, Port: port}, To: "end"}},
				}}
				if mode != "stale exit" {
					command := `chmod 444 "$KONTORA_TICKET_FILE"`
					if mode == "hook failure replay" {
						command += "; exit 1"
					}
					h.cfg.Hooks = config.Hooks{config.HookStageEnd: {{Run: command, OnFailure: "pause"}}}
				}
				path := h.writeTicket("tst-metrics.md", h.taskMD("tst-metrics", "todo", "graph"))
				t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o644)) })
				calls := 0
				d, collect := h.newMetricsDaemon(h.cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
					calls++
					if kind == "agent" {
						_, err := session.PublishResult(p.Env[session.ResultFileEnvVar], session.Result{Outcome: "complete", Summary: "node finished"}, 2)
						require.NoError(t, err)
					}
					if mode == "stale exit" {
						current := h.readTask("tst-metrics.md")
						require.NoError(t, current.SetField("status", "open"))
						data, err := current.Marshal()
						require.NoError(t, err)
						require.NoError(t, os.WriteFile(path, data, 0o644))
					}
					started := time.Now()
					return process.Result{StartedAt: started, ExitedAt: started.Add(2 * time.Second), Termination: process.TerminationProcessGroupGone}, nil
				}), WithFinalSummarySpawner(func(context.Context, FinalSummaryParams) (string, error) { return "summary", nil }))
				d.windows.list = func(string) ([]string, error) { return nil, nil }
				d.installTicketLocked("tst-metrics", newTicketState(h.readTask("tst-metrics.md"), path))
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				d.runTicket(ctx, "tst-metrics")
				d.background.Wait()
				before := collect()
				require.NotContains(t, before, "kontora.stage.runs", "an uncommitted transition must not record a run")
				require.NotContains(t, before, "kontora.stage.duration")
				if mode == "stale exit" {
					got := h.readTask("tst-metrics.md")
					require.Equal(t, ticket.StatusOpen, got.Status)
					require.Contains(t, got.LastError, `node "work"`)
					require.Contains(t, got.LastError, "Run checks that it stopped")
					rec, err := loadExecution(h.cfg, got.ID)
					require.NoError(t, err)
					require.Equal(t, "recovery_required", rec.Phase)
					require.Equal(t, rec.Invocation.ID, got.InvocationID)
					require.Equal(t, 1, calls)
					return
				}
				rec, err := loadExecution(h.cfg, "tst-metrics")
				require.NoError(t, err)
				require.Equal(t, "transition", rec.Phase)
				require.Contains(t, d.pendingFinalizations, rec.Invocation.ID)
				if mode == "shutdown replay" {
					cancel()
				}
				d.handleFileChanged(path)
				d.background.Wait()
				require.NotContains(t, collect(), "kontora.stage.runs", "a failed replay must not record a run")
				require.NoError(t, os.Chmod(path, 0o644))
				for range 3 {
					d.handleFileChanged(path)
					d.background.Wait()
				}
				got := h.readTask("tst-metrics.md")
				outcome, status := "success", ticket.StatusHumanReview
				if mode == "hook failure replay" {
					outcome, status = "failure", ticket.StatusPaused
				}
				require.Equal(t, status, got.Status)
				require.Len(t, got.History, 1)
				require.Empty(t, got.InvocationID)
				require.Empty(t, d.pendingFinalizations)
				require.NoFileExists(t, executionPath(h.cfg, got.ID))
				require.Equal(t, 1, calls)
				measured := collect()
				requireWorkflowRunMetrics(t, measured, map[string]int64{outcome: 1},
					map[string]int64{node.ID: 1}, map[string]int64{agent: 1})
				require.Equal(t, float64(2), histogramPoint(t, measured["kontora.stage.duration"]).Sum)
			})
		}
	}
}

func TestWorkflowExitCodeCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, payload, wantStage, reason  string
		status                            ticket.Status
		outcome                           ticket.RunOutcome
		exit                              int
		termination                       process.TerminationEvidence
		runnerErr                         error
		providerErr, hookErr, blockedEdge bool
		uncertain, unverifiedExit         bool
	}{
		{name: "report overrides zero", payload: failedReport, wantStage: "stop", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "Migration failed"},
		{name: "report explains nonzero", payload: failedReport, exit: 7, wantStage: "stop", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "Migration failed"},
		{name: "provider pauses reported failure", payload: failedReport, providerErr: true, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "agent error"},
		{name: "hook pauses reported failure", payload: failedReport, hookErr: true, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "stage_end"},
		{name: "runner pauses reported failure", payload: failedReport, runnerErr: errors.New("launch failed"), wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "launch failed"},
		{name: "zero follows complete", wantStage: "end", status: ticket.StatusHumanReview, outcome: ticket.RunOutcomeComplete},
		{name: "nonzero follows failed", exit: 7, wantStage: "stop", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed},
		{name: "confirmed high exit follows failed", exit: 143, wantStage: "stop", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed},
		{name: "synthetic idle success cannot complete", unverifiedExit: true, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "does not confirm a normal agent exit"},
		{name: "synthetic window loss cannot take failed", unverifiedExit: true, exit: 1, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "does not confirm a normal agent exit"},
		{name: "valid blocked follows edge despite nonzero", exit: 7, payload: `{"outcome":"blocked","summary":"need access","next_step":"grant access"}`, blockedEdge: true, wantStage: "end", status: ticket.StatusHumanReview, outcome: ticket.RunOutcomeBlocked},
		{name: "valid blocked pauses without edge", payload: `{"outcome":"blocked","summary":"need access","next_step":"grant access"}`, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeBlocked, reason: "grant access"},
		{name: "complete report cannot hide nonzero", exit: 7, payload: `{"outcome":"complete","summary":"done"}`, wantStage: "stop", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed},
		{name: "invalid report", payload: `{`, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeProtocolError, reason: "result protocol"},
		{name: "nonregular report", payload: "directory", wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeProtocolError, reason: "not a regular file"},
		{name: "observed report disappeared", payload: "disappeared", wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeProtocolError, reason: "previously observed report is missing"},
		{name: "runner error despite zero", runnerErr: errors.New("launch failed"), wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeProtocolError, reason: "executable infrastructure error"},
		{name: "not started", termination: process.TerminationNotStarted, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "did not start"},
		{name: "shell launch status", unverifiedExit: true, exit: 127, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "does not confirm a normal agent exit"},
		{name: "shell signal status", unverifiedExit: true, exit: 143, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "does not confirm a normal agent exit"},
		{name: "unconfirmed stop", uncertain: true, wantStage: "work", status: ticket.StatusPaused, reason: "cannot confirm"},
		{name: "provider error despite zero", providerErr: true, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "agent error"},
		{name: "end hook failure despite zero", hookErr: true, wantStage: "work", status: ticket.StatusPaused, outcome: ticket.RunOutcomeFailed, reason: "stage_end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			graph := &config.WorkflowGraph{Version: 2, Entry: "work", Nodes: []config.WorkflowNode{
				{ID: "work", Type: "agent", Stage: "step1", Agent: "agent1", Completion: config.WorkflowCompletionExitCode},
				{ID: "end", Type: "end", Status: "human_review"}, {ID: "stop", Type: "end", Status: "paused"},
			}, Edges: []config.WorkflowEdge{
				{From: config.WorkflowPort{Node: "work", Port: "complete"}, To: "end"},
				{From: config.WorkflowPort{Node: "work", Port: "failed"}, To: "stop"},
			}}
			if tc.blockedEdge {
				graph.Edges = append(graph.Edges, config.WorkflowEdge{From: config.WorkflowPort{Node: "work", Port: "blocked"}, To: "end"})
			}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			h.cfg.Agents["agent1"] = config.Agent{Binary: "true", Environment: map[string]string{session.ExitCodeCompletionEnvVar: "0"}, FailurePatterns: []string{"provider unavailable"}}
			if tc.hookErr {
				h.cfg.Hooks = config.Hooks{config.HookStageEnd: {{Run: "exit 7", OnFailure: "pause"}}}
			}
			d := h.newDaemon(loadWorkflowTestConfig(t, h.cfg), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				inv, err := session.InvocationFromEnv(func(key string) string { return p.Env[key] })
				require.NoError(t, err)
				require.True(t, inv.ExitCodeCompletion)
				require.Contains(t, renderedPrompt(p), stageFailureInstructions)
				require.NotContains(t, p.Args, "--append-system-prompt")
				prompt := renderedPrompt(p)
				require.Contains(t, prompt, "outputs.commit")
				require.Contains(t, prompt, "outputs.pull_request")
				require.Contains(t, prompt, "Reuse verified results without repeating those writes")
				require.True(t, p.RequireTermination)
				require.True(t, p.ObservePayloadExit)
				switch tc.payload {
				case "":
				case "directory":
					require.NoError(t, os.MkdirAll(inv.ResultPath, 0o700))
				case "disappeared":
					_, err := session.PublishResult(inv.ResultPath, session.Result{Outcome: "complete", Summary: "done"}, inv.Version)
					require.NoError(t, err)
					require.True(t, p.TerminalReported())
					require.NoError(t, os.Remove(inv.ResultPath))
				default:
					require.NoError(t, os.MkdirAll(filepath.Dir(inv.ResultPath), 0o700))
					require.NoError(t, os.WriteFile(inv.ResultPath, []byte(tc.payload), 0o600))
				}
				if tc.providerErr {
					require.NoError(t, os.MkdirAll(filepath.Dir(p.LogFile), 0o700))
					require.NoError(t, os.WriteFile(p.LogFile, []byte("provider unavailable\n"), 0o600))
				}
				evidence := tc.termination
				if evidence == process.TerminationUnknown && !tc.uncertain {
					evidence = process.TerminationProcessGroupGone
				}
				now := time.Now()
				return process.Result{ExitCode: tc.exit, NormalExit: !tc.unverifiedExit, StartedAt: now, ExitedAt: now, Termination: evidence}, tc.runnerErr
			}))
			const id = "tst-exit-code"
			path := h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
			d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
			d.runTicket(context.Background(), id)
			got := h.readTask(id + ".md")
			require.Equal(t, tc.status, got.Status)
			require.Equal(t, tc.wantStage, got.Stage)
			require.Contains(t, got.LastError, tc.reason)
			if tc.outcome != "" {
				require.Len(t, got.History, 1)
				require.Equal(t, tc.outcome, got.History[0].RunOutcome)
			}
			if tc.payload == failedReport && tc.wantStage == "stop" {
				require.Equal(t, tc.exit, got.History[0].ExitCode)
				require.Equal(t, "Migration failed", got.History[0].OutcomeReason)
			}
			if tc.wantStage == "work" {
				require.Empty(t, got.GraphState.Transitions)
			}
		})
	}
}

func TestWorkflowClaudeDroppedStreamAndPiLimit(t *testing.T) {
	for _, tc := range []struct {
		name, completion                                      string
		retrySucceeds, noEdge, replay, rejectHook, supervised bool
		lateReport, missingActionInputs, pi                   bool
	}{
		{name: "Pi exit_code retries then succeeds", pi: true, completion: config.WorkflowCompletionExitCode, retrySucceeds: true},
		{name: "Pi required report without failed edge", pi: true, noEdge: true},
		{name: "required report retries then succeeds", retrySucceeds: true},
		{name: "publication closes before stage_end", lateReport: true},
		{name: "failed edge to action with missing inputs", missingActionInputs: true},
		{name: "exit_code retries then exhausts", completion: config.WorkflowCompletionExitCode},
		{name: "no failed edge", noEdge: true},
		{name: "saved repeat replay then exhaustion", replay: true},
		{name: "stage_end rejects the transition", rejectHook: true},
		{name: "supervised child retries then succeeds", supervised: true, retrySucceeds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			const id, file = "tst-dropped-stream", "tst-dropped-stream.md"
			edge := func(from, port, to string) config.WorkflowEdge {
				return config.WorkflowEdge{From: config.WorkflowPort{Node: from, Port: port}, To: to}
			}
			graph := &config.WorkflowGraph{Version: 2, Entry: "work",
				Nodes: []config.WorkflowNode{
					{ID: "work", Type: "agent", Stage: "step1", Agent: "agent1", Completion: tc.completion},
					{ID: "finish", Type: "end", Status: "human_review"},
				},
				Edges: []config.WorkflowEdge{edge("work", "complete", "finish")},
			}
			if tc.missingActionInputs {
				h.cfg.PluginsDir = t.TempDir()
				h.cfg.Plugins = map[string]config.Plugin{"ci": {Package: "ci"}}
				pluginDir := filepath.Join(h.cfg.PluginsDir, "ci")
				require.NoError(t, os.Mkdir(pluginDir, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(pluginDir, "plugin.lua"), []byte(`return require('kontora').plugin {
  name = 'ci', version = '1', api_version = 2,
  actions = {{name = 'consume', ports = {'ok'}, inputs = {'previous.outputs'}, run = function() error('missing inputs') end}}
}`), 0o600))
				graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "consume", Type: "action", Mode: "ci/consume", Inputs: []string{"previous.outputs"}, Timeout: config.Duration{Duration: time.Second}})
				graph.Edges = append(graph.Edges, edge("work", "failed", "consume"), edge("consume", "ok", "finish"))
			} else if !tc.noEdge {
				graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "retry", Type: "loop", Max: 1}, config.WorkflowNode{ID: "stop", Type: "end", Status: "paused"})
				graph.Edges = append(graph.Edges, edge("work", "failed", "retry"), edge("retry", "repeat", "work"), edge("retry", "exhausted", "stop"))
			}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			h.cfg.Agents["agent1"] = config.Agent{Binary: "claude"}
			wantReason := claudeDroppedStreamReason
			if tc.pi {
				h.cfg.Agents["agent1"] = config.Agent{Binary: "pi"}
				wantReason = piLimitReason
			}
			claudeDir := t.TempDir()
			h.cfg.Environment = map[string]string{"CLAUDE_CONFIG_DIR": claudeDir}
			transcriptDir := filepath.Join(claudeDir, "projects", "graph-worktree")
			require.NoError(t, os.MkdirAll(transcriptDir, 0o700))

			hookRuns := filepath.Join(t.TempDir(), "hook-runs")
			hook := fmt.Sprintf(`printf '%%s\n' "$KONTORA_RUN_OUTCOME" >> %s`, shellQuote(hookRuns))
			if tc.replay {
				// Let the first stage_end finish and the transition journal be saved, but block the ticket write.
				hook = fmt.Sprintf(`if [ ! -e %s ]; then chmod 444 "$KONTORA_TICKET_FILE"; fi; `, shellQuote(hookRuns)) + hook
			}
			var setHookReportPath func(string)
			if tc.lateReport {
				var script string
				script, setHookReportPath = lateResultHook(t)
				hook += "; " + script
			} else if tc.rejectHook {
				hook += "; exit 7"
			}
			h.cfg.Hooks = config.Hooks{config.HookStageEnd: {{Run: hook, OnFailure: "pause"}}}
			var cfg *config.Config
			var opts []Option
			if tc.missingActionInputs {
				h.cfg.TmuxSession = "kontora-test-" + newSessionID()
				path := filepath.Join(t.TempDir(), "config.yaml")
				data, err := yaml.Marshal(h.cfg)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, data, 0o600))
				loaded, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), path)
				require.NoError(t, err)
				cfg, opts = loaded, append(opts, WithLoadedPlugins(plugins))
			} else {
				cfg = loadWorkflowTestConfig(t, h.cfg)
			}

			var launches []RunnerParams
			d, collect := h.newMetricsDaemon(cfg, append(opts, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				launches = append(launches, p)
				inv, err := session.InvocationFromEnv(func(key string) string { return p.Env[key] })
				require.NoError(t, err)
				require.Equal(t, tc.completion == config.WorkflowCompletionExitCode, inv.ExitCodeCompletion)
				if inv.ExitCodeCompletion {
					require.True(t, p.RequireTermination)
					require.True(t, p.ObservePayloadExit)
				}
				if tc.supervised {
					require.True(t, p.RequireTermination)
					require.Contains(t, renderedPrompt(p), "## Supervised local delivery")
				}
				now := time.Now()
				result := process.Result{ExitCode: 0, NormalExit: true, StartedAt: now.Add(-time.Second), ExitedAt: now, Termination: process.TerminationProcessGroupGone}
				if setHookReportPath != nil {
					setHookReportPath(inv.ResultPath)
				}
				if tc.retrySucceeds && len(launches) == 2 {
					_, err := session.PublishResult(inv.ResultPath, session.Result{Outcome: "complete", Summary: "retry finished"}, inv.Version)
					return result, err
				}
				if tc.pi {
					writePiLimitSession(t, p, now)
					return result, nil
				}
				require.NotEmpty(t, p.SessionID)
				return result, os.WriteFile(filepath.Join(transcriptDir, p.SessionID+".jsonl"), []byte(claudeDroppedStream(now)), 0o600)
			}), WithFinalSummarySpawner(func(context.Context, FinalSummaryParams) (string, error) { return "workflow summary", nil }))...)
			md := h.taskMD(id, "todo", "graph")
			if tc.supervised {
				h.writeTicket(supEpic+".md", h.agentEpicMD(supEpic, "paused", id))
				md = strings.Replace(h.epicChildMD(id, "todo", supEpic, "2026-01-02T00:00:00Z"), "pipeline: one-stage", "pipeline: graph", 1)
			}
			path := h.writeTicket(file, md)
			if tc.replay {
				t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o644)) })
			}
			require.NoError(t, d.initialScan(h.tasksDir))
			runQueuedVisit := func() {
				// Step the queue synchronously so we can inspect state before the next visit.
				require.Equal(t, []string{id}, d.queuedIDs())
				d.mu.Lock()
				d.removeQueuedLocked(id)
				d.mu.Unlock()
				d.runTicket(t.Context(), id)
			}
			runQueuedVisit()
			require.Len(t, launches, 1)
			if tc.replay {
				require.Equal(t, ticket.StatusInProgress, h.readTask(file).Status)
				journal, err := loadExecution(cfg, id)
				require.NoError(t, err)
				require.Equal(t, "transition", journal.Phase)
				require.NotNil(t, journal.Transition)
				require.NotContains(t, collect(), "kontora.stage.runs", "the ticket write has not committed")
				require.NoError(t, os.Remove(filepath.Join(transcriptDir, launches[0].SessionID+".jsonl")))
				require.NoError(t, os.Chmod(path, 0o644))
				for range 3 {
					d.handleFileChanged(path)
					d.background.Wait()
				}
				require.Equal(t, journal.Transition.GraphState, h.readTask(file).GraphState)
				require.NoFileExists(t, executionPath(cfg, id))
				require.Len(t, launches, 1, "replaying the saved transition must not relaunch the failed visit")
			}

			first := h.readTask(file)
			require.Len(t, first.History, 1)
			require.Equal(t, ticket.RunOutcomeFailed, first.History[0].RunOutcome)
			require.Zero(t, first.History[0].ExitCode)
			require.Equal(t, launches[0].Env[session.InvocationIDEnvVar], first.History[0].InvocationID)
			require.Contains(t, first.History[0].OutcomeReason, wantReason)
			require.Empty(t, first.InvocationID)
			wantOutcomes := map[string]int64{"failure": 1}
			wantHooks := "failed\n"
			if tc.missingActionInputs {
				require.Equal(t, "consume", first.Stage)
				require.Equal(t, ticket.StatusPaused, first.Status)
				require.Contains(t, first.LastError, `freeze inputs for action "consume": previous.outputs`)
				require.Contains(t, first.LastError, claudeDroppedStreamReason)
			} else if tc.noEdge || tc.rejectHook {
				require.Equal(t, "work", first.Stage)
				require.Equal(t, ticket.StatusPaused, first.Status)
				require.Equal(t, first.History[0].NodeVisitID, first.GraphState.VisitID)
				require.Empty(t, first.GraphState.Transitions)
				require.Empty(t, first.GraphState.LoopCounts)
				if tc.noEdge {
					require.Contains(t, first.LastError, "no failed edge")
					require.Contains(t, first.LastError, wantReason)
				} else {
					require.Contains(t, first.LastError, "stage_end")
					require.Contains(t, first.LastError, "exited with code 7")
				}
			} else {
				require.Equal(t, "work", first.Stage)
				require.Equal(t, ticket.StatusTodo, first.Status)
				require.Equal(t, map[string]int{"retry": 1}, first.GraphState.LoopCounts)
				require.Len(t, first.GraphState.Transitions, 2)
				for i, want := range [][3]string{{"work", "failed", "retry"}, {"retry", "repeat", "work"}} {
					got := first.GraphState.Transitions[i]
					require.Equal(t, want, [3]string{got.From, got.Port, got.To})
				}
				runQueuedVisit()
				require.Len(t, launches, 2)
				require.Equal(t, launches[0].Dir, launches[1].Dir)
				got := h.readTask(file)
				require.Len(t, got.History, 2)
				require.Equal(t, first.History[0], got.History[0])
				second := got.History[1]
				require.NotEqual(t, first.History[0].InvocationID, second.InvocationID)
				require.Equal(t, launches[1].Env[session.InvocationIDEnvVar], second.InvocationID)
				require.NotEqual(t, first.History[0].NodeVisitID, second.NodeVisitID)
				require.Equal(t, first.GraphState.VisitID, second.NodeVisitID)
				require.Equal(t, first.GraphState.LoopCounts, got.GraphState.LoopCounts)
				if tc.retrySucceeds {
					require.Equal(t, ticket.StatusHumanReview, got.Status)
					require.Equal(t, "finish", got.Stage)
					require.Equal(t, ticket.RunOutcomeComplete, second.RunOutcome)
					wantOutcomes["success"]++
					wantHooks += "complete\n"
				} else {
					require.Equal(t, ticket.StatusPaused, got.Status)
					require.Equal(t, "stop", got.Stage)
					require.Contains(t, got.LastError, "loop retry exhausted")
					require.Contains(t, got.LastError, claudeDroppedStreamReason)
					require.Equal(t, ticket.RunOutcomeFailed, second.RunOutcome)
					require.Contains(t, second.OutcomeReason, claudeDroppedStreamReason)
					require.Zero(t, second.ExitCode)
					require.Len(t, got.GraphState.Transitions, 4)
					exhausted := got.GraphState.Transitions[3]
					require.Equal(t, [3]string{"retry", "exhausted", "stop"}, [3]string{exhausted.From, exhausted.Port, exhausted.To})
					wantOutcomes["failure"]++
					wantHooks += "failed\n"
				}
			}
			require.Empty(t, d.queuedIDs(), "no further visit should be queued after the workflow stops")
			hooks, err := os.ReadFile(hookRuns)
			require.NoError(t, err)
			require.Equal(t, wantHooks, string(hooks), "stage_end must run once per invocation, not during replay")
			d.background.Wait()
			requireWorkflowRunMetrics(t, collect(), wantOutcomes,
				map[string]int64{"work": int64(len(launches))}, map[string]int64{"agent1": int64(len(launches))})
		})
	}
}

func TestWorkflowFailureWithoutEdgeRetry(t *testing.T) {
	for _, mode := range []string{"check", "report", "reported failure", config.WorkflowCompletionExitCode} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			const id = "tst-retry-visit"
			const nodeID = "work"
			node := config.WorkflowNode{ID: nodeID, Type: "agent", Stage: "step1", Agent: "agent1"}
			passPort, failPort := "complete", "failed"
			exitCode := mode == config.WorkflowCompletionExitCode || mode == "reported failure"
			switch mode {
			case "check":
				node = config.WorkflowNode{ID: nodeID, Type: "check", Command: "true", Timeout: config.Duration{Duration: time.Minute}}
				passPort, failPort = "pass", "fail"
			case config.WorkflowCompletionExitCode, "reported failure":
				node.Completion = config.WorkflowCompletionExitCode
			}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: nodeID, Nodes: []config.WorkflowNode{
				node, {ID: "end", Type: "end", Status: "human_review"},
			}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: nodeID, Port: passPort}, To: "end"}}}}
			h.cfg.Environment = map[string]string{session.AllowOutputsEnvVar: "1"}
			h.cfg.Agents["agent1"] = config.Agent{Binary: "pi", Environment: map[string]string{session.ExitCodeCompletionEnvVar: "1"}}
			var launches []RunnerParams
			d := h.newDaemon(loadWorkflowTestConfig(t, h.cfg), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				launches = append(launches, p)
				inv, err := session.InvocationFromEnv(func(key string) string { return p.Env[key] })
				require.NoError(t, err)
				require.Equal(t, exitCode, inv.ExitCodeCompletion)
				require.Equal(t, mode != "check", inv.AllowOutputs)
				if mode == "check" {
					var ack strings.Builder
					getenv := func(key string) string { return p.Env[key] }
					payload := `{"outcome":"complete","summary":"Check passed"`
					outputs := `,"outputs":{"issues":[{"title":"Check output","url":"https://tracker.example.test/42"}]}}`
					err := cli.ReportResult(inv.TicketID, "", strings.NewReader(payload+outputs), &ack, getenv)
					require.ErrorContains(t, err, "outputs require a graph agent invocation")
					require.Empty(t, ack.String())
					require.NoFileExists(t, inv.ResultPath)
					require.NoError(t, cli.ReportResult(inv.TicketID, "", strings.NewReader(payload+`}`), &ack, getenv))
				}
				if mode == "report" {
					_, err := session.PublishResult(inv.ResultPath, session.Result{Outcome: "complete", Summary: "done"}, inv.Version)
					require.NoError(t, err)
				}
				now := time.Now()
				result := process.Result{StartedAt: now, ExitedAt: now, NormalExit: true, Termination: process.TerminationProcessGroupGone}
				if len(launches) == 1 && mode == "reported failure" {
					_, err := inv.PublishResult(session.Result{Outcome: "failed", Summary: "Migration failed"})
					require.NoError(t, err)
				} else if len(launches) == 1 {
					result.ExitCode = 7
				}
				return result, nil
			}), WithFinalSummarySpawner(func(context.Context, FinalSummaryParams) (string, error) {
				return "workflow summary", nil
			}))
			path := h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
			d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
			d.runTicket(context.Background(), id)
			paused := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusPaused, paused.Status)
			require.Equal(t, nodeID, paused.Stage)
			if mode == "reported failure" {
				require.Contains(t, paused.LastError, "Migration failed")
			} else {
				require.Contains(t, paused.LastError, "exited with code 7 (no "+failPort+" edge)")
			}
			require.Empty(t, paused.GraphState.Transitions)
			require.Nil(t, paused.GraphState.LastResult)
			require.Empty(t, paused.GraphState.LoopCounts)
			require.Empty(t, paused.InvocationID)
			require.Len(t, paused.History, 1)
			require.Equal(t, ticket.RunOutcomeFailed, paused.History[0].RunOutcome)

			if mode != "check" {
				p := spawnAgentParams{cfg: d.config(), ticketID: id, stageName: nodeID, wtPath: launches[0].Dir,
					graphState: paused.GraphState, log: d.ticketLog(id)}
				require.True(t, d.writeResumeRecord(p, agentKindPi, "", ""))
				plantPiSession(t, p.cfg, id, p.sessionStage(nil), "interrupted.jsonl", time.Now().Add(time.Second))
				d.windows.list = nil
			}
			require.NoError(t, d.RetryTicket(id))
			d.runTicket(context.Background(), id)
			got := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusHumanReview, got.Status)
			require.Len(t, got.History, 2)
			require.Equal(t, paused.History[0], got.History[0])
			require.Equal(t, got.History[0].NodeVisitID, got.History[1].NodeVisitID)
			require.NotEqual(t, got.History[0].InvocationID, got.History[1].InvocationID)
			require.Len(t, got.GraphState.Transitions, 1)
			if mode != "check" {
				require.NotContains(t, launches[0].Args, "--session")
				require.Contains(t, launches[1].Args, "--session")
				for _, launch := range launches {
					text := renderedPrompt(launch)
					require.Contains(t, text, "ask one concrete question")
					require.Contains(t, text, "within the stage deadline")
					require.Contains(t, text, "If no live reply is possible or the obstacle remains, report blocked")
					require.Equal(t, exitCode, strings.Contains(text, "normal runner exit with status 0 can complete this node"))
					require.Equal(t, !exitCode, strings.Contains(text, "Publish an invocation-bound version 2 result"))
				}
			}
		})
	}
}

func TestGraphResultInstructions(t *testing.T) {
	for _, verdicts := range [][]string{nil, {"needs changes", "approve"}, {"修正", "quote\"and\\slash"}} {
		text := graphResultInstructions(session.Invocation{Version: session.GraphResultVersion, Verdicts: verdicts})
		require.NotContains(t, text, stageFailureInstructions)
		if len(verdicts) == 0 {
			require.NotContains(t, text, "declared verdict")
			continue
		}
		encoded, err := json.Marshal(verdicts)
		require.NoError(t, err)
		require.Contains(t, text, "one declared verdict: "+string(encoded)+".")
	}
	for _, tc := range []struct {
		binary       string
		promptTarget int
	}{{"true", 0}, {"claude", 1}, {"pi", 2}} {
		t.Run(tc.binary, func(t *testing.T) {
			agent := config.Agent{Binary: tc.binary}
			inv := session.Invocation{Version: session.GraphResultVersion}
			prompt, brief, system := graphAgentPrompts(agent, "Prompt", "Brief", inv, true)
			require.NotContains(t, prompt+brief+system, "Optional review evidence")
			for _, part := range []string{prompt, brief, system} {
				require.NotContains(t, part, "## Delivery outputs")
			}

			inv.AllowOutputs = true
			prompt, brief, system = graphAgentPrompts(agent, "Prompt", "Brief", inv, false)
			require.Contains(t, prompt+brief+system, "## Delivery outputs")
			require.NotContains(t, prompt+brief+system, "Optional review evidence")
			prompt, brief, system = graphAgentPrompts(agent, "Prompt", "Brief", inv, true)
			for i, part := range []string{prompt, brief, system} {
				if i != tc.promptTarget {
					require.NotContains(t, part, "## Delivery outputs")
					continue
				}
				for _, field := range []string{"commit", "pull_request", "ci", "artifacts", "documents", "issues", "pushes", "previews", "deployments", "releases"} {
					require.Contains(t, part, "outputs."+field)
				}
				require.Contains(t, part, "kind: review")
				require.Contains(t, part, "only local .md or .markdown document")
				require.Contains(t, part, "media_type: image/png")
				require.Contains(t, part, "Anyone with board access")
				require.Contains(t, part, "64 KiB of UTF-8 Markdown, four PNGs of up to 16,777,216 pixels each, 8 MiB total")
				require.Contains(t, part, "Do not create a review report unless the task calls for one")
				require.Contains(t, part, "Reuse verified results without repeating those writes")
				require.Contains(t, part, "cannot publish anything or release a workflow wait")
			}
		})
	}
}

func TestWorkflowAdmission(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stage      string
		annotation bool
		supervisor bool
		status     ticket.Status
	}{
		{name: "terminal entry", status: ticket.StatusHumanReview},
		{name: "annotation refused", annotation: true, status: ticket.StatusPaused},
		{name: "epic supervisor refused", supervisor: true, status: ticket.StatusPaused},
		{name: "legacy stage refused", stage: "step1", status: ticket.StatusPaused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			graph := &config.WorkflowGraph{Version: 2, Entry: "end", Nodes: []config.WorkflowNode{{ID: "end", Type: "end", Status: "human_review"}}}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			h.cfg = loadWorkflowTestConfig(t, h.cfg)
			calls := make(chan struct{}, 1)
			d := h.newDaemon(h.cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
				calls <- struct{}{}
				return process.Result{}, nil
			}))
			body := h.taskMD("tst-entry", "todo", "graph")
			if tc.annotation {
				body = strings.Replace(body, "status: todo", "status: todo\nannotation_return_status: open", 1)
			}
			if tc.supervisor {
				body = strings.Replace(body, "status: todo", "status: todo\nkind: epic\nepic_execution: agent", 1)
			}
			if tc.stage != "" {
				body = strings.Replace(body, "status: todo", "status: todo\nstage: "+tc.stage, 1)
			}
			h.writeTicket("tst-entry.md", body)
			ctx, cancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			t.Cleanup(func() { cancel(); require.NoError(t, <-errCh) })
			got := h.waitForStatus("tst-entry.md", tc.status, 10*time.Second)
			require.Empty(t, got.History)
			require.Empty(t, got.StartedAt)
			require.Empty(t, got.InvocationID)
			if tc.annotation || tc.supervisor {
				require.Contains(t, got.LastError, "graph workflows do not support annotation runs or epic supervisors")
			}
			if tc.stage != "" {
				require.Contains(t, got.LastError, `must start at its entry "end"; saved stage is "step1"; use workflow-restart`)
			}
			select {
			case <-calls:
				t.Fatal("non-executable admission launched a runner")
			default:
			}
			d.mu.Lock()
			require.Empty(t, d.running)
			require.Empty(t, d.runningBranches)
			d.mu.Unlock()
		})
	}
}
