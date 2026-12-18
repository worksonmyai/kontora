package daemon

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

const testInputBranch = "feature/merge"

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.invalid"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// addBranchOrigin gives repo a local bare origin and a local-only work branch.
func addBranchOrigin(t *testing.T, repo string) (origin, tip string) {
	t.Helper()
	origin = filepath.Join(t.TempDir(), "origin.git")
	gitIn(t, repo, "clone", "--bare", repo, origin)
	gitIn(t, repo, "remote", "add", "origin", origin)
	tip = commitOnBranch(t, repo, testInputBranch, "main")
	return origin, tip
}

func commitOnBranch(t *testing.T, repo, branch, parent string) string {
	t.Helper()
	tree := gitIn(t, repo, "rev-parse", parent+"^{tree}")
	oid := gitIn(t, repo, "commit-tree", tree, "-p", parent, "-m", "work on "+branch)
	gitIn(t, repo, "update-ref", "refs/heads/"+branch, oid)
	return oid
}

func branchInputPatch(t *testing.T, info *web.GitBranchInfo) map[string]json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(info)
	require.NoError(t, err)
	return map[string]json.RawMessage{"target": raw}
}

func newBranchInputDaemon(t *testing.T) (*testHarness, *Daemon) {
	t.Helper()
	h := newHarness(t)
	h.cfg.Projects = map[string]config.Project{"local": {Path: h.repoDir, Pipeline: "one-stage"}}
	inputs := []config.InputDefinition{{ID: "target", Label: "Branch", Type: config.InputGitBranch, Required: true}}
	h.cfg.Pipelines["merge-branch"] = config.PipelineDefinition{Legacy: h.cfg.Pipelines["one-stage"].Legacy, Inputs: inputs}
	h.cfg.Pipelines["review-pr"] = config.PipelineDefinition{Legacy: h.cfg.Pipelines["one-stage"].Legacy,
		Inputs: []config.InputDefinition{{ID: "pull_request", Label: "Pull request", Type: config.InputGitHubPR}}}
	h.cfg.Templates = map[string]config.TicketTemplate{
		"resolve": {Name: "Resolve conflicts", Pipeline: "merge-branch",
			Title: "Merge {{ inputs.target.base }} into {{ inputs.target.branch }}",
			Body:  "Start at {{ inputs.target.sha }} ({{ inputs.target.source }}), merge {{ inputs.target.base_sha }}."},
	}
	return h, h.newDaemon(h.cfg)
}

func TestBranchLookupAndCreateVerifiesSelection(t *testing.T) {
	h, d := newBranchInputDaemon(t)
	_, tip := addBranchOrigin(t, h.repoDir)
	base := gitIn(t, h.repoDir, "rev-parse", "main")
	ctx := context.Background()

	require.Equal(t, "unconfigured", d.LookupBranch(ctx, h.repoDir, testInputBranch, "", "").Status, "a path is not a project key")
	require.Equal(t, "missing", d.LookupBranch(ctx, "local", "absent", "", "").Status)
	lookup := d.LookupBranch(ctx, "local", testInputBranch, "", "")
	require.Equal(t, "found", lookup.Status, lookup.Error)
	require.Equal(t, &web.GitBranchInfo{Project: "local", Path: h.repoDir, Branch: testInputBranch, Source: "local",
		SHA: tip, Base: "main", BaseSHA: base}, lookup.Branch)

	stale := *lookup.Branch
	stale.SHA = base
	req := web.CreateTicketRequest{Template: "resolve", Inputs: branchInputPatch(t, &stale), Path: "/client/path", Branch: "client", BaseBranch: "client-base"}
	_, err := d.CreateTicket(req)
	var lookupErr *web.BranchLookupError
	require.ErrorAs(t, err, &lookupErr)
	require.Equal(t, "changed", lookupErr.Result.Status)
	require.Equal(t, tip, lookupErr.Result.Branch.SHA)
	require.Empty(t, d.ListTickets(web.ListTicketsOptions{}))

	req.Inputs = branchInputPatch(t, lookup.Branch)
	created, err := d.CreateTicket(req)
	require.NoError(t, err)
	require.Equal(t, "open", created.Status)
	require.Equal(t, "merge-branch", created.Pipeline)
	require.Equal(t, "Merge main into "+testInputBranch, created.Title)
	require.Equal(t, h.repoDir, created.Path)
	require.Equal(t, testInputBranch, created.Branch)
	require.Equal(t, "main", created.BaseBranch)
	stored := h.readTask(created.ID + ".md")
	want := ticket.GitBranchInput{Project: "local", Branch: testInputBranch, Source: "local", SHA: tip, Base: "main", BaseSHA: base}
	require.Equal(t, &want, stored.GitBranch())
	require.Contains(t, stored.Body, "Start at "+tip+" (local), merge "+base+".")
	require.Equal(t, stored.Inputs, created.Inputs)
	require.Equal(t, "main", gitIn(t, h.repoDir, "branch", "--show-current"), "lookup must not check out the branch")

	require.NoError(t, d.mutateTicket(created.ID, func(t *ticket.Ticket) error {
		t.SetBody(t.Body + "\n## Notes\n\nKeep this note.\n")
		return nil
	}))
	before := h.readTask(created.ID + ".md")
	for _, tc := range []struct {
		update web.UpdateTicketRequest
		want   string
	}{
		{web.UpdateTicketRequest{Path: new("/elsewhere")}, "follow the pull request or branch input"},
		{web.UpdateTicketRequest{Branch: new("other")}, "follow the pull request or branch input"},
		{web.UpdateTicketRequest{BaseBranch: new("release")}, "follow the pull request or branch input"},
		{web.UpdateTicketRequest{Pipeline: new("review-pr")}, `this ticket follows input "target"`},
		{web.UpdateTicketRequest{Inputs: map[string]json.RawMessage{"target": json.RawMessage("null")}}, "cannot remove"},
		{web.UpdateTicketRequest{Inputs: map[string]json.RawMessage{"target": json.RawMessage(`{"url":"https://github.com/example/repo/pull/1"}`)}}, "must include project"},
	} {
		require.ErrorContains(t, d.UpdateTicket(created.ID, tc.update), tc.want)
		require.Equal(t, before, h.readTask(created.ID+".md"))
	}
	require.ErrorContains(t, d.InitTicket(created.ID, web.InitTicketRequest{Pipeline: "review-pr"}), `this ticket follows input "target"`)
	require.Equal(t, before, h.readTask(created.ID+".md"))

	// A refresh after the first checkout keeps that checkout.
	b := before.GitBranch()
	_, _, err = d.createTicketWorktreeContext(ctx, h.cfg, worktree.CreateOpts{RepoPath: h.repoDir, RepoName: h.repoName, TaskID: created.ID,
		Branch: b.Branch, Base: b.Base, ExistingBranch: &worktree.BranchCheckout{Source: b.Source, Head: b.SHA, Base: b.Base, BaseHead: b.BaseSHA}})
	require.NoError(t, err)
	occupied := d.LookupBranch(ctx, "local", testInputBranch, "", "")
	require.Equal(t, "occupied", occupied.Status)
	require.Contains(t, occupied.Error, "Only a Done ticket hands over its checkout, and "+created.ID+" is open.")
	require.Equal(t, "found", d.LookupBranch(ctx, "local", testInputBranch, "", created.ID).Status)

	next := commitOnBranch(t, h.repoDir, testInputBranch, tip)
	require.ErrorAs(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Inputs: branchInputPatch(t, lookup.Branch)}), &lookupErr)
	require.Equal(t, next, lookupErr.Result.Branch.SHA)
	require.NoError(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Inputs: branchInputPatch(t, lookupErr.Result.Branch)}))
	stored = h.readTask(created.ID + ".md")
	require.Equal(t, next, stored.GitBranch().SHA)
	require.Contains(t, stored.Body, "Start at "+next+" (local)")
	require.Contains(t, stored.Body, "## Notes\n\nKeep this note.")
	require.Equal(t, testInputBranch, stored.Branch)
}

func TestBranchInputTakesOverDoneTicketCheckout(t *testing.T) {
	h, d := newBranchInputDaemon(t)
	_, tip := addBranchOrigin(t, h.repoDir)
	source, err := ticket.Parse(strings.NewReader(h.taskMD("tst-source", "done", "one-stage")))
	require.NoError(t, err)
	require.NoError(t, source.SetField("branch", testInputBranch))
	data, err := source.Marshal()
	require.NoError(t, err)
	h.writeTicket("tst-source.md", string(data))
	path := filepath.Join(h.wtDir, h.repoName, "tst-source")
	gitIn(t, h.repoDir, "worktree", "add", path, testInputBranch)
	require.NoError(t, rememberTicketCheckout(h.cfg, worktree.CreateOpts{RepoPath: h.repoDir, TaskID: "tst-source", Branch: testInputBranch}, path))
	// The ignored file also keeps the moved checkout after the ticket is done.
	require.NoError(t, os.WriteFile(filepath.Join(h.repoDir, ".git", "info", "exclude"), []byte("node_modules/\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(path, "node_modules"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(path, "node_modules", "pkg"), []byte("installed\n"), 0o600))
	stop := startDaemon(t, d)
	defer stop()

	lookup := d.LookupBranch(t.Context(), "local", testInputBranch, "", "")
	require.Equal(t, "found", lookup.Status, lookup.Error)
	require.Equal(t, tip, lookup.Branch.SHA)
	created, err := d.CreateTicket(web.CreateTicketRequest{Template: "resolve", Status: "todo", Inputs: branchInputPatch(t, lookup.Branch)})
	require.NoError(t, err)
	h.waitForStatus(created.ID+".md", ticket.StatusDone, 10*time.Second)
	require.NoDirExists(t, path)
	moved := d.pullRequestCheckoutPath(h.repoName, created.ID)
	require.Equal(t, tip, gitIn(t, moved, "rev-parse", "HEAD"))
	require.FileExists(t, filepath.Join(moved, "node_modules", "pkg"))
	own, err := readTicketCheckout(h.cfg, created.ID)
	require.NoError(t, err)
	require.Equal(t, moved, own.Path)
}

func TestCheckoutKindSwitchKeepsGeneratedBrief(t *testing.T) {
	const prURL = "https://github.com/example/repo/pull/7"
	for _, tc := range []struct {
		name, title, body string
		wantErr           bool
	}{
		{name: "template renders the pull request", title: "Review PR #{{ inputs.pull_request.number }}",
			body: "Handle threads on {{ inputs.pull_request.branch }}.", wantErr: true},
		{name: "template ignores the pull request", title: "Review", body: "Handle open threads."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newBranchInputDaemon(t)
			h.cfg.Templates["review"] = config.TicketTemplate{Name: "Review", Pipeline: "review-pr", Title: tc.title, Body: tc.body}
			pr := ticket.GitHubPRInput{URL: prURL, Head: strings.Repeat("a", 40), Repo: "example/repo", Number: 7, Branch: "feature/pr", Base: "main"}
			title, body, err := h.cfg.Templates["review"].Render(h.cfg.Pipelines["review-pr"].Inputs, templateInputFields(ticket.InputValues{"pull_request": pr}))
			require.NoError(t, err)
			tk, err := ticket.Parse(strings.NewReader(h.taskMD("tst-kind", "open", "review-pr")))
			require.NoError(t, err)
			require.NoError(t, tk.SetField("template", "review"))
			require.NoError(t, tk.SetField("inputs", ticket.InputValues{"pull_request": pr}))
			tk.SetBody("# " + title + "\n\n" + body + "\n")
			brief := tk.Body
			branch := ticket.GitBranchInput{Project: "local", Branch: testInputBranch, Source: "local", SHA: strings.Repeat("b", 40), Base: "main", BaseSHA: strings.Repeat("c", 40)}
			err = refreshCheckoutTemplateDescription(h.cfg, tk, ticket.InputValues{"target": branch})
			if tc.wantErr {
				require.ErrorIs(t, err, web.ErrInvalidState)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, brief, tk.Body, "the brief is never filled with blank pull request fields")
		})
	}
}
