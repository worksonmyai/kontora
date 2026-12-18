package daemon

import (
	"context"
	"fmt"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// checkoutHandover decides whether ticket own may take over the worktree wt,
// which holds branch. source is the ticket whose managed worktree wt is, or
// empty when wt is no ticket's. A non-empty reason says why source keeps it.
// A ticket hands over its checkout only when it is Done, recorded that
// checkout and nothing still uses it, and the checkout has no local changes.
// The caller must not hold d.mu.
func (d *Daemon) checkoutHandover(cfg *config.Config, repo, common, branch, wt, own string) (source string, from *worktree.Checkout, reason string) {
	source = d.worktreeTicket(repo, wt)
	if source == "" || source == own {
		return "", nil, ""
	}
	d.mu.Lock()
	var t *ticket.Ticket
	if ts, ok := d.tickets[source]; ok && ts.ticket != nil {
		t = ts.ticket.Clone()
	}
	switch {
	case t == nil:
		reason = fmt.Sprintf("Ticket %s is not on this board.", source)
	case !t.Kontora || t.Kind != "" || t.HasOwnershipMetadata():
		reason = fmt.Sprintf("Only an ordinary Kontora ticket hands over its checkout, and %s is not one.", source)
	case t.Status != ticket.StatusDone:
		reason = fmt.Sprintf("Only a Done ticket hands over its checkout, and %s is %s.", source, t.Status)
	default:
		reason = d.checkoutUserLocked(t)
	}
	d.mu.Unlock()
	if reason != "" {
		return source, nil, reason
	}
	if ticketBranch(cfg, t) != branch {
		return source, nil, fmt.Sprintf("Ticket %s now names another branch.", source)
	}
	path := launchWorktreePath(wt)
	recorded, err := readTicketCheckout(cfg, source)
	if err != nil || recorded == nil || *recorded != (worktree.Checkout{Repository: common, Path: path, Branch: branch}) {
		return source, nil, fmt.Sprintf("Kontora has no record that ticket %s made this checkout.", source)
	}
	if err := d.workflowWorktreeHolder(repo, path); err != nil {
		return source, nil, sentence(err.Error())
	}
	if d.GuardTicketLaunch("", common, branch, path) != nil {
		return source, nil, "A ticket launch that is not confirmed stopped holds the checkout."
	}
	if err := worktree.CheckHandover(repo, *recorded); err != nil {
		return source, nil, sentence(err.Error())
	}
	return source, recorded, ""
}

// takenCheckout is a checkout a launch took over from another ticket.
type takenCheckout struct {
	source, from string
	moved        bool
}

// launchHandover offers checkout creation the Done ticket's checkout that
// holds branch. It returns an error when another ticket keeps the branch.
func (d *Daemon) launchHandover(cfg *config.Config, t *ticket.Ticket, repo, branch string) (*worktree.Handover, *takenCheckout, error) {
	at, lookupErr := worktree.FindWorktreeForBranch(repo, branch)
	common, commonErr := worktree.CommonDir(repo)
	if lookupErr != nil || commonErr != nil || at == "" || d.ownsCheckoutAt(cfg, repo, common, branch, at, t.ID) {
		return nil, nil, nil //nolint:nilerr // Checkout creation repeats both lookups and reports their errors.
	}
	source, from, reason := d.checkoutHandover(cfg, repo, common, branch, at, t.ID)
	switch {
	case source == "":
		return nil, nil, nil
	case from == nil:
		return nil, nil, fmt.Errorf("branch %q is checked out for ticket %s at %s, outside this ticket's worktree. %s", branch, source, at, reason)
	}
	taken := &takenCheckout{source: source, from: from.Path}
	return &worktree.Handover{From: *from, AfterMove: func(path string) error {
		taken.moved = true
		if err := rememberTicketCheckout(cfg, worktree.CreateOpts{RepoPath: repo, TaskID: t.ID, Branch: branch}, path); err != nil {
			return fmt.Errorf("recording ticket checkout: %w", err)
		}
		// The source's own cleanup must not find this checkout as its own.
		if err := removeWorktreeMarker(ticketCheckoutPath(cfg, source)); err != nil {
			return fmt.Errorf("clearing the checkout record of ticket %s: %w", source, err)
		}
		return nil
	}}, taken, nil
}

// noteCheckoutHandover tells both tickets where the checkout went. A note that
// cannot be saved costs only the explanation.
func (d *Daemon) noteCheckoutHandover(ctx context.Context, p prepareWorktreeParams, taken *takenCheckout, path string) {
	saved, err := d.patchExecution(ctx, p.t, p.filePath, func(fresh *ticket.Ticket) error {
		appendSystemNote(fresh, fmt.Sprintf("Took over the checkout of Done ticket %s and moved it from %s to %s.", taken.source, taken.from, path))
		return nil
	})
	if err != nil {
		p.log.Warn("checkout handover note not saved", "err", err)
	} else {
		*p.t = *saved
	}
	err = d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(taken.source)
		if err != nil {
			return err
		}
		appendSystemNote(st.Ticket, fmt.Sprintf("Ticket %s took over this ticket's checkout and moved it from %s to %s.", p.ticketID, taken.from, path))
		return repo.Save(st)
	})
	if err != nil {
		p.log.Warn("checkout handover note not saved", "ticket", taken.source, "err", err)
		return
	}
	d.broadcastTicketUpdateLocking(taken.source)
}
