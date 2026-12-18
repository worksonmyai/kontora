package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// checkoutPreflight explains why the pull request or branch in values cannot
// get its own checkout in the project at path now. It reads the origin URLs,
// Git's worktree registrations, the daemon's branch reservations and the
// board's queued and active tickets. It never fetches or writes. own is the
// ticket that would hold the checkout.
func (d *Daemon) checkoutPreflight(ctx context.Context, cfg *config.Config, values ticket.InputValues, path, own string) string {
	blocker, _ := d.checkoutConflict(ctx, cfg, values, path, own, true)
	return blocker
}

// checkoutPreview is checkoutPreflight that also returns a notice when the
// launch would take over a Done ticket's checkout.
func (d *Daemon) checkoutPreview(ctx context.Context, cfg *config.Config, values ticket.InputValues, path, own string) (blocker, notice string) {
	return d.checkoutConflict(ctx, cfg, values, path, own, true)
}

// launchCheckoutConflict repeats only the daemon reservation check at launch.
// Checkout creation itself checks the origin and Git's registrations.
func (d *Daemon) launchCheckoutConflict(ctx context.Context, cfg *config.Config, t *ticket.Ticket) string {
	blocker, _ := d.checkoutConflict(ctx, cfg, t.Inputs, t.Path, t.ID, false)
	return blocker
}

func (d *Daemon) checkoutConflict(ctx context.Context, cfg *config.Config, values ticket.InputValues, path, own string, preview bool) (blocker, notice string) {
	var branch string
	pr, b := values.PullRequest(), values.GitBranch()
	switch {
	case pr != nil:
		branch = pr.Branch
	case b != nil:
		branch = b.Branch
	default:
		return "", ""
	}
	if err := worktree.ValidateBranchName(branch); err != nil || strings.EqualFold(branch, "main") || strings.EqualFold(branch, "master") {
		return fmt.Sprintf("Kontora does not run ticket work on branch %q.", branch), ""
	}
	repo := config.ExpandTilde(path)
	common, err := worktree.CommonDir(repo)
	if err != nil {
		return fmt.Sprintf("%s is not a Git checkout.", path), ""
	}
	if preview {
		if pr != nil {
			if err := worktree.CheckPullRequestOrigin(ctx, repo, pr.Repo); err != nil {
				return fmt.Sprintf("The project checkout at %s cannot work on %s: %v.", path, pr.Repo, err), ""
			}
		}
		at, err := worktree.FindWorktreeForBranch(repo, branch)
		if err != nil {
			return fmt.Sprintf("Cannot read the worktrees of %s: %v.", path, err), ""
		}
		if at != "" && !d.ownsCheckoutAt(cfg, repo, common, branch, at, own) {
			holder, from, reason := d.checkoutHandover(cfg, repo, common, branch, at, own)
			switch {
			case from != nil:
				notice = fmt.Sprintf("When this ticket starts, Kontora moves the checkout of Done ticket %s at %s to this ticket. Ignored files, such as installed dependencies, move with it.", holder, at)
			case holder != "":
				return fmt.Sprintf("Branch %s is checked out for ticket %s at %s. %s", branch, holder, at, reason), ""
			default:
				return fmt.Sprintf("Branch %s is checked out at %s. Kontora needs its own checkout of the branch.", branch, at), ""
			}
		}
	}
	d.mu.Lock()
	holder, held := d.branchHolderLocked(common + "\x00" + branch)
	var leases []string
	if preview {
		for id, ts := range d.tickets {
			t := ts.ticket
			if id == own || t == nil || t.Kind != "" || config.NormalizeRepoPath(t.Path) != config.NormalizeRepoPath(path) {
				continue
			}
			switch t.Status { //nolint:exhaustive // Only these statuses can start or hold a checkout soon.
			case ticket.StatusTodo, ticket.StatusInProgress, ticket.StatusPaused:
				if ticketBranch(cfg, t) == branch {
					leases = append(leases, id)
				}
			}
		}
	}
	d.mu.Unlock()
	if held && holder != own {
		return fmt.Sprintf("Branch %s is reserved by %s, which is running or recovering.", branch, describeHolder(holder)), ""
	}
	if len(leases) > 0 {
		slices.Sort(leases)
		return fmt.Sprintf("Ticket %s is queued or active on branch %s.", leases[0], branch), ""
	}
	return "", notice
}

func describeHolder(holder string) string {
	if ticket.IsSafeID(holder) {
		return "ticket " + holder
	}
	return holder
}

// ownsCheckoutAt accepts the checkout recorded for own, and the managed path
// an interrupted creation for own may have left.
func (d *Daemon) ownsCheckoutAt(cfg *config.Config, repo, common, branch, at, own string) bool {
	if own == "" {
		return false
	}
	resolved, err := filepath.EvalSymlinks(at)
	if err != nil {
		resolved = at
	}
	if recorded, err := readTicketCheckout(cfg, own); err == nil && recorded != nil {
		return *recorded == worktree.Checkout{Repository: common, Path: resolved, Branch: branch}
	}
	managed := d.pullRequestCheckoutPath(filepath.Base(repo), own)
	return resolved == managed || at == d.worktrees.Path(filepath.Base(repo), own)
}

// worktreeTicket names the ticket whose managed worktree is at path, if any.
func (d *Daemon) worktreeTicket(repo, path string) string {
	id := filepath.Base(path)
	if !ticket.IsSafeID(id) {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		resolved = path
	}
	if resolved == d.pullRequestCheckoutPath(filepath.Base(repo), id) || path == d.worktrees.Path(filepath.Base(repo), id) {
		return id
	}
	return ""
}
