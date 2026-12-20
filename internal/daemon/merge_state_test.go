package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func mergeStateFixture(t *testing.T, status, branch string) *testHarness {
	t.Helper()
	h := newHarness(t)
	mustGit(t, h.repoDir, "switch", "-c", "kontora/work")
	require.NoError(t, os.WriteFile(filepath.Join(h.repoDir, "work.txt"), []byte("ticket work\n"), 0o600))
	mustGit(t, h.repoDir, "add", "work.txt")
	mustGit(t, h.repoDir, "commit", "-m", "ticket work")
	mustGit(t, h.repoDir, "switch", "main")
	body := h.taskMD("tst-merge", status, "one-stage")
	if branch != "" {
		body = strings.Replace(body, "---\n# ", "branch: "+branch+"\n---\n# ", 1)
	}
	h.writeTicket("tst-merge.md", body)
	return h
}

func TestRefreshMergeStates(t *testing.T) {
	for _, tc := range []struct {
		name, status, branch, initial string
		change                        string
		after                         string
		event                         bool
	}{
		{name: "ahead", status: "done", branch: "kontora/work", initial: "unmerged"},
		{name: "merge", status: "done", branch: "kontora/work", initial: "unmerged", change: "merge", after: "merged", event: true},
		{name: "human review", status: "human_review", branch: "kontora/work"},
		{name: "branchless", status: "done"},
		{name: "base edit", status: "done", branch: "kontora/work", initial: "unmerged", change: "base", event: true},
		{name: "leaves done", status: "done", branch: "kontora/work", initial: "unmerged", change: "status"},
		{name: "ref disappears", status: "done", branch: "kontora/work", initial: "unmerged", change: "delete", event: true},
		{name: "ticket branch checked out", status: "done", branch: "kontora/work", initial: "unmerged", change: "checkout", event: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := mergeStateFixture(t, tc.status, tc.branch)
			d := h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))
			const id = "tst-merge"
			assertState := func(want string) {
				t.Helper()
				info, err := d.GetTicket(id)
				require.NoError(t, err)
				require.Equal(t, want, info.MergeState)
				if want != "" {
					require.Equal(t, "main", info.MergeTarget)
					return
				}
				body, err := json.Marshal(info)
				require.NoError(t, err)
				require.NotContains(t, string(body), `"merge_state"`)
				require.NotContains(t, string(body), `"merge_target"`)
			}
			d.refreshMergeStates(t.Context())
			assertState(tc.initial)
			events, unsubscribe := d.Subscribe()
			defer unsubscribe()
			switch tc.change {
			case "merge":
				mustGit(t, h.repoDir, "merge", "--ff-only", "kontora/work")
			case "delete":
				mustGit(t, h.repoDir, "branch", "-D", "kontora/work")
			case "checkout":
				mustGit(t, h.repoDir, "switch", "kontora/work")
			case "base":
				d.mu.Lock()
				d.tickets[id].ticket.BaseBranch = "missing"
				d.installTicketLocked(id, d.tickets[id])
				d.mu.Unlock()
				assertState("")
			case "status":
				d.mu.Lock()
				d.tickets[id].ticket.Status = ticket.StatusHumanReview
				d.installTicketLocked(id, d.tickets[id])
				d.mu.Unlock()
			}
			d.refreshMergeStates(t.Context())
			want := tc.after
			if tc.change == "" {
				want = tc.initial
			}
			assertState(want)
			if tc.event {
				select {
				case ev := <-events:
					require.Equal(t, "ticket_updated", ev.Type)
					require.Equal(t, id, ev.Ticket.ID)
					require.Equal(t, want, ev.Ticket.MergeState)
				default:
					t.Fatal("missing ticket_updated")
				}
			}
			d.refreshMergeStates(t.Context())
			require.Empty(t, events)
		})
	}
}

func TestRefreshMergeStatesViaEpic(t *testing.T) {
	for _, tc := range []struct {
		name, target                               string
		includesChild, editSquash, viaEpic, rewind bool
	}{
		{name: "squash then rewind epic", target: "main", includesChild: true, viaEpic: true, rewind: true},
		{name: "squash to epic delivery base", target: "release", includesChild: true, viaEpic: true},
		{name: "child not in epic", target: "main"},
		{name: "epic title alone", target: "main", includesChild: true, editSquash: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id, parent = "tst-merge", "tst-epic"
			h := mergeStateFixture(t, "done", "kontora/work")
			child := h.epicChildMD(id, "done", parent, "2026-01-01T00:00:00Z")
			h.writeTicket(id+".md", strings.Replace(child, "---\n# ", "branch: kontora/work\nbase_branch: main\n---\n# ", 1))
			epic := h.agentEpicMD(parent, "human_review", id)
			h.writeTicket(parent+".md", strings.Replace(epic, "---\n# ", "branch: kontora/epic\nbase_branch: "+tc.target+"\n---\n# ", 1))
			if tc.target != "main" {
				mustGit(t, h.repoDir, "branch", tc.target)
			}
			mustGit(t, h.repoDir, "switch", "-c", "kontora/epic")
			require.NoError(t, os.WriteFile(filepath.Join(h.repoDir, "epic.txt"), []byte("epic work\n"), 0o600))
			mustGit(t, h.repoDir, "add", "epic.txt")
			mustGit(t, h.repoDir, "commit", "-m", "epic work")
			if tc.includesChild {
				mustGit(t, h.repoDir, "merge", "--no-ff", "-m", "Integrate child", "kontora/work")
			}
			mustGit(t, h.repoDir, "switch", tc.target)
			d := h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))
			assertState := func(state, target string, viaEpic bool) {
				t.Helper()
				info, err := d.GetTicket(id)
				require.NoError(t, err)
				require.Equal(t, state, info.MergeState)
				require.Equal(t, target, info.MergeTarget)
				require.Equal(t, viaEpic, info.MergeViaEpic)
			}
			d.refreshMergeStates(t.Context())
			assertState("unmerged", "main", false)
			events, unsubscribe := d.Subscribe()
			defer unsubscribe()

			mustGit(t, h.repoDir, "merge", "--squash", "kontora/epic")
			title := "Deliver epic work"
			if tc.editSquash {
				require.NoError(t, os.WriteFile(filepath.Join(h.repoDir, "epic.txt"), []byte("edited at merge\n"), 0o600))
				mustGit(t, h.repoDir, "add", "epic.txt")
				title = "Integrate child"
			}
			mustGit(t, h.repoDir, "commit", "-m", title)
			d.refreshMergeStates(t.Context())
			if tc.viaEpic {
				assertState("merged", tc.target, true)
				select {
				case ev := <-events:
					require.Equal(t, "ticket_updated", ev.Type)
					require.Equal(t, id, ev.Ticket.ID)
					require.True(t, ev.Ticket.MergeViaEpic)
				default:
					t.Fatal("missing ticket_updated")
				}
			} else {
				assertState("unmerged", "main", false)
			}
			if tc.rewind {
				mustGit(t, h.repoDir, "branch", "-f", "kontora/epic", "HEAD^")
				d.refreshMergeStates(t.Context())
				assertState("unmerged", "main", false)
			}
		})
	}
}

func addMergeDelivery(tk *ticket.Ticket, outputs runoutput.Outputs) {
	tk.GraphState = &ticket.GraphState{ExecutionID: "delivery", DefinitionFingerprint: "definition"}
	tk.History = append(tk.History, ticket.HistoryEntry{
		WorkflowExecutionID: "delivery", DefinitionFingerprint: "definition", Stage: "push",
		InvocationID: "push-invocation", NodeVisitID: "delivery.1", RunOutcome: ticket.RunOutcomeComplete, Outputs: &outputs,
	})
}

func TestRefreshMergeStatesSavedCommit(t *testing.T) {
	for _, tc := range []struct {
		name, integration, source, want string
		live                            bool
	}{
		{name: "ancestry", integration: "merge", source: "commit", want: "merged"},
		{name: "patch", integration: "squash", source: "PR", want: "merged"},
		{name: "title alone", integration: "title", source: "commit", want: "unmerged"},
		{name: "no report", integration: "merge"},
		{name: "missing object", integration: "merge", source: "missing"},
		{name: "imported", integration: "merge", source: "imported"},
		{name: "previous execution", integration: "merge", source: "previous"},
		{name: "adopted definition", integration: "merge", source: "adopted", want: "merged"},
		{name: "live tip takes precedence", integration: "merge", source: "commit", want: "unmerged", live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := mergeStateFixture(t, "done", "kontora/work")
			d := h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))
			const id = "tst-merge"
			tk := d.tickets[id].ticket
			sha := eventTestGit(t, h.repoDir, "rev-parse", "kontora/work")
			if tc.source != "" {
				outputs := runoutput.Outputs{Commit: runoutput.Commit{SHA: sha, Subject: "ticket work"}}
				switch tc.source {
				case "PR":
					outputs = runoutput.Outputs{PullRequest: runoutput.PullRequest{URL: prTestURL, HeadBranch: tk.Branch, BaseBranch: "main", HeadSHA: sha}}
				case "missing":
					outputs.Commit.SHA = prTestSHA
				}
				addMergeDelivery(tk, outputs)
				switch tc.source {
				case "imported":
					tk.ImportedHistoryCount = 1
				case "previous":
					tk.GraphState.ExecutionID = "new-execution"
				case "adopted":
					tk.GraphState.DefinitionFingerprint = "new-definition"
				}
			}
			switch tc.integration {
			case "merge":
				mustGit(t, h.repoDir, "merge", "--ff-only", "kontora/work")
			case "squash":
				mustGit(t, h.repoDir, "merge", "--squash", "kontora/work")
				mustGit(t, h.repoDir, "commit", "-m", "squashed work")
			case "title":
				mustGit(t, h.repoDir, "commit", "--allow-empty", "-m", "ticket work (#42)")
			}
			if tc.live {
				mustGit(t, h.repoDir, "switch", "kontora/work")
				require.NoError(t, os.WriteFile(filepath.Join(h.repoDir, "work.txt"), []byte("new changes\n"), 0o600))
				mustGit(t, h.repoDir, "commit", "-am", "new work")
				mustGit(t, h.repoDir, "switch", "main")
			} else {
				mustGit(t, h.repoDir, "branch", "-D", "kontora/work")
			}
			d.refreshMergeStates(t.Context())
			info, err := d.GetTicket(id)
			require.NoError(t, err)
			require.Equal(t, tc.want, info.MergeState)
			if tc.want != "" {
				require.Equal(t, "main", info.MergeTarget)
			}
		})
	}
}

func mergeStatePRFixture(t *testing.T) (*testHarness, *Daemon, string) {
	t.Helper()
	h := mergeStateFixture(t, "done", "kontora/work")
	h.cfg.Projects = map[string]config.Project{"project": {Path: h.repoDir, GitHubRepo: "example/repo"}}
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	tk := d.tickets["tst-merge"].ticket
	sha := eventTestGit(t, h.repoDir, "rev-parse", tk.Branch)
	addMergeDelivery(tk, runoutput.Outputs{PullRequest: runoutput.PullRequest{
		URL: prTestURL, HeadBranch: tk.Branch, BaseBranch: "release", HeadSHA: sha,
	}})
	return h, d, sha
}

func TestRefreshMergeStatesSavedPR(t *testing.T) {
	for _, tc := range []struct {
		name, change, want, localTarget string
		noRequest                       bool
	}{
		{name: "edited squash before local refs update", change: "squash", want: "merged"},
		{name: "deleted branch with verified PR", change: "deleted", want: "merged"},
		{name: "open", change: "open", want: "unmerged"},
		{name: "closed unmerged", change: "closed", want: "unmerged"},
		{name: "head SHA changed", change: "sha", want: "unmerged"},
		{name: "head branch changed", change: "head", want: "unmerged"},
		{name: "base changed", change: "base", want: "unmerged"},
		{name: "base repo changed", change: "repo", want: "unmerged"},
		{name: "fork", change: "fork", want: "unmerged"},
		{name: "PR number changed", change: "number", want: "unmerged"},
		{name: "GitHub error", change: "error", want: "unmerged"},
		{name: "explicit ticket base differs", change: "ticket-base", want: "unmerged", noRequest: true},
		{name: "matching tracking base", change: "tracking", want: "merged"},
		{name: "remapped tracking base", change: "remapped-tracking", want: "merged"},
		{name: "tracking base from another repo", change: "other-remote", want: "unmerged", localTarget: "origin/release", noRequest: true},
		{name: "tracking base from another branch", change: "other-branch", want: "unmerged", localTarget: "origin/release", noRequest: true},
		{name: "tracking base excluded by remote", change: "excluded", want: "unmerged", localTarget: "origin/release", noRequest: true},
		{name: "ambiguous tracking base", change: "ambiguous", want: "unmerged", localTarget: "origin/release", noRequest: true},
		{name: "local branch shadows tracking base", change: "local-base", want: "unmerged", localTarget: "origin/release", noRequest: true},
		{name: "literal local base matches PR", change: "literal-base", want: "merged"},
		{name: "different configured checkout", change: "project", want: "unmerged", noRequest: true},
		{name: "different checkout through symlink parent", change: "symlink-parent", want: "unmerged", noRequest: true},
		{name: "linked worktree shares project checkout", change: "worktree", want: "merged"},
		{name: "local branch advanced", change: "local", want: "unmerged", noRequest: true},
		{name: "previous execution", change: "previous", want: "unmerged", noRequest: true},
		{name: "imported report", change: "imported", want: "unmerged", noRequest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := stubPRLookupGH(t)
			h, d, sha := mergeStatePRFixture(t)
			const id = "tst-merge"
			tk := d.tickets[id].ticket
			state, head, base, headRepo, baseRepo := "closed", tk.Branch, "release", "example/repo", "example/repo"
			merged, number := true, 42
			switch tc.change {
			case "squash":
				mustGit(t, h.repoDir, "switch", "-c", "github-release")
				mustGit(t, h.repoDir, "merge", "--squash", tk.Branch)
				require.NoError(t, os.WriteFile(filepath.Join(h.repoDir, "work.txt"), []byte("edited at merge\n"), 0o600))
				mustGit(t, h.repoDir, "commit", "-am", "edited squash")
				mustGit(t, h.repoDir, "switch", "main")
			case "deleted":
				mustGit(t, h.repoDir, "branch", "-D", tk.Branch)
			case "open":
				state, merged = "open", false
			case "closed":
				merged = false
			case "sha":
				sha = prTestSHA2
			case "head":
				head = "kontora/other"
			case "base":
				base = "main"
			case "repo":
				baseRepo = "another/repo"
			case "fork":
				headRepo = "another/repo"
			case "number":
				number++
			case "error":
				t.Setenv("KONTORA_TEST_PR_ERROR", "gh: server error (HTTP 500)")
			case "ticket-base":
				tk.BaseBranch = "main"
			case "tracking", "remapped-tracking", "other-remote", "other-branch", "excluded", "ambiguous", "local-base", "literal-base":
				setupPRTrackingBase(t, h.repoDir, tk, tc.change)
				base = tk.History[0].Outputs.PullRequest.BaseBranch
			case "project":
				cfg := *h.cfg
				cfg.Projects = map[string]config.Project{"project": {Path: t.TempDir(), GitHubRepo: "example/repo"}}
				d.cfg.Store(&cfg)
			case "symlink-parent":
				other := t.TempDir()
				clone := filepath.Join(other, filepath.Base(h.repoDir))
				mustGit(t, h.repoDir, "clone", "--single-branch", h.repoDir, clone)
				sibling := filepath.Join(other, "subdir")
				require.NoError(t, os.Mkdir(sibling, 0o700))
				link := filepath.Join(filepath.Dir(h.repoDir), "link")
				require.NoError(t, os.Symlink(sibling, link))
				tk.Path = link + "/../" + filepath.Base(h.repoDir)
			case "worktree":
				tk.Path = filepath.Join(t.TempDir(), "linked")
				mustGit(t, h.repoDir, "worktree", "add", "--detach", tk.Path, "main")
			case "local":
				mustGit(t, h.repoDir, "switch", tk.Branch)
				mustGit(t, h.repoDir, "commit", "--allow-empty", "-m", "new head")
				mustGit(t, h.repoDir, "switch", "main")
			case "previous":
				tk.GraphState.ExecutionID = "new-execution"
			case "imported":
				tk.ImportedHistoryCount = 1
			}
			setPRLookupRepoReply(t, number, state, headRepo, baseRepo, head, base, sha, "Delivery", merged)
			d.refreshMergeStates(t.Context())
			info, err := d.GetTicket(id)
			require.NoError(t, err)
			require.Equal(t, tc.want, info.MergeState)
			switch tc.want {
			case "merged":
				require.Equal(t, base, info.MergeTarget)
			case "unmerged":
				wantTarget := tc.localTarget
				if wantTarget == "" {
					wantTarget = "main"
				}
				require.Equal(t, wantTarget, info.MergeTarget)
			default:
				require.Empty(t, info.MergeTarget)
			}
			if tc.noRequest {
				require.NoFileExists(t, capture)
			} else {
				require.FileExists(t, capture)
			}
		})
	}
}

func setupPRTrackingBase(t *testing.T, repo string, tk *ticket.Ticket, variant string) {
	t.Helper()
	url := "https://github.com/example/repo.git"
	if variant == "other-remote" {
		url = "https://github.com/example/other.git"
	}
	mustGit(t, repo, "remote", "add", "origin", url)
	tk.BaseBranch = "origin/release"
	switch variant {
	case "remapped-tracking":
		tk.BaseBranch = "origin/delivered"
		mustGit(t, repo, "config", "remote.origin.fetch", "refs/heads/release:refs/remotes/"+tk.BaseBranch)
	case "other-branch":
		mustGit(t, repo, "config", "remote.origin.fetch", "refs/heads/another:refs/remotes/"+tk.BaseBranch)
	case "excluded":
		mustGit(t, repo, "config", "--add", "remote.origin.fetch", "^refs/heads/release")
	case "ambiguous":
		mustGit(t, repo, "remote", "add", "other", "https://github.com/example/other.git")
		mustGit(t, repo, "config", "remote.other.fetch", "refs/heads/release:refs/remotes/"+tk.BaseBranch)
	case "local-base", "literal-base":
		mustGit(t, repo, "branch", tk.BaseBranch, "main")
		if variant == "literal-base" {
			tk.History[0].Outputs.PullRequest.BaseBranch = tk.BaseBranch
		}
	}
	mustGit(t, repo, "update-ref", "refs/remotes/"+tk.BaseBranch, "main")
}

func TestRefreshMergeStatesPRCache(t *testing.T) {
	capture := stubPRLookupGH(t)
	h, d, sha := mergeStatePRFixture(t)
	const id = "tst-merge"
	setPRLookupReply(t, 42, "open", "example/repo", "kontora/work", "release", sha, "Delivery", false)
	now := time.Now()
	d.refreshMergeStatesAt(t.Context(), now)
	require.NoError(t, os.Remove(capture))
	events, unsubscribe := d.Subscribe()
	defer unsubscribe()
	setPRLookupReply(t, 42, "closed", "example/repo", "kontora/work", "release", sha, "Delivery", true)
	d.refreshMergeStatesAt(t.Context(), now.Add(mergePRRetry-time.Second))
	require.NoFileExists(t, capture)
	require.Empty(t, events)

	d.refreshMergeStatesAt(t.Context(), now.Add(mergePRRetry))
	select {
	case ev := <-events:
		require.Equal(t, "ticket_updated", ev.Type)
		require.Equal(t, id, ev.Ticket.ID)
		require.Equal(t, "merged", ev.Ticket.MergeState)
		require.Equal(t, "release", ev.Ticket.MergeTarget)
	default:
		t.Fatal("missing ticket_updated")
	}
	require.NoError(t, os.Remove(capture))
	d.refreshMergeStatesAt(t.Context(), now.Add(2*mergePRRetry))
	require.NoFileExists(t, capture)
	require.Empty(t, events)

	mustGit(t, h.repoDir, "switch", "kontora/work")
	mustGit(t, h.repoDir, "commit", "--allow-empty", "-m", "after delivery")
	mustGit(t, h.repoDir, "switch", "main")
	d.refreshMergeStatesAt(t.Context(), now.Add(2*mergePRRetry))
	info, err := d.GetTicket(id)
	require.NoError(t, err)
	require.Equal(t, "unmerged", info.MergeState)
	require.NoFileExists(t, capture)

	mustGit(t, h.repoDir, "branch", "-f", "kontora/work", sha)
	tk := d.tickets[id].ticket
	tk.History[0].InvocationID = "new-delivery"
	t.Setenv("KONTORA_TEST_PR_ERROR", "gh: server error (HTTP 500)")
	d.refreshMergeStatesAt(t.Context(), now.Add(2*mergePRRetry))
	info, err = d.GetTicket(id)
	require.NoError(t, err)
	require.Equal(t, "unmerged", info.MergeState)
	require.NoError(t, os.Remove(capture))
	d.refreshMergeStatesAt(t.Context(), now.Add(2*mergePRRetry+mergeStateInterval))
	require.NoFileExists(t, capture)
}

func TestRefreshMergeStatesDiscardsObsoletePR(t *testing.T) {
	for _, field := range []string{"status", "branch", "base", "project", "project path", "delivery", "ref", "remote", "checkout identity"} {
		t.Run(field, func(t *testing.T) {
			capture := stubPRLookupGH(t)
			h, d, sha := mergeStatePRFixture(t)
			const id = "tst-merge"
			var checkoutLink string
			switch field {
			case "remote":
				mustGit(t, h.repoDir, "remote", "add", "origin", "https://github.com/example/repo.git")
				mustGit(t, h.repoDir, "update-ref", "refs/remotes/origin/release", "main")
				d.tickets[id].ticket.BaseBranch = "origin/release"
			case "checkout identity":
				checkoutLink = filepath.Join(t.TempDir(), "checkout")
				require.NoError(t, os.Symlink(h.repoDir, checkoutLink))
				d.tickets[id].ticket.Path = checkoutLink
			}
			d.installTicketLocked(id, d.tickets[id])
			setPRLookupReply(t, 42, "closed", "example/repo", "kontora/work", "release", sha, "Delivery", true)
			proceed := filepath.Join(t.TempDir(), "proceed")
			t.Setenv("KONTORA_TEST_PR_PROCEED", proceed)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				d.refreshMergeStates(ctx)
			}()
			defer func() { cancel(); <-done }()
			require.Eventually(t, func() bool { _, err := os.Stat(capture); return err == nil }, 5*time.Second, 10*time.Millisecond)

			info, err := d.GetTicket(id)
			require.NoError(t, err)
			require.Equal(t, "unmerged", info.MergeState)
			events, unsubscribe := d.Subscribe()
			defer unsubscribe()
			d.mu.Lock()
			tk := d.tickets[id].ticket
			switch field {
			case "status":
				tk.Status = ticket.StatusHumanReview
			case "branch":
				tk.Branch = "kontora/other"
			case "base":
				tk.BaseBranch = "main"
			case "project":
				cfg := *h.cfg
				cfg.Projects = map[string]config.Project{"other": {Path: h.repoDir, GitHubRepo: "example/repo"}}
				d.cfg.Store(&cfg)
			case "project path":
				cfg := *h.cfg
				cfg.Projects = map[string]config.Project{"project": {Path: t.TempDir(), GitHubRepo: "example/repo"}}
				d.cfg.Store(&cfg)
			case "delivery":
				h := tk.History[0]
				h.InvocationID = "new-invocation"
				tk.History = append(tk.History, h)
			}
			d.mu.Unlock()
			switch field {
			case "ref":
				mustGit(t, h.repoDir, "branch", "-f", "kontora/work", "main")
			case "remote":
				mustGit(t, h.repoDir, "remote", "set-url", "origin", "https://github.com/example/other.git")
			case "checkout identity":
				other := filepath.Join(t.TempDir(), "other")
				mustGit(t, h.repoDir, "clone", "--single-branch", h.repoDir, other)
				require.NoError(t, os.Remove(checkoutLink))
				require.NoError(t, os.Symlink(other, checkoutLink))
			}
			require.NoError(t, os.WriteFile(proceed, nil, 0o600))
			<-done
			require.Empty(t, events)
			info, err = d.GetTicket(id)
			require.NoError(t, err)
			require.NotEqual(t, "merged", info.MergeState)
		})
	}
}

func TestRefreshMergeStatesPRBudget(t *testing.T) {
	capture := stubPRLookupGH(t)
	_, d, sha := mergeStatePRFixture(t)
	original := d.tickets["tst-merge"].ticket
	setPRLookupReply(t, 42, "closed", "example/repo", "kontora/work", "release", sha, "Delivery", true)
	for i := 0; i <= mergePRLimit; i++ {
		id := fmt.Sprintf("tst-%d", i)
		tk := original.Clone()
		tk.ID = id
		if i > 0 {
			tk.History[0].Outputs.PullRequest.URL = fmt.Sprintf("https://github.com/example/repo/pull/%d", 42+i)
		}
		d.installTicketLocked(id, newTicketState(tk, ""))
	}
	now := time.Now()
	d.refreshMergeStatesAt(t.Context(), now)
	calls, err := os.ReadFile(capture + ".calls")
	require.NoError(t, err)
	require.Len(t, strings.Split(strings.TrimSpace(string(calls)), "\n"), mergePRLimit)
	require.Equal(t, 1, strings.Count(string(calls), "repos/example/repo/pulls/42\n"))
	for _, id := range []string{"tst-0", "tst-merge"} {
		info, err := d.GetTicket(id)
		require.NoError(t, err)
		require.Equal(t, "merged", info.MergeState)
	}
	deferred := fmt.Sprintf("tst-%d", mergePRLimit)
	require.True(t, d.mergeStates[deferred].prRetryAt.IsZero())
	d.refreshMergeStatesAt(t.Context(), now.Add(mergeStateInterval))
	require.False(t, d.mergeStates[deferred].prRetryAt.IsZero())
}

func TestRefreshMergeStatesAfterDeepening(t *testing.T) {
	h := mergeStateFixture(t, "done", "kontora/work")
	mustGit(t, h.repoDir, "merge", "--ff-only", "kontora/work")
	mustGit(t, h.repoDir, "commit", "--allow-empty", "-m", "next main commit")
	repo := filepath.Join(t.TempDir(), "shallow")
	mustGit(t, h.repoDir, "clone", "--depth=1", "--no-single-branch", "file://"+h.repoDir, repo)
	mustGit(t, repo, "branch", "kontora/work", "origin/kontora/work")
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	const id = "tst-merge"
	d.tickets[id].ticket.Path = repo
	d.installTicketLocked(id, d.tickets[id])
	assertState := func(want string) {
		t.Helper()
		d.refreshMergeStates(t.Context())
		info, err := d.GetTicket(id)
		require.NoError(t, err)
		require.Equal(t, want, info.MergeState)
	}
	assertState("")
	refs, err := runGit(repo, "show-ref")
	require.NoError(t, err)
	mustGit(t, repo, "fetch", "--deepen=1", "origin")
	after, err := runGit(repo, "show-ref")
	require.NoError(t, err)
	require.Equal(t, refs, after)
	shallow, err := runGit(repo, "rev-parse", "--is-shallow-repository")
	require.NoError(t, err)
	require.Equal(t, "true", strings.TrimSpace(shallow))
	assertState("merged")
}
