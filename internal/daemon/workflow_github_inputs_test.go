package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket/app"
)

func TestGitHubPackageDeliveryInput(t *testing.T) {
	for _, tc := range []struct {
		name, repo string
		pr, reject bool
	}{
		{name: "commit", repo: "github.com/owner/repo"},
		{name: "pull request", repo: "github.com/owner/repo", pr: true},
		{name: "fork with the same commit", repo: "github.com/fork/repo", pr: true, reject: true},
		{name: "different host", repo: "git.example/owner/repo", pr: true, reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testGitHubPackageDeliveryInput(t, tc.repo, tc.pr, tc.reject)
		})
	}
}

func testGitHubPackageDeliveryInput(t *testing.T, repo string, pr, reject bool) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	h.cfg.TmuxSession = "kontora-test-" + newSessionID()
	h.cfg.PluginsDir = t.TempDir()
	path, err := filepath.Abs("../../plugins/github/plugin.lua")
	require.NoError(t, err)
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	require.NoError(t, os.WriteFile(gh, []byte(`#!/bin/sh
[ "$GH_CONFIG_DIR" = "${0%/*}" ] || exit 98
printf '%s\n' "$3 $4" >> "$0.calls"
case "$1 $4" in
  'api '*/check-runs\?*) /bin/cat "$0.response";;
  'api '*/statuses\?*) printf '[]';;
  *) exit 99;;
esac
`), 0o700))
	require.NoError(t, os.WriteFile(gh+".response", []byte(`[{"name":"lint","status":"queued"}]`), 0o600))
	// Use a different key so the legacy github/checks adapter cannot supply the commit.
	h.cfg.Plugins = map[string]config.Plugin{"ci": {
		Package: path, Grants: []string{"exec:*"}, With: []byte(fmt.Sprintf(`{"gh":%q,"gh_config_dir":%q}`, gh, dir)),
	}}
	configurePluginWait(h, "ci/checks", fmt.Sprintf(`{"repo":%q}`, repo), nil)
	graph := h.cfg.Pipelines["plugin"].Graph
	graph.Nodes[0].Inputs = []string{"delivery.commit"}
	graph.Entry = "publish"
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "publish", Type: "agent", Agent: "agent1", Stage: "step2"})
	graph.Edges = append(graph.Edges, conditionTestEdge("publish", "complete", "checks"))
	clock := newWorkflowWaitTestClock()
	d := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		sha := eventTestGit(t, p.Dir, "rev-parse", "HEAD")
		mustGit(t, p.Dir, "commit", "--allow-empty", "-m", "Local work before wait entry")
		outputs := &runoutput.Outputs{Commit: runoutput.Commit{SHA: sha, Subject: "Published"}}
		if pr {
			mustGit(t, p.Dir, "remote", "add", "origin", "https://github.com/owner/repo.git")
			outputs.PullRequest = runoutput.PullRequest{URL: "https://github.com/Owner/Repo/pull/42", BaseBranch: "main",
				HeadBranch: eventTestGit(t, p.Dir, "branch", "--show-current"), HeadSHA: sha}
		}
		return workflowWaitTestResult(clock, 0), publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "Published", Outputs: outputs})
	}))
	const id = pluginWaitTestID
	h.writeTicket(id+".md", h.taskMD(id, "todo", "plugin"))
	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(t.Context(), id)
	parked := h.readTask(id + ".md")
	w := workflowWait(parked)
	require.NotNil(t, w, parked.LastError)
	require.False(t, w.Disarmed, parked.LastError)
	require.False(t, w.DeliveryCommitRequired)
	require.NotNil(t, w.Inputs)
	require.Equal(t, []string{"delivery.commit"}, w.Inputs.Bindings)
	if pr {
		require.Equal(t, "github.com/owner/repo", w.Inputs.DeliveryRepository)
		for _, changed := range []string{"", "github.com/fork/repo"} {
			edited := parked.Clone()
			edited.GraphState.Wait.Inputs.DeliveryRepository = changed
			require.ErrorContains(t, app.ValidateWorkflowWaitEvidence(graph, edited, edited.GraphState), "delivery pull request")
		}
	} else {
		require.Empty(t, w.Inputs.DeliveryRepository)
	}
	require.Nil(t, w.Inputs.Outputs)
	sha := parked.History[0].Outputs.Commit.SHA
	require.Equal(t, sha, w.RequiredCommit)
	require.NotEqual(t, sha, eventTestGit(t, w.Worktree, "rev-parse", "HEAD"))
	d.reconcileWorkflowWaits(t.Context())
	d.background.Wait()
	pending := h.readTask(id + ".md")
	if reject {
		require.True(t, pending.GraphState.Wait.Disarmed, pending.LastError)
		require.Contains(t, pending.LastError, "with.repo must match the delivery pull request repository github.com/owner/repo")
		require.NoFileExists(t, gh+".calls")
		return
	}
	require.Equal(t, "1 of 1 checks running", pending.GraphState.Wait.ProbeSummary, pending.GraphState.Wait.ProbeError)
	require.Len(t, pending.GraphState.Transitions, 1)
	require.Nil(t, pending.GraphState.Transitions[0].Outputs)

	mustGit(t, w.Worktree, "commit", "--allow-empty", "-m", "Local work after wait entry")
	require.NoError(t, os.WriteFile(gh+".response", []byte(`[{"name":"lint","status":"completed","conclusion":"success"}]`), 0o600))
	restarted := startPluginWaitTestDaemon(t, h, WithWorkflowWaitClock(clock))
	require.NoError(t, restarted.initialScan(h.tasksDir))
	clock.Advance(w.Poll)
	restarted.reconcileWorkflowWaits(t.Context())
	restarted.background.Wait()
	got := h.readTask(id + ".md")
	require.Equal(t, "stop", got.Stage, got.LastError)
	require.Len(t, got.GraphState.WaitHistory, 1)
	require.Equal(t, w.Inputs, got.GraphState.WaitHistory[0].Inputs)
	require.Equal(t, w.Deadline, got.GraphState.WaitHistory[0].Deadline)
	require.Len(t, got.GraphState.Transitions, 2)
	require.Equal(t, &runoutput.Outputs{CI: []runoutput.CIRun{{
		Name: "GitHub checks", SHA: sha, Status: "passed", URL: "https://github.com/owner/repo/commit/" + sha,
	}}}, got.GraphState.Transitions[1].Outputs)
	calls, err := os.ReadFile(gh + ".calls")
	require.NoError(t, err)
	prefix := "github.com repos/owner/repo/commits/" + sha
	probe := prefix + "/check-runs?per_page=100&page=1&filter=latest\n" + prefix + "/statuses?per_page=100&page=1\n"
	require.Equal(t, probe+probe, string(calls))
}
