package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func validateWorkflowLaunchInputs(cfg *config.Config, t *ticket.Ticket) error {
	if err := checkoutDeclarationConflict(cfg.Pipelines[t.Pipeline].Inputs, t.Inputs); err != nil {
		return err
	}
	for _, input := range cfg.Pipelines[t.Pipeline].Inputs {
		value, present := t.Inputs[input.ID]
		if !present {
			if input.Required {
				return fmt.Errorf("workflow %q requires input %q", t.Pipeline, input.ID)
			}
			continue
		}
		var valid bool
		switch input.Type {
		case config.InputGitHubPR:
			switch pr := value.(type) {
			case ticket.GitHubPRInput:
				valid = true
			case *ticket.GitHubPRInput:
				valid = pr != nil
			}
		case config.InputGitBranch:
			_, valid = value.(ticket.GitBranchInput)
		case config.InputFile:
			valid = validFileInput(value, true)
		case config.InputGitHubPRRef:
			valid = validPRReference(value)
		default:
			valid = validScalarInput(input, value)
		}
		if !valid {
			return fmt.Errorf("workflow %q: input %q must be %s", t.Pipeline, input.ID, input.Type)
		}
	}
	if pr := t.PullRequest(); pr != nil {
		return validateStoredPullRequest(cfg, t, pr)
	}
	if b := t.GitBranch(); b != nil {
		return validateStoredBranch(cfg, t, b)
	}
	return nil
}

func validateStoredPullRequest(cfg *config.Config, t *ticket.Ticket, pr *ticket.GitHubPRInput) error {
	link, ok := parseGitHubPRURL(pr.URL)
	if !ok || !strings.EqualFold(link.repo, pr.Repo) || link.number != pr.Number || !strings.EqualFold(pr.URL, link.url()) {
		return fmt.Errorf("stored pull request URL does not match a GitHub repository and pull request number")
	}
	if !githubSHA.MatchString(pr.Head) || strings.ToLower(pr.Head) != pr.Head {
		return fmt.Errorf("stored pull request requires a full head commit SHA")
	}
	if pr.Branch == "" || pr.Base == "" || strings.EqualFold(pr.Branch, pr.Base) ||
		t.Branch != pr.Branch || t.BaseBranch != pr.Base {
		return fmt.Errorf("ticket branch and base branch must match the stored pull request head and base")
	}
	_, project, ok := cfg.ProjectForGitHubRepo(pr.Repo)
	if !ok || t.Path == "" || config.NormalizeRepoPath(project.Path) != config.NormalizeRepoPath(t.Path) {
		return fmt.Errorf("ticket path must match the configured project for pull request repository %s", pr.Repo)
	}
	return nil
}

// recheckPullRequestReferences asks GitHub again about every reference the
// workflow declares. A changed head or an unverifiable head repository needs
// a fresh review of the input. The checkout is never derived from them.
func recheckPullRequestReferences(ctx context.Context, cfg *config.Config, t *ticket.Ticket) error {
	refs := t.Inputs.PullRequestRefs()
	for _, def := range cfg.Pipelines[t.Pipeline].Inputs {
		ref, ok := refs[def.ID]
		if def.Type != config.InputGitHubPRRef || !ok {
			continue
		}
		lookup := lookupPullRequestMode(ctx, cfg, ref.URL, config.InputModeReference)
		if lookup.Status != "found" {
			return fmt.Errorf("recheck pull request reference %q: %s", def.ID, lookup.Error)
		}
		if lookup.PR.SHA != ref.HeadSHA || !strings.EqualFold(lookup.PR.HeadRepo, ref.HeadRepo) || lookup.PR.Head != ref.HeadBranch {
			return fmt.Errorf("pull request reference %q (%s#%d) now has head %s on %s:%s instead of the reviewed %s; review the input again",
				def.ID, ref.Repo, ref.Number, shortSHA(lookup.PR.SHA), lookup.PR.HeadRepo, lookup.PR.Head, shortSHA(ref.HeadSHA))
		}
	}
	return nil
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func launchInputsDigest(t *ticket.Ticket) [32]byte {
	if len(t.Inputs) == 0 {
		return [32]byte{}
	}
	data, _ := json.Marshal(t.Inputs) // InputValues contains only text, booleans, GitHubPRInput and GitBranchInput.
	return sha256.Sum256(data)
}

// createLaunchWorktree returns the checkout it took over from a Done ticket in
// taken, or nil.
func (d *Daemon) createLaunchWorktree(ctx context.Context, cfg *config.Config, t *ticket.Ticket, branch string, existingOnly bool) (repo, path string, created bool, taken *takenCheckout, err error) {
	repoName, repo, err := d.resolvePath(t)
	if err != nil {
		return "", "", false, nil, fmt.Errorf("resolve path failed: %w", err)
	}
	opts := worktree.CreateOpts{RepoPath: repo, RepoName: repoName, TaskID: t.ID, Branch: branch, Base: ticketBase(t)}
	if pr := t.PullRequest(); pr != nil {
		if err := validateStoredPullRequest(cfg, t, pr); err != nil {
			return "", "", false, nil, err
		}
		if branch != pr.Branch {
			return "", "", false, nil, fmt.Errorf("reserved branch does not match the stored pull request head")
		}
		prior, err := readTicketCheckout(cfg, t.ID)
		if err != nil {
			return "", "", false, nil, fmt.Errorf("read pull request worktree identity: %w", err)
		}
		if err := worktree.CheckPullRequestOrigin(ctx, repo, pr.Repo); err != nil {
			return "", "", false, nil, err
		}
		head, err := currentPullRequestHead(ctx, cfg, pr)
		if err != nil {
			return "", "", false, nil, err
		}
		opts.PullRequest = &worktree.PullRequestCheckout{
			Repository: pr.Repo, Head: pr.Head, LiveHead: head, PriorCheckout: prior, ExistingOnly: existingOnly,
		}
	}
	if b := t.GitBranch(); b != nil {
		if err := validateStoredBranch(cfg, t, b); err != nil {
			return "", "", false, nil, err
		}
		if branch != b.Branch {
			return "", "", false, nil, fmt.Errorf("reserved branch does not match the stored branch input")
		}
		prior, err := readTicketCheckout(cfg, t.ID)
		if err != nil {
			return "", "", false, nil, fmt.Errorf("read branch worktree identity: %w", err)
		}
		opts.ExistingBranch = &worktree.BranchCheckout{
			Source: b.Source, Head: b.SHA, Base: b.Base, BaseHead: b.BaseSHA, PriorCheckout: prior, ExistingOnly: existingOnly,
		}
	}
	if opts.PullRequest != nil || opts.ExistingBranch != nil {
		// Another execution may have taken the branch since the preview or
		// the queue check. Refuse before hooks or agents see the checkout.
		if conflict := d.launchCheckoutConflict(ctx, cfg, t); conflict != "" {
			return "", "", false, nil, fmt.Errorf("checkout conflict: %s", conflict)
		}
		if !existingOnly {
			if opts.Handover, taken, err = d.launchHandover(cfg, t, repo, branch); err != nil {
				return "", "", false, nil, err
			}
		}
	}
	if err := d.GuardTicketLaunch(t.ID, "", "", launchWorktreePath(d.worktrees.Path(repoName, t.ID))); err != nil {
		return "", "", false, nil, err
	}
	if opts.PullRequest == nil && opts.ExistingBranch == nil {
		path, created, err = d.createTicketWorktree(cfg, opts)
	} else {
		path, created, err = d.createTicketWorktreeContext(ctx, cfg, opts)
	}
	if err == nil && created {
		e := d.ticketLaunchEvent(ctx, cfg, t, event.WorktreeCreated, path)
		e.Branch = branch
		d.publishLaunchObservation(e)
	}
	if taken != nil && !taken.moved {
		taken = nil
	}
	return repo, path, created, taken, err
}

func (d *Daemon) checkTicketLaunchInputs(ctx context.Context, cfg *config.Config, t *ticket.Ticket, dir string, refresh bool) error {
	if err := validateWorkflowLaunchInputs(cfg, t); err != nil {
		return err
	}
	if !t.HasCheckoutInput() {
		return nil
	}
	repoName, repo, err := d.resolvePath(t)
	if err != nil {
		return err
	}
	path := launchWorktreePath(dir)
	expected := d.pullRequestCheckoutPath(repoName, t.ID)
	if path == "" || path != expected {
		return fmt.Errorf("pull request or branch launch requires the ticket worktree at %s", expected)
	}
	if refresh {
		_, _, _, _, err := d.createLaunchWorktree(ctx, cfg, t, t.Branch, true)
		return err
	}
	if b := t.GitBranch(); b != nil {
		if err := d.checkStoredTicketCheckout(cfg, t, repo, path); err != nil {
			return err
		}
		return worktree.CheckBranchHead(ctx, path, b.SHA)
	}
	pr := t.PullRequest()
	if err := d.checkStoredPullRequestCheckout(ctx, cfg, t, repo, path, pr); err != nil {
		return err
	}
	head, err := currentPullRequestHead(ctx, cfg, pr)
	if err != nil {
		return err
	}
	return worktree.CheckPullRequestHead(ctx, path, head)
}

func (d *Daemon) checkStoredPullRequestCheckout(ctx context.Context, cfg *config.Config, t *ticket.Ticket, repo, path string, pr *ticket.GitHubPRInput) error {
	if err := d.checkStoredTicketCheckout(cfg, t, repo, path); err != nil {
		return err
	}
	return worktree.CheckPullRequestOrigin(ctx, path, pr.Repo)
}

// checkStoredTicketCheckout verifies that a pull request or branch ticket runs
// in the checkout recorded for it, on its branch. Hooks can change both.
func (d *Daemon) checkStoredTicketCheckout(cfg *config.Config, t *ticket.Ticket, repo, path string) error {
	expected := d.pullRequestCheckoutPath(filepath.Base(repo), t.ID)
	if launchWorktreePath(path) != expected {
		return fmt.Errorf("the ticket must run in its worktree at %s", expected)
	}
	recorded, err := readTicketCheckout(cfg, t.ID)
	if err != nil {
		return fmt.Errorf("read ticket worktree identity: %w", err)
	}
	common, err := worktree.CommonDir(repo)
	if err != nil {
		return err
	}
	if recorded == nil || *recorded != (worktree.Checkout{Repository: common, Path: path, Branch: t.Branch}) {
		return fmt.Errorf("%w: the recorded ticket checkout does not match the launch; review the worktree before retrying", worktree.ErrRecoveryRequired)
	}
	return worktree.CheckBranch(repo, path, t.Branch)
}

func currentPullRequestHead(ctx context.Context, cfg *config.Config, pr *ticket.GitHubPRInput) (string, error) {
	lookup := lookupPullRequest(ctx, cfg, pr.URL)
	if lookup.Status != "found" {
		return "", fmt.Errorf("recheck pull request: %s", lookup.Error)
	}
	if lookup.PR.Head != pr.Branch || lookup.PR.Base != pr.Base {
		return "", fmt.Errorf("pull request head or base branch changed; review and save the pull request input again")
	}
	return lookup.PR.SHA, nil
}

func (d *Daemon) pullRequestCheckoutPath(repoName, id string) string {
	path := d.worktrees.Path(repoName, id)
	return filepath.Join(launchWorktreePath(filepath.Dir(path)), filepath.Base(path))
}
