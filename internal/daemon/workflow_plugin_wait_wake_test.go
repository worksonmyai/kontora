package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestPluginWaitWakeAfterRestart(t *testing.T) {
	h := newHarness(t)
	h.cfg.TmuxSession = "kontora-test-" + newSessionID()
	h.cfg.AutoPickUp = new(false)
	h.cfg.PluginsDir = t.TempDir()
	h.cfg.Plugins = map[string]config.Plugin{
		"ci": {Grants: []string{"tickets.read", "tickets.write"}, Package: writePluginEventScript(t, `
local k = require('kontora')
return k.plugin{name='ci', api_version=2, permissions={'tickets.read','tickets.write'},
 waits={{mode='checks',ports={'pass','fail'},inputs={'commit'},default_poll='2m',min_poll='30s',probe=function(i)
   if i.poll_count > 0 then
     local t = k.tickets.get(i.ticket_id)
     k.tickets.note{id=t.id,source=t.source,revision=t.revision,request_id=i.wait_id,text='checking '..i.commit}
   end
   return {summary='Pending '..i.commit}
 end}}}`)},
		"observer": {Package: writePluginEventScript(t, `
return require('kontora').plugin{name='observer', api_version=2,
 subscriptions={{id='notes',event='note_added',durable=true,handle=function() end}}}`)},
	}
	configurePluginWait(h, "ci/checks", `{}`, nil)
	h.cfg.Pipelines["plugin"].Graph.Nodes[0].Inputs = []string{"commit"}
	clock := newWorkflowWaitTestClock()
	d := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock))
	parked := enterPluginWait(t, h, d, true)
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	require.NoError(t, d.pluginRuntime.Load().Close(t.Context()))
	pending := h.readTask(parked.ID + ".md")
	w := workflowWait(pending)
	require.NotNil(t, w, pending.LastError)
	require.NotEmpty(t, w.RequiredCommit)
	require.Equal(t, "Pending "+w.RequiredCommit, w.ProbeSummary, w.ProbeError)
	require.NoError(t, pending.SetRunTriggerChain([]string{"plugin:starter"}))
	saveWorkflowWaitTestTicket(t, filepath.Join(h.tasksDir, parked.ID+".md"), pending)
	mustGit(t, w.Worktree, "commit", "--allow-empty", "-m", "new HEAD")
	head := eventTestGit(t, w.Worktree, "rev-parse", "HEAD")
	require.NotEqual(t, head, w.RequiredCommit)

	clock.Advance(45 * time.Second)
	d = startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock))
	require.NoError(t, d.openPluginJournal(h.tasksDir))
	require.NoError(t, d.initialScan(h.tasksDir))
	ctx := subscriptionContext(t.Context(), "ci", event.Event{TriggerChain: []string{"plugin:sender"}})
	for _, mismatch := range []struct{ mode, commit string }{
		{"other/checks", w.RequiredCommit}, {"checks", w.RequiredCommit}, {w.Kind, head}, {w.Kind, w.RequiredCommit[:8]}, {w.Kind, ""},
	} {
		require.NoError(t, d.wakePluginWait(ctx, mismatch.mode, mismatch.commit))
	}
	require.Equal(t, pending.GraphState, h.readTask(parked.ID+".md").GraphState)
	select {
	case <-d.workflowWaitWake:
	default:
	}
	require.NoError(t, d.wakePluginWait(ctx, w.Kind, w.RequiredCommit))
	require.Len(t, d.workflowWaitWake, 1)
	d.background.Wait()
	scheduled := h.readTask(parked.ID + ".md")
	require.Equal(t, clock.Now(), scheduled.GraphState.Wait.NextPoll)
	require.Equal(t, 1, scheduled.GraphState.Wait.PollCount)
	require.Equal(t, pending.RunTriggerChain(), scheduled.RunTriggerChain())
	require.NoError(t, d.wakePluginWait(ctx, w.Kind, w.RequiredCommit))
	require.Equal(t, scheduled.GraphState, h.readTask(parked.ID+".md").GraphState)

	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	got := h.readTask(parked.ID + ".md")
	require.Equal(t, ticket.StatusPaused, got.Status)
	require.Empty(t, got.GraphState.Transitions)
	wait := workflowWait(got)
	require.NotNil(t, wait, got.LastError)
	require.Equal(t, w.ID, wait.ID)
	require.Equal(t, "pending", wait.Phase)
	require.False(t, wait.Disarmed)
	require.Equal(t, 2, wait.PollCount)
	require.Equal(t, "Pending "+w.RequiredCommit, wait.ProbeSummary, wait.ProbeError)
	require.Equal(t, clock.Now().Add(w.Poll), wait.NextPoll)
	require.Contains(t, got.Body, "checking "+w.RequiredCommit)
	item, ok, err := d.pluginJournal.Claim(time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, event.NoteAdded, item.Event.Kind)
	require.Equal(t, []string{"plugin:starter", "plugin:ci"}, item.Event.TriggerChain)
}

func TestPluginWaitWakeSkipsProtectedSchedules(t *testing.T) {
	for _, reason := range []string{"legacy schedule", "disarmed", "accepted manual release", "other owner"} {
		t.Run(reason, func(t *testing.T) {
			h := pluginWaitFixture(t, "'commit'", "return nil", nil)
			clock := newWorkflowWaitTestClock()
			d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
			parked := enterPluginWait(t, h, d, true)
			path := filepath.Join(h.tasksDir, parked.ID+".md")
			w := workflowWait(parked)
			w.PollCount = 1
			w.NextPoll = clock.Now().Add(w.Poll)
			w.PollNotBefore = clock.Now().Add(30 * time.Second)
			switch reason {
			case "legacy schedule":
				w.PollNotBefore = time.Time{}
			case "disarmed":
				w.Disarmed = true
			}
			require.NoError(t, parked.SetField("graph_state", parked.GraphState))
			if reason == "other owner" {
				require.NoError(t, parked.SetField("claimed_by", "other"))
			}
			saveWorkflowWaitTestTicket(t, path, parked)
			d.installTicketLocked(parked.ID, newTicketState(parked, path))
			if reason == "accepted manual release" {
				req := eventHumanRequest(&resultFixture{tkt: parked})
				req.Port = "pass"
				eventPath, release := manualReleaseEvent(t, d, parked, path, req)
				require.NoError(t, saveWorkflowEvent(eventPath, release))
			}
			clock.Advance(time.Minute)
			require.NoError(t, d.wakePluginWait(t.Context(), w.Kind, w.RequiredCommit))
			require.Equal(t, parked.GraphState, h.readTask(parked.ID+".md").GraphState)
		})
	}
}

func TestPluginWaitWakeBackoff(t *testing.T) {
	for _, tc := range []struct {
		name    string
		result  pluginwire.ProbeResult
		err     error
		minimum time.Duration
	}{
		{name: "minimum poll", minimum: 30 * time.Second},
		{name: "shorter retry", result: pluginwire.ProbeResult{RetryAfter: time.Second}, minimum: 30 * time.Second},
		{name: "pending retry", result: pluginwire.ProbeResult{RetryAfter: time.Minute}, minimum: time.Minute},
		{name: "temporary error", err: &pluginwire.CallError{RetryAfter: time.Minute, Err: errors.New("busy")}, minimum: time.Minute},
		{name: "retry beyond normal interval", result: pluginwire.ProbeResult{RetryAfter: 3 * time.Minute}, minimum: 3 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pluginWaitFixture(t, "'commit'", "return nil", nil)
			clock := newWorkflowWaitTestClock()
			var calls []time.Time
			fake := &fakePluginRegistry{probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
				calls = append(calls, clock.Now())
				clock.Advance(5 * time.Second)
				return tc.result, tc.err
			}}
			start := func() *Daemon {
				d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(fake))
				require.NoError(t, d.initialScan(h.tasksDir))
				return d
			}
			d := start()
			parked := enterPluginWait(t, h, d, true)
			w := workflowWait(parked)
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			firstAllowed := clock.Now().Add(tc.minimum)
			pending := h.readTask(parked.ID + ".md")
			require.Equal(t, clock.Now().Add(max(tc.minimum, w.Poll)), pending.GraphState.Wait.NextPoll)

			d = start()
			clock.Advance(time.Second)
			require.NoError(t, d.wakePluginWait(t.Context(), w.Kind, w.RequiredCommit))
			require.Equal(t, firstAllowed, h.readTask(parked.ID+".md").GraphState.Wait.NextPoll)
			d = start()
			clock.Advance(firstAllowed.Sub(clock.Now()) - time.Millisecond)
			require.NoError(t, d.wakePluginWait(t.Context(), w.Kind, w.RequiredCommit))
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			require.Len(t, calls, 1)
			clock.Advance(time.Millisecond)
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			require.Len(t, calls, 2)
			require.Equal(t, firstAllowed, calls[1])
		})
	}
}
