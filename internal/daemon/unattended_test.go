package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestUnattendedGraphDecision(t *testing.T) {
	for _, mode := range []string{"result", "exit_code", "human"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Agents["agent1"] = config.Agent{Binary: "pi", Environment: map[string]string{unattendedEnv: "1"}}
			h.cfg.SystemPrompt = "Do not publish."
			work := config.WorkflowNode{ID: "work", Type: "agent", Agent: "agent1", Stage: "step1"}
			switch mode {
			case "exit_code":
				work.Completion = config.WorkflowCompletionExitCode
			case "result":
				work.Wake = &config.WorkflowWake{Max: 1}
			}
			graph := &config.WorkflowGraph{Version: 2, Entry: "work", Nodes: []config.WorkflowNode{
				work, {ID: "end", Type: "end", Status: "human_review"},
			}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "work", Port: "complete"}, To: "end"}}}
			if mode == "human" {
				graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "decision", Type: "wait", Mode: "human"})
				graph.Edges = append(graph.Edges,
					config.WorkflowEdge{From: config.WorkflowPort{Node: "work", Port: "blocked"}, To: "decision"},
					config.WorkflowEdge{From: config.WorkflowPort{Node: "decision", Port: "released"}, To: "end"})
			}
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: graph}
			const id, question = "tst-decision", "Which target must I verify?"
			var d *Daemon
			calls := 0
			d = h.newDaemon(loadWorkflowTestConfig(t, h.cfg), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				calls++
				require.Equal(t, "1", p.Env[unattendedEnv])
				require.Contains(t, p.Args, "Do not publish.")
				prompt := renderedPrompt(p)
				for _, text := range []string{"do step1", "## Workflow result", "## Handoff instructions", "Do not ask live questions", "all feasible checks", "Never assume approval", "ticket note", "publish a blocked result", "next_step", "including on retry"} {
					require.Contains(t, prompt, text)
				}
				for _, text := range []string{"Wait for the reply", "ask one concrete question", "## User clarifications"} {
					require.NotContains(t, prompt, text)
				}
				now := time.Now()
				result := process.Result{StartedAt: now, ExitedAt: now, NormalExit: true, Termination: process.TerminationProcessGroupGone}
				if calls == 1 {
					require.NoError(t, d.AddNote(id, web.AddNoteRequest{Text: question, Author: "agent1"}))
					return result, publishWorkflowWaitTestResult(p, session.Result{Outcome: "blocked", Summary: "Local tests passed.", NextStep: question})
				}
				require.Contains(t, h.readTask(id+".md").Body, "Verify staging.")
				return result, publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "Verified."})
			}), WithFinalSummarySpawner(func(context.Context, FinalSummaryParams) (string, error) { return "Verified.", nil }))
			path := h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
			d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
			d.runTicket(context.Background(), id)
			parked := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusPaused, parked.Status)
			require.Empty(t, parked.InvocationID)
			require.Len(t, parked.History, 1)
			require.Equal(t, ticket.RunOutcomeBlocked, parked.History[0].RunOutcome)
			require.Equal(t, question, parked.History[0].NextStep)
			require.Empty(t, d.liveRuns)
			require.Empty(t, d.waiting)
			require.NoError(t, d.AddNote(id, web.AddNoteRequest{Text: "Verify staging.", Author: "operator"}))
			require.Equal(t, ticket.StatusPaused, h.readTask(id+".md").Status)
			require.Equal(t, 1, calls)
			if mode == "human" {
				require.Equal(t, "decision", parked.Stage)
				require.NotNil(t, parked.GraphState.Wait)
				require.Error(t, d.RetryTicket(id))
				_, err := d.WorkflowRelease(id, eventHumanRequest(&resultFixture{tkt: parked}))
				require.NoError(t, err)
				require.Equal(t, ticket.StatusHumanReview, h.readTask(id+".md").Status)
				require.Equal(t, 1, calls)
				return
			}
			require.Contains(t, parked.LastError, question)
			require.Equal(t, "work", parked.Stage)
			require.Empty(t, parked.GraphState.Transitions)
			require.Nil(t, parked.GraphState.Wait)
			require.NoError(t, d.RetryTicket(id))
			d.runTicket(context.Background(), id)
			finished := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusHumanReview, finished.Status)
			require.Len(t, finished.History, 2)
			require.Equal(t, parked.GraphState.VisitID, finished.History[1].NodeVisitID)
			require.NotEqual(t, parked.History[0].InvocationID, finished.History[1].InvocationID)
			require.False(t, finished.History[1].Continuation)
		})
	}
}

func TestUnattendedAgentEnvironment(t *testing.T) {
	t.Setenv(unattendedEnv, "1")
	for _, tc := range []struct {
		name, global, agent string
		want                bool
	}{
		{name: "inherited environment is not config"},
		{name: "global", global: "1", want: true},
		{name: "agent wins", global: "0", agent: "1", want: true},
		{name: "agent opts out", global: "1", agent: "0"},
		{name: "agent clears", global: "1", agent: ""},
		{name: "only literal one", agent: "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Environment: map[string]string{}}
			if tc.global != "" {
				cfg.Environment[unattendedEnv] = tc.global
			}
			agent := config.Agent{Binary: "claude"}
			if tc.agent != "" || tc.name == "agent clears" {
				agent.Environment = map[string]string{unattendedEnv: tc.agent}
			}
			p := spawnAgentParams{ticketID: "test", agentCfg: agent}
			prompt := "Resume work." + buildOperationalAppendix(p.ticketID, "ticket", "work", true, "") + resultRecoveryPrompt(false, "epic")
			params := RunnerParams{Env: agentEnv(cfg, agent, "", "", "", p.ticketID), Args: []string{prompt}}
			configureTicketInteraction(&params, p, "epic")
			require.Contains(t, params.Env, unattendedEnv)
			require.Equal(t, tc.want, params.Env[unattendedEnv] == "1")
			if tc.want {
				require.Contains(t, renderedPrompt(params), "Resume work.")
				require.Contains(t, renderedPrompt(params), "publish a blocked result")
				require.NotContains(t, renderedPrompt(params), "Wait for the reply")
			} else {
				require.Equal(t, prompt, renderedPrompt(params))
			}
		})
	}
	params := RunnerParams{Args: []string{"-c", "do-something"}, Env: map[string]string{unattendedEnv: "1"}}
	configureTicketInteraction(&params, spawnAgentParams{}, "")
	require.Equal(t, []string{"-c", "do-something"}, params.Args, "a promptless stage must keep its command")
}

func TestUnattendedAutomation(t *testing.T) {
	h, d, def, _ := automationFixture(t)
	h.cfg.Environment = map[string]string{unattendedEnv: "1"}
	_, err := d.RunAutomation(def.ID, "unattended", nil)
	require.NoError(t, err)
	d.runner = func(_ context.Context, p RunnerParams) (process.Result, error) {
		prompt := renderedPrompt(p)
		require.Contains(t, prompt, "Do not ask live questions")
		require.Contains(t, prompt, "publish a blocked result")
		require.NotContains(t, prompt, "ticket note")
		require.NotContains(t, prompt, "Wait for the reply")
		return process.Result{Termination: process.TerminationProcessGroupGone}, nil
	}
	require.True(t, automationTakeJob(t, d).run(context.Background()))
}

func TestInteractiveQuestionDurations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wait.json")
	end := time.Now().UTC().Truncate(time.Millisecond)
	start := end.Add(-4 * time.Hour)
	require.NoError(t, os.WriteFile(path+".timing", []byte(`{"waiting_ms":1800000}`), 0o600))
	waiting, active := questionDurations(path, nil, start, end)
	require.Equal(t, 30*time.Minute, waiting)
	require.Equal(t, 210*time.Minute, active)
	open := &waitingState{Tool: "ask_user_question", Since: end.Add(-time.Hour), WaitingSince: end.Add(-3 * time.Hour), WaitedMS: 1800000}
	waiting, active = questionDurations(path, open, start, end)
	require.Equal(t, 210*time.Minute, waiting)
	require.Equal(t, 30*time.Minute, active)
	open.WaitedMS = 1<<63 - 1
	waiting, active = questionDurations(path, open, start, end)
	require.Equal(t, 4*time.Hour, waiting)
	require.Zero(t, active)
	h := newHarness(t)
	stop := h.newDaemon(h.cfg).watchAgentQuestion("tst-question", path)
	require.NoFileExists(t, path+".timing")
	require.NoError(t, os.WriteFile(path+".timing", []byte(`{`), 0o600))
	waiting, active = questionDurations(path, nil, start, end)
	require.Zero(t, waiting)
	require.Equal(t, 4*time.Hour, active)
	stop()
	require.NoFileExists(t, path+".timing")
}
