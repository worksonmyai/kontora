package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func enterReportedCommitWait(t *testing.T, intervening bool) (*testHarness, *Daemon, *workflowWaitTestClock, *ticket.Ticket) {
	t.Helper()
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	h.cfg.TmuxSession = "kontora-test-" + newSessionID()
	h.cfg.PluginsDir = t.TempDir()
	h.cfg.Plugins = map[string]config.Plugin{"ci": {Package: "provider"}}
	dir := filepath.Join(h.cfg.PluginsDir, "provider")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.lua"), []byte(`
return require('kontora').plugin {
  name='ci', version='1', api_version=2,
  waits={{mode='checks', inputs={'delivery.commit','previous.outputs'}, ports={'pass','fail'}, default_poll='1m',
    probe=function(input)
      assert(input.commit == input.previous_outputs.commit.sha)
      assert(input.previous_outputs.commit.subject == 'Published')
      if input.poll_count == 0 then return {summary='Pending'} end
      return {port='pass', output='Finished', outputs={ci={{name='build', url='https://ci.example/build', sha=input.commit, status='passed'}}}}
    end}},
}`), 0o600))
	configurePluginWait(h, "ci/checks", `{}`, nil)
	graph := h.cfg.Pipelines["plugin"].Graph
	graph.Nodes[0].Inputs = []string{"delivery.commit", "previous.outputs"}
	graph.Entry = "publish"
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "publish", Type: "agent", Agent: "agent1", Stage: "step2"})
	next := "checks"
	if intervening {
		next = "verify"
		graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: next, Type: "agent", Agent: "agent1", Stage: "step2"})
		graph.Edges = append(graph.Edges, conditionTestEdge(next, "complete", "checks"))
	}
	graph.Edges = append(graph.Edges, conditionTestEdge("publish", "complete", next))
	clock := newWorkflowWaitTestClock()
	d := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		var outputs *runoutput.Outputs
		if p.Env[session.ResultStageEnvVar] == "publish" {
			sha := eventTestGit(t, p.Dir, "rev-parse", "HEAD")
			outputs = &runoutput.Outputs{Commit: runoutput.Commit{SHA: sha, Subject: "Published"}}
			mustGit(t, p.Dir, "commit", "--allow-empty", "-m", "Local work")
		}
		return workflowWaitTestResult(clock, 0), publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "Complete", Outputs: outputs})
	}))
	h.writeTicket(pluginWaitTestID+".md", h.taskMD(pluginWaitTestID, "todo", "plugin"))
	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(t.Context(), pluginWaitTestID)
	if intervening {
		d.runTicket(t.Context(), pluginWaitTestID)
	}
	parked := h.readTask(pluginWaitTestID + ".md")
	require.Equal(t, "checks", parked.Stage, parked.LastError)
	require.Equal(t, ticket.StatusPaused, parked.Status)
	require.NotNil(t, workflowWait(parked))
	return h, d, clock, parked
}

func TestPluginWaitInputsSurviveRestartAndRetry(t *testing.T) {
	h, d, clock, parked := enterReportedCommitWait(t, false)
	w := workflowWait(parked)
	require.False(t, w.Disarmed, parked.LastError)
	require.NotNil(t, w.Inputs)
	require.Equal(t, parked.History[0].InvocationID, w.Inputs.Producer.InvocationID)
	require.Equal(t, parked.History[0].Outputs, w.Inputs.Outputs)
	sha := parked.History[0].Outputs.Commit.SHA
	require.Equal(t, sha, w.RequiredCommit)
	require.NotEqual(t, sha, eventTestGit(t, w.Worktree, "rev-parse", "HEAD"))
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	pending := h.readTask(parked.ID + ".md")
	require.Equal(t, "Pending", pending.GraphState.Wait.ProbeSummary, pending.GraphState.Wait.ProbeError)
	require.Len(t, pending.GraphState.Transitions, 1)
	require.Nil(t, pending.GraphState.Transitions[0].Outputs)
	require.NoError(t, d.PauseTicket(parked.ID))
	mustGit(t, w.Worktree, "commit", "--allow-empty", "-m", "Another local change")
	restarted := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock))
	require.NoError(t, restarted.initialScan(h.tasksDir))
	require.NoError(t, restarted.RetryTicket(parked.ID))
	clock.Advance(w.Poll)
	restarted.reconcileWorkflowWaits(t.Context())
	restarted.background.Wait()
	got := h.readTask(parked.ID + ".md")
	require.Equal(t, "stop", got.Stage, got.LastError)
	require.Equal(t, parked.History, got.History)
	require.Len(t, got.GraphState.WaitHistory, 1)
	require.Equal(t, w.Inputs, got.GraphState.WaitHistory[0].Inputs)
	require.Equal(t, w.Deadline, got.GraphState.WaitHistory[0].Deadline)
	require.Equal(t, "Finished", got.GraphState.WaitHistory[0].Output)
	require.Len(t, got.GraphState.Transitions, 2)
	require.Equal(t, &runoutput.Outputs{CI: []runoutput.CIRun{{Name: "build", URL: "https://ci.example/build", SHA: sha, Status: "passed"}}}, got.GraphState.Transitions[1].Outputs)
}

func TestPluginWaitInputsNoEarlierProducer(t *testing.T) {
	h, d, _, parked := enterReportedCommitWait(t, true)
	require.Len(t, parked.History, 2)
	require.NotNil(t, parked.History[0].Outputs)
	require.Nil(t, parked.History[1].Outputs)
	require.True(t, workflowWait(parked).Disarmed)
	require.Contains(t, parked.LastError, "preceding executable")
	require.ErrorIs(t, d.RetryTicket(parked.ID), app.ErrInvalidState)
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	require.Zero(t, d.plugins().List()[0].Calls)
	require.Equal(t, parked.GraphState, h.readTask(parked.ID+".md").GraphState)
}

func TestPluginWaitInputsRejectChangedProducer(t *testing.T) {
	for _, action := range []string{"retry", "manual", "timeout", "release replay", "probe"} {
		t.Run(action, func(t *testing.T) {
			h, d, clock, parked := enterReportedCommitWait(t, false)
			path := filepath.Join(h.tasksDir, parked.ID+".md")
			req := eventHumanRequest(&resultFixture{tkt: parked})
			req.Port = "pass"
			switch action {
			case "retry":
				parked.GraphState.Wait.Disarmed = true
			case "timeout":
				parked.GraphState.Wait.PollCount = 1
				clock.Advance(parked.GraphState.Wait.Deadline.Sub(clock.Now()))
			case "release replay":
				eventPath, event := manualReleaseEvent(t, d, parked, path, req)
				require.NoError(t, saveWorkflowEvent(eventPath, event))
			}
			parked.History[0].InvocationID = "other-attempt"
			require.NoError(t, parked.SetField("history", parked.History))
			require.NoError(t, parked.SetField("graph_state", parked.GraphState))
			saveWorkflowWaitTestTicket(t, path, parked)
			d.installTicketLocked(parked.ID, newTicketState(parked, path))
			switch action {
			case "retry":
				require.ErrorIs(t, d.RetryTicket(parked.ID), app.ErrInvalidState)
			case "manual":
				receipt, err := d.WorkflowRelease(parked.ID, req)
				require.Nil(t, receipt)
				require.ErrorIs(t, err, web.ErrInvalidState)
			case "release replay":
				d.reconcileWorkflowEvents()
			default:
				d.reconcileWorkflowWaits(t.Context())
				d.background.Wait()
			}
			got := h.readTask(parked.ID + ".md")
			require.Equal(t, parked.Stage, got.Stage)
			require.Empty(t, got.GraphState.WaitHistory)
			require.Equal(t, parked.GraphState.Transitions, got.GraphState.Transitions)
			require.Zero(t, d.plugins().List()[0].Calls)
			if action != "manual" && action != "retry" {
				require.Contains(t, got.LastError, "accepted outputs")
			}
		})
	}
}

func TestPluginWaitInputsControlReplay(t *testing.T) {
	h, d, clock, parked := enterReportedCommitWait(t, false)
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	pending := h.readTask(parked.ID + ".md")
	path := filepath.Join(h.tasksDir, parked.ID+".md")
	require.NoError(t, os.Chmod(path, 0o444))
	t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o644)) })
	clock.Advance(pending.GraphState.Wait.Poll)
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	journal := workflowControlPath(d.config(), parked.ID)
	require.FileExists(t, journal)
	require.NoError(t, os.Chmod(path, 0o644))
	changed := pending.Clone()
	changed.History[0].DefinitionFingerprint = "different-graph"
	require.NoError(t, changed.SetField("history", changed.History))
	saveWorkflowWaitTestTicket(t, path, changed)
	d.reconcileControlTransitions()
	got := h.readTask(parked.ID + ".md")
	require.Equal(t, pending.GraphState, got.GraphState)
	require.Contains(t, got.LastError, "accepted outputs")
	require.FileExists(t, journal)
	saveWorkflowWaitTestTicket(t, path, pending)
	clock.Advance(time.Second)
	d.reconcileControlTransitions()
	got = h.readTask(parked.ID + ".md")
	require.NoFileExists(t, journal)
	require.Equal(t, "stop", got.Stage)
	require.Len(t, got.GraphState.Transitions, 2)
	outputs := got.GraphState.Transitions[1].Outputs
	require.NotNil(t, outputs)
	require.Len(t, outputs.CI, 1)
	require.Equal(t, parked.GraphState.Wait.RequiredCommit, outputs.CI[0].SHA)
}

func TestPluginWaitLateOutputsAfterManualRelease(t *testing.T) {
	h := pluginWaitFixture(t, "", "return nil", nil)
	started, finish := make(chan struct{}), make(chan struct{})
	d := h.newDaemon(h.cfg, WithPluginRegistry(&fakePluginRegistry{probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
		close(started)
		<-finish
		return pluginwire.ProbeResult{Port: "fail", Outputs: &runoutput.Outputs{Issues: []runoutput.Issue{{Title: "Failure", URL: "https://ci.example/issue"}}}}, nil
	}}))
	parked := enterPluginWait(t, h, d, false)
	d.reconcileWorkflowWaits(t.Context())
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("probe did not start")
	}
	req := eventHumanRequest(&resultFixture{tkt: parked})
	req.Port = "pass"
	receipt, err := d.WorkflowRelease(parked.ID, req)
	close(finish)
	d.background.Wait()
	require.NoError(t, err)
	got := h.readTask(parked.ID + ".md")
	require.Equal(t, receipt, got.GraphState.WaitHistory[0].Receipt)
	require.Len(t, got.GraphState.Transitions, 1)
	require.Equal(t, "pass", got.GraphState.Transitions[0].Port)
	require.Nil(t, got.GraphState.Transitions[0].Outputs)
}
