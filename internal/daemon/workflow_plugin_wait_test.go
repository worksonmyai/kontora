package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
	"gopkg.in/yaml.v3"
)

const pluginWaitTestID = "tst-plugin-wait"

func pluginWaitFixture(t *testing.T, needs, body string, poll *config.Duration) *testHarness {
	t.Helper()
	h := newHarness(t)
	h.cfg.TmuxSession = "kontora-test-" + newSessionID()
	h.cfg.AutoPickUp = new(false)
	h.cfg.PluginsDir = t.TempDir()
	h.cfg.Plugins = map[string]config.Plugin{"ci": {Path: "plugin.lua"}}
	script := fmt.Sprintf(`local k = require('kontora')
return k.plugin {name = 'ci', version = '1', waits = {{
  mode = 'checks', ports = {'pass', 'fail'}, needs = {%s}, default_poll = '2m', min_poll = '30s',
  settings = {{name = 'job', type = 'string', required = true}},
  probe = function(input) %s end,
}}}`, needs, body)
	require.NoError(t, os.WriteFile(filepath.Join(h.cfg.PluginsDir, "plugin.lua"), []byte(script), 0600))
	configurePluginWait(h, "ci/checks", `{"job":"lint"}`, poll)
	require.NoError(t, (configload.Loader{}).Validate(h.cfg))
	return h
}

func configurePluginWait(h *testHarness, mode, settings string, poll *config.Duration) {
	h.cfg.Stages["step1"] = config.Stage{Prompt: "Check result: {{ .Wake.Output }}"}
	graph := &config.WorkflowGraph{Version: 2, Entry: "checks", Nodes: []config.WorkflowNode{
		{ID: "checks", Type: "wait", Mode: mode, Timeout: config.Duration{Duration: time.Hour}, Poll: poll, With: []byte(settings)},
		{ID: "repair", Type: "agent", Stage: "step1", Agent: "agent1"},
		{ID: "stop", Type: "end", Status: "paused"},
	}}
	for _, edge := range []struct{ from, port, to string }{
		{"checks", "pass", "stop"}, {"checks", "fail", "repair"}, {"checks", "timeout", "repair"},
		{"repair", "complete", "stop"}, {"repair", "failed", "stop"},
	} {
		graph.Edges = append(graph.Edges, config.WorkflowEdge{From: config.WorkflowPort{Node: edge.from, Port: edge.port}, To: edge.to})
	}
	h.cfg.Pipelines["plugin"] = config.PipelineDefinition{Graph: graph}
}

func enterPluginWait(t *testing.T, h *testHarness, d *Daemon, checkout bool) *ticket.Ticket {
	t.Helper()
	path := h.writeTicket(pluginWaitTestID+".md", h.taskMD(pluginWaitTestID, "todo", "plugin"))
	tkt := h.readTask(pluginWaitTestID + ".md")
	if checkout {
		branch := effectiveClaimBranch(h.cfg, tkt)
		eventTestGit(t, h.repoDir, "worktree", "add", "-b", branch, filepath.Join(h.wtDir, "plugin"), "HEAD")
	}
	d.installTicketLocked(tkt.ID, newTicketState(tkt, path))
	d.runTicket(t.Context(), tkt.ID)
	return h.readTask(pluginWaitTestID + ".md")
}

func pluginWaitAttempts(t *testing.T, d *Daemon, count int) []pluginwire.Attempt {
	t.Helper()
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Plugin: "ci", TicketID: pluginWaitTestID})
	require.NoError(t, err)
	require.Len(t, history.Attempts, count)
	return history.Attempts
}

func TestArmPluginWait(t *testing.T) {
	for _, tc := range []struct {
		name, needs string
		checkout    bool
		commit      bool
		poll        *config.Duration
		wantError   bool
	}{
		{name: "no checkout needed"},
		{name: "worktree only", needs: "'worktree'", checkout: true},
		{name: "commit freezes HEAD", needs: "'commit'", checkout: true, commit: true, poll: &config.Duration{Duration: time.Minute}},
		{name: "missing worktree", needs: "'worktree'", wantError: true},
		{name: "missing worktree for commit", needs: "'commit'", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pluginWaitFixture(t, tc.needs, "return nil", tc.poll)
			clock := newWorkflowWaitTestClock()
			d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
			got := enterPluginWait(t, h, d, tc.checkout)
			require.Equal(t, ticket.StatusPaused, got.Status)
			if tc.wantError {
				require.Nil(t, workflowWait(got))
				require.Contains(t, got.LastError, fmt.Sprintf("requires a worktree with branch %q checked out", effectiveClaimBranch(h.cfg, got)))
				return
			}
			w := workflowWait(got)
			require.NotNil(t, w)
			require.Equal(t, "ci/checks", w.Kind)
			require.Equal(t, "pending", w.Phase)
			require.Equal(t, d.instanceName, got.ClaimedBy)
			require.Equal(t, clock.Now(), w.NextPoll)
			require.Equal(t, clock.Now().Add(time.Hour), w.Deadline)
			poll := 2 * time.Minute
			if tc.poll != nil {
				poll = tc.poll.Duration
			}
			require.Equal(t, poll, w.Poll)
			if tc.checkout {
				require.DirExists(t, w.Worktree)
			} else {
				require.Empty(t, w.Worktree)
			}
			if tc.commit {
				repository, commit, err := worktree.DeploymentEvidence(h.repoDir, w.Worktree)
				require.NoError(t, err)
				require.Equal(t, repository, w.Repository)
				require.Equal(t, commit, w.RequiredCommit)
			} else {
				require.Empty(t, w.RequiredCommit)
			}
		})
	}
}

func TestPluginWaitReleaseProjection(t *testing.T) {
	for _, tc := range []struct {
		name          string
		changeTimeout bool
		elapsed       time.Duration
		want          time.Duration
	}{
		{name: "unchanged graph under new config", elapsed: 20 * time.Minute, want: 40 * time.Minute},
		{name: "changed wait timeout before disarm", changeTimeout: true},
		{name: "expired before reconciliation", elapsed: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pluginWaitFixture(t, "", "return nil", nil)
			clock := newWorkflowWaitTestClock()
			d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
			parked := enterPluginWait(t, h, d, false)
			info, err := d.GetTicket(parked.ID)
			require.NoError(t, err)
			require.Equal(t, &web.PluginReleaseInfo{ConfigRevision: d.GetConfig().Revision, RemainingMS: time.Hour.Milliseconds()}, info.PluginRelease)

			next := *d.config()
			next.RuntimeRevision = d.GetConfig().Revision + 1
			if tc.changeTimeout {
				graph := *next.Pipelines[parked.Pipeline].Graph
				graph.Nodes = append([]config.WorkflowNode(nil), graph.Nodes...)
				graph.Nodes[0].Timeout.Duration *= 2
				next.Pipelines = map[string]config.PipelineDefinition{parked.Pipeline: {Graph: &graph}}
			}
			d.cfg.Store(&next)
			clock.Advance(tc.elapsed)
			info, err = d.GetTicket(parked.ID)
			require.NoError(t, err)
			require.Equal(t, parked.GraphState.Revision, info.GraphExecution.Revision)
			require.False(t, info.GraphExecution.Wait.Disarmed)
			var want *web.PluginReleaseInfo
			if tc.want > 0 {
				want = &web.PluginReleaseInfo{ConfigRevision: next.RuntimeRevision, RemainingMS: tc.want.Milliseconds()}
			}
			require.Equal(t, want, info.PluginRelease)
			list := d.ListTickets(web.ListTicketsOptions{})
			require.Len(t, list, 1)
			require.Equal(t, want, list[0].PluginRelease)

			if tc.changeTimeout {
				events, unsubscribe := d.Subscribe()
				defer unsubscribe()
				d.reconcileWorkflowWaits(t.Context())
				select {
				case event := <-events:
					require.Equal(t, "ticket_updated", event.Type)
					require.True(t, event.Ticket.GraphExecution.Wait.Disarmed)
					require.Nil(t, event.Ticket.PluginRelease)
				default:
					t.Fatal("disarm did not publish a ticket update")
				}
			}
		})
	}
}

func TestPluginWaitPollResults(t *testing.T) {
	type reply struct {
		result pluginwire.ProbeResult
		err    error
	}
	pending := reply{result: pluginwire.ProbeResult{Summary: "3 of 14 checks running"}}
	unavailable := reply{err: registry.ErrUnavailable}
	for _, tc := range []struct {
		name                   string
		replies                []reply
		expire                 bool
		port, output, probeErr string
		disarmed               bool
		delay                  time.Duration
	}{
		{name: "pending checks", replies: []reply{pending}, output: pending.result.Summary, delay: 2 * time.Minute},
		{name: "failing checks", replies: []reply{{result: pluginwire.ProbeResult{Port: "fail", Output: "lint failed"}}}, port: "fail", output: "lint failed"},
		{name: "plugin not loaded", replies: []reply{unavailable}, probeErr: "plugin unavailable", delay: 2 * time.Minute},
		{name: "permanent error", replies: []reply{{err: &pluginwire.CallError{Permanent: true, Err: errors.New("repository not found")}}}, probeErr: "repository not found", disarmed: true},
		{name: "checks never finish", replies: []reply{pending}, expire: true, port: "timeout", output: pending.result.Summary},
		{name: "last probe failed at deadline", replies: []reply{pending, unavailable}, expire: true, output: pending.result.Summary, probeErr: "plugin unavailable", disarmed: true},
		{name: "retry after temporary error", replies: []reply{{err: &pluginwire.CallError{RetryAfter: 3 * time.Minute, Err: errors.New("rate limited")}}}, probeErr: "rate limited", delay: 3 * time.Minute},
		{name: "retry after pending result", replies: []reply{{result: pluginwire.ProbeResult{RetryAfter: 3 * time.Minute}}}, delay: 3 * time.Minute},
		{name: "retry beyond deadline", replies: []reply{{result: pluginwire.ProbeResult{RetryAfter: time.Hour}}}, delay: time.Hour},
		{name: "successful retry clears error", replies: []reply{unavailable, pending}, output: pending.result.Summary, delay: 2 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pluginWaitFixture(t, "", "return nil", nil)
			clock := newWorkflowWaitTestClock()
			var inputs []pluginwire.ProbeInput
			fake := &fakePluginRegistry{probe: func(_ context.Context, input pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
				index := len(inputs)
				inputs = append(inputs, input)
				if index >= len(tc.replies) {
					return pluginwire.ProbeResult{}, errors.New("unexpected extra probe")
				}
				clock.Advance(time.Second)
				return tc.replies[index].result, tc.replies[index].err
			}}
			var prompt string
			d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(fake), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				prompt = strings.Join(p.Args, "\n")
				return workflowWaitTestResult(clock, 1), nil
			}))
			parked := enterPluginWait(t, h, d, false)
			w := workflowWait(parked)
			require.NotNil(t, w)
			d.sem.used = d.sem.limit
			for i := range tc.replies {
				if i != 0 {
					clock.Advance(h.readTask(parked.ID + ".md").GraphState.Wait.NextPoll.Sub(clock.Now()))
				}
				d.reconcileWorkflowWaits(t.Context())
				d.background.Wait()
			}
			if tc.expire {
				clock.Advance(w.Deadline.Sub(clock.Now()))
				d.reconcileWorkflowWaits(t.Context())
			}
			require.Equal(t, d.sem.limit, d.sem.used)
			d.sem.used = 0
			require.Len(t, inputs, len(tc.replies))
			attempts := pluginWaitAttempts(t, d, len(tc.replies))
			for i, input := range inputs {
				require.Equal(t, pluginwire.Trigger{
					Plugin: "ci", Kind: "probe", Callback: "ci/checks", TicketID: parked.ID, Workflow: parked.Pipeline,
					ExecutionID: w.ExecutionID, NodeID: w.NodeID, WaitID: w.ID, Attempt: i + 1,
				}, attempts[len(inputs)-1-i].Trigger)
				require.Equal(t, i, input.PollCount)
				require.Equal(t, w.Kind, input.Mode)
				require.Equal(t, w.ID, input.WaitID)
				require.Equal(t, parked.ID, input.TicketID)
				require.Equal(t, w.NodeID, input.NodeID)
				require.Equal(t, w.ExecutionID, input.ExecutionID)
				require.Equal(t, w.RequestedAt, input.EnteredAt)
				require.Equal(t, w.Deadline, input.Deadline)
				require.JSONEq(t, `{"job":"lint"}`, string(input.Settings))
			}
			got := h.readTask(parked.ID + ".md")
			require.NoFileExists(t, workflowProbePath(h.cfg, parked.ID))
			if tc.port != "" {
				require.Nil(t, got.GraphState.Wait)
				require.Equal(t, ticket.StatusTodo, got.Status)
				require.True(t, got.GraphState.Continuation)
				require.Equal(t, &ticket.WakeContext{Reason: tc.port, Output: tc.output, WaitID: w.ID}, got.GraphState.Wake)
				require.Equal(t, tc.port, got.GraphState.Transitions[0].Port)
				require.Equal(t, tc.output, got.GraphState.WaitHistory[0].Output)
				if tc.port == "fail" {
					d.runTicket(t.Context(), parked.ID)
					require.Contains(t, prompt, "Check result: lint failed")
				}
				return
			}
			w = got.GraphState.Wait
			require.Equal(t, ticket.StatusPaused, got.Status)
			require.Equal(t, "pending", w.Phase)
			require.Equal(t, len(tc.replies), w.PollCount)
			require.Equal(t, tc.disarmed, w.Disarmed)
			require.Equal(t, tc.output, w.Output)
			require.Equal(t, tc.probeErr, w.ProbeError)
			if tc.delay > 0 {
				require.Equal(t, clock.Now().Add(tc.delay), w.NextPoll)
				require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Pending, NextPoll: w.PluginNextPoll()}, attempts[0].Resolution)
				d.reconcileWorkflowWaits(t.Context())
				d.background.Wait()
				require.Len(t, inputs, len(tc.replies), "do not poll before NextPoll")
			}
			if tc.disarmed {
				require.Contains(t, got.LastError, tc.probeErr)
				if !tc.expire {
					require.NoError(t, d.RetryTicket(parked.ID))
					require.False(t, h.readTask(parked.ID+".md").GraphState.Wait.Disarmed)
				}
			}
		})
	}
}

func TestPluginWaitRetryAfterInstanceRename(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deadline bool
	}{
		{name: "poll"},
		{name: "deadline without a completed probe", deadline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pluginWaitFixture(t, "", "return nil", nil)
			clock := newWorkflowWaitTestClock()
			polls := 0
			d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(&fakePluginRegistry{
				probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
					polls++
					return pluginwire.ProbeResult{Port: "fail"}, nil
				},
			}))
			parked := enterPluginWait(t, h, d, false)
			w := workflowWait(parked)
			require.NotNil(t, w)
			require.NoError(t, d.PauseTicket(parked.ID))
			path := d.tickets[parked.ID].filePath
			previous := h.readTask(parked.ID + ".md")
			require.NoError(t, previous.SetField("claimed_by", "previous-name"))
			require.NoError(t, previous.SetField("started_at", clock.Now()))
			data, err := previous.Marshal()
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, data, 0600))
			j, err := d.ticketLaunchJournal()
			require.NoError(t, err)
			require.NoError(t, j.Replace(nil, launchjournal.Record{TicketID: parked.ID, Generation: "former-claim",
				State: launchjournal.Stopped, ClaimOwner: previous.ClaimedBy, ClaimStarted: executionOf(previous).started}))

			require.NoError(t, d.RetryTicket(parked.ID))
			rearmed := h.readTask(parked.ID + ".md")
			require.Equal(t, ticket.StatusPaused, rearmed.Status)
			require.Equal(t, d.instanceName, rearmed.ClaimedBy)
			require.False(t, d.queued[parked.ID])
			require.Equal(t, w.ID, rearmed.GraphState.Wait.ID)
			require.Equal(t, previous.GraphState.Revision+1, rearmed.GraphState.Revision)
			if tc.deadline {
				clock.Advance(w.Deadline.Sub(clock.Now()))
			}
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			got := h.readTask(parked.ID + ".md")
			if tc.deadline {
				require.Zero(t, polls)
				pluginWaitAttempts(t, d, 0)
				require.True(t, got.GraphState.Wait.Disarmed)
				require.Contains(t, got.LastError, "reached its deadline without a completed probe")
			} else {
				require.Equal(t, 1, polls)
				require.Nil(t, got.GraphState.Wait)
				require.Equal(t, "fail", got.GraphState.Wake.Reason)
			}
		})
	}
}

func TestPluginWaitRestartDuringProbe(t *testing.T) {
	h := pluginWaitFixture(t, "", "return nil", nil)
	clock := newWorkflowWaitTestClock()
	reached := make(chan struct{})
	fake := &fakePluginRegistry{probe: func(ctx context.Context, _ pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
		close(reached)
		<-ctx.Done()
		return pluginwire.ProbeResult{}, ctx.Err()
	}}
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(fake))
	parked := enterPluginWait(t, h, d, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d.reconcileWorkflowWaits(ctx)
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("plugin was not called")
	}
	d.reconcileWorkflowWaits(ctx)
	require.Equal(t, time.Minute, d.nextWorkflowWait(clock.Now()))
	require.Equal(t, parked.GraphState, h.readTask(parked.ID+".md").GraphState)
	require.NoFileExists(t, workflowProbePath(h.cfg, parked.ID))
	pluginWaitAttempts(t, d, 0)
	cancel()
	d.background.Wait()
	attempt := pluginWaitAttempts(t, d, 1)[0]
	require.Equal(t, pluginwire.Canceled, attempt.Outcome)
	require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Discarded}, attempt.Resolution)

	persisted := h.readTask(parked.ID + ".md")
	require.Equal(t, parked.GraphState, persisted.GraphState)
	fake.probe = func(_ context.Context, _ pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
		return pluginwire.ProbeResult{Summary: "polled after restart"}, nil
	}
	restarted := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(fake))
	restarted.installTicketLocked(parked.ID, newTicketState(persisted, filepath.Join(h.tasksDir, parked.ID+".md")))
	restarted.reconcileWorkflowWaits(t.Context())
	restarted.background.Wait()
	w := h.readTask(parked.ID + ".md").GraphState.Wait
	require.Equal(t, "pending", w.Phase)
	require.Equal(t, 1, w.PollCount)
	require.Equal(t, "polled after restart", w.Output)
}

func startPluginWaitTestDaemon(t *testing.T, h *testHarness, opts ...Option) *Daemon {
	t.Helper()
	data, err := yaml.Marshal(h.cfg)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, data, 0600))
	cfg, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), path)
	require.NoError(t, err)
	d := h.newDaemon(cfg, opts...)
	stop, err := d.startPlugins(t.Context(), cfg, plugins)
	require.NoError(t, err)
	t.Cleanup(stop)
	return d
}

func TestPluginWaitWithLua(t *testing.T) {
	for _, tc := range []struct{ name, reply, wantError string }{
		{"return port", `return {port = 'fail', output = input.settings.job .. ' failed'}`, ""},
		{"permanent error", `error(k.permanent('repository not found'))`, "repository not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pluginWaitFixture(t, "", tc.reply, nil)
			d := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(newWorkflowWaitTestClock()))
			parked := enterPluginWait(t, h, d, false)
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			got := h.readTask(parked.ID + ".md")
			attempt := pluginWaitAttempts(t, d, 1)[0]
			trace, err := d.pluginHistory.Trace(attempt.TraceID)
			require.NoError(t, err)
			require.Equal(t, "1", trace.Version)
			require.Contains(t, trace.PhasesMS, "execution")
			data, err := json.Marshal(trace)
			require.NoError(t, err)
			require.NotContains(t, string(data), "lint")
			require.NotContains(t, string(data), "repository not found")
			if tc.wantError != "" {
				require.Equal(t, pluginwire.Error, trace.Outcome)
				require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Disarmed}, trace.Resolution)
				require.Equal(t, ticket.StatusPaused, got.Status)
				require.True(t, got.GraphState.Wait.Disarmed)
				require.Contains(t, got.LastError, tc.wantError)
			} else {
				require.Equal(t, pluginwire.OK, trace.Outcome)
				require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Released, Port: "fail"}, trace.Resolution)
				require.Equal(t, "repair", got.Stage)
				require.Equal(t, "lint failed", got.GraphState.Wake.Output)
			}
		})
	}
}

func TestPluginWaitLuaProbeBudget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		remaining time.Duration
		budget    time.Duration
	}{
		{name: "probe cap", remaining: time.Hour, budget: time.Minute},
		{name: "workflow deadline", remaining: 5 * time.Second, budget: 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pluginWaitFixture(t, "", `return {summary = tostring(k.remaining_time())}`, nil)
			clock := newWorkflowWaitTestClock()
			d := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock))
			parked := enterPluginWait(t, h, d, false)
			clock.Advance(parked.GraphState.Wait.Deadline.Sub(clock.Now()) - tc.remaining)
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()

			w := h.readTask(parked.ID + ".md").GraphState.Wait
			require.NotNil(t, w)
			require.Empty(t, w.ProbeError)
			remaining, err := strconv.ParseFloat(w.ProbeSummary, 64)
			require.NoError(t, err)
			require.Greater(t, remaining, (tc.budget - 2*time.Second).Seconds())
			require.LessOrEqual(t, remaining, tc.budget.Seconds())
		})
	}
}

func TestGitHubWaitProbeRetry(t *testing.T) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	h.cfg.PluginsDir = t.TempDir()
	gh := filepath.Join(t.TempDir(), "gh")
	commit := eventTestGit(t, h.repoDir, "rev-parse", "HEAD")
	const checkURL = "https://ci.example/go-lint"
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  'api --hostname github.com repos/owner/repo/commits/%s/check-runs?'*)
    /bin/cat "$0.response";;
  'api --hostname github.com repos/owner/repo/commits/%s/statuses?'*)
    printf '[]';;
  *) printf 'Unexpected gh command: %%s\n' "$*" >&2; exit 99;;
esac
`, commit, commit)
	require.NoError(t, os.WriteFile(gh, []byte(script), 0o700))
	require.NoError(t, os.WriteFile(gh+".response", []byte(`{}`), 0o600))
	h.cfg.Plugins = map[string]config.Plugin{"github": {With: []byte(fmt.Sprintf(`{"gh":%q}`, gh))}}
	configurePluginWait(h, "github/checks", `{"repo":"github.com/owner/repo","no_checks":"pass"}`, nil)
	clock := newWorkflowWaitTestClock()
	var prompt string
	d := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		prompt = strings.Join(p.Args, "\n")
		return workflowWaitTestResult(clock, 0), nil
	}))
	parked := enterPluginWait(t, h, d, true)
	wait := workflowWait(parked)
	require.NotNil(t, wait)
	require.Equal(t, commit, wait.RequiredCommit)
	eventTestGit(t, wait.Worktree, "commit", "--allow-empty", "-m", "new HEAD")

	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	got := h.readTask(parked.ID + ".md")
	require.Nil(t, got.GraphState.Wake)
	pending := workflowWait(got)
	require.NotNil(t, pending)
	require.Equal(t, wait.ID, pending.ID)
	require.Equal(t, "pending", pending.Phase)
	require.False(t, pending.Disarmed)
	require.Equal(t, 1, pending.PollCount)
	require.Contains(t, pending.ProbeError, "Expected an array in projected output from gh api check-runs page 1")
	require.Equal(t, clock.Now().Add(wait.Poll), pending.NextPoll)

	valid := fmt.Sprintf(`[{"name":"go-lint","status":"completed","conclusion":"failure","details_url":%q}]`, checkURL)
	require.NoError(t, os.WriteFile(gh+".response", []byte(valid), 0o600))
	clock.Advance(wait.Poll)
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	got = h.readTask(parked.ID + ".md")
	require.Equal(t, "repair", got.Stage)
	require.Equal(t, "fail", got.GraphState.Wake.Reason)
	d.runTicket(t.Context(), got.ID)
	require.Contains(t, prompt, "Check result: 1 of 1 checks failed\n- go-lint (failure) "+checkURL)
}

func TestGitHubWaitDeliveryCommit(t *testing.T) {
	const missing = "require a commit or pull request from the preceding executable"
	const mismatch = "delivery pull request must match repository"
	for _, tc := range []struct {
		name, report, wantErr string
		useDefault, intervene bool
		detach                bool
	}{
		{name: "commit output", report: "commit"},
		{name: "PR head takes precedence", report: "both"},
		{name: "push list cannot supply delivery commit", report: "push list", wantErr: missing},
		{name: "commit output with push list", report: "commit and push list"},
		{name: "default uses HEAD despite report", report: "commit", useDefault: true},
		{name: "missing report", wantErr: missing},
		{name: "detached checkout after successful exit without report", detach: true, wantErr: "requires a worktree with branch"},
		{name: "intervening executable did not report", report: "commit", intervene: true, wantErr: missing},
		{name: "mismatched PR repo", report: "repo", wantErr: mismatch},
		{name: "mismatched PR branch", report: "branch", wantErr: mismatch},
		{name: "unavailable commit", report: "missing commit", wantErr: "cannot verify delivery commit"},
		{name: "commit outside ticket ancestry", report: "unrelated commit", wantErr: "is not an ancestor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			h.cfg.TmuxSession = "kontora-test-" + newSessionID()
			h.cfg.PluginsDir = t.TempDir()
			gh := filepath.Join(t.TempDir(), "gh")
			require.NoError(t, os.WriteFile(gh, []byte(`#!/bin/sh
printf '%s\n' "$3 $4" >> "$0.calls"
case "$1 $4" in
  'api '*/check-runs\?*) /bin/cat "$0.response";;
  'api '*/statuses\?*) printf '[]';;
  *) exit 99;;
esac
`), 0o700))
			require.NoError(t, os.WriteFile(gh+".response", []byte(`[{"name":"CI","status":"queued"}]`), 0o600))
			h.cfg.Plugins = map[string]config.Plugin{"github": {With: []byte(fmt.Sprintf(`{"gh":%q}`, gh))}}
			settings := `{"repo":"github.com/owner/repo"}`
			if !tc.useDefault {
				settings = `{"repo":"github.com/owner/repo","commit_source":"delivery"}`
			}
			configurePluginWait(h, "github/checks", settings, nil)
			graph := h.cfg.Pipelines["plugin"].Graph
			graph.Entry = "push"
			producer := config.WorkflowNode{ID: "push", Type: "agent", Agent: "agent1", Stage: "step2"}
			if tc.detach {
				producer.Completion = config.WorkflowCompletionExitCode
				graph.Edges = append(graph.Edges, conditionTestEdge("push", "failed", "stop"))
			}
			graph.Nodes = append(graph.Nodes, producer)
			to := "checks"
			if tc.intervene {
				to = "verify"
				graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "verify", Type: "agent", Agent: "agent1", Stage: "step2"})
				graph.Edges = append(graph.Edges, config.WorkflowEdge{From: config.WorkflowPort{Node: "verify", Port: "complete"}, To: "checks"})
			}
			graph.Edges = append(graph.Edges, config.WorkflowEdge{From: config.WorkflowPort{Node: "push", Port: "complete"}, To: to})
			clock := newWorkflowWaitTestClock()
			var delivered, entryHEAD string
			var reported *runoutput.Outputs
			d := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
				if tc.detach {
					mustGit(t, p.Dir, "checkout", "--detach")
					result := workflowWaitTestResult(clock, 0)
					result.NormalExit = true
					return result, nil
				}
				var outputs *runoutput.Outputs
				if p.Env[session.ResultStageEnvVar] == "push" {
					branch := eventTestGit(t, p.Dir, "branch", "--show-current")
					delivered = eventTestGit(t, p.Dir, "rev-parse", "HEAD")
					mustGit(t, p.Dir, "commit", "--allow-empty", "-m", "local work after delivery")
					entryHEAD = eventTestGit(t, p.Dir, "rev-parse", "HEAD")
					if tc.report != "" {
						outputs = &runoutput.Outputs{Commit: runoutput.Commit{SHA: delivered, Subject: "Pushed work"}}
					}
					switch tc.report {
					case "both", "repo", "branch":
						outputs.Commit.SHA = entryHEAD
						outputs.PullRequest = runoutput.PullRequest{URL: "https://github.com/owner/repo/pull/42", BaseBranch: "main", HeadBranch: branch, HeadSHA: delivered}
						switch tc.report {
						case "repo":
							outputs.PullRequest.URL = prTestURL
						case "branch":
							outputs.PullRequest.HeadBranch = "other"
						}
					case "push list", "commit and push list":
						outputs.Pushes = []runoutput.Push{{Repository: "https://github.com/owner/repo", Branch: branch, SHA: entryHEAD}}
						if tc.report == "push list" {
							outputs.Commit = runoutput.Commit{}
						}
					case "missing commit":
						outputs.Commit.SHA = prTestSHA
					case "unrelated commit":
						mustGit(t, h.repoDir, "commit", "--allow-empty", "-m", "unrelated work")
						outputs.Commit.SHA = eventTestGit(t, h.repoDir, "rev-parse", "HEAD")
					}
					reported = outputs
				}
				return workflowWaitTestResult(clock, 0), publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "Completed work", Outputs: outputs})
			}))
			const id = pluginWaitTestID
			h.writeTicket(id+".md", h.taskMD(id, "todo", "plugin"))
			require.NoError(t, d.initialScan(h.tasksDir))
			d.runTicket(t.Context(), id)
			if tc.intervene {
				d.runTicket(t.Context(), id)
			}
			parked := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusPaused, parked.Status)
			require.Equal(t, "checks", parked.Stage)
			require.Empty(t, parked.InvocationID)
			require.NoFileExists(t, executionPath(d.config(), id))
			if tc.intervene {
				require.Len(t, parked.History, 2)
			} else {
				require.Len(t, parked.History, 1)
			}
			require.Equal(t, "push", parked.History[0].Stage)
			require.Equal(t, ticket.RunOutcomeComplete, parked.History[0].RunOutcome)
			require.Equal(t, reported, parked.History[0].Outputs)
			if tc.intervene {
				require.Equal(t, "verify", parked.History[1].Stage)
				require.Nil(t, parked.History[1].Outputs)
			}
			w := workflowWait(parked)
			require.NotNil(t, w)
			require.Equal(t, !tc.useDefault, w.DeliveryCommitRequired)
			if tc.wantErr != "" {
				require.True(t, w.Disarmed)
				require.Contains(t, parked.LastError, tc.wantErr)
				require.Empty(t, w.RequiredCommit)
				if tc.detach {
					require.Empty(t, w.Worktree)
				}
				err := d.RetryTicket(id)
				require.ErrorIs(t, err, app.ErrInvalidState)
				require.ErrorContains(t, err, "workflow-restart")
				require.Contains(t, parked.LastError, "workflow-restart")
				d.reconcileWorkflowWaits(t.Context())
				d.background.Wait()
				retried := h.readTask(id + ".md")
				require.Equal(t, parked.GraphState, retried.GraphState)
				require.Equal(t, parked.LastError, retried.LastError)
				require.Equal(t, parked.History, retried.History)
				require.NoFileExists(t, gh+".calls")
				return
			}
			want := delivered
			if tc.useDefault {
				want = entryHEAD
			}
			require.False(t, w.Disarmed)
			require.Equal(t, want, w.RequiredCommit)
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			polled := h.readTask(id + ".md")
			require.Equal(t, 1, polled.GraphState.Wait.PollCount)
			require.Empty(t, polled.GraphState.Wait.ProbeError)
			require.NoError(t, d.PauseTicket(id))
			mustGit(t, w.Worktree, "commit", "--allow-empty", "-m", "new HEAD after arming")

			restarted := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock))
			require.NoError(t, restarted.initialScan(h.tasksDir))
			require.NoError(t, restarted.RetryTicket(id))
			clock.Advance(w.Poll)
			require.NoError(t, os.WriteFile(gh+".response", []byte(`[{"name":"CI","status":"completed","conclusion":"success"}]`), 0o600))
			restarted.reconcileWorkflowWaits(t.Context())
			restarted.background.Wait()
			finished := h.readTask(id + ".md")
			require.Equal(t, "stop", finished.Stage)
			require.Len(t, finished.GraphState.WaitHistory, 1)
			require.Equal(t, want, finished.GraphState.WaitHistory[0].RequiredCommit)
			calls, err := os.ReadFile(gh + ".calls")
			require.NoError(t, err)
			prefix := "github.com repos/owner/repo/commits/" + want
			runs := prefix + "/check-runs?per_page=100&page=1&filter=latest\n"
			statuses := prefix + "/statuses?per_page=100&page=1\n"
			require.Equal(t, strings.Repeat(runs+statuses, 2), string(calls))
		})
	}
}

func TestGitHubWaitDeliveryWithoutFrozenEvidenceCannotAdvance(t *testing.T) {
	for _, action := range []string{"manual pass", "poll", "poll without checkout", "timeout", "release replay"} {
		t.Run(action, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			h.cfg.TmuxSession = "kontora-test-" + newSessionID()
			h.cfg.PluginsDir = t.TempDir()
			h.cfg.Plugins = map[string]config.Plugin{"github": {Path: "replacement.lua"}}
			require.NoError(t, os.WriteFile(filepath.Join(h.cfg.PluginsDir, "replacement.lua"), []byte(`
local k = require('kontora')
return k.plugin {name = 'github', version = '1', waits = {{
  mode = 'checks', ports = {'pass', 'fail'}, default_poll = '1m', min_poll = '30s',
  settings = {{name = 'repo', type = 'string'}, {name = 'commit_source', type = 'string'}},
  probe = function() return {port = 'pass'} end,
}}}
`), 0600))
			configurePluginWait(h, "github/checks", `{"repo":"github.com/owner/repo","commit_source":"delivery"}`, nil)
			require.NoError(t, (configload.Loader{}).Validate(h.cfg))
			clock := newWorkflowWaitTestClock()
			d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
			parked := enterPluginWait(t, h, d, true)
			w := workflowWait(parked)
			require.NotNil(t, w)
			require.True(t, w.Disarmed)
			require.Empty(t, w.RequiredCommit)
			require.DirExists(t, w.Worktree)

			// Simulate older on-disk state without the delivery marker.
			w.Disarmed = false
			w.DeliveryCommitRequired = false
			wantError := "require a commit frozen at entry"
			switch action {
			case "poll without checkout":
				w.RequiredCommit = eventTestGit(t, w.Worktree, "rev-parse", "HEAD")
				w.Worktree = ""
				wantError = "require a worktree"
			case "timeout":
				w.PollCount = 1
				clock.Advance(w.Deadline.Sub(clock.Now()))
			}
			require.NoError(t, parked.SetField("graph_state", parked.GraphState))
			require.NoError(t, parked.SetField("last_error", ""))
			path := filepath.Join(h.tasksDir, parked.ID+".md")
			saveWorkflowWaitTestTicket(t, path, parked)
			polls := 0
			d = h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(&fakePluginRegistry{
				probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
					polls++
					return pluginwire.ProbeResult{Port: "pass"}, nil
				},
			}))
			require.NoError(t, d.initialScan(h.tasksDir))
			req := eventHumanRequest(&resultFixture{tkt: parked})
			req.Port = "pass"
			switch action {
			case "manual pass":
				receipt, err := d.WorkflowRelease(parked.ID, req)
				require.ErrorIs(t, err, web.ErrInvalidState)
				require.ErrorContains(t, err, wantError)
				require.ErrorContains(t, err, "workflow-restart")
				require.Nil(t, receipt)
				require.NoDirExists(t, d.pluginReleaseDir(parked))
			case "release replay":
				withCommit := parked.Clone()
				withCommit.GraphState.Wait.RequiredCommit = eventTestGit(t, w.Worktree, "rev-parse", "HEAD")
				eventPath, event := manualReleaseEvent(t, d, withCommit, path, req)
				require.NoError(t, saveWorkflowEvent(eventPath, event))
				d.reconcileWorkflowEventsContext(t.Context())
			default:
				d.reconcileWorkflowWaits(t.Context())
				d.background.Wait()
			}
			got := h.readTask(parked.ID + ".md")
			require.Equal(t, "checks", got.Stage)
			require.Equal(t, ticket.StatusPaused, got.Status)
			require.Empty(t, got.GraphState.WaitHistory)
			require.Zero(t, polls)
			switch action {
			case "manual pass":
				require.Equal(t, parked.GraphState, got.GraphState)
				require.Empty(t, got.LastError)
			case "release replay":
				require.Equal(t, parked.GraphState, got.GraphState)
				require.Contains(t, got.LastError, wantError)
				require.Contains(t, got.LastError, "workflow-restart")
			default:
				require.True(t, got.GraphState.Wait.Disarmed)
				require.Equal(t, w.PollCount, got.GraphState.Wait.PollCount)
				require.Contains(t, got.LastError, wantError)
				require.Contains(t, got.LastError, "workflow-restart")
			}
		})
	}
}

func TestPluginWaitJournalProtectsPort(t *testing.T) {
	h := pluginWaitFixture(t, "", "return nil", nil)
	calls := 0
	fake := &fakePluginRegistry{probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
		calls++
		if calls == 1 {
			return pluginwire.ProbeResult{Port: "fail", Output: "journaled output"}, nil
		}
		return pluginwire.ProbeResult{Summary: "still pending"}, nil
	}}
	clock := newWorkflowWaitTestClock()
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(fake))
	parked := enterPluginWait(t, h, d, false)
	path := filepath.Join(h.tasksDir, parked.ID+".md")
	require.NoError(t, os.Chmod(path, 0444))
	t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0644)) })
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	attempt := pluginWaitAttempts(t, d, 1)[0]
	require.Equal(t, pluginwire.OK, attempt.Outcome)
	require.Equal(t, pluginwire.Resolution{Decision: pluginwire.SaveFailed}, attempt.Resolution)
	journal := workflowControlPath(h.cfg, parked.ID)
	require.FileExists(t, journal)
	other := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
	other.instanceName = "other-daemon"
	other.reconcileControlTransitions()
	require.FileExists(t, journal, "a non-owner must not retire the saved transition")
	d.reconcileControlTransitions()
	require.FileExists(t, journal)
	require.Equal(t, parked.GraphState, h.readTask(parked.ID+".md").GraphState)

	require.NoError(t, os.Chmod(path, 0644))
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	require.Equal(t, 1, calls, "the next poll must wait for journal replay")
	d.reconcileControlTransitions()
	require.Equal(t, parked.GraphState, h.readTask(parked.ID+".md").GraphState)
	require.FileExists(t, journal)

	clock.Advance(time.Second)
	d.reconcileControlTransitions()
	got := h.readTask(parked.ID + ".md")
	require.Equal(t, "repair", got.Stage)
	require.Equal(t, "journaled output", got.GraphState.Wake.Output)
	require.NoFileExists(t, journal)
	require.Equal(t, attempt, pluginWaitAttempts(t, d, 1)[0])
}

func TestPluginWaitAcceptedDestinationRechecksCheckout(t *testing.T) {
	h := pluginWaitFixture(t, "", "return nil", nil)
	graph := h.cfg.Pipelines["plugin"].Graph
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "deploy", Type: "wait", Mode: "deployment", Environment: "test"})
	graph.Edges[0].To = "deploy"
	graph.Edges = append(graph.Edges, conditionTestEdge("deploy", "released", "stop"))
	clock := newWorkflowWaitTestClock()
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
	parked := enterPluginWait(t, h, d, false)
	checkout := filepath.Join(h.wtDir, "destination")
	eventTestGit(t, h.repoDir, "worktree", "add", "-b", parked.Branch, checkout, "HEAD")
	path := filepath.Join(h.tasksDir, parked.ID+".md")
	req := eventHumanRequest(&resultFixture{tkt: parked})
	req.Port = "pass"
	eventPath, event := manualReleaseEvent(t, d, parked, path, req)
	destination := event.Applications[0].After.State.Wait
	require.NotNil(t, destination)
	require.NoError(t, saveWorkflowEvent(eventPath, event))
	eventTestGit(t, h.repoDir, "worktree", "remove", checkout)

	d.reconcileWorkflowEvents()
	got := h.readTask(parked.ID + ".md")
	require.Equal(t, parked.GraphState, got.GraphState)
	require.Contains(t, got.LastError, `arm workflow wait "deploy"`)
	require.NoFileExists(t, workflowControlPath(h.cfg, parked.ID))
	eventTestGit(t, h.repoDir, "worktree", "add", checkout, parked.Branch)
	clock.Advance(time.Second)
	d.reconcileWorkflowEvents()
	got = h.readTask(parked.ID + ".md")
	require.Equal(t, "deploy", got.Stage)
	require.Equal(t, destination, got.GraphState.Wait)
	require.Len(t, got.GraphState.WaitHistory, 1)
	require.Equal(t, event.Receipt, got.GraphState.WaitHistory[0].Receipt)
}

func TestPluginWaitDestinationCannotArm(t *testing.T) {
	for _, tc := range []struct {
		name, port string
		manual     bool
	}{
		{name: "probe result", port: "fail"},
		{name: "deadline", port: "timeout"},
		{name: "manual release", port: "fail", manual: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := tc.port
			h := pluginWaitFixture(t, "", "return nil", nil)
			graph := h.cfg.Pipelines["plugin"].Graph
			graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "deploy", Type: "wait", Mode: "deployment", Environment: "test", Timeout: config.Duration{Duration: time.Hour}})
			for i := range graph.Edges {
				if graph.Edges[i].From.Port == port {
					graph.Edges[i].To = "deploy"
				}
			}
			for _, destinationPort := range []string{"released", "timeout"} {
				graph.Edges = append(graph.Edges, config.WorkflowEdge{From: config.WorkflowPort{Node: "deploy", Port: destinationPort}, To: "repair"})
			}
			reply := pluginwire.ProbeResult{Output: "latest output"}
			if port != "timeout" {
				reply.Port = port
			}
			calls := 0
			fake := &fakePluginRegistry{probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
				calls++
				return reply, nil
			}}
			clock := newWorkflowWaitTestClock()
			d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(fake))
			parked := enterPluginWait(t, h, d, false)
			if tc.manual {
				req := eventHumanRequest(&resultFixture{tkt: parked})
				req.Port = port
				receipt, err := d.WorkflowRelease(parked.ID, req)
				require.ErrorIs(t, err, web.ErrInvalidState)
				require.ErrorContains(t, err, `arm workflow wait "deploy": deployment wait requires an existing worktree`)
				require.Nil(t, receipt)
				require.NoDirExists(t, d.workflowEventsDir())
				require.Equal(t, parked.GraphState, h.readTask(parked.ID+".md").GraphState)
				req.Port = "pass"
				receipt, err = d.WorkflowRelease(parked.ID, req)
				require.NoError(t, err)
				require.Equal(t, receipt, h.readTask(parked.ID + ".md").GraphState.WaitHistory[0].Receipt)
				return
			}
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			if port == "timeout" {
				clock.Advance(parked.GraphState.Wait.Deadline.Sub(clock.Now()))
				d.reconcileWorkflowWaits(t.Context())
			}
			got := h.readTask(parked.ID + ".md")
			require.Equal(t, ticket.StatusPaused, got.Status)
			require.Equal(t, parked.Stage, got.Stage)
			require.Equal(t, parked.GraphState.Wait.ID, got.GraphState.Wait.ID)
			require.True(t, got.GraphState.Wait.Disarmed)
			require.Equal(t, reply.Output, got.GraphState.Wait.Output)
			require.Contains(t, got.LastError, fmt.Sprintf("release plugin wait through %q: arm workflow wait %q", port, "deploy"))
			require.Contains(t, got.LastError, "deployment wait requires an existing worktree")
			if port != "timeout" {
				attempt := pluginWaitAttempts(t, d, 1)[0]
				require.Equal(t, pluginwire.OK, attempt.Outcome)
				require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Disarmed}, attempt.Resolution)
			}
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			require.Equal(t, 1, calls)
		})
	}
}

func TestPluginWaitReceiptIsolation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		own     bool
		expired bool
	}{
		{name: "own receipt blocks poll", own: true},
		{name: "own receipt blocks expiry", own: true, expired: true},
		{name: "another receipt permits poll"},
		{name: "another receipt permits expiry", expired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pluginWaitFixture(t, "", "return nil", nil)
			calls := 0
			fake := &fakePluginRegistry{probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
				calls++
				if tc.expired {
					return pluginwire.ProbeResult{}, nil
				}
				return pluginwire.ProbeResult{Port: "fail"}, nil
			}}
			clock := newWorkflowWaitTestClock()
			d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(fake))
			parked := enterPluginWait(t, h, d, false)
			wantPort, initialCalls := "fail", 0
			if tc.expired {
				d.reconcileWorkflowWaits(t.Context())
				d.background.Wait()
				parked = h.readTask(parked.ID + ".md")
				clock.Advance(parked.GraphState.Wait.Deadline.Sub(clock.Now()))
				wantPort, initialCalls = "timeout", 1
			}
			owner := parked.Clone()
			if !tc.own {
				require.NoError(t, owner.SetField("id", "tst-other"))
			}
			dir := d.pluginReleaseDir(owner)
			require.NoError(t, os.MkdirAll(dir, 0700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{"), 0600))
			for range 2 {
				d.reconcileWorkflowWaits(t.Context())
				d.background.Wait()
			}
			got := h.readTask(parked.ID + ".md")
			if tc.own {
				require.Equal(t, initialCalls, calls)
				require.Equal(t, parked.GraphState, got.GraphState)
				require.Equal(t, time.Minute, d.nextWorkflowWait(clock.Now()))
				return
			}
			require.Equal(t, 1, calls)
			require.Equal(t, "repair", got.Stage)
			require.Equal(t, wantPort, got.GraphState.Wake.Reason)
		})
	}
}

type pluginCompletionClock struct {
	*workflowWaitTestClock
	completion chan time.Time
	watch      atomic.Bool
}

func (c *pluginCompletionClock) Now() time.Time {
	now := c.workflowWaitTestClock.Now()
	if c.watch.Swap(false) {
		c.completion <- now
	}
	return now
}

func TestPluginWaitDeadlineDoesNotDropCompletedProbe(t *testing.T) {
	h := pluginWaitFixture(t, "", "return nil", nil)
	clock := &pluginCompletionClock{workflowWaitTestClock: newWorkflowWaitTestClock(), completion: make(chan time.Time, 1)}
	finish := make(chan struct{})
	fake := &fakePluginRegistry{probe: func(ctx context.Context, _ pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
		select {
		case <-finish:
			return pluginwire.ProbeResult{Port: "fail", Output: "on-time result"}, nil
		case <-ctx.Done():
			return pluginwire.ProbeResult{}, ctx.Err()
		}
	}}
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(fake))
	parked := enterPluginWait(t, h, d, false)
	d.reconcileWorkflowWaits(t.Context())
	func() {
		workflowEventsMu.Lock()
		defer workflowEventsMu.Unlock()
		clock.watch.Store(true)
		close(finish)
		select {
		case completed := <-clock.completion:
			require.True(t, completed.Before(parked.GraphState.Wait.Deadline))
		case <-time.After(5 * time.Second):
			t.Fatal("probe did not complete")
		}
		clock.Advance(parked.GraphState.Wait.Deadline.Sub(clock.workflowWaitTestClock.Now()))
		d.reconcileWorkflowWaitsLocked(t.Context())
	}()
	d.background.Wait()
	got := h.readTask(parked.ID + ".md")
	require.Equal(t, "repair", got.Stage)
	require.Equal(t, "fail", got.GraphState.Wake.Reason)
	require.Equal(t, "on-time result", got.GraphState.Wake.Output)
}

func TestPluginWaitRejectsProbeCompletedAtDeadline(t *testing.T) {
	h := pluginWaitFixture(t, "", "return nil", nil)
	clock := newWorkflowWaitTestClock()
	fake := &fakePluginRegistry{probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
		clock.Advance(time.Second)
		return pluginwire.ProbeResult{Port: "fail"}, nil
	}}
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithPluginRegistry(fake))
	parked := enterPluginWait(t, h, d, false)
	clock.Advance(parked.GraphState.Wait.Deadline.Sub(clock.Now()) - time.Second)
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()

	got := h.readTask(parked.ID + ".md")
	require.Equal(t, parked.Stage, got.Stage)
	require.True(t, got.GraphState.Wait.Disarmed)
	require.Contains(t, got.LastError, "without a completed probe")
	require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Discarded}, pluginWaitAttempts(t, d, 1)[0].Resolution)
}

func TestPluginWaitEntryClaimsTicket(t *testing.T) {
	h := pluginWaitFixture(t, "'worktree'", "return nil", nil)
	clock := newWorkflowWaitTestClock()
	owner := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
	parked := enterPluginWait(t, h, owner, true)
	require.Equal(t, owner.instanceName, parked.ClaimedBy)
	peerCfg := *h.cfg
	peerCfg.InstanceName += "-peer"
	peer := h.newDaemon(&peerCfg, WithWorkflowWaitClock(clock), WithPluginRegistry(&fakePluginRegistry{probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
		t.Error("peer must not poll a wait owned by another instance")
		return pluginwire.ProbeResult{}, nil
	}}))
	path := filepath.Join(h.tasksDir, parked.ID+".md")
	peer.installTicketLocked(parked.ID, newTicketState(parked.Clone(), path))
	require.NoError(t, os.Rename(parked.GraphState.Wait.Worktree, parked.GraphState.Wait.Worktree+"-missing"))
	peer.reconcileWorkflowWaits(t.Context())
	peer.background.Wait()
	require.Equal(t, parked.GraphState, h.readTask(parked.ID+".md").GraphState)
}

func TestPluginWaitPublishedProbeTrace(t *testing.T) {
	h := pluginWaitFixture(t, "", "return nil", nil)
	fake := &fakePluginRegistry{probe: func(context.Context, pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
		return pluginwire.ProbeResult{Port: "fail"}, nil
	}}
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(newWorkflowWaitTestClock()), WithPluginRegistry(fake))
	parked := enterPluginWait(t, h, d, false)
	failTicketJournal(t, d, "after-replace", event.WaitReleased)
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	require.Equal(t, "repair", h.readTask(parked.ID+".md").Stage)
	attempt := pluginWaitAttempts(t, d, 1)[0]
	require.Equal(t, pluginwire.OK, attempt.Outcome)
	require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Uncertain}, attempt.Resolution)
}

func TestPluginWaitDiscardsStaleProbe(t *testing.T) {
	for _, change := range []string{"base branch", "reload", "missing ticket"} {
		t.Run(change, func(t *testing.T) {
			h := pluginWaitFixture(t, "", "return nil", nil)
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			data, err := yaml.Marshal(h.cfg)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(configPath, data, 0600))
			cfg, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), configPath)
			require.NoError(t, err)
			plugins.Close()
			cfg.ApplyEnvOverrides()
			cfg.TicketsDir = h.tasksDir
			inputs := make(chan pluginwire.ProbeInput, 2)
			finish := make(chan struct{})
			fake := &fakePluginRegistry{probe: func(ctx context.Context, input pluginwire.ProbeInput) (pluginwire.ProbeResult, error) {
				inputs <- input
				select {
				case <-finish:
					return pluginwire.ProbeResult{Port: "fail", Output: "probe output"}, nil
				case <-ctx.Done():
					return pluginwire.ProbeResult{}, ctx.Err()
				}
			}}
			d := h.newDaemon(cfg, WithConfigPath(configPath), WithWorkflowWaitClock(newWorkflowWaitTestClock()), WithPluginRegistry(fake))
			parked := enterPluginWait(t, h, d, false)
			d.reconcileWorkflowWaits(t.Context())
			select {
			case input := <-inputs:
				require.Empty(t, input.BaseBranch)
			case <-time.After(5 * time.Second):
				t.Fatal("plugin was not called")
			}
			wantBase := ""
			path := filepath.Join(h.tasksDir, parked.ID+".md")
			switch change {
			case "base branch":
				wantBase = "new-base"
				require.NoError(t, d.UpdateTicket(parked.ID, web.UpdateTicketRequest{BaseBranch: &wantBase}))
			case "reload":
				require.NoError(t, d.reloadConfig())
			case "missing ticket":
				require.NoError(t, os.Rename(path, path+".away"))
			}
			close(finish)
			d.background.Wait()
			if change == "missing ticket" {
				require.NoFileExists(t, path)
				require.NoError(t, os.Rename(path+".away", path))
			}
			got := h.readTask(parked.ID + ".md")
			require.Equal(t, wantBase, got.BaseBranch)
			require.Equal(t, parked.GraphState, got.GraphState)
			discarded := pluginWaitAttempts(t, d, 1)[0]
			require.Equal(t, pluginwire.OK, discarded.Outcome)
			require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Discarded}, discarded.Resolution)
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			require.Len(t, inputs, 1)
			require.Equal(t, wantBase, (<-inputs).BaseBranch)
			require.Equal(t, "repair", h.readTask(parked.ID+".md").Stage)
			retry := pluginWaitAttempts(t, d, 2)[0]
			require.Equal(t, discarded.Trigger, retry.Trigger)
			require.NotEqual(t, discarded.TraceID, retry.TraceID)
			require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Released, Port: "fail"}, retry.Resolution)
		})
	}
}

func TestPluginWaitReloadChecksRequiredEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, need string
		accepted   bool
	}{
		{name: "new commit requirement", need: "commit"},
		{name: "new worktree requirement", need: "worktree"},
		{name: "accepted release before restart", need: "worktree", accepted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			need := tc.need
			h := pluginWaitFixture(t, "", "return {port = 'fail'}", nil)
			data, err := yaml.Marshal(h.cfg)
			require.NoError(t, err)
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(configPath, data, 0600))
			cfg, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), configPath)
			require.NoError(t, err)
			d := h.newDaemon(cfg, WithConfigPath(configPath), WithWorkflowWaitClock(newWorkflowWaitTestClock()))
			stop, err := d.startPlugins(t.Context(), cfg, plugins)
			require.NoError(t, err)
			t.Cleanup(stop)
			parked := enterPluginWait(t, h, d, need == "commit")
			var event *workflowEvent
			if tc.accepted {
				req := eventHumanRequest(&resultFixture{tkt: parked})
				req.Port = "pass"
				path := filepath.Join(h.tasksDir, parked.ID+".md")
				var eventPath string
				eventPath, event = manualReleaseEvent(t, d, parked, path, req)
				require.NoError(t, saveWorkflowEvent(eventPath, event))
			}
			scriptPath := filepath.Join(h.cfg.PluginsDir, "plugin.lua")
			script, err := os.ReadFile(scriptPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(scriptPath, []byte(strings.Replace(string(script), "needs = {}", "needs = {'"+need+"'}", 1)), 0600))
			if tc.accepted {
				cfg, runtimes, err := (configload.Loader{}).LoadPlugins(t.Context(), configPath)
				require.NoError(t, err)
				restarted := h.newDaemon(cfg, WithWorkflowWaitClock(d.workflowClock))
				stop, err := restarted.startPlugins(t.Context(), cfg, runtimes)
				require.NoError(t, err)
				t.Cleanup(stop)
				require.NoError(t, restarted.initialScan(h.tasksDir))
				for range 2 {
					restarted.reconcileWorkflowWaits(t.Context())
					restarted.background.Wait()
				}
				require.Equal(t, parked.GraphState, h.readTask(parked.ID+".md").GraphState)
				restarted.reconcileWorkflowEvents()
				got := h.readTask(parked.ID + ".md")
				require.Equal(t, "stop", got.Stage)
				require.Len(t, got.GraphState.WaitHistory, 1)
				require.Equal(t, event.Receipt, got.GraphState.WaitHistory[0].Receipt)
				require.Zero(t, restarted.plugins().List()[0].Calls)
				return
			}
			require.NoError(t, d.reloadConfig())
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			got := h.readTask(parked.ID + ".md")
			require.Equal(t, parked.Stage, got.Stage)
			require.True(t, got.GraphState.Wait.Disarmed)
			require.Contains(t, got.LastError, "requires a "+need)
			require.Contains(t, got.LastError, "workflow-restart")
			require.Zero(t, d.plugins().List()[0].Calls)
		})
	}
}

func TestPluginWaitOutputLimit(t *testing.T) {
	summary, output, truncated := pluginWaitOutput("summary\r\nignore", strings.Repeat("€", 6000))
	require.Equal(t, "summary", summary)
	require.True(t, truncated)
	require.Len(t, output, 16*1024-2)
	require.True(t, utf8.ValidString(output))
	require.True(t, strings.HasPrefix(output, "summary\n€"))
}
