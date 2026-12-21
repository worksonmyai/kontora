package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

const waitCheckData = `{"commit":"001","attempt":2,"cached":false}`

func pluginWaitBindingFixture(t *testing.T, human bool) *testHarness {
	t.Helper()
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	h.cfg.TmuxSession = "kontora-test-" + newSessionID()
	h.cfg.PluginsDir = t.TempDir()
	h.cfg.Plugins = map[string]config.Plugin{"ci": {Package: "provider"}}
	dir := filepath.Join(h.cfg.PluginsDir, "provider")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.lua"), []byte(`
local checks = {version=1, fields={
  {name='commit', type='string', required=true},
  {name='attempt', type='int', required=true},
  {name='cached', type='bool', required=true},
}}
return require('kontora').plugin {
  name='ci', version='1', api_version=2, required_features={'workflow_bindings'},
  waits={
    {mode='checks', ports={'pass','fail'}, default_poll='1m', produces={pass=checks},
     probe=function() return {port='pass', data={commit='001', attempt=2, cached=false}} end},
    {mode='approval', ports={'approved'}, default_poll='1m', accepts={report=checks},
     probe=function(input)
       local report = input.bindings.report
       assert(report.commit == '001' and report.attempt == 2 and report.cached == false)
       if input.poll_count == 0 then return {summary='Pending'} end
       return {port='approved'}
     end},
  },
}`), 0o600))
	configurePluginWait(h, "ci/checks", `{}`, nil)
	graph := h.cfg.Pipelines["plugin"].Graph
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "approval", Type: "wait", Mode: "ci/approval",
		Timeout:  config.Duration{Duration: time.Hour},
		Bindings: map[string]config.WorkflowBinding{"report": {Node: "checks", Port: "pass"}},
	})
	graph.Edges[0].To = "approval"
	graph.Edges = append(graph.Edges, conditionTestEdge("approval", "approved", "stop"), conditionTestEdge("approval", "timeout", "stop"))
	if human {
		graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "review", Type: "wait", Mode: "human"})
		graph.Edges[0].To = "review"
		graph.Edges = append(graph.Edges, conditionTestEdge("review", "released", "approval"))
	}
	return h
}

func TestPluginWaitBindingsReplay(t *testing.T) {
	for _, human := range []bool{false, true} {
		name := "probe journal"
		if human {
			name = "human receipt"
		}
		t.Run(name, func(t *testing.T) {
			h := pluginWaitBindingFixture(t, human)
			clock := newWorkflowWaitTestClock()
			d := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock))
			parked := enterPluginWait(t, h, d, false)
			path := filepath.Join(h.tasksDir, parked.ID+".md")
			if !human {
				require.NoError(t, os.Chmod(path, 0o444))
				t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o644)) })
			}
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			if human {
				d.reconcileControlTransitions()
				review := h.readTask(parked.ID + ".md")
				require.Equal(t, "review", review.Stage, review.LastError)
				req := eventHumanRequest(&resultFixture{tkt: review})
				eventPath, event := manualReleaseEvent(t, d, review, path, req)
				require.NoError(t, saveWorkflowEvent(eventPath, event))
			} else {
				require.FileExists(t, workflowControlPath(d.config(), parked.ID))
				require.Equal(t, parked.GraphState, h.readTask(parked.ID+".md").GraphState)
				require.NoError(t, os.Chmod(path, 0o644))
			}

			restarted := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock))
			require.NoError(t, restarted.initialScan(h.tasksDir))
			restarted.reconcileWorkflowEvents()
			restarted.reconcileControlTransitions()
			approval := h.readTask(parked.ID + ".md")
			require.Equal(t, "approval", approval.Stage, approval.LastError)
			s := approval.GraphState
			require.NotNil(t, s.Wait, approval.LastError)
			require.False(t, s.Wait.Disarmed, approval.LastError)
			report := s.Wait.FrozenBindings["report"]
			require.Equal(t, parked.GraphState.Wait.ID, report.WaitID)
			require.NotEqual(t, s.Wait.ID, report.WaitID)
			require.Equal(t, &report, s.Transitions[0].PluginResult)
			require.Equal(t, report, s.PluginResults["checks"])
			require.JSONEq(t, waitCheckData, report.Data)
			require.Zero(t, restarted.plugins().List()[0].Calls)
			restarted.reconcileWorkflowWaits(t.Context())
			restarted.background.Wait()
			pending := h.readTask(parked.ID + ".md")
			require.Equal(t, "Pending", pending.GraphState.Wait.ProbeSummary, pending.GraphState.Wait.ProbeError)
			require.NoError(t, restarted.PauseTicket(parked.ID))
			require.NoError(t, restarted.RetryTicket(parked.ID))
			clock.Advance(s.Wait.Poll)
			restarted.reconcileWorkflowWaits(t.Context())
			restarted.background.Wait()
			got := h.readTask(parked.ID + ".md")
			require.Equal(t, "stop", got.Stage, got.LastError)
			history := got.GraphState.WaitHistory
			require.Equal(t, report, history[len(history)-1].FrozenBindings["report"])
		})
	}
}

func TestPluginWaitBindingsHumanReceiptRejectsChangedProducer(t *testing.T) {
	for _, change := range []string{"result", "edge", "both"} {
		t.Run(change, func(t *testing.T) {
			h := pluginWaitBindingFixture(t, true)
			d := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(newWorkflowWaitTestClock()))
			parked := enterPluginWait(t, h, d, false)
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			d.reconcileControlTransitions()
			review := h.readTask(parked.ID + ".md")
			require.Equal(t, "review", review.Stage, review.LastError)
			require.Empty(t, review.GraphState.Wait.FrozenBindings)
			path := filepath.Join(h.tasksDir, review.ID+".md")
			req := eventHumanRequest(&resultFixture{tkt: review})
			eventPath, event := manualReleaseEvent(t, d, review, path, req)
			require.NoError(t, saveWorkflowEvent(eventPath, event))

			// A sync replaces CI evidence without changing the human wait or its revision.
			s := review.GraphState
			result := s.PluginResults["checks"]
			result.Data = `{"commit":"002","attempt":2,"cached":false}`
			if change != "edge" {
				s.PluginResults["checks"] = result
			}
			if change != "result" {
				s.Transitions[0].PluginResult = &result
			}
			require.NoError(t, review.SetField("graph_state", s))
			saveWorkflowWaitTestTicket(t, path, review)
			d.installTicketLocked(review.ID, newTicketState(review, path))
			d.reconcileWorkflowEvents()
			got := h.readTask(review.ID + ".md")
			require.Equal(t, "review", got.Stage)
			require.Equal(t, s, got.GraphState)
			require.Contains(t, got.LastError, "changed after the release decision")
		})
	}
}

func TestPluginWaitBindingsManualReleaseBeatsLateProbe(t *testing.T) {
	h := pluginWaitBindingFixture(t, false)
	require.NoError(t, (configload.Loader{}).Validate(h.cfg))
	started, finish := make(chan struct{}), make(chan struct{})
	d := h.newDaemon(h.cfg, WithPluginRegistry(&fakePluginRegistry{probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
		close(started)
		<-finish
		return pluginwire.ProbeResult{Port: "pass", Data: []byte(waitCheckData)}, nil
	}}))
	parked := enterPluginWait(t, h, d, false)
	d.reconcileWorkflowWaits(t.Context())
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(finish)
		t.Fatal("probe did not start")
	}
	req := eventHumanRequest(&resultFixture{tkt: parked})
	req.Port = "pass"
	receipt, err := d.WorkflowRelease(parked.ID, req)
	close(finish)
	d.background.Wait()
	require.NoError(t, err)
	d.reconcileWorkflowEvents()
	got := h.readTask(parked.ID + ".md")
	require.Equal(t, ticket.StatusPaused, got.Status)
	require.Equal(t, "approval", got.Stage)
	require.Contains(t, got.LastError, "report")
	require.Equal(t, receipt, got.GraphState.WaitHistory[0].Receipt)
	require.Len(t, got.GraphState.Transitions, 1)
	result := got.GraphState.Transitions[0].PluginResult
	require.NotNil(t, result)
	require.Equal(t, req.WaitID, result.WaitID)
	require.Empty(t, result.Data)
	require.Equal(t, *result, got.GraphState.PluginResults["checks"])
	require.Empty(t, got.GraphState.FrozenBindings)
	require.Nil(t, got.GraphState.Wait)
}

func TestPluginWaitBindingsRejectChangedSelection(t *testing.T) {
	for _, action := range []string{"retry", "manual", "probe", "probe in flight", "receipt replay", "control replay"} {
		t.Run(action, func(t *testing.T) {
			h := pluginWaitBindingFixture(t, false)
			d := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(newWorkflowWaitTestClock()))
			parked := enterPluginWait(t, h, d, false)
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			d.reconcileControlTransitions()
			current := h.readTask(parked.ID + ".md")
			require.Equal(t, "approval", current.Stage, current.LastError)
			path := filepath.Join(h.tasksDir, current.ID+".md")
			req := eventHumanRequest(&resultFixture{tkt: current})
			req.Port = "approved"
			before := current.Clone()
			complete := func() {
				d.pollPluginWait(t.Context(), t.Context(), d.config(), before, path, func(context.Context) (pluginwire.ProbeResult, error) {
					return pluginwire.ProbeResult{Port: "approved"}, nil
				})
			}
			switch action {
			case "receipt replay":
				eventPath, event := manualReleaseEvent(t, d, current, path, req)
				require.NoError(t, saveWorkflowEvent(eventPath, event))
			case "control replay":
				require.NoError(t, os.Chmod(path, 0o444))
				complete()
				require.NoError(t, os.Chmod(path, 0o644))
				require.FileExists(t, workflowControlPath(d.config(), current.ID))
			}
			s := current.GraphState
			s.Wait.Disarmed = action == "retry"
			result := s.Wait.FrozenBindings["report"]
			if action == "probe in flight" || action == "receipt replay" || action == "control replay" {
				// Simulate a sync that replaced the entire report without changing the wait revision.
				result.Data = `{"commit":"002","attempt":2,"cached":false}`
				s.PluginResults["checks"] = result
				s.Transitions[0].PluginResult = &result
				s.FrozenBindings["report"] = result
			} else {
				result.WaitID = "other-check"
			}
			s.Wait.FrozenBindings["report"] = result
			require.NoError(t, current.SetField("graph_state", current.GraphState))
			saveWorkflowWaitTestTicket(t, path, current)
			d.installTicketLocked(current.ID, newTicketState(current, path))
			switch action {
			case "retry":
				require.ErrorIs(t, d.RetryTicket(current.ID), app.ErrInvalidState)
			case "manual":
				_, err := d.WorkflowRelease(current.ID, req)
				require.ErrorIs(t, err, web.ErrInvalidState)
			case "receipt replay", "control replay":
				d.reconcileWorkflowEvents()
			case "probe in flight":
				complete()
			default:
				d.reconcileWorkflowWaits(t.Context())
				d.background.Wait()
			}
			got := h.readTask(parked.ID + ".md")
			require.Equal(t, current.Stage, got.Stage)
			require.Equal(t, current.GraphState.Transitions, got.GraphState.Transitions)
			require.Equal(t, current.GraphState.WaitHistory, got.GraphState.WaitHistory)
			if action == "receipt replay" || action == "control replay" {
				require.Contains(t, got.LastError, "bindings changed")
			}
			require.EqualValues(t, 1, d.plugins().List()[0].Calls)
		})
	}
}
