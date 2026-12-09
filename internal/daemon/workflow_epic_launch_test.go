package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestWorkflowExitCodeEpicLaunchScope(t *testing.T) {
	for _, tc := range []struct {
		name, reason            string
		inHook, atGate, journal bool
	}{
		{name: "activates during stage_start", inHook: true, reason: errEpicExitCodeCompletion.Error()},
		{name: "activates after launch intent", journal: true, atGate: true, reason: errEpicExitCodeCompletion.Error()},
		{name: "activates after gate release", journal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEpicAgentHarness(t)
			h.cfg.AutoPickUp = new(false)
			const epicID, childID = "epc-launch", "tst-launch-child"
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
				Version: 2, Entry: "work",
				Nodes: []config.WorkflowNode{
					{ID: "work", Type: "agent", Stage: "step1", Agent: "agent1", Completion: config.WorkflowCompletionExitCode},
					{ID: "end", Type: "end", Status: "human_review"}, {ID: "failed", Type: "end", Status: "paused"},
				},
				Edges: []config.WorkflowEdge{
					{From: config.WorkflowPort{Node: "work", Port: "complete"}, To: "end"},
					{From: config.WorkflowPort{Node: "work", Port: "failed"}, To: "failed"},
				},
			}}
			start, unblock, end := filepath.Join(h.logsDir, "hook-start"), filepath.Join(h.logsDir, "unblock"), filepath.Join(h.logsDir, "hook-end")
			if tc.inHook {
				h.cfg.Hooks = config.Hooks{
					config.HookStageStart: {{Run: fmt.Sprintf(`: > %s; until [ -f %s ]; do sleep 0.02; done`, shellQuote(start), shellQuote(unblock)), OnFailure: "pause"}},
					config.HookStageEnd:   {{Run: ": > " + shellQuote(end), OnFailure: "pause"}},
				}
			}
			h.writeTicket(epicID+".md", h.epicMD(epicID, "open", childID))
			child := strings.Replace(h.epicChildMD(childID, "todo", epicID, "2026-01-02T00:00:00Z"), "pipeline: one-stage", "pipeline: graph", 1)
			h.writeTicket(childID+".md", child)
			var d *Daemon
			launches := 0
			d = h.newDaemon(loadWorkflowTestConfig(t, h.cfg), WithRunner(func(ctx context.Context, p RunnerParams) (process.Result, error) {
				if tc.journal {
					require.NoError(t, p.OnWindowCreated(conditionTestWindow))
					require.NoError(t, p.BeforeRelease())
					if tc.atGate {
						require.NoError(t, d.runTicketRequest(ctx, epicID))
					}
					if err := p.withLaunchScope(func() error {
						lock, err := os.Open(filepath.Join(h.tasksDir, ".kontora", "mutation.lock"))
						require.NoError(t, err)
						defer lock.Close()
						require.ErrorIs(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), syscall.EWOULDBLOCK)
						return nil
					}); err != nil {
						return process.Result{ExitCode: -1, Termination: process.TerminationWindowGone}, err
					}
					p.OnReady()
				}
				launches++
				if tc.journal && !tc.atGate {
					require.NoError(t, d.runTicketRequest(ctx, epicID), "release must not hold activation until agent exit")
				}
				now := time.Now()
				return process.Result{StartedAt: now, ExitedAt: now, NormalExit: true, Termination: process.TerminationWindowGone}, nil
			}))
			d.journalRunner = tc.journal
			require.NoError(t, d.initialScan(h.tasksDir))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if tc.inHook {
				done := make(chan struct{})
				go func() { defer close(done); d.runTicket(ctx, childID) }()
				defer func() { cancel(); <-done }()
				require.Eventually(t, func() bool { _, err := os.Stat(start); return err == nil }, 5*time.Second, 10*time.Millisecond)
				require.NotEmpty(t, h.readTask(childID+".md").InvocationID, "stage_start follows binding")
				require.NoError(t, d.runTicketRequest(ctx, epicID))
				require.NoError(t, os.WriteFile(unblock, nil, 0o600))
				<-done
				require.FileExists(t, end, "stage_end still pairs with a completed stage_start")
			} else {
				d.runTicket(ctx, childID)
			}
			got := h.readTask(childID + ".md")
			require.Len(t, got.History, 1)
			require.Empty(t, got.InvocationID)
			require.NoFileExists(t, executionPath(d.config(), childID))
			if tc.journal {
				j, err := d.ticketLaunchJournal()
				require.NoError(t, err)
				r, err := j.Load(childID)
				require.NoError(t, err)
				require.Equal(t, launchjournal.Stopped, r.State)
			}
			require.True(t, h.readTask(epicID+".md").IsAgentEpic())
			if tc.reason != "" {
				require.Zero(t, launches)
				require.Equal(t, ticket.StatusPaused, got.Status)
				require.Equal(t, "work", got.Stage)
				require.Empty(t, got.GraphState.Transitions)
				require.Contains(t, got.LastError, tc.reason)
				require.Equal(t, ticket.RunOutcomeFailed, got.History[0].RunOutcome)
			} else {
				require.Equal(t, 1, launches)
				require.Equal(t, ticket.StatusHumanReview, got.Status)
				require.Equal(t, "end", got.Stage)
			}
		})
	}
}
