package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

const (
	prLaunchID     = "tst-pull-request"
	prLaunchBranch = "feature/pull-request"
	prLaunchRepo   = "example-org/widget"
)

func prLaunchTicket(t *testing.T, h *testHarness, status, workflow string, inputs ticket.InputValues) *ticket.Ticket {
	t.Helper()
	tk, err := ticket.Parse(strings.NewReader(h.taskMD(prLaunchID, status, workflow)))
	require.NoError(t, err)
	require.NoError(t, tk.SetField("branch", prLaunchBranch))
	require.NoError(t, tk.SetField("base_branch", "main"))
	if inputs != nil {
		require.NoError(t, tk.SetField("inputs", inputs))
	}
	return tk
}

func prLaunchStore(t *testing.T, h *testHarness, tk *ticket.Ticket) {
	t.Helper()
	data, err := tk.Marshal()
	require.NoError(t, err)
	h.writeTicket(tk.ID+".md", string(data))
}

func configurePRLaunch(h *testHarness, workflow string) {
	def := h.cfg.Pipelines[workflow]
	def.Inputs = []config.InputDefinition{{ID: "pull_request", Type: config.InputGitHubPR, Required: true}}
	h.cfg.Pipelines[workflow] = def
	h.cfg.Projects = map[string]config.Project{"widget": {Path: h.repoDir, GitHubRepo: prLaunchRepo}}
}

func prLaunchInput(head string) ticket.GitHubPRInput {
	return ticket.GitHubPRInput{URL: "https://github.com/" + prLaunchRepo + "/pull/123", Number: 123,
		Repo: prLaunchRepo, Branch: prLaunchBranch, Base: "main", Head: head}
}

func TestPullRequestLaunchRefusesInvalidStoredInputs(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		explicit     bool
		edit         func(*testing.T, *testHarness, *ticket.Ticket, ticket.GitHubPRInput)
	}{
		{"automatic pickup missing PR", `requires input "pull_request"`, false, func(t *testing.T, _ *testHarness, tk *ticket.Ticket, _ ticket.GitHubPRInput) {
			require.NoError(t, tk.DeleteField("inputs"))
		}},
		{"explicit pickup PR from wrong input ID", `this ticket follows input "other"`, true, func(t *testing.T, _ *testHarness, tk *ticket.Ticket, pr ticket.GitHubPRInput) {
			require.NoError(t, tk.SetField("inputs", ticket.InputValues{"other": pr}))
		}},
		{"explicit pickup URL stored as text", `input "pull_request" must be github_pr`, true, func(t *testing.T, _ *testHarness, tk *ticket.Ticket, pr ticket.GitHubPRInput) {
			require.NoError(t, tk.SetField("inputs", ticket.InputValues{"pull_request": pr.URL}))
		}},
		{"PR repo disagrees with URL", "stored pull request URL", false, func(t *testing.T, _ *testHarness, tk *ticket.Ticket, pr ticket.GitHubPRInput) {
			pr.URL = "https://github.com/another/widget/pull/123"
			require.NoError(t, tk.SetField("inputs", ticket.InputValues{"pull_request": pr}))
		}},
		{"PR missing full head SHA", "full head commit SHA", false, func(t *testing.T, _ *testHarness, tk *ticket.Ticket, pr ticket.GitHubPRInput) {
			pr.Head = "abc123"
			require.NoError(t, tk.SetField("inputs", ticket.InputValues{"pull_request": pr}))
		}},
		{"ticket branch mismatch", "must match the stored pull request head and base", false, func(t *testing.T, _ *testHarness, tk *ticket.Ticket, _ ticket.GitHubPRInput) {
			require.NoError(t, tk.SetField("branch", "old-branch"))
		}},
		{"ticket base mismatch", "must match the stored pull request head and base", false, func(t *testing.T, _ *testHarness, tk *ticket.Ticket, _ ticket.GitHubPRInput) {
			require.NoError(t, tk.SetField("base_branch", "other-base"))
		}},
		{"path points to an unconfigured clone", "must match the configured project", false, func(t *testing.T, h *testHarness, tk *ticket.Ticket, _ ticket.GitHubPRInput) {
			path := filepath.Join(t.TempDir(), "other-clone")
			mustGit(t, h.repoDir, "clone", h.repoDir, path)
			require.NoError(t, tk.SetField("path", path))
		}},
		{"project origin changed", "origin fetch URL does not identify", false, func(t *testing.T, h *testHarness, _ *ticket.Ticket, _ ticket.GitHubPRInput) {
			mustGit(t, h.repoDir, "remote", "add", "origin", "https://github.com/another/widget.git")
		}},
		{"required text blank", `input "purpose" must be text`, false, func(t *testing.T, h *testHarness, tk *ticket.Ticket, _ ticket.GitHubPRInput) {
			def := h.cfg.Pipelines[tk.Pipeline]
			def.Inputs = []config.InputDefinition{{ID: "purpose", Type: config.InputText, Required: true}}
			h.cfg.Pipelines[tk.Pipeline] = def
			require.NoError(t, tk.SetField("inputs", ticket.InputValues{"purpose": "  "}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GIT_ALLOW_PROTOCOL", "file")
			h := newHarness(t)
			const workflow = "one-stage"
			configurePRLaunch(h, workflow)
			status := "todo"
			if tc.explicit {
				status = "open"
				h.cfg.AutoPickUp = new(false)
			}
			pr := prLaunchInput(eventTestGit(t, h.repoDir, "rev-parse", "HEAD"))
			tk := prLaunchTicket(t, h, status, workflow, ticket.InputValues{"pull_request": pr})
			tc.edit(t, h, tk, pr)
			prLaunchStore(t, h, tk)
			var launches atomic.Int32
			d := h.newDaemon(h.cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
				launches.Add(1)
				return process.Result{}, fmt.Errorf("unexpected runner launch")
			}))
			stop := startDaemon(t, d)
			defer stop()
			if tc.explicit {
				require.ErrorContains(t, d.RunTicket(prLaunchID), tc.reason)
				require.Equal(t, ticket.StatusOpen, h.readTask(prLaunchID+".md").Status)
			} else {
				got := h.waitForStatus(prLaunchID+".md", ticket.StatusPaused, 5*time.Second)
				require.Contains(t, got.LastError, tc.reason)
			}
			require.Zero(t, launches.Load())
			require.NoDirExists(t, d.worktrees.Path(h.repoName, prLaunchID))
		})
	}
}

func setupPRLaunchRemote(t *testing.T, h *testHarness) (origin, tip string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ALLOW_PROTOCOL", "file:ssh")
	root := t.TempDir()
	origin = filepath.Join(root, "origin.git")
	mustGit(t, h.repoDir, "clone", "--bare", h.repoDir, origin)
	mustGit(t, h.repoDir, "switch", "-c", prLaunchBranch)
	mustGit(t, h.repoDir, "commit", "--allow-empty", "-m", "pull request head")
	tip = eventTestGit(t, h.repoDir, "rev-parse", "HEAD")
	mustGit(t, h.repoDir, "push", origin, "HEAD:refs/heads/"+prLaunchBranch)
	mustGit(t, h.repoDir, "switch", "main")
	mustGit(t, h.repoDir, "branch", "-D", prLaunchBranch)
	mustGit(t, h.repoDir, "remote", "add", "origin", "git@github.com:"+prLaunchRepo+".git")
	ssh := filepath.Join(root, "fixture-ssh")
	require.NoError(t, os.WriteFile(ssh, []byte(`#!/bin/sh
[ "$1" = 'git@github.com' ] && [ "$2" = "git-upload-pack 'example-org/widget.git'" ] || exit 99
exec git upload-pack "$PR_TEST_ORIGIN"
`), 0o700))
	t.Setenv("GIT_SSH_VARIANT", "simple")
	t.Setenv("GIT_SSH_COMMAND", ssh)
	t.Setenv("PR_TEST_ORIGIN", origin)
	stubPRLookupGH(t)
	setPRLookupRepoReply(t, 123, "open", prLaunchRepo, prLaunchRepo, prLaunchBranch, "main", tip, "Test pull request", false)
	return origin, tip
}

func TestPullRequestLaunchRetryPreservesLocalWork(t *testing.T) {
	h := newHarness(t)
	const workflow = "retry-stage"
	configurePRLaunch(h, workflow)
	origin, tip := setupPRLaunchRemote(t, h)
	prLaunchStore(t, h, prLaunchTicket(t, h, "todo", workflow, ticket.InputValues{"pull_request": prLaunchInput(tip)}))

	runner := writeScript(t, fmt.Sprintf(`set -eu
[ "$(git branch --show-current)" = %q ]
if [ ! -f retry-notes ]; then
  [ "$(git rev-parse HEAD)" = %q ]
  git commit --allow-empty -m 'local work before retry'
  git rev-parse HEAD >retry-notes
  exit 1
fi
[ "$(git rev-parse HEAD)" = "$(git rev-parse --verify "$(head -n 1 retry-notes)")" ]
echo 'successful retry' >>retry-notes
`, prLaunchBranch, tip))
	h.cfg.Agents["agent1"] = config.Agent{Binary: runner}
	d := h.newDaemon(h.cfg)
	stop := startDaemon(t, d)
	defer stop()
	got := h.waitForStatus(prLaunchID+".md", ticket.StatusDone, 10*time.Second)
	path := d.worktrees.Path(h.repoName, prLaunchID)
	data, err := os.ReadFile(filepath.Join(path, "retry-notes"))
	require.NoError(t, err, "completion must keep an uncommitted file")
	localHead := eventTestGit(t, path, "rev-parse", "HEAD")
	require.Equal(t, localHead+"\nsuccessful retry\n", string(data))
	require.Equal(t, tip, eventTestGit(t, path, "rev-parse", "HEAD^"))

	require.NoError(t, os.Remove(filepath.Join(path, "retry-notes")))
	require.Eventually(t, func() bool {
		d.cleanupWorktree(testLogger(t), got)
		_, err := os.Stat(path)
		return os.IsNotExist(err)
	}, 5*time.Second, 100*time.Millisecond)
	require.Equal(t, localHead, eventTestGit(t, h.repoDir, "rev-parse", "refs/heads/"+prLaunchBranch))
	require.Equal(t, tip, eventTestGit(t, origin, "rev-parse", "refs/heads/"+prLaunchBranch))
}

func TestPullRequestLaunchRechecksCheckoutAfterStageStart(t *testing.T) {
	for _, tc := range []struct{ name, hook, reason string }{
		{"origin changed", "git remote set-url origin git@github.com:another-org/widget.git", "origin fetch URL does not identify"},
		{"head moved back", "git reset --soft HEAD^", "worktree no longer contains the current pull request commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			const workflow = "one-stage"
			configurePRLaunch(h, workflow)
			_, tip := setupPRLaunchRemote(t, h)
			prLaunchStore(t, h, prLaunchTicket(t, h, "todo", workflow, ticket.InputValues{"pull_request": prLaunchInput(tip)}))
			h.cfg.Hooks = config.Hooks{config.HookStageStart: {{Name: "change checkout", Run: tc.hook}}}
			var launches atomic.Int32
			d := h.newDaemon(h.cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
				launches.Add(1)
				return process.Result{}, fmt.Errorf("unexpected runner launch")
			}))
			stop := startDaemon(t, d)
			defer stop()
			got := h.waitForStatus(prLaunchID+".md", ticket.StatusPaused, 5*time.Second)
			require.Contains(t, got.LastError, tc.reason)
			require.Zero(t, launches.Load())
			require.DirExists(t, d.worktrees.Path(h.repoName, prLaunchID))
		})
	}
}

func TestPullRequestLaunchChecksLiveStateBeforeCheckout(t *testing.T) {
	for _, tc := range []struct{ name, state, base, reason string }{
		{"closed", "closed", "main", "PR #123 is closed"},
		{"retargeted", "open", "release", "head or base branch changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			const workflow = "one-stage"
			configurePRLaunch(h, workflow)
			_, tip := setupPRLaunchRemote(t, h)
			setPRLookupRepoReply(t, 123, tc.state, prLaunchRepo, prLaunchRepo, prLaunchBranch, tc.base, tip, "Test pull request", false)
			prLaunchStore(t, h, prLaunchTicket(t, h, "todo", workflow, ticket.InputValues{"pull_request": prLaunchInput(tip)}))
			var launches atomic.Int32
			d := h.newDaemon(h.cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
				launches.Add(1)
				return process.Result{}, fmt.Errorf("unexpected runner launch")
			}))
			stop := startDaemon(t, d)
			defer stop()
			got := h.waitForStatus(prLaunchID+".md", ticket.StatusPaused, 5*time.Second)
			require.Contains(t, got.LastError, tc.reason)
			require.Zero(t, launches.Load())
			require.NoDirExists(t, d.worktrees.Path(h.repoName, prLaunchID))
		})
	}
}

const handoverSourceID = "tst-source"

// storeHandoverSource saves a ticket whose checkout of the pull request branch
// holds an ignored file, as an agent's dependency install would leave it.
func storeHandoverSource(t *testing.T, h *testHarness, status, tip string, record bool) string {
	t.Helper()
	tk, err := ticket.Parse(strings.NewReader(h.taskMD(handoverSourceID, status, "one-stage")))
	require.NoError(t, err)
	require.NoError(t, tk.SetField("branch", prLaunchBranch))
	prLaunchStore(t, h, tk)
	path := filepath.Join(h.wtDir, h.repoName, handoverSourceID)
	mustGit(t, h.repoDir, "worktree", "add", "-b", prLaunchBranch, path, tip)
	common, err := worktree.CommonDir(h.repoDir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(common, "info", "exclude"), []byte("node_modules/\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(path, "node_modules"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(path, "node_modules", "pkg"), []byte("installed\n"), 0o600))
	if record {
		require.NoError(t, rememberTicketCheckout(h.cfg, worktree.CreateOpts{RepoPath: h.repoDir, TaskID: handoverSourceID, Branch: prLaunchBranch}, path))
	}
	return path
}

func TestPullRequestLaunchTakesOverDoneTicketCheckout(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		noRecord     bool
		// change runs in the source checkout before the daemon starts.
		change func(t *testing.T, path string)
		// reason is why the source keeps its checkout; empty when it hands it over.
		reason string
	}{
		{name: "done ticket with ignored files", status: "done"},
		{name: "ticket in human review", status: "human_review", reason: "Only a Done ticket hands over its checkout"},
		{name: "untracked file", status: "done", change: func(t *testing.T, path string) {
			require.NoError(t, os.WriteFile(filepath.Join(path, "notes"), []byte("unfinished\n"), 0o600))
		}, reason: "uncommitted changes or untracked files"},
		{name: "checkout without record", status: "done", noRecord: true, reason: "no record that ticket " + handoverSourceID + " made this checkout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			const workflow = "one-stage"
			configurePRLaunch(h, workflow)
			_, tip := setupPRLaunchRemote(t, h)
			source := storeHandoverSource(t, h, tc.status, tip, !tc.noRecord)
			if tc.change != nil {
				tc.change(t, source)
			}
			prLaunchStore(t, h, prLaunchTicket(t, h, "todo", workflow, ticket.InputValues{"pull_request": prLaunchInput(tip)}))
			runner := writeScript(t, fmt.Sprintf(`set -eu
[ "$(git branch --show-current)" = %q ]
[ "$(basename "$PWD")" = %q ]
[ -f node_modules/pkg ]
`, prLaunchBranch, prLaunchID))
			h.cfg.Agents["agent1"] = config.Agent{Binary: runner}
			d := h.newDaemon(h.cfg)
			stop := startDaemon(t, d)
			defer stop()
			path := d.pullRequestCheckoutPath(h.repoName, prLaunchID)

			if tc.reason != "" {
				got := h.waitForStatus(prLaunchID+".md", ticket.StatusPaused, 10*time.Second)
				require.Contains(t, got.LastError, "outside this ticket's worktree")
				require.Contains(t, got.LastError, tc.reason)
				require.DirExists(t, source)
				require.NoDirExists(t, path)
				return
			}
			got := h.waitForStatus(prLaunchID+".md", ticket.StatusDone, 10*time.Second)
			require.Contains(t, got.Body, "Took over the checkout of Done ticket "+handoverSourceID)
			require.NoDirExists(t, source)
			require.FileExists(t, filepath.Join(path, "node_modules", "pkg"))
			own, err := readTicketCheckout(h.cfg, prLaunchID)
			require.NoError(t, err)
			require.Equal(t, path, own.Path)
			gone, err := readTicketCheckout(h.cfg, handoverSourceID)
			require.NoError(t, err)
			require.Nil(t, gone, "the source no longer owns a checkout")
			require.Contains(t, h.readTask(handoverSourceID+".md").Body, "Ticket "+prLaunchID+" took over this ticket's checkout")
		})
	}
}
