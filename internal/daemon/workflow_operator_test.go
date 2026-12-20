package daemon

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/tmux"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestWorkflowOperatorRestartIntegration(t *testing.T) {
	h := newHarness(t)
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: workflowTestGraph()}
	h.cfg.Agents["agent1"] = config.Agent{Binary: "claude"}
	h.cfg.Agents["agent2"] = config.Agent{Binary: "claude"}
	h.cfg = loadWorkflowTestConfig(t, h.cfg)
	var approve atomic.Bool
	var spawns summarySpawns
	var mu sync.Mutex
	logs := make(map[string]bool)
	d := h.newDaemon(h.cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		mu.Lock()
		require.False(t, logs[p.LogFile], "restart must not overwrite an earlier execution log")
		logs[p.LogFile] = true
		mu.Unlock()
		inv, err := session.InvocationFromEnv(func(key string) string { return p.Env[key] })
		require.NoError(t, err)
		verdict := ""
		if inv.Stage == "review" {
			verdict = "changes"
			if approve.Load() {
				verdict = "approve"
			}
		}
		_, err = session.PublishResult(inv.ResultPath, session.Result{Outcome: "complete", Summary: "fake node finished", Verdict: verdict}, 2)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(p.LogFile, []byte(inv.ID), 0o600))
		now := time.Now()
		return process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}, nil
	}), WithFinalSummarySpawner(spawns.spawner("workflow summary")))
	h.writeTicket("tst-restart.md", h.taskMD("tst-restart", "todo", "graph"))
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	defer func() { cancel(); require.NoError(t, <-errCh) }()
	before := h.waitForStatus("tst-restart.md", ticket.StatusPaused, 15*time.Second)
	waitForAgentsDone(t, d, 5*time.Second)
	require.Len(t, before.History, 8)
	require.Equal(t, 3, before.GraphState.LoopCounts["revise"])
	for _, action := range []func() error{
		func() error { return d.RetryTicket(before.ID) },
		func() error { return d.MoveTicket(before.ID, "todo") },
		func() error { return d.SkipStage(before.ID) },
	} {
		require.ErrorIs(t, action(), web.ErrInvalidState)
	}
	require.NoError(t, d.MoveTicket(before.ID, "open"))
	require.ErrorIs(t, d.RunTicket(before.ID), web.ErrInvalidState)
	require.NoError(t, d.SetStage(before.ID, "review"))
	selected := h.readTask("tst-restart.md")
	require.Equal(t, []ticket.GraphOverride{{Kind: "set-stage", From: "stop", To: "review", Revision: selected.GraphState.Revision}}, selected.GraphState.Overrides)
	approve.Store(true)
	require.NoError(t, d.WorkflowRestart(before.ID))
	after := h.waitForStatus("tst-restart.md", ticket.StatusHumanReview, 10*time.Second)
	h.waitForFinalSummary("tst-restart.md", "workflow summary", 5*time.Second)
	require.Len(t, spawns.all(), 1)
	waitForAgentsDone(t, d, 5*time.Second)
	require.Len(t, after.History, 10)
	assert.Equal(t, before.History, after.History[:8])
	assert.NotEqual(t, before.GraphState.ExecutionID, after.GraphState.ExecutionID)
	assert.Empty(t, after.GraphState.LoopCounts)
	require.Len(t, after.GraphState.PreviousExecutions, 1)
	assert.Equal(t, before.GraphState.Transitions, after.GraphState.PreviousExecutions[0].Transitions)
	assert.Equal(t, selected.GraphState.Overrides, after.GraphState.PreviousExecutions[0].Overrides)
	mu.Lock()
	defer mu.Unlock()
	assert.Len(t, logs, 10)
	for path := range logs {
		require.FileExists(t, path)
	}
}

func TestWorkflowDaemonRestartResumesVisit(t *testing.T) {
	for _, tc := range []struct {
		name, kind, resumeFlag               string
		resume, fallback, noPickup, finished bool
	}{
		{name: "Claude", kind: agentKindClaude, resumeFlag: "--resume", resume: true},
		{name: "Pi", kind: agentKindPi, resumeFlag: "--session", resume: true},
		{name: "resume disabled", kind: agentKindClaude, resumeFlag: "--resume"},
		{name: "resume refused", kind: agentKindClaude, resumeFlag: "--resume", resume: true, fallback: true},
		{name: "check"},
		{name: "check with auto-pickup disabled", noPickup: true},
		{name: "clean check exit races shutdown", finished: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := h.defaultConfig(agentKindClaude, "true")
			claudeDir := t.TempDir()
			cfg.Environment = map[string]string{"CLAUDE_CONFIG_DIR": claudeDir}
			if tc.kind == agentKindPi {
				cfg.SystemPrompt = t.TempDir() + "/system prompt.md"
				require.NoError(t, os.WriteFile(cfg.SystemPrompt, []byte("Keep the configured stage instructions."), 0o600))
			}
			graph := workflowAdmissionGraph()
			if tc.kind == "" {
				graph.Nodes[0] = config.WorkflowNode{ID: "work", Type: "check", Command: "exit 0", Timeout: config.Duration{Duration: time.Minute}}
				graph.Edges[0].From.Port, graph.Edges[1].From.Port = "pass", "fail"
			} else {
				agent := cfg.Agents["agent1"]
				agent.Binary, agent.Resume = tc.kind, new(tc.resume)
				cfg.Agents["agent1"] = agent
			}
			cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			cfg = loadWorkflowTestConfig(t, cfg)
			file := resumeTicketID + ".md"
			started := make(chan RunnerParams, 1)
			window := tmux.WindowIdentity{SocketPath: "/tmp/workflow-restart-test", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
			first := h.newDaemon(cfg, WithRunner(func(ctx context.Context, p RunnerParams) (process.Result, error) {
				require.NoError(t, p.OnWindowCreated(window))
				require.NoError(t, p.BeforeRelease())
				p.OnReady()
				now := time.Now()
				started <- p
				<-ctx.Done()
				result := process.Result{StartedAt: now, ExitedAt: time.Now(), Termination: process.TerminationWindowGone}
				if !tc.finished {
					result.ExitCode, result.Interruption = -1, ctx.Err()
				}
				return result, nil
			}))
			first.journalRunner = true
			path := h.writeTicket(file, h.taskMD(resumeTicketID, "todo", "graph"))
			first.installTicketLocked(resumeTicketID, newTicketState(h.readTask(file), path))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stopped := make(chan struct{})
			go func() { defer close(stopped); first.runTicket(ctx, resumeTicketID) }()
			var launch RunnerParams
			select {
			case launch = <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("first visit did not start")
			}
			before := h.readTask(file)
			var sessionArg string
			switch tc.kind {
			case agentKindClaude:
				sessionArg = launch.SessionID
				plantClaudeSession(t, claudeDir, sessionArg)
			case agentKindPi:
				p := spawnAgentParams{stageName: before.Stage, graphState: before.GraphState}
				sessionArg = plantPiSession(t, cfg, resumeTicketID, p.sessionStage(nil), "interrupted.jsonl", time.Now())
			}
			cancel()
			<-stopped

			cfg.AutoPickUp = new(!tc.noPickup)
			var launches []RunnerParams
			second := h.newDaemon(cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				launches = append(launches, p)
				require.NoError(t, p.OnWindowCreated(window))
				require.NoError(t, p.BeforeRelease())
				p.OnReady()
				now := time.Now()
				result := process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationWindowGone}
				if tc.fallback && len(launches) == 1 {
					return result, errors.New("session refused")
				}
				if tc.kind == "" {
					return result, nil
				}
				return result, publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "continued"})
			}))
			second.journalRunner = true
			require.NoError(t, second.initialScan(h.tasksDir))
			queued := h.readTask(file)
			if tc.finished {
				require.Equal(t, ticket.StatusPaused, queued.Status)
				require.Empty(t, second.queuedIDs())
				return
			}
			require.Equal(t, ticket.StatusTodo, queued.Status)
			require.Empty(t, queued.InvocationID)
			require.Equal(t, before.GraphState, queued.GraphState)
			if tc.noPickup {
				require.Empty(t, second.queuedIDs())
				return
			}
			require.Equal(t, []string{resumeTicketID}, second.queuedIDs())
			second.runTicket(t.Context(), resumeTicketID)
			require.NotEmpty(t, launches)
			resumed := launches[0]
			if tc.fallback {
				require.Len(t, launches, 2)
				assert.NotContains(t, launches[1].Args, tc.resumeFlag)
				assert.NotEqual(t, launches[0].Env[session.InvocationIDEnvVar], launches[1].Env[session.InvocationIDEnvVar])
				assert.NotEqual(t, launches[0].LogFile, launches[1].LogFile)
			} else {
				require.Len(t, launches, 1)
			}
			after := h.readTask(file)
			require.Equal(t, "next", after.Stage)
			require.Equal(t, 1, after.GraphState.LoopCounts["budget"])
			assert.Equal(t, before.GraphState.ExecutionID, after.GraphState.ExecutionID)
			assert.Equal(t, launch.Dir, resumed.Dir)
			assert.NotEqual(t, launch.LogFile, resumed.LogFile)
			assert.NotEqual(t, launch.Env[session.InvocationIDEnvVar], resumed.Env[session.InvocationIDEnvVar])
			assert.Equal(t, before.GraphState.VisitID, after.History[len(after.History)-1].NodeVisitID)
			if tc.resume {
				i := slices.Index(resumed.Args, tc.resumeFlag)
				require.GreaterOrEqual(t, i, 0, "%v", resumed.Args)
				assert.Equal(t, sessionArg, resumed.Args[i+1])
				assert.Contains(t, renderedPrompt(resumed), "was interrupted when the daemon restarted")
				assert.Contains(t, renderedPrompt(resumed), "Publish an invocation-bound version 2 result")
			} else if tc.resumeFlag != "" {
				assert.NotContains(t, resumed.Args, tc.resumeFlag)
			}
			if tc.kind != "" {
				for _, call := range append([]RunnerParams{launch}, launches...) {
					i := slices.Index(call.Args, "--append-system-prompt")
					require.GreaterOrEqual(t, i, 0)
					brief := call.Args[i+1]
					if tc.kind == agentKindPi {
						require.Equal(t, cfg.SystemPrompt, brief)
						next := slices.Index(call.Args[i+2:], "--append-system-prompt")
						require.GreaterOrEqual(t, next, 0)
						brief = call.Args[i+3+next]
					}
					assert.Contains(t, brief, "check which delivery actions already succeeded")
					assert.Contains(t, brief, "Reuse verified results without repeating those writes")
					assert.Contains(t, brief, "Reporting grants no permission")
					assert.NotContains(t, renderedPrompt(call), "## Delivery outputs")
				}
			}
		})
	}
}

func TestWorkflowDaemonRestartAfterUncertainStop(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		noWindow, delayedProof, operator, check bool
		timeout, noInterruption, movedOpen      bool
	}{
		{name: "window recorded"},
		{name: "no window recorded", noWindow: true},
		{name: "startup cannot inspect window", delayedProof: true},
		{name: "operator pause races shutdown", operator: true},
		{name: "move to open before confirmed shutdown", movedOpen: true},
		{name: "check node", check: true},
		{name: "stage deadline fires before shutdown", timeout: true},
		{name: "runner reports no interruption", noInterruption: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := h.defaultConfig(agentKindClaude, "true")
			claudeDir := t.TempDir()
			cfg.Environment = map[string]string{"CLAUDE_CONFIG_DIR": claudeDir}
			graph := workflowAdmissionGraph()
			if tc.check {
				graph.Nodes[0] = config.WorkflowNode{ID: "work", Type: "check", Command: "exit 0", Timeout: config.Duration{Duration: time.Minute}}
				graph.Edges[0].From.Port, graph.Edges[1].From.Port = "pass", "fail"
			}
			cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			cfg = loadWorkflowTestConfig(t, cfg)
			file := resumeTicketID + ".md"
			window := tmux.WindowIdentity{SocketPath: "/tmp/workflow-restart-test", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
			started := make(chan RunnerParams, 1)
			release := make(chan struct{})
			first := h.newDaemon(cfg, WithRunner(func(ctx context.Context, p RunnerParams) (process.Result, error) {
				if !tc.noWindow {
					require.NoError(t, p.OnWindowCreated(window))
					require.NoError(t, p.BeforeRelease())
					p.OnReady()
				}
				now := time.Now()
				stageCtx := ctx
				if tc.timeout {
					var cancel context.CancelFunc
					stageCtx, cancel = context.WithTimeout(ctx, 0)
					defer cancel()
				}
				started <- p
				<-stageCtx.Done()
				<-release
				result := process.Result{StartedAt: now, ExitedAt: time.Now(), ExitCode: -1}
				if tc.movedOpen {
					result.Termination = process.TerminationWindowGone
					result.Interruption = ctx.Err()
					return result, ctx.Err()
				}
				if tc.timeout {
					return result, errors.Join(process.ErrTerminationUncertain, stageCtx.Err(), ctx.Err())
				}
				if !tc.noInterruption {
					result.Interruption = ctx.Err()
				}
				return result, process.ErrTerminationUncertain
			}))
			first.journalRunner = true
			path := h.writeTicket(file, h.taskMD(resumeTicketID, "todo", "graph"))
			first.installTicketLocked(resumeTicketID, newTicketState(h.readTask(file), path))
			ctx, cancel := context.WithCancel(t.Context())
			stop := sync.OnceFunc(func() { cancel(); close(release) })
			defer stop()
			stopped := make(chan struct{})
			go func() { defer close(stopped); first.runTicket(ctx, resumeTicketID) }()
			var launch RunnerParams
			select {
			case launch = <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("first visit did not start")
			}
			before := h.readTask(file)
			require.NotEmpty(t, before.InvocationID)
			if !tc.check && !tc.noWindow {
				plantClaudeSession(t, claudeDir, launch.SessionID)
			}
			if tc.operator {
				require.NoError(t, first.PauseTicket(resumeTicketID))
			}
			if tc.movedOpen {
				require.NoError(t, first.MoveTicket(resumeTicketID, "open"))
				require.NoError(t, publishWorkflowWaitTestResult(launch, session.Result{Outcome: "blocked", Summary: "stale report", NextStep: "inspect"}))
			}
			stop()
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("first visit did not stop")
			}

			interrupted := h.readTask(file)
			require.Equal(t, before.InvocationID, interrupted.InvocationID)
			rec, err := loadExecution(cfg, resumeTicketID)
			require.NoError(t, err)
			switch {
			case tc.noWindow || tc.check || tc.timeout || tc.noInterruption:
				require.Equal(t, ticket.StatusPaused, interrupted.Status)
				require.Equal(t, "cannot confirm the previous workflow run stopped", interrupted.LastError)
				require.Equal(t, "recovery_required", rec.Phase)
			case tc.operator:
				require.Equal(t, ticket.StatusPaused, interrupted.Status)
			case tc.movedOpen:
				require.Equal(t, ticket.StatusOpen, interrupted.Status)
				require.Equal(t, "running", rec.Phase)
			default:
				require.Equal(t, ticket.StatusInProgress, interrupted.Status)
				require.Equal(t, "running", rec.Phase)
				require.NotNil(t, rec.PendingHistory)
			}

			var launches []RunnerParams
			second := h.newDaemon(cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				launches = append(launches, p)
				require.NoError(t, p.OnWindowCreated(window))
				require.NoError(t, p.BeforeRelease())
				p.OnReady()
				now := time.Now()
				return process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationWindowGone},
					publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "continued"})
			}))
			second.journalRunner = true
			absent := func(id tmux.WindowIdentity) (bool, error) {
				require.Equal(t, window, id)
				return false, nil
			}
			second.windows.inspectIdentity = absent
			if tc.delayedProof {
				second.windows.inspectIdentity = func(id tmux.WindowIdentity) (bool, error) {
					require.Equal(t, window, id)
					return false, process.ErrTerminationUncertain
				}
			}
			require.NoError(t, second.reconcileTicketLaunchesContext(t.Context(), true))
			require.NoError(t, second.initialScan(h.tasksDir))
			if interrupted.Status == ticket.StatusPaused {
				require.Equal(t, ticket.StatusPaused, h.readTask(file).Status)
				require.Empty(t, second.queuedIDs())
				return
			}
			if tc.delayedProof {
				require.Equal(t, ticket.StatusInProgress, h.readTask(file).Status)
				require.Equal(t, 1, second.sem.used)
				require.Empty(t, second.queuedIDs())
				require.NoError(t, second.reconcileTicketLaunchesWithInspection(t.Context(), false, absent))
			}
			j, err := second.ticketLaunchJournal()
			require.NoError(t, err)
			stoppedLaunch, err := j.Load(resumeTicketID)
			require.NoError(t, err)
			require.Equal(t, launchjournal.Stopped, stoppedLaunch.State)
			queued := h.readTask(file)
			if tc.movedOpen {
				require.Equal(t, ticket.StatusOpen, queued.Status)
				require.Equal(t, before.InvocationID, queued.InvocationID)
				require.Equal(t, before.GraphState, queued.GraphState)
				require.Contains(t, queued.LastError, `moved to open while node "work" ran`)
				require.Empty(t, queued.History)
				require.Empty(t, second.queuedIDs())
				rec, err := loadExecution(cfg, resumeTicketID)
				require.NoError(t, err)
				require.Equal(t, "recovery_required", rec.Phase)
				require.NoError(t, second.RunTicket(resumeTicketID))
				require.Empty(t, h.readTask(file).InvocationID)
				second.runTicket(t.Context(), resumeTicketID)
				require.Len(t, launches, 1)
				continued := h.readTask(file)
				require.NotEmpty(t, continued.History)
				assert.NotEqual(t, before.InvocationID, continued.History[len(continued.History)-1].InvocationID)
				return
			}
			require.Equal(t, ticket.StatusTodo, queued.Status)
			require.Empty(t, queued.InvocationID)
			require.Equal(t, []string{resumeTicketID}, second.queuedIDs())
			require.Zero(t, second.sem.used)
			require.Len(t, queued.History, 1)
			assert.Equal(t, before.InvocationID, queued.History[0].InvocationID)
			assert.Equal(t, ticket.RunOutcomeFailed, queued.History[0].RunOutcome)
			assert.Equal(t, workflowRestartReason, queued.History[0].OutcomeReason)

			second.runTicket(t.Context(), resumeTicketID)
			require.Len(t, launches, 1)
			args := launches[0].Args
			i := slices.Index(args, "--resume")
			require.GreaterOrEqual(t, i, 0, "%v", args)
			require.Less(t, i+1, len(args), "%v", args)
			assert.Equal(t, launch.SessionID, args[i+1])
		})
	}
}

func TestWorkflowInterruptedCheckRecoveryIntegration(t *testing.T) {
	h := newHarness(t)
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
		Version: 2, Entry: "test", Nodes: []config.WorkflowNode{
			{ID: "test", Type: "check", Command: "exit 0", Timeout: config.Duration{Duration: time.Minute}},
			{ID: "accept", Type: "end", Status: "human_review"},
			{ID: "stop", Type: "end", Status: "paused"},
		}, Edges: []config.WorkflowEdge{
			{From: config.WorkflowPort{Node: "test", Port: "pass"}, To: "accept"},
			{From: config.WorkflowPort{Node: "test", Port: "fail"}, To: "stop"},
		},
	}}
	h.cfg = loadWorkflowTestConfig(t, h.cfg)
	calls := 0
	d := h.newDaemon(h.cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		calls++
		require.Equal(t, "/bin/sh", p.Binary)
		now := time.Now()
		result := process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}
		if calls == 1 {
			result.Interruption = context.Canceled
		}
		return result, nil
	}))
	path := h.writeTicket("tst-recover.md", h.taskMD("tst-recover", "todo", "graph"))
	d.installTicketLocked("tst-recover", newTicketState(h.readTask("tst-recover.md"), path))
	d.runTicket(context.Background(), "tst-recover")
	before := h.readTask("tst-recover.md")
	require.Equal(t, ticket.StatusPaused, before.Status)
	require.NotEmpty(t, before.InvocationID)
	require.Empty(t, before.GraphState.Transitions)
	require.NoError(t, d.RetryTicket(before.ID))
	d.runTicket(context.Background(), before.ID)
	after := h.readTask("tst-recover.md")
	require.Equal(t, ticket.StatusHumanReview, after.Status)
	require.Len(t, after.History, 2)
	assert.Equal(t, before.GraphState.ExecutionID, after.GraphState.ExecutionID)
	assert.Equal(t, before.GraphState.VisitID, after.History[1].NodeVisitID)
	assert.NotEqual(t, after.History[0].InvocationID, after.History[1].InvocationID)
	assert.Equal(t, "pass", after.GraphState.Transitions[0].Port)
	assert.Equal(t, 2, calls)
}

// fixReviewGraph allows one fix pass between reviews.
func fixReviewGraph() *config.WorkflowGraph {
	return &config.WorkflowGraph{Version: 2, Entry: "implement", Nodes: []config.WorkflowNode{
		{ID: "implement", Type: "agent", Stage: "step1", Agent: "agent1"},
		{ID: "review", Type: "agent", Stage: "review", Agent: "agent2", Verdicts: []string{"approve", "changes"}},
		{ID: "approved", Type: "condition", When: &config.WorkflowCondition{Field: "verdict", Equals: "approve"}},
		{ID: "fix-budget", Type: "loop", Max: 1},
		{ID: "fix-review", Type: "agent", Stage: "step1", Agent: "agent1"},
		{ID: "accept", Type: "end", Status: "human_review"},
		{ID: "stop", Type: "end", Status: "paused"},
	}, Edges: []config.WorkflowEdge{
		{From: config.WorkflowPort{Node: "implement", Port: "complete"}, To: "review"},
		{From: config.WorkflowPort{Node: "implement", Port: "failed"}, To: "stop"},
		{From: config.WorkflowPort{Node: "review", Port: "complete"}, To: "approved"},
		{From: config.WorkflowPort{Node: "review", Port: "failed"}, To: "stop"},
		{From: config.WorkflowPort{Node: "approved", Port: "true"}, To: "accept"},
		{From: config.WorkflowPort{Node: "approved", Port: "false"}, To: "fix-budget"},
		{From: config.WorkflowPort{Node: "fix-budget", Port: "repeat"}, To: "fix-review"},
		{From: config.WorkflowPort{Node: "fix-budget", Port: "exhausted"}, To: "stop"},
		{From: config.WorkflowPort{Node: "fix-review", Port: "complete"}, To: "review"},
		{From: config.WorkflowPort{Node: "fix-review", Port: "failed"}, To: "stop"},
	}}
}

func TestWorkflowRestartFromIntegration(t *testing.T) {
	h := newHarness(t)
	h.cfg.Stages["review"] = h.cfg.Stages["step1"]
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: fixReviewGraph()}
	h.cfg.Agents["agent1"] = config.Agent{Binary: "claude"}
	h.cfg.Agents["agent2"] = config.Agent{Binary: "claude"}
	h.cfg = loadWorkflowTestConfig(t, h.cfg)
	var approve atomic.Bool
	var mu sync.Mutex
	var worktree string
	d := h.newDaemon(h.cfg, WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		inv, err := session.InvocationFromEnv(func(key string) string { return p.Env[key] })
		require.NoError(t, err)
		verdict := ""
		if inv.Stage == "review" {
			verdict = "changes"
			if approve.Load() {
				verdict = "approve"
			}
		}
		mu.Lock()
		worktree = p.Dir
		mu.Unlock()
		_, err = session.PublishResult(inv.ResultPath, session.Result{Outcome: "complete", Summary: "fake node finished", Verdict: verdict}, 2)
		require.NoError(t, err)
		now := time.Now()
		return process.Result{StartedAt: now, ExitedAt: now, Termination: process.TerminationProcessGroupGone}, nil
	}), WithFinalSummarySpawner((&summarySpawns{}).spawner("workflow summary")))
	h.writeTicket("tst-from.md", h.taskMD("tst-from", "todo", "graph"))
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	defer func() { cancel(); require.NoError(t, <-errCh) }()
	before := h.waitForStatus("tst-from.md", ticket.StatusPaused, 15*time.Second)
	waitForAgentsDone(t, d, 5*time.Second)
	require.Equal(t, "stop", before.Stage)
	require.Len(t, before.History, 4)
	mu.Lock()
	dirty := worktree + "/uncommitted.txt"
	mu.Unlock()
	require.NoError(t, os.WriteFile(dirty, []byte("keep"), 0o600))

	preview, err := d.WorkflowRestartPreview(before.ID, "fix-review")
	require.NoError(t, err)
	assert.Equal(t, "fix-review", preview.First)
	assert.Equal(t, []web.WorkflowRestartExit{{Port: "complete", To: "review"}, {Port: "failed", To: "stop"}}, preview.Exits)
	assert.Equal(t, before, h.readTask("tst-from.md"), "preview writes nothing")

	approve.Store(true)
	info, err := d.WorkflowRestartFrom(before.ID, web.WorkflowRestartFromRequest{Node: "fix-review", PreviewToken: preview.PreviewToken})
	require.NoError(t, err)
	require.NotNil(t, info.GraphExecution)
	assert.Equal(t, "fix-review", info.GraphExecution.CurrentNode, "the response is the committed cursor")
	assert.Equal(t, "fix-review", info.GraphExecution.StartNode)
	_, err = d.WorkflowRestartFrom(before.ID, web.WorkflowRestartFromRequest{Node: "fix-review", PreviewToken: preview.PreviewToken})
	require.ErrorIs(t, err, web.ErrInvalidState, "a repeated submission must not start another execution")

	after := h.waitForStatus("tst-from.md", ticket.StatusHumanReview, 10*time.Second)
	waitForAgentsDone(t, d, 5*time.Second)
	require.Len(t, after.History, 6)
	assert.Equal(t, before.History, after.History[:4])
	assert.Equal(t, "fix-review", after.History[4].Stage, "the first new visit is the selected node")
	assert.Equal(t, after.GraphState.ExecutionID+".1", after.History[4].NodeVisitID)
	assert.Equal(t, "review", after.History[5].Stage)
	assert.Equal(t, "fix-review", after.GraphState.StartNode)
	assert.Equal(t, "accept", after.Stage)
	require.Len(t, after.GraphState.PreviousExecutions, 1)
	assert.Equal(t, before.GraphState.Transitions, after.GraphState.PreviousExecutions[0].Transitions)
	assert.FileExists(t, dirty)
}
