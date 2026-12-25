package daemon

import (
	"context"
	"log/slog"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

type terminalTransitionKey struct{}

type terminalCleanupRequest struct {
	claim    *executionClaim
	expected *ticket.Ticket
}

func isTerminalOverride(s ticket.Status) bool {
	return s == ticket.StatusCancelled || s == ticket.StatusDone || s == ticket.StatusArchived
}

func (d *Daemon) authorizeObservedTerminalCleanupLocked(log *slog.Logger, before, after *ticket.Ticket, filePath string) {
	// The watcher can see Skip and a later selection as one edit. A new graph
	// cursor at done cannot prove that the operator set the status directly.
	if old, next := before.GraphState, after.GraphState; after.Status == ticket.StatusDone && next != nil &&
		(old == nil || old.ExecutionID != next.ExecutionID || old.Revision != next.Revision || before.Stage != after.Stage) {
		return
	}
	d.authorizeTerminalCleanupLocked(log, before, after, filePath)
}

// A terminal status alone does not authorize removal. Keep the transition
// that authorized cleanup so teardown can check it after the run stops.
func (d *Daemon) authorizeTerminalCleanupLocked(log *slog.Logger, before, after *ticket.Ticket, filePath string) {
	if before.Status == after.Status || !isTerminalOverride(after.Status) || !after.Kontora || after.HasOwnershipMetadata() || d.claimedElsewhere(after) {
		return
	}
	cfg := d.config()
	if !sameTicketCheckoutTarget(cfg, before, after) {
		log.Warn("worktree cleanup skipped because ticket checkout identity changed")
		return
	}
	expected := after.Clone()
	if claim := d.executions[after.ID]; claim != nil {
		if claim.snapshot == nil || !sameTicketCheckoutTarget(cfg, claim.snapshot, after) {
			log.Warn("worktree cleanup skipped because execution checkout identity changed")
			return
		}
		if d.pendingOverrideCleanup == nil {
			d.pendingOverrideCleanup = make(map[string]terminalCleanupRequest)
		}
		d.pendingOverrideCleanup[after.ID] = terminalCleanupRequest{claim: claim, expected: expected}
		return
	}
	d.background.Go(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if current := d.readTerminalCleanupTicketLocked(expected, filePath); current != nil {
			d.cleanupWorktreeLocked(log, current, "")
		}
	})
}

// Read under the same lock as worktree removal. Set-stage can change the graph
// revision without changing the terminal status or checkout fields.
func (d *Daemon) readTerminalCleanupTicketLocked(expected *ticket.Ticket, filePath string) *ticket.Ticket {
	current, err := ticket.ParseFile(filePath)
	if err != nil || !current.Kontora || current.HasOwnershipMetadata() || d.claimedElsewhere(current) {
		return nil
	}
	want, got := executionOf(expected), executionOf(current)
	// The stopped run can clear its invocation binding before teardown.
	if got.invocation == "" {
		want.invocation = ""
	}
	if got != want || !derefTime(current.CompletedAt).Equal(derefTime(expected.CompletedAt)) ||
		!derefTime(current.ArchivedAt).Equal(derefTime(expected.ArchivedAt)) {
		return nil
	}
	return current
}

func (d *Daemon) finishOrdinaryRun(ctx context.Context, cancel context.CancelFunc, ticketID, branchKey, filePath string, log *slog.Logger) {
	cancel()
	claim := executionFrom(ctx)
	retained := ordinaryReservationRetained(ctx)
	if retained && claim == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if claim != nil && d.executions[ticketID] != claim {
		return
	}
	cleanup := d.pendingOverrideCleanup[ticketID]
	delete(d.pendingOverrideCleanup, ticketID)
	_, wasRunning := d.running[ticketID]
	hadPosition := d.workflowCardProgressLocked(d.tickets[ticketID]) != nil
	if retained {
		claim.cardProgress = web.WorkflowCardProgress{}
	} else {
		delete(d.executions, ticketID)
		delete(d.running, ticketID)
		d.telegramReviews.wake(ticketID)
		if branchKey != "" && d.runningBranches[branchKey] == ticketID {
			delete(d.runningBranches, branchKey)
		}
		if ts := d.tickets[ticketID]; ts != nil && ts.ticket.IsAgentEpic() {
			// Reconciliation skips the epic while the previous turn owns its claim.
			d.signalSupervisors()
		}
	}
	if hadPosition || wasRunning && !retained {
		d.publishTicketSnapshotLocked(ticketID)
	}
	if !retained && cleanup.expected != nil && cleanup.claim == claim {
		if current := d.readTerminalCleanupTicketLocked(cleanup.expected, filePath); current != nil {
			d.cleanupWorktreeLocked(log, current, branchKey)
		}
	}
}
