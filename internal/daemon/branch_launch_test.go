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
)

const branchLaunchID = "tst-branch-input"

func configureBranchLaunch(h *testHarness, workflow string) {
	def := h.cfg.Pipelines[workflow]
	def.Inputs = []config.InputDefinition{{ID: "target", Type: config.InputGitBranch, Required: true}}
	h.cfg.Pipelines[workflow] = def
	h.cfg.Projects = map[string]config.Project{"local": {Path: h.repoDir}}
}

// storeBranchLaunch saves a ticket with the branch input the lookup returns now.
func storeBranchLaunch(t *testing.T, h *testHarness, workflow string) ticket.GitBranchInput {
	t.Helper()
	lookup := lookupBranch(context.Background(), h.cfg, "local", testInputBranch, "", nil)
	require.Equal(t, "found", lookup.Status, lookup.Error)
	input := gitBranchInput(lookup.Branch)
	tk, err := ticket.Parse(strings.NewReader(h.taskMD(branchLaunchID, "todo", workflow)))
	require.NoError(t, err)
	require.NoError(t, tk.SetField("branch", input.Branch))
	require.NoError(t, tk.SetField("base_branch", input.Base))
	require.NoError(t, tk.SetField("inputs", ticket.InputValues{"target": input}))
	data, err := tk.Marshal()
	require.NoError(t, err)
	h.writeTicket(tk.ID+".md", string(data))
	return input
}

func TestBranchLaunchStartsAtLocalTipAndRetryKeepsWork(t *testing.T) {
	h := newHarness(t)
	const workflow = "retry-stage"
	configureBranchLaunch(h, workflow)
	origin, tip := addBranchOrigin(t, h.repoDir)
	input := storeBranchLaunch(t, h, workflow)
	require.Equal(t, ticket.BranchSourceLocal, input.Source)

	runner := writeScript(t, fmt.Sprintf(`set -eu
[ "$(git branch --show-current)" = %q ]
git cat-file -e %s^{commit}
if [ ! -f retry-notes ]; then
  [ "$(git rev-parse HEAD)" = %q ]
  git -c user.name=T -c user.email=t@example.invalid commit --allow-empty -m 'local work before retry'
  git rev-parse HEAD >retry-notes
  exit 1
fi
[ "$(git rev-parse HEAD)" = "$(head -n 1 retry-notes)" ]
echo 'successful retry' >>retry-notes
`, testInputBranch, input.BaseSHA, tip))
	h.cfg.Agents["agent1"] = config.Agent{Binary: runner}
	d := h.newDaemon(h.cfg)
	stop := startDaemon(t, d)
	defer stop()
	got := h.waitForStatus(branchLaunchID+".md", ticket.StatusDone, 10*time.Second)
	path := d.worktrees.Path(h.repoName, branchLaunchID)
	data, err := os.ReadFile(filepath.Join(path, "retry-notes"))
	require.NoError(t, err)
	localHead := eventTestGit(t, path, "rev-parse", "HEAD")
	require.Equal(t, localHead+"\nsuccessful retry\n", string(data))
	require.Equal(t, tip, eventTestGit(t, path, "rev-parse", "HEAD^"))

	require.NoError(t, os.Remove(filepath.Join(path, "retry-notes")))
	require.Eventually(t, func() bool {
		d.cleanupWorktree(testLogger(t), got)
		_, err := os.Stat(path)
		return os.IsNotExist(err)
	}, 5*time.Second, 100*time.Millisecond)
	require.Equal(t, localHead, eventTestGit(t, h.repoDir, "rev-parse", "refs/heads/"+testInputBranch), "cleanup keeps the branch")
	require.Empty(t, eventTestGit(t, origin, "for-each-ref", "refs/heads/"+testInputBranch), "Kontora does not publish the branch")
	require.Equal(t, "main", eventTestGit(t, h.repoDir, "branch", "--show-current"))
}

func TestBranchLaunchPausesBeforeRunner(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		// change runs after the input is saved and before the daemon starts.
		change   func(t *testing.T, h *testHarness)
		hook     string
		worktree bool
	}{
		{name: "local branch moved", reason: "moved or was deleted", change: func(t *testing.T, h *testHarness) {
			commitOnBranch(t, h.repoDir, testInputBranch, testInputBranch)
		}},
		{name: "local branch deleted", reason: "moved or was deleted", change: func(t *testing.T, h *testHarness) {
			mustGit(t, h.repoDir, "branch", "-D", testInputBranch)
		}},
		{name: "branch checked out elsewhere", reason: "outside this ticket's worktree", change: func(t *testing.T, h *testHarness) {
			mustGit(t, h.repoDir, "worktree", "add", filepath.Join(t.TempDir(), "other"), testInputBranch)
		}},
		{name: "ticket branch edited by hand", reason: "must match the stored branch input", change: func(t *testing.T, h *testHarness) {
			tk := h.readTask(branchLaunchID + ".md")
			require.NoError(t, tk.SetField("branch", "other"))
			data, err := tk.Marshal()
			require.NoError(t, err)
			h.writeTicket(branchLaunchID+".md", string(data))
		}},
		{name: "hook moves head back", reason: "starting commit", hook: "git reset --soft HEAD^", worktree: true},
		{name: "hook switches branch", reason: "expected refs/heads/" + testInputBranch, hook: "git switch -c hook-branch", worktree: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			const workflow = "one-stage"
			configureBranchLaunch(h, workflow)
			addBranchOrigin(t, h.repoDir)
			storeBranchLaunch(t, h, workflow)
			before := eventTestGit(t, h.repoDir, "for-each-ref", "refs/heads")
			if tc.change != nil {
				tc.change(t, h)
				before = eventTestGit(t, h.repoDir, "for-each-ref", "refs/heads")
			}
			if tc.hook != "" {
				h.cfg.Hooks = config.Hooks{config.HookStageStart: {{Name: "change checkout", Run: tc.hook}}}
			}
			var launches atomic.Int32
			d := h.newDaemon(h.cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
				launches.Add(1)
				return process.Result{}, fmt.Errorf("unexpected runner launch")
			}))
			stop := startDaemon(t, d)
			defer stop()
			got := h.waitForStatus(branchLaunchID+".md", ticket.StatusPaused, 5*time.Second)
			require.Contains(t, got.LastError, tc.reason)
			require.Zero(t, launches.Load())
			if tc.worktree {
				require.DirExists(t, d.worktrees.Path(h.repoName, branchLaunchID))
				return
			}
			require.NoDirExists(t, d.worktrees.Path(h.repoName, branchLaunchID))
			require.Equal(t, before, eventTestGit(t, h.repoDir, "for-each-ref", "refs/heads"), "a refused launch keeps every branch")
		})
	}
}
