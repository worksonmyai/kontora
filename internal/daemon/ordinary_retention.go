package daemon

import (
	"context"
	"log/slog"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func (d *Daemon) finishOrdinaryRun(ctx context.Context, cancel context.CancelFunc, ticketID, branchKey, filePath string, log *slog.Logger) {
	cancelled := ctx.Err() != nil
	cancel()
	if ordinaryReservationRetained(ctx) {
		return
	}
	claim := executionFrom(ctx)
	d.mu.Lock()
	if claim != nil && d.executions[ticketID] != claim {
		d.mu.Unlock()
		return
	}
	delete(d.executions, ticketID)
	delete(d.running, ticketID)
	if branchKey != "" && d.runningBranches[branchKey] == ticketID {
		delete(d.runningBranches, branchKey)
	}
	d.mu.Unlock()
	if cancelled {
		if current, err := ticket.ParseFile(filePath); err == nil && current.ID == ticketID && isTerminalOverride(current.Status) {
			if claim != nil && (claim.snapshot == nil || !sameTicketCheckoutTarget(d.config(), claim.snapshot, current)) {
				log.Warn("worktree cleanup skipped because execution checkout identity changed")
				return
			}
			d.cleanupTicketWorktree(log, current, filePath, branchKey)
		}
	}
}
