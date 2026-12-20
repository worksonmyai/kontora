package daemon

import (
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
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// prTargetGH answers GitHub API calls from files: list.json for a pull
// request search and NUMBER.json for one pull request. Every call is logged.
type prTargetGH struct {
	dir, calls string
}

func stubPRTargetGH(t *testing.T) *prTargetGH {
	t.Helper()
	dir := t.TempDir()
	g := &prTargetGH{dir: filepath.Join(dir, "replies"), calls: filepath.Join(dir, "calls")}
	require.NoError(t, os.MkdirAll(g.dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte(`#!/bin/sh
printf '%s\n' "$6" >> "$KONTORA_TEST_GH_CALLS"
case "$6" in
  *"pulls?"*) reply="$KONTORA_TEST_GH_DIR/list.json" ;;
  *) reply="$KONTORA_TEST_GH_DIR/${6##*/}.json" ;;
esac
if [ ! -f "$reply" ]; then
  echo "gh: Not Found (HTTP 404)" >&2
  exit 1
fi
cat "$reply"
`), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KONTORA_TEST_GH_DIR", g.dir)
	t.Setenv("KONTORA_TEST_GH_CALLS", g.calls)
	return g
}

func ghPull(number int, state, headRepo, headRef, baseRef, sha string, merged bool) map[string]any {
	var repo any = map[string]string{"full_name": headRepo}
	if headRepo == "" {
		repo = nil
	}
	return map[string]any{
		"number": number, "state": state, "merged": merged, "title": fmt.Sprintf("PR %d", number),
		"head": map[string]any{"ref": headRef, "sha": sha, "repo": repo},
		"base": map[string]any{"ref": baseRef, "repo": map[string]string{"full_name": "Example/Repo"}},
	}
}

func (g *prTargetGH) pull(t *testing.T, p map[string]any) {
	t.Helper()
	data, err := json.Marshal(p)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(g.dir, fmt.Sprint(p["number"])+".json"), data, 0o600))
}

func (g *prTargetGH) list(t *testing.T, pulls ...map[string]any) {
	t.Helper()
	if pulls == nil {
		pulls = []map[string]any{}
	}
	data, err := json.Marshal(pulls)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(g.dir, "list.json"), data, 0o600))
}

func (g *prTargetGH) called(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(g.calls)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	return strings.Fields(string(data))
}

func (g *prTargetGH) reset(t *testing.T) {
	t.Helper()
	require.NoError(t, os.RemoveAll(g.calls))
}

func TestPullRequestLookupByExactBranch(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	g := stubPRTargetGH(t)
	g.pull(t, ghPull(42, "open", "Example/Repo", "feature/x", "main", prTestSHA, false))
	ctx := t.Context()
	for _, tc := range []struct {
		name, project, branch string
		list                  []map[string]any
		want                  string
		number                int
		matches               []int
	}{
		{name: "one exact match", project: "local", branch: "feature/x", want: "found", number: 42, list: []map[string]any{
			ghPull(42, "open", "Example/Repo", "feature/x", "main", prTestSHA, false),
			ghPull(43, "open", "someone/repo", "feature/x", "main", prTestSHA2, false),
			ghPull(44, "open", "Example/Repo", "feature/x-2", "main", prTestSHA2, false),
		}},
		{name: "several matches need a choice", project: "local", branch: "feature/x", want: "ambiguous", matches: []int{42, 40}, list: []map[string]any{
			ghPull(40, "closed", "Example/Repo", "feature/x", "main", prTestSHA2, true),
			ghPull(42, "open", "Example/Repo", "feature/x", "main", prTestSHA, false),
		}},
		{name: "no match", project: "local", branch: "feature/x", want: "notfound"},
		{name: "unknown project", project: "elsewhere", branch: "feature/x", want: "unconfigured"},
		{name: "unsafe branch", project: "local", branch: "-x", want: "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.reset(t)
			g.list(t, tc.list...)
			result := d.LookupPullRequest(ctx, web.PRLookupQuery{Project: tc.project, Branch: tc.branch})
			require.Equal(t, tc.want, result.Status, result.Error)
			calls := g.called(t)
			if tc.want == "unconfigured" || tc.want == "invalid" {
				require.Empty(t, calls, "nothing is asked of GitHub")
				return
			}
			require.Contains(t, calls[0], "repos/example/repo/pulls?state=all&per_page=30&head=example%3Afeature%2Fx")
			if tc.number != 0 {
				require.Equal(t, tc.number, result.PR.Number)
				require.Equal(t, "branch", result.Source)
				require.Equal(t, h.repoDir, result.PR.Path)
				require.Empty(t, result.Blocker)
			}
			var got []int
			for _, m := range result.Matches {
				got = append(got, m.Number)
			}
			require.Equal(t, tc.matches, got)
			if tc.want == "ambiguous" {
				require.Equal(t, "merged", result.Matches[1].State)
				require.Len(t, calls, 1, "an ambiguous lookup picks nothing")
			}
		})
	}
}

func TestPullRequestLookupFromSourceTicket(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	g := stubPRTargetGH(t)
	g.pull(t, ghPull(42, "open", "Example/Repo", "feature/x", "main", prTestSHA, false))
	g.pull(t, ghPull(43, "open", "Example/Repo", "feature/y", "main", prTestSHA2, false))
	g.pull(t, ghPull(99, "open", "Example/Repo", "unrelated", "main", prTestSHA2, false))
	g.list(t, ghPull(42, "open", "Example/Repo", "feature/x", "main", prTestSHA, false))

	write := func(id string, edit func(*ticket.Ticket)) {
		tk, err := ticket.ParseBytes([]byte(h.taskMD(id, "done", "one-stage") +
			"\nSee https://github.com/example/repo/pull/99 for an unrelated fix.\n\n## Notes\n\nAlso https://github.com/example/repo/pull/99\n"))
		require.NoError(t, err)
		require.NoError(t, tk.SetField("branch", "feature/x"))
		if edit != nil {
			edit(tk)
			if state, history := tk.GraphState, tk.History; state != nil {
				require.NoError(t, tk.SetField("history", history))
				require.NoError(t, tk.SetField("graph_state", state))
			}
		}
		data, err := tk.Marshal()
		require.NoError(t, err)
		h.writeTicket(id+".md", string(data))
	}
	write("tst-old", nil)
	write("tst-delivered", func(tk *ticket.Ticket) {
		addMergeDelivery(tk, runoutput.Outputs{PullRequest: runoutput.PullRequest{URL: "https://github.com/example/repo/pull/43",
			BaseBranch: "main", HeadBranch: "feature/y", HeadSHA: prTestSHA2}})
	})
	write("tst-moved", func(tk *ticket.Ticket) {
		addMergeDelivery(tk, runoutput.Outputs{PullRequest: runoutput.PullRequest{URL: "https://github.com/example/repo/pull/43",
			BaseBranch: "main", HeadBranch: "feature/old", HeadSHA: prTestSHA2}})
	})
	write("tst-saved", func(tk *ticket.Ticket) {
		require.NoError(t, tk.SetField("inputs", ticket.InputValues{"pull_request": ticket.GitHubPRInput{
			URL: "https://github.com/example/repo/pull/43", Head: prTestSHA2, Repo: "example/repo", Number: 43, Branch: "feature/y", Base: "main"}}))
	})

	for _, tc := range []struct {
		id, want, source string
		number           int
	}{
		{id: "tst-old", want: "found", source: "branch", number: 42},
		{id: "tst-delivered", want: "found", source: "delivery", number: 43},
		{id: "tst-moved", want: "changed", source: "delivery", number: 43},
		{id: "tst-saved", want: "found", source: "input", number: 43},
		{id: "tst-missing", want: "notfound"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			g.reset(t)
			result := d.LookupPullRequest(t.Context(), web.PRLookupQuery{Source: tc.id})
			require.Equal(t, tc.want, result.Status, result.Error)
			require.Equal(t, tc.source, result.Source)
			if tc.number != 0 {
				require.Equal(t, tc.number, result.PR.Number)
			}
			for _, call := range g.called(t) {
				require.NotContains(t, call, "pulls/99", "notes never select a pull request")
			}
		})
	}
}

func TestPullRequestCheckoutPreflight(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	ctx := t.Context()
	patch := prInputPatch(prTestSHA, "main")
	patch["scope"] = json.RawMessage(`"all threads"`)
	preview := func(status string) web.TemplateTicketPreview {
		t.Helper()
		p, err := d.PreviewTemplateTicket(ctx, web.TemplateTicketRequest{Template: "address-review", Status: status, Inputs: patch})
		require.NoError(t, err)
		return p
	}
	require.Empty(t, preview("todo").Blockers)

	other := filepath.Join(t.TempDir(), "other")
	mustGit(t, h.repoDir, "worktree", "add", "-b", "feature/review", other)
	queued := preview("todo")
	require.Len(t, queued.Blockers, 1)
	require.Contains(t, queued.Blockers[0], "Branch feature/review is checked out at")
	require.Empty(t, queued.PreviewToken, "an occupied checkout can only be saved as a draft")
	draft := preview("open")
	require.Empty(t, draft.Blockers)
	require.Contains(t, strings.Join(draft.Warnings, "\n"), "cannot be queued until the checkout is free")
	require.NotEmpty(t, draft.PreviewToken)
	lookup := d.LookupPullRequest(ctx, web.PRLookupQuery{URL: prTestURL})
	require.Equal(t, "found", lookup.Status)
	require.Contains(t, lookup.Blocker, "checked out at")
	require.Empty(t, d.LookupPullRequest(ctx, web.PRLookupQuery{URL: prTestURL, Mode: config.InputModeReference}).Blocker)

	_, err := d.CreateTicket(web.CreateTicketRequest{Title: "Queued", Pipeline: "review-pr", Status: "todo", Inputs: prInputPatch(prTestSHA, "main")})
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.ErrorContains(t, err, "Save the ticket as a draft")
	first, err := d.CreateTemplateTicket(ctx, web.TemplateTicketRequest{Template: "address-review", Status: "open", Inputs: patch, PreviewToken: draft.PreviewToken})
	require.NoError(t, err)
	err = d.RunTicket(first.ID)
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.ErrorContains(t, err, "cannot queue ticket "+first.ID)
	require.Equal(t, ticket.StatusOpen, h.readTask(first.ID+".md").Status)
	err = d.MoveTicket(first.ID, "todo")
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.ErrorContains(t, err, "cannot queue ticket "+first.ID, "a move does not fall back to a retry")
	require.Equal(t, ticket.StatusOpen, h.readTask(first.ID+".md").Status)

	mustGit(t, h.repoDir, "worktree", "remove", other)
	require.NoError(t, d.RunTicket(first.ID))
	require.Equal(t, ticket.StatusTodo, h.readTask(first.ID+".md").Status)
	mustGit(t, h.repoDir, "worktree", "add", other, "feature/review")
	err = d.UpdateTicket(first.ID, web.UpdateTicketRequest{Inputs: prInputPatch(prTestSHA, "main")})
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.ErrorContains(t, err, "is queued: Branch feature/review is checked out at")
	mustGit(t, h.repoDir, "worktree", "remove", other)
	require.NoError(t, d.UpdateTicket(first.ID, web.UpdateTicketRequest{Inputs: prInputPatch(prTestSHA, "main")}))
	queued = preview("todo")
	require.Equal(t, []string{fmt.Sprintf("Ticket %s is queued or active on branch feature/review. Save the ticket as a draft.", first.ID)}, queued.Blockers)
}

func TestPullRequestCheckoutPreflightOffersDoneTicketCheckout(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	ctx := t.Context()
	patch := prInputPatch(prTestSHA, "main")
	patch["scope"] = json.RawMessage(`"all threads"`)
	preview := func() web.TemplateTicketPreview {
		t.Helper()
		p, err := d.PreviewTemplateTicket(ctx, web.TemplateTicketRequest{Template: "address-review", Status: "todo", Inputs: patch})
		require.NoError(t, err)
		return p
	}
	source, err := ticket.ParseBytes([]byte(h.taskMD("tst-source", "done", "one-stage")))
	require.NoError(t, err)
	require.NoError(t, source.SetField("branch", "feature/review"))
	data, err := source.Marshal()
	require.NoError(t, err)
	file := h.writeTicket("tst-source.md", string(data))
	d.installTicketLocked(source.ID, newTicketState(source, file))
	path := filepath.Join(h.wtDir, h.repoName, source.ID)
	mustGit(t, h.repoDir, "worktree", "add", "-b", "feature/review", path)
	require.NoError(t, rememberTicketCheckout(h.cfg, worktree.CreateOpts{RepoPath: h.repoDir, TaskID: source.ID, Branch: "feature/review"}, path))

	queued := preview()
	require.Empty(t, queued.Blockers)
	require.NotEmpty(t, queued.PreviewToken)
	require.Contains(t, strings.Join(queued.Warnings, "\n"), "Kontora moves the checkout of Done ticket tst-source")
	require.Empty(t, d.LookupPullRequest(ctx, web.PRLookupQuery{URL: prTestURL}).Blocker)

	reviewing := source.Clone()
	require.NoError(t, reviewing.SetField("status", string(ticket.StatusHumanReview)))
	d.installTicketLocked(source.ID, newTicketState(reviewing, file))
	queued = preview()
	require.Len(t, queued.Blockers, 1)
	require.Contains(t, queued.Blockers[0], "Branch feature/review is checked out for ticket tst-source")
	require.Contains(t, queued.Blockers[0], "Only a Done ticket hands over its checkout")
}

func TestPullRequestLaunchRefusesLateCheckoutConflict(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Review", Pipeline: "review-pr", Status: "open", Inputs: prInputPatch(prTestSHA, "main")})
	require.NoError(t, err)
	stored := h.readTask(created.ID + ".md")
	common, err := worktree.CommonDir(h.repoDir)
	require.NoError(t, err)
	d.mu.Lock()
	d.runningBranches[common+"\x00feature/review"] = "tst-other"
	d.mu.Unlock()
	_, path, _, taken, err := d.createLaunchWorktree(t.Context(), d.config(), stored, stored.Branch, false)
	require.ErrorContains(t, err, "checkout conflict: Branch feature/review is reserved by ticket tst-other")
	require.Empty(t, path)
	require.Nil(t, taken)
	require.NoDirExists(t, d.pullRequestCheckoutPath(filepath.Base(h.repoDir), created.ID), "nothing touches the checkout")
}

func newPRReferenceDaemon(t *testing.T) (*testHarness, *Daemon, *prTargetGH) {
	t.Helper()
	h := newHarness(t)
	mustGit(t, h.repoDir, "remote", "add", "origin", "https://github.com/example/repo.git")
	h.cfg.Projects = map[string]config.Project{"local": {GitHubRepo: "Example/Repo", Path: h.repoDir, Pipeline: "one-stage"}}
	h.cfg.Pipelines["inspect"] = config.PipelineDefinition{Legacy: h.cfg.Pipelines["one-stage"].Legacy,
		Inputs: []config.InputDefinition{{ID: "upstream", Label: "Upstream", Type: config.InputGitHubPRRef, Mode: config.InputModeReference, Required: true}}}
	h.cfg.Pipelines["review-upstream"] = config.PipelineDefinition{Legacy: h.cfg.Pipelines["one-stage"].Legacy,
		Inputs: []config.InputDefinition{{ID: "upstream", Label: "Upstream", Type: config.InputGitHubPR, Required: true}}}
	g := stubPRTargetGH(t)
	// A merged fork whose head branch, main, also exists in the trusted checkout.
	g.pull(t, ghPull(7, "closed", "someone/repo", "main", "main", prTestSHA, true))
	return h, h.newDaemon(h.cfg), g
}

func prReferencePatch(sha string) map[string]json.RawMessage {
	return map[string]json.RawMessage{"upstream": json.RawMessage(fmt.Sprintf(`{"url":"https://github.com/example/repo/pull/7","sha":%q}`, sha))}
}

func TestPullRequestReferenceNeverSelectsTheCheckout(t *testing.T) {
	h, d, g := newPRReferenceDaemon(t)
	ctx := t.Context()
	checkout := d.LookupPullRequest(ctx, web.PRLookupQuery{URL: "https://github.com/example/repo/pull/7"})
	require.Equal(t, "merged", checkout.Status, "a checkout needs an open pull request")
	ref := d.LookupPullRequest(ctx, web.PRLookupQuery{URL: "https://github.com/example/repo/pull/7", Mode: config.InputModeReference})
	require.Equal(t, "found", ref.Status, ref.Error)
	require.Equal(t, "someone/repo", ref.PR.Fork)
	require.Empty(t, ref.Blocker)

	_, err := d.CreateTicket(web.CreateTicketRequest{Title: "Port the fix", Path: h.repoDir, Pipeline: "inspect", Status: "open", Inputs: prReferencePatch(prTestSHA2)})
	var lookupErr *web.PRLookupError
	require.ErrorAs(t, err, &lookupErr)
	require.Equal(t, "changed", lookupErr.Result.Status)

	created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Port the fix", Path: h.repoDir, Pipeline: "inspect", Status: "open", Inputs: prReferencePatch(prTestSHA)})
	require.NoError(t, err)
	stored := h.readTask(created.ID + ".md")
	require.Equal(t, ticket.GitHubPRRefInput{URL: "https://github.com/example/repo/pull/7", Repo: "example/repo", Number: 7, Title: "PR 7",
		State: "merged", HeadRepo: "someone/repo", HeadBranch: "main", HeadSHA: prTestSHA, BaseBranch: "main"}, stored.Inputs["upstream"])
	require.False(t, stored.HasCheckoutInput())
	require.Empty(t, stored.Branch, "the reference does not set the branch")
	require.Equal(t, h.repoDir, stored.Path)
	require.NoError(t, validateWorkflowLaunchInputs(d.config(), stored))
	require.NoError(t, recheckPullRequestReferences(ctx, d.config(), stored))

	err = d.UpdateTicket(created.ID, web.UpdateTicketRequest{Pipeline: new("review-upstream")})
	require.ErrorContains(t, err, `input "upstream" requires a valid github_pr value`, "a reference cannot satisfy a checkout input")
	require.Equal(t, "inspect", h.readTask(created.ID+".md").Pipeline)

	g.pull(t, ghPull(7, "closed", "someone/repo", "main", "main", prTestSHA2, true))
	require.ErrorContains(t, recheckPullRequestReferences(ctx, d.config(), stored), "review the input again")
	g.pull(t, ghPull(7, "closed", "", "main", "main", prTestSHA, true))
	require.ErrorContains(t, recheckPullRequestReferences(ctx, d.config(), stored), "cannot verify its commits")
}

func TestPullRequestReferenceChangePausesBeforeHooks(t *testing.T) {
	h, _, g := newPRReferenceDaemon(t)
	hookLog := filepath.Join(t.TempDir(), "hooks.log")
	h.cfg.Hooks = config.Hooks{
		config.HookWorktreeCreated: {appendHook("created", hookLog, "$KONTORA_EVENT")},
		config.HookStageStart:      {appendHook("before", hookLog, "$KONTORA_EVENT")},
	}
	d := h.newDaemon(h.cfg)
	created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Port the fix", Path: h.repoDir, Pipeline: "inspect", Status: "open", Inputs: prReferencePatch(prTestSHA)})
	require.NoError(t, err)
	g.pull(t, ghPull(7, "closed", "someone/repo", "main", "main", prTestSHA2, true))

	stop := startDaemon(t, d)
	defer stop()
	require.NoError(t, d.RunTicket(created.ID))
	paused := h.waitForStatus(created.ID+".md", ticket.StatusPaused, 15*time.Second)
	require.Contains(t, paused.LastError, "review the input again")
	require.Empty(t, readLines(t, hookLog), "no hook runs after the reference changed")
}
