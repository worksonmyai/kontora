package daemon

import (
	"context"
	"log/slog"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) finishOrdinaryRun(ctx context.Context, cancel context.CancelFunc, ticketID, branchKey, filePath string, log *slog.Logger) {
	cancelled := ctx.Err() != nil
	cancel()
	claim := executionFrom(ctx)
	retained := ordinaryReservationRetained(ctx)
	if retained && claim == nil {
		return
	}
	d.mu.Lock()
	if claim != nil && d.executions[ticketID] != claim {
		d.mu.Unlock()
		return
	}
	hadPosition := d.workflowCardProgressLocked(d.tickets[ticketID]) != nil
	if retained {
		claim.cardProgress = web.WorkflowCardProgress{}
	} else {
		delete(d.executions, ticketID)
		delete(d.running, ticketID)
		if branchKey != "" && d.runningBranches[branchKey] == ticketID {
			delete(d.runningBranches, branchKey)
		}
	}
	if hadPosition {
		d.publishTicketSnapshotLocked(ticketID)
	}
	d.mu.Unlock()
	if cancelled && !retained {
		if current, err := ticket.ParseFile(filePath); err == nil && current.ID == ticketID && isTerminalOverride(current.Status) {
			if claim != nil && (claim.snapshot == nil || !sameTicketCheckoutTarget(d.config(), claim.snapshot, current)) {
				log.Warn("worktree cleanup skipped because execution checkout identity changed")
				return
			}
			d.cleanupTicketWorktree(log, current, filePath, branchKey)
		}
	}
}
