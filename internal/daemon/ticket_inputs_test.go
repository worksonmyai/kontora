package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func prInputPatch(sha, base string) map[string]json.RawMessage {
	return map[string]json.RawMessage{"pull_request": json.RawMessage(fmt.Sprintf(`{"url":%q,"head":%q,"base":%q,"title":"client title","repo":"client/repo","branch":"client-branch"}`, prTestURL, sha, base))}
}

func newTicketInputDaemon(t *testing.T) (*testHarness, *Daemon) {
	t.Helper()
	h := newHarness(t)
	h.cfg.Statuses = []string{"custom"}
	h.cfg.Projects = map[string]config.Project{"local": {GitHubRepo: "Example/Repo", Path: h.repoDir, Pipeline: "one-stage"}}
	h.cfg.Pipelines["review-pr"] = config.PipelineDefinition{
		Legacy: h.cfg.Pipelines["one-stage"].Legacy, Pushes: true,
		Inputs: []config.InputDefinition{{ID: "pull_request", Label: "Pull request", Type: config.InputGitHubPR, Required: true}},
	}
	h.cfg.Templates = map[string]config.TicketTemplate{
		"address-review": {Name: "Address review", Pipeline: "review-pr", Description: "Apply review feedback.",
			Title:  "Review PR #{{ inputs.pull_request.number }}",
			Body:   "Handle {{ inputs.scope }} on {{ inputs.pull_request.head }} -> {{ inputs.pull_request.base }} at {{ inputs.pull_request.sha }}.",
			Inputs: []config.InputDefinition{{ID: "scope", Label: "Review scope", Type: config.InputText, Required: true, Placeholder: "All comments"}}},
	}
	mustGit(t, h.repoDir, "remote", "add", "origin", "https://github.com/example/repo.git")
	stubPRLookupGH(t)
	setPRLookupReply(t, 42, "open", "Example/Repo", "feature/review", "main", prTestSHA, "Untrusted author title", false)
	return h, h.newDaemon(h.cfg)
}

func TestCreatePRTemplateVerifiesInputsAndRendersOnServer(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	req := web.CreateTicketRequest{Template: "address-review", Inputs: prInputPatch(prTestSHA2, "release"),
		Title: "Client title", Body: "Client body", Path: "/client/path", Branch: "client-head", BaseBranch: "client-base"}
	_, err := d.CreateTicket(req)
	require.ErrorContains(t, err, `input "scope"`)
	require.Empty(t, d.ListTickets(web.ListTicketsOptions{}))

	req.Inputs["scope"] = json.RawMessage(`"{{ inputs.pull_request.title }}"`)
	_, err = d.CreateTicket(req)
	var lookupError *web.PRLookupError
	require.ErrorAs(t, err, &lookupError)
	require.Equal(t, "changed", lookupError.Result.Status)
	require.Equal(t, prTestSHA, lookupError.Result.PR.SHA)
	require.Equal(t, "main", lookupError.Result.PR.Base)
	require.Empty(t, d.ListTickets(web.ListTicketsOptions{}))

	req.Inputs["pull_request"] = prInputPatch(prTestSHA, "main")["pull_request"]
	created, err := d.CreateTicket(req)
	require.NoError(t, err)
	require.Equal(t, "open", created.Status)
	require.Equal(t, "address-review", created.Template)
	require.Equal(t, "review-pr", created.Pipeline)
	require.Equal(t, "Review PR #42", created.Title)
	require.Equal(t, h.repoDir, created.Path)
	require.Equal(t, "feature/review", created.Branch)
	require.Equal(t, "main", created.BaseBranch)

	stored := h.readTask(created.ID + ".md")
	require.Contains(t, stored.Body, "Handle {{ inputs.pull_request.title }} on feature/review -> main at "+prTestSHA)
	require.NotContains(t, stored.Body, "Untrusted author title")
	require.NotContains(t, stored.Body, "Client body")
	require.Equal(t, &ticket.GitHubPRInput{URL: prTestURL, Head: prTestSHA, Repo: "example/repo", Number: 42,
		Title: "Untrusted author title", Branch: "feature/review", Base: "main"}, stored.PullRequest())
	require.Equal(t, stored.Inputs, created.Inputs)
	cfg := d.GetConfig()
	require.Len(t, cfg.Templates, 1)
	require.Equal(t, "address-review", cfg.Templates[0].ID)
	for _, p := range cfg.PipelineInfos {
		if p.Name == "review-pr" {
			require.True(t, p.Pushes)
			require.Equal(t, h.cfg.Pipelines[p.Name].Inputs, p.Inputs)
		}
	}
}

func TestRetargetPRTemplateRefreshesGeneratedDescription(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	patch := prInputPatch(prTestSHA, "main")
	patch["scope"] = json.RawMessage(`"open threads"`)
	created, err := d.CreateTicket(web.CreateTicketRequest{Template: "address-review", Inputs: patch})
	require.NoError(t, err)
	require.NoError(t, d.mutateTicket(created.ID, func(t *ticket.Ticket) error {
		t.SetBody(t.Body + "\n## Notes\n\nKeep this note.\n")
		return nil
	}))

	setPRLookupReply(t, 42, "open", "Example/Repo", "feature/replacement", "main", prTestSHA2, "Author title", false)
	req := web.UpdateTicketRequest{Inputs: prInputPatch(prTestSHA2, "main")}
	require.NoError(t, d.UpdateTicket(created.ID, req))
	stored := h.readTask(created.ID + ".md")
	require.Contains(t, stored.Body, "Handle open threads on feature/replacement -> main at "+prTestSHA2)
	require.Contains(t, stored.Body, "## Notes\n\nKeep this note.")

	require.NoError(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Description: new("# Edited instructions\n\nUse feature/replacement.\n")}))
	setPRLookupReply(t, 42, "open", "Example/Repo", "feature/next", "main", prTestSHA, "Author title", false)
	require.ErrorContains(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Inputs: prInputPatch(prTestSHA, "main")}), "generated brief")
	require.Equal(t, "feature/replacement", h.readTask(created.ID+".md").Branch)
}

func TestCreatePRWorkflowValidatesRequiredInputsAndUsesGitHubPath(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	_, err := d.CreateTicket(web.CreateTicketRequest{Title: "Needs a PR", Path: h.repoDir, Pipeline: "review-pr", Status: "open"})
	require.ErrorContains(t, err, `input "pull_request"`)
	setPRLookupReply(t, 42, "open", "Example/Repo", "feature/review", "release/new", prTestSHA, "Author title", false)
	created, err := d.CreateTicket(web.CreateTicketRequest{Title: "My brief", Body: "My body", Pipeline: "review-pr", Status: "todo", Inputs: prInputPatch(prTestSHA, "release/new")})
	require.NoError(t, err)
	require.Equal(t, "todo", created.Status)
	require.Equal(t, "release/new", created.BaseBranch)
	require.Equal(t, h.repoDir, created.Path)
	require.Equal(t, "My brief", created.Title)
	require.Empty(t, created.Template)
	require.Contains(t, h.readTask(created.ID+".md").Body, "My body")
}

func TestUpdateWorkflowAndPRInputsAtomically(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Existing ticket", Path: "/different/repo", Pipeline: "one-stage", Status: "open"})
	require.NoError(t, err)
	id := created.ID
	review := "review-pr"
	req := web.UpdateTicketRequest{Pipeline: &review}
	require.ErrorContains(t, d.UpdateTicket(id, req), `input "pull_request"`)

	var lookupError *web.PRLookupError
	for _, mismatch := range []map[string]json.RawMessage{prInputPatch(prTestSHA2, "main"), prInputPatch(prTestSHA, "release")} {
		req.Inputs = mismatch
		require.ErrorAs(t, d.UpdateTicket(id, req), &lookupError)
		require.Equal(t, "changed", lookupError.Result.Status)
	}
	before := h.readTask(id + ".md")
	require.Equal(t, "one-stage", before.Pipeline)
	require.Equal(t, "/different/repo", before.Path)
	require.Empty(t, before.Inputs)

	req.Inputs = prInputPatch(prTestSHA, "main")
	req.Path = new("ignored")
	req.Branch = new("ignored")
	req.BaseBranch = new("ignored")
	require.NoError(t, d.UpdateTicket(id, req))
	updated := h.readTask(id + ".md")
	require.Equal(t, review, updated.Pipeline)
	require.Equal(t, h.repoDir, updated.Path)
	require.Equal(t, "feature/review", updated.Branch)
	require.Equal(t, "main", updated.BaseBranch)
	require.Equal(t, prTestSHA, updated.PullRequest().Head)
	require.Equal(t, before.Body, updated.Body)

	for _, fields := range []web.UpdateTicketRequest{{Path: new("wrong")}, {Branch: new("wrong")}, {BaseBranch: new("wrong")}} {
		require.ErrorIs(t, d.UpdateTicket(id, fields), web.ErrInvalidState)
	}
	require.ErrorIs(t, d.InitTicket(id, web.InitTicketRequest{Pipeline: review, Path: "wrong", Status: "open"}), web.ErrInvalidState)
	require.ErrorIs(t, d.InitTicket(id, web.InitTicketRequest{Pipeline: review, BaseBranch: new("wrong"), Status: "open"}), web.ErrInvalidState)
	setPRLookupReply(t, 42, "closed", "Example/Repo", "feature/review", "main", prTestSHA, "Author title", false)
	require.ErrorAs(t, d.UpdateTicket(id, web.UpdateTicketRequest{Inputs: req.Inputs}), &lookupError)
	require.Equal(t, "closed", lookupError.Result.Status)
	require.Equal(t, updated.Inputs, h.readTask(id+".md").Inputs)
}

func TestUpdatePRInputsRefusesStaleWorkflowAfterLookup(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Existing", Path: h.repoDir, Pipeline: "one-stage", Status: "open"})
	require.NoError(t, err)
	proceed := filepath.Join(t.TempDir(), "proceed")
	t.Setenv("KONTORA_TEST_PR_PROCEED", proceed)
	result := make(chan error, 1)
	go func() {
		result <- d.UpdateTicketContext(t.Context(), created.ID, web.UpdateTicketRequest{Pipeline: new("review-pr"), Inputs: prInputPatch(prTestSHA, "main")})
	}()
	capture := os.Getenv("KONTORA_TEST_PR_ARGV")
	require.Eventually(t, func() bool { _, err := os.Stat(capture); return err == nil }, 3*time.Second, 10*time.Millisecond)
	require.NoError(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Pipeline: new("two-stage")}))
	require.NoError(t, os.WriteFile(proceed, nil, 0o600))
	require.ErrorIs(t, <-result, web.ErrInvalidState)
	stored := h.readTask(created.ID + ".md")
	require.Equal(t, "two-stage", stored.Pipeline)
	require.Empty(t, stored.Inputs)
}

func TestUpdatePRInputsChecksStatusAndCheckout(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	for _, status := range []ticket.Status{ticket.StatusOpen, ticket.StatusTodo, ticket.StatusPaused, ticket.StatusHumanReview, ticket.StatusDone, "custom"} {
		t.Run(string(status), func(t *testing.T) {
			created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Existing", Path: h.repoDir, Status: "open", Branch: "feature/review"})
			require.NoError(t, err)
			require.NoError(t, d.mutateTicket(created.ID, func(t *ticket.Ticket) error { return t.SetField("status", status) }))
			path := filepath.Join(h.wtDir, "working-copy")
			checkout := worktree.CreateOpts{RepoPath: h.repoDir, TaskID: created.ID, Branch: "old-branch"}
			require.NoError(t, rememberTicketCheckout(h.cfg, checkout, path))
			req := web.UpdateTicketRequest{Pipeline: new("review-pr"), Inputs: prInputPatch(prTestSHA, "main")}
			err = d.UpdateTicket(created.ID, req)
			require.ErrorIs(t, err, web.ErrInvalidState)
			if status == ticket.StatusDone || status == "custom" {
				require.ErrorContains(t, err, "status")
				return
			}
			require.ErrorContains(t, err, "existing checkout")
			require.Empty(t, h.readTask(created.ID+".md").Inputs)
			checkout.Branch = "feature/review"
			require.NoError(t, rememberTicketCheckout(h.cfg, checkout, path))
			require.ErrorContains(t, d.UpdateTicket(created.ID, req), "existing checkout")
			path = d.worktrees.Path(h.repoName, created.ID)
			require.NoError(t, rememberTicketCheckout(h.cfg, checkout, path))
			require.NoError(t, d.UpdateTicket(created.ID, req))
			restored := h.readTask(created.ID + ".md")
			require.Equal(t, status, restored.Status)
			require.Equal(t, "feature/review", restored.PullRequest().Branch)
		})
	}
}

func TestUpdatePRInputsRejectsRetargetUnrecordedCheckout(t *testing.T) {
	h, d := newTicketInputDaemon(t)
	created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Existing", Path: h.repoDir, Status: "open", Branch: "old-branch"})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(d.worktrees.Path(h.repoName, created.ID), 0o755))
	err = d.UpdateTicket(created.ID, web.UpdateTicketRequest{Pipeline: new("review-pr"), Inputs: prInputPatch(prTestSHA, "main")})
	require.ErrorContains(t, err, "existing checkout")
	require.Equal(t, "old-branch", h.readTask(created.ID+".md").Branch)
}
