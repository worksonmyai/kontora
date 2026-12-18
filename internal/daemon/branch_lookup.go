package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

const branchLookupTimeout = 30 * time.Second

// LookupBranch resolves a branch for New ticket or for an input edit of
// ticketID. The edited ticket's own checkout of the branch is not occupied,
// and neither is a Done ticket's checkout that the ticket would take over.
func (d *Daemon) LookupBranch(ctx context.Context, project, branch, base, ticketID string) web.BranchLookupResult {
	cfg := d.config()
	var own *worktree.Checkout
	if ticketID != "" && filepath.Base(ticketID) == ticketID && ticketID != "." && ticketID != ".." {
		own, _ = readTicketCheckout(cfg, ticketID)
	} else {
		ticketID = ""
	}
	var refusal string
	if own == nil {
		own, refusal = d.projectBranchHandover(cfg, ticketID, project, branch)
	}
	result := lookupBranch(ctx, cfg, project, branch, base, own)
	if result.Status == worktree.BranchOccupied && refusal != "" {
		result.Error += " " + refusal
	}
	return result
}

// branchHandover returns the Done ticket's checkout of branch in project that
// a ticket would take over at launch, or nil.
type branchHandover func(project, branch string) *worktree.Checkout

func (d *Daemon) findBranchHandover(cfg *config.Config, own string) branchHandover {
	return func(project, branch string) *worktree.Checkout {
		from, _ := d.projectBranchHandover(cfg, own, project, branch)
		return from
	}
}

// projectBranchHandover is checkoutHandover for a branch in a configured
// project. reason says why a ticket's checkout of the branch does not move.
func (d *Daemon) projectBranchHandover(cfg *config.Config, own, projectID, branch string) (from *worktree.Checkout, reason string) {
	project, ok := cfg.Projects[projectID]
	if !ok || projectID == "" {
		return nil, ""
	}
	repo := config.ExpandTilde(project.Path)
	wt, err := worktree.FindWorktreeForBranch(repo, branch)
	if err != nil || wt == "" {
		return nil, ""
	}
	common, err := worktree.CommonDir(repo)
	if err != nil {
		return nil, ""
	}
	_, from, reason = d.checkoutHandover(cfg, repo, common, branch, wt, own)
	return from, reason
}

// lookupBranch resolves refs in the configured project. Callers name a project
// key, never a filesystem path.
func lookupBranch(ctx context.Context, cfg *config.Config, projectID, branch, base string, own *worktree.Checkout) web.BranchLookupResult {
	project, ok := cfg.Projects[projectID]
	if !ok || projectID == "" {
		return web.BranchLookupResult{Status: "unconfigured", Error: fmt.Sprintf("Project %q is not set up in Kontora. Choose a configured project.", projectID)}
	}
	ctx, cancel := context.WithTimeout(ctx, branchLookupTimeout)
	defer cancel()
	found, err := worktree.LookupBranch(ctx, config.ExpandTilde(project.Path), branch, base, own)
	if err != nil {
		if lookupErr, ok := errors.AsType[*worktree.BranchLookupError](err); ok {
			return web.BranchLookupResult{Status: lookupErr.Status, Error: lookupErr.Message}
		}
		if ctx.Err() != nil {
			return web.BranchLookupResult{Status: worktree.BranchNetwork, Error: "Branch lookup did not finish in time. Try again."}
		}
		return web.BranchLookupResult{Status: worktree.BranchNetwork, Error: "Branch lookup failed: " + err.Error()}
	}
	return web.BranchLookupResult{Status: worktree.BranchFound, Branch: &web.GitBranchInfo{
		Project: projectID, Path: project.Path, Branch: found.Branch, Source: found.Source, SHA: found.SHA,
		OriginSHA: found.OriginSHA, Base: found.Base, BaseSHA: found.BaseSHA,
	}}
}

func gitBranchInput(info *web.GitBranchInfo) ticket.GitBranchInput {
	return ticket.GitBranchInput{Project: info.Project, Branch: info.Branch, Source: info.Source, SHA: info.SHA,
		OriginSHA: info.OriginSHA, Base: info.Base, BaseSHA: info.BaseSHA}
}

// verifySubmittedBranch repeats the lookup and refuses a submission whose
// reviewed values no longer match. free names the checkout of the branch that
// does not make it occupied.
func verifySubmittedBranch(ctx context.Context, cfg *config.Config, raw json.RawMessage, free func(project, branch string) *worktree.Checkout) (*web.GitBranchInfo, error) {
	var expected struct {
		Project   string `json:"project"`
		Path      string `json:"path"`
		Branch    string `json:"branch"`
		Source    string `json:"source"`
		SHA       string `json:"sha"`
		OriginSHA string `json:"origin_sha"`
		Base      string `json:"base"`
		BaseSHA   string `json:"base_sha"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil || expected.Project == "" || expected.Branch == "" || expected.SHA == "" {
		return nil, invalidTicketInput("a branch input must include project, branch and the reviewed commit")
	}
	lookup := lookupBranch(ctx, cfg, expected.Project, expected.Branch, expected.Base, free(expected.Project, expected.Branch))
	if lookup.Status == worktree.BranchFound {
		got := lookup.Branch
		if got.Path != expected.Path || got.Source != expected.Source || !strings.EqualFold(got.SHA, expected.SHA) ||
			!strings.EqualFold(got.OriginSHA, expected.OriginSHA) || got.Base != expected.Base || !strings.EqualFold(got.BaseSHA, expected.BaseSHA) {
			lookup.Status = "changed"
			lookup.Error = "The branch, its origin copy or the base changed after lookup. Review the new values, then submit again."
		}
	}
	if lookup.Status != worktree.BranchFound {
		return nil, &web.BranchLookupError{Result: lookup}
	}
	return lookup.Branch, nil
}

func validateStoredBranch(cfg *config.Config, t *ticket.Ticket, b *ticket.GitBranchInput) error {
	if b.Source != ticket.BranchSourceLocal && b.Source != ticket.BranchSourceOrigin {
		return fmt.Errorf("stored branch input has unknown source %q", b.Source)
	}
	for _, sha := range []string{b.SHA, b.BaseSHA} {
		if !githubSHA.MatchString(sha) || strings.ToLower(sha) != sha {
			return fmt.Errorf("stored branch input requires full commit SHAs")
		}
	}
	if b.OriginSHA != "" && (!githubSHA.MatchString(b.OriginSHA) || strings.ToLower(b.OriginSHA) != b.OriginSHA) {
		return fmt.Errorf("stored branch input has an invalid origin commit")
	}
	if err := worktree.ValidateBranchName(b.Branch); err != nil {
		return err
	}
	if err := worktree.ValidateBranchName(b.Base); err != nil {
		return err
	}
	if strings.EqualFold(b.Branch, b.Base) || t.Branch != b.Branch || t.BaseBranch != b.Base {
		return fmt.Errorf("ticket branch and base branch must match the stored branch input")
	}
	project, ok := cfg.Projects[b.Project]
	if !ok || t.Path == "" || config.NormalizeRepoPath(project.Path) != config.NormalizeRepoPath(t.Path) {
		return fmt.Errorf("ticket path must match configured project %q from the branch input", b.Project)
	}
	return nil
}
