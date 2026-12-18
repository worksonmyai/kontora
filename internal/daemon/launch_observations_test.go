package daemon

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
)

// Keep the journal live but leave its dispatcher stopped, so an observation
// can be checked at the launch boundary without relying on callback timing.
func watchLaunchObservations(t *testing.T, d *Daemon) func() []event.Event {
	t.Helper()
	require.NoError(t, d.openPluginJournal(d.config().TicketsDir))
	routes := &pluginSubscriptions{byID: make(map[string]pluginSubscription)}
	for _, kind := range []event.Kind{event.WorktreeCreated, event.StageStarted, event.AutomationCompleted} {
		s := pluginSubscription{Subscription: "audit/" + string(kind), Identity: "audit-v1", name: "audit", kind: kind}
		routes.byID[s.Subscription] = s
		routes.durable = append(routes.durable, s)
	}
	d.pluginSubscriptions.Store(routes)
	return func() []event.Event {
		t.Helper()
		rows, err := d.pluginJournal.Snapshot()
		require.NoError(t, err)
		var events []event.Event
		for _, row := range rows {
			events = append(events, row.Event)
		}
		return events
	}
}

func TestPluginTicketLaunchObservations(t *testing.T) {
	for _, tc := range []struct {
		name, pipeline           string
		veto, refused, pluginRun bool
		stages                   []string
	}{
		{name: "checkout reused", pipeline: "two-stage", stages: []string{"step1", "step2"}},
		{name: "simple ticket", stages: []string{simpleStageName}},
		{name: "plugin queues pipeline", pluginRun: true, pipeline: "two-stage", stages: []string{"step1", "step2"}},
		{name: "start hook paused", pipeline: "one-stage", veto: true},
		{name: "runner refused", pipeline: "one-stage", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if tc.veto {
				h.cfg.Hooks = config.Hooks{config.HookStageStart: {{Run: "exit 1", OnFailure: config.HookOnFailurePause}}}
			}
			d := h.newDaemon(h.cfg)
			events := watchLaunchObservations(t, d)
			calls := 0
			d.runner = func(_ context.Context, p RunnerParams) (process.Result, error) {
				calls++
				require.Len(t, events(), calls, "only the new checkout and previous launches should be visible before ready")
				if tc.refused {
					return process.Result{Termination: process.TerminationNotStarted}, errors.New("launch refused")
				}
				p.OnReady()
				p.OnReady()
				require.Len(t, events(), calls+1, "publish once while the stage is running")
				return process.Result{StartedAt: time.Now(), ExitedAt: time.Now(), Termination: process.TerminationProcessGroupGone}, nil
			}
			const id = "tst-launch"
			ctx := withBotTriggerChain(t.Context(), automation.Run{AutomationID: "parent"})
			chain := []string{"parent"}
			if tc.pluginRun {
				seedPluginEventTicket(h, d, id, h.taskMD(id, "open", tc.pipeline))
				require.NoError(t, d.pluginHost("runner").RunTicket(ctx, id))
				chain = append(chain, "plugin:runner")
				ctx = t.Context()
			} else {
				seedPluginEventTicket(h, d, id, h.taskMD(id, "todo", tc.pipeline))
			}
			for range max(1, len(tc.stages)) {
				d.runTicket(ctx, id)
			}
			got := events()
			require.Len(t, got, 1+len(tc.stages))
			require.Equal(t, event.WorktreeCreated, got[0].Kind)
			require.NotEmpty(t, got[0].Worktree)
			require.NotEmpty(t, got[0].Branch)
			for i, e := range got {
				require.Equal(t, id, e.TicketID)
				require.NotEmpty(t, e.Revision)
				require.Equal(t, chain, e.TriggerChain)
				require.Empty(t, e.Plugin)
				require.Equal(t, got[0].Worktree, e.Worktree)
				require.Equal(t, got[0].Branch, e.Branch)
				if i > 0 {
					require.Equal(t, event.StageStarted, e.Kind)
					require.Equal(t, tc.stages[i-1], e.Stage)
				}
			}
			if tc.veto || tc.refused {
				require.Equal(t, ticket.StatusPaused, h.readTask(id+".md").Status)
			}
			if tc.veto {
				require.Zero(t, calls)
			}
		})
	}
}

func TestPluginCheckLaunchObservation(t *testing.T) {
	h := newHarness(t)
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
		Version: 2, Entry: "tests", Nodes: []config.WorkflowNode{
			{ID: "tests", Type: "check", Command: "true", Timeout: config.Duration{Duration: time.Minute}},
			{ID: "pass", Type: "end", Status: "human_review"}, {ID: "fail", Type: "end", Status: "paused"},
		}, Edges: []config.WorkflowEdge{
			{From: config.WorkflowPort{Node: "tests", Port: "pass"}, To: "pass"},
			{From: config.WorkflowPort{Node: "tests", Port: "fail"}, To: "fail"},
		},
	}}
	d := h.newDaemon(loadWorkflowTestConfig(t, h.cfg), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		p.OnReady()
		return process.Result{StartedAt: time.Now(), ExitedAt: time.Now(), Termination: process.TerminationProcessGroupGone}, nil
	}))
	events := watchLaunchObservations(t, d)
	const id = "tst-check"
	seedPluginEventTicket(h, d, id, h.taskMD(id, "todo", "graph"))
	d.runTicket(t.Context(), id)
	got := events()
	require.Len(t, got, 2)
	require.Equal(t, event.WorktreeCreated, got[0].Kind)
	require.Equal(t, event.StageStarted, got[1].Kind)
	require.Equal(t, "tests", got[1].Stage)
	require.NotEmpty(t, got[1].InvocationID)
	require.Equal(t, got[0].InvocationID, got[1].InvocationID)
}

func TestPluginActionLaunchObservation(t *testing.T) {
	h, d := newActionRecoveryDaemon(t, `return {port='opened'}`, 5*time.Second, false)
	events := watchLaunchObservations(t, d)
	d.runTicket(t.Context(), actionRecoveryID)
	got := events()
	require.Len(t, got, 2)
	require.Equal(t, event.WorktreeCreated, got[0].Kind)
	require.Equal(t, event.StageStarted, got[1].Kind)
	history := h.readTask(actionRecoveryID + ".md").History
	require.Len(t, history, 1)
	require.NotEmpty(t, got[1].InvocationID)
	require.Equal(t, history[0].InvocationID, got[1].InvocationID)
	require.Equal(t, history[0].WorkflowExecutionID, got[1].ExecutionID)
	require.Equal(t, history[0].NodeVisitID, got[1].VisitID)
	require.Equal(t, history[0].Stage, got[1].Stage)
}

func TestPluginAutomationLaunchObservations(t *testing.T) {
	for _, tc := range []struct {
		name, workspace, outcome string
		veto, stop               bool
	}{
		{name: "normal", workspace: "worktree", outcome: "complete"},
		{name: "failed before runner", workspace: "repo", veto: true, outcome: "failed"},
		{name: "cancelled before launch", workspace: "repo", stop: true, outcome: "skipped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, d, def, cfg := frozenAutomationFixture(t, tc.workspace)
			if tc.veto {
				cfg.Hooks = config.Hooks{config.HookStageStart: {{Run: "exit 1", OnFailure: config.HookOnFailurePause}}}
			}
			events := watchLaunchObservations(t, d)
			d.runner = func(_ context.Context, p RunnerParams) (process.Result, error) {
				p.OnReady()
				got := events()
				require.Len(t, got, 1)
				require.Equal(t, event.WorktreeCreated, got[0].Kind)
				require.Equal(t, p.Dir, got[0].Worktree)
				return process.Result{Termination: process.TerminationProcessGroupGone}, os.WriteFile(p.Env["KONTORA_RESULT_FILE"], []byte(`{"outcome":"complete","summary":"finished"}`), 0o600)
			}
			start := func() {
				_, err := d.pluginHost("writer").RunAutomation(t.Context(), def.Key, []byte(`{"request_id":"first"}`))
				require.NoError(t, err)
			}
			start()
			runs, err := d.AutomationRuns(def.ID)
			require.NoError(t, err)
			require.Len(t, runs, 1)
			run := runs[0]
			if tc.stop {
				_, err = d.StopAutomation(def.ID, run.N)
				require.NoError(t, err)
			}
			require.Empty(t, events())
			require.True(t, automationTakeJob(t, d).run(t.Context()))
			start() // Receipt replay and another stop cannot publish again.
			saved, err := d.StopAutomation(def.ID, run.N)
			require.NoError(t, err)
			require.Equal(t, tc.outcome, saved.Outcome)
			got := events()
			if tc.workspace == "worktree" {
				require.Len(t, got, 2)
			} else {
				require.Len(t, got, 1)
			}
			for _, e := range got {
				require.Equal(t, def.ID, e.AutomationID)
				require.Equal(t, strconv.FormatUint(run.N, 10), e.RunID)
				require.Equal(t, run.InvocationID, e.InvocationID)
				require.Equal(t, []string{"plugin:writer", def.ID}, e.TriggerChain)
			}
			completed := got[len(got)-1]
			require.Equal(t, event.AutomationCompleted, completed.Kind)
			require.Equal(t, tc.outcome, completed.Status)
			require.Equal(t, saved.CompletedAt.UTC(), completed.At)
		})
	}
}

func TestPluginAutomationAdmissionObservation(t *testing.T) {
	for _, overlap := range []string{"queue", "replace"} {
		t.Run(overlap, func(t *testing.T) {
			_, d, def, _ := automationFixture(t)
			def.Overlap = overlap
			_, err := d.UpdateAutomation(def.ID, def.Revision, def.Spec)
			require.NoError(t, err)
			events := watchLaunchObservations(t, d)
			start := func(request string) automation.Run {
				run, err := d.RunAutomation(def.ID, request, nil)
				require.NoError(t, err)
				return run
			}
			start("first")
			second := start("second")
			require.Empty(t, events())
			skipped := start("third")
			if overlap == "replace" {
				skipped = second
			}
			start("third") // replay must not repeat either completion
			got := events()
			require.Len(t, got, 1)
			require.Equal(t, event.AutomationCompleted, got[0].Kind)
			require.Equal(t, "skipped", got[0].Status)
			require.Equal(t, skipped.InvocationID, got[0].InvocationID)
		})
	}
}

func TestPluginAutomationRecoveryObservation(t *testing.T) {
	_, d, def, _ := automationFixture(t)
	events := watchLaunchObservations(t, d)
	run := recoveryAllocate(t, d, def.ID, "interrupted", "running")
	d.recoverAutomationRuns()
	require.Empty(t, events(), "unconfirmed termination is not a completion")
	run = recoveryArtifact(t, d, run, recoveryAbsentTmux(t))
	d.recoverAutomationRun(run)
	d.recoverAutomationRun(run)
	got := events()
	require.Len(t, got, 1)
	require.Equal(t, event.AutomationCompleted, got[0].Kind)
	require.Equal(t, "failed", got[0].Status)
	require.Equal(t, run.InvocationID, got[0].InvocationID)
}
