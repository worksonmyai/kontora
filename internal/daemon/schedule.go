package daemon

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

// scheduleRecheck caps how long the schedule timer sleeps while a deadline is
// pending. Go timers run on the monotonic clock, which does not advance while
// the machine is suspended, so a single long sleep across a laptop lid would
// fire well after the ticket was due. Rechecking against the wall clock bounds
// that lateness.
const scheduleRecheck = time.Minute

// scheduleIdle is the sleep when no ticket is waiting on a deadline. Every path
// that can create one signals the wake channel, so this is only a backstop
// against a signal that was never sent.
const scheduleIdle = time.Hour

// scheduleFloor is the shortest sleep the loop takes, so a deadline that is
// already past when the wait is computed cannot spin it.
const scheduleFloor = time.Second

// scheduleRetryInitial and scheduleRetryMax bound the wait after a promotion fails.
// A file that cannot be written (a read-only mount, a bad mode) fails the same
// way every pass, and without a backoff the deadline stays due and the loop
// retries every scheduleFloor for as long as the ticket exists.
const (
	scheduleRetryInitial = 5 * time.Second
	scheduleRetryMax     = 5 * time.Minute
)

// scheduleBackoff is when the loop may try a failed promotion again, and the
// wait that produced it, which the next failure doubles.
type scheduleBackoff struct {
	at   time.Time
	wait time.Duration
}

// ScheduleTicket sets or clears a ticket's pickup time.
//
// The whole read-modify-write holds d.mu, for the reason SetStage does: a
// scheduler pickup takes the same lock to claim a ticket, and a write built on
// a ticket parsed before the claim would put back the status, started_at and
// claimed_by the claim wrote.
func (d *Daemon) ScheduleTicket(id string, req web.ScheduleTicketRequest) error {
	return d.scheduleTicket(context.Background(), id, req)
}

func (d *Daemon) scheduleTicket(ctx context.Context, id string, req web.ScheduleTicketRequest) error {
	if err := d.ordinaryMutationAllowedContext(ctx, id); err != nil {
		return err
	}
	var at time.Time
	if !req.Clear {
		parsed, err := ticket.ParseSchedule(req.ScheduledAt)
		if err != nil {
			return fmt.Errorf("%w: %s", web.ErrInvalidSchedule, err)
		}
		if ticket.SchedulePast(parsed, time.Now()) {
			return fmt.Errorf("%w: %s is in the past (%s)", web.ErrInvalidSchedule, ticket.FieldScheduledAt, ticket.FormatSchedule(parsed))
		}
		at = parsed
	}
	if ctx.Value(pluginTicketWriteKey{}) != nil {
		return d.schedulePluginTicket(ctx, id, req.Clear, at)
	}

	if err := lockWithContext(ctx, &d.mu); err != nil {
		return err
	}
	defer d.mu.Unlock()

	ts, ok := d.tickets[id]
	if !ok {
		return web.ErrTicketNotFound
	}
	// Only setting a schedule is refused by status. Clearing one has to work
	// wherever a stale timestamp can end up, or the only way out of it is the
	// hand edit the docs tell people not to make.
	refuse := d.scheduleSetRefusalLocked
	if req.Clear {
		refuse = d.scheduleWriteRefusalLocked
	}
	if err := refuse(id, ts.ticket); err != nil {
		return err
	}
	filePath := ts.filePath

	// Read from disk rather than from the cache: the file is the state a pickup
	// would act on, and the watcher is debounced, so the cache can lag an edit.
	t2, err := ticket.ParseFile(filePath)
	if err != nil {
		return err
	}
	if err := refuse(id, t2); err != nil {
		return err
	}

	chain := botTriggerChain(ctx)
	if err := applyTicketSchedule(t2, req.Clear, at, chain); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.writeAttributedTicketLocked(t2, filePath, notify.OriginRequest, ticketWrite{triggerChain: chain}); err != nil {
		return err
	}
	// After the write, not before: a failed write would otherwise leave a todo
	// ticket out of the queue with nothing left to put it back.
	if !req.Clear {
		d.removeQueuedLocked(id)
	}
	delete(d.scheduleRetry, id)
	d.reconcileScheduleWriteLocked(id, t2, filePath, chain)
	d.signalSchedule()
	return nil
}

func applyTicketSchedule(t *ticket.Ticket, cancelSchedule bool, at time.Time, chain []string) error {
	if cancelSchedule {
		if err := t.ClearSchedule(); err != nil {
			return fmt.Errorf("clearing %s: %w", ticket.FieldScheduledAt, err)
		}
		return nil
	}
	if err := t.SetScheduleWithTriggerChain(at, chain); err != nil {
		return fmt.Errorf("setting %s: %w", ticket.FieldScheduledAt, err)
	}
	// The scheduler moves the ticket to todo when the pickup time arrives.
	if t.Status != ticket.StatusOpen {
		if err := t.SetField("status", string(ticket.StatusOpen)); err != nil {
			return fmt.Errorf("setting status: %w", err)
		}
	}
	return nil
}

// reconcileScheduleWriteLocked adopts the committed ticket and attributes its
// parent's derived status to the same action before dropping the chain.
func (d *Daemon) reconcileScheduleWriteLocked(id string, t *ticket.Ticket, path string, chain []string) {
	next := &ticketState{ticket: t, filePath: path, modTime: d.tickets[id].modTime}
	if t.Status == ticket.StatusTodo {
		next.triggerChain = chain
	}
	d.replaceTicketStateLocked(id, next)
	d.reconcileDependenciesLocked(id)
	d.rederiveParentEpicLocked(t, epicPluginChange{triggerChain: chain})
	d.signalWorkflowWait()
	d.broadcastTicketUpdate(id)
}

// scheduleWriteRefusalLocked reports why the daemon cannot write a ticket's
// schedule field at all. A running agent owns the file, so a write under it is
// lost when the run writes the file back. Must be called with d.mu held.
func (d *Daemon) scheduleWriteRefusalLocked(id string, t *ticket.Ticket) error {
	if t.HasOwnershipMetadata() {
		return ticket.ErrManaged
	}
	if err := ticket.CheckBoardControl(expandTilde(d.config().TicketsDir)); err != nil {
		return err
	}
	// d.running is registered when the scheduler claims the ticket, before the
	// file says in_progress, so it catches a pickup the cached status has not
	// seen yet.
	if _, running := d.running[id]; running {
		return fmt.Errorf("%w: cannot schedule ticket %s while it is running", web.ErrInvalidState, id)
	}
	return nil
}

// scheduleSetRefusalLocked reports why a ticket cannot be given a schedule, or
// nil when it can. It guards both ends: the action a person asks for, and the
// promotion the timer would make. Must be called with d.mu held.
func (d *Daemon) scheduleSetRefusalLocked(id string, t *ticket.Ticket) error {
	if t.HasWorkflowWaitAuthority() || d.workflowProbeActiveLocked(id) {
		return fmt.Errorf("%w: cannot schedule ticket %s with an active workflow wait", web.ErrInvalidState, id)
	}
	cfg := d.config()
	if err := app.ValidateWorkflowReentry(cfg, t); err != nil {
		return err
	}
	if !t.Kontora {
		return fmt.Errorf("%w: ticket %s is not initialized", web.ErrInvalidState, id)
	}
	// A schedule is a promise to move the ticket to todo, and an epic's status
	// is derived from its children. It is never picked up either, so the
	// timestamp would only put a status on it that nothing acts on.
	if t.Kind == ticket.KindEpic {
		return fmt.Errorf("%w: %s is an epic, which is never picked up", web.ErrInvalidState, id)
	}
	if err := d.scheduleWriteRefusalLocked(id, t); err != nil {
		return err
	}
	switch t.Status { //nolint:exhaustive // only open and todo can be scheduled
	case ticket.StatusOpen, ticket.StatusTodo:
	default:
		return fmt.Errorf("%w: cannot schedule ticket %s in status %s (must be open or todo)", web.ErrInvalidState, id, t.Status)
	}
	// A Plannotator session owns the ticket text, and a pending annotation owns
	// the next pickup. Either way the schedule would compete for the same move.
	if _, annotating := d.plannotator[id]; annotating {
		return fmt.Errorf("%w: a plannotator session is open for ticket %s", web.ErrInvalidState, id)
	}
	if t.AnnotationReturnStatus != "" {
		return fmt.Errorf("%w: an annotation run is pending on ticket %s", web.ErrInvalidState, id)
	}
	if reason := app.WorkflowAssignmentMismatch(cfg, t); reason != "" {
		return fmt.Errorf("%w: ticket %s, pipeline %q: %s", web.ErrInvalidState, id, t.Pipeline, reason)
	}
	return nil
}

// warnObservedWorkflowMismatchLocked is for newly read tickets at startup or
// on a change, not the scheduler's periodic scan. Supply nil before at startup.
func (d *Daemon) warnObservedWorkflowMismatchLocked(before, after *ticket.Ticket) {
	cfg := d.config()
	var previous string
	if before != nil && before.Pipeline == after.Pipeline {
		previous = app.WorkflowAssignmentMismatch(cfg, before)
	}
	d.warnWorkflowMismatch(after, previous, app.WorkflowAssignmentMismatch(cfg, after))
}

func (d *Daemon) warnWorkflowMismatch(t *ticket.Ticket, previous, current string) {
	if current != "" && current != previous {
		d.ticketLog(t.ID).Warn("saved workflow assignment is incompatible", "pipeline", t.Pipeline, "reason", current)
	}
}

// signalSchedule asks the schedule loop to recompute its next deadline. The
// channel is buffered and the send never blocks, so it is safe to call with or
// without d.mu held.
func (d *Daemon) signalSchedule() {
	select {
	case d.scheduleWake <- struct{}{}:
	default:
	}
}

// scheduleLoop promotes due tickets and sleeps until the nearest remaining
// deadline. One timer and an O(n) scan of the ticket map replace a delayed
// heap: ticket counts are small, and a heap would need stale-entry handling for
// every reschedule, clear and deletion.
func (d *Daemon) scheduleLoop(ctx context.Context) {
	timer := time.NewTimer(scheduleIdle)
	defer timer.Stop()

	for {
		d.promoteDueSchedules(time.Now())
		timer.Reset(d.nextScheduleWait(time.Now()))
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-d.scheduleWake:
		}
	}
}

// nextScheduleWait is how long the loop may sleep before scanning again.
func (d *Daemon) nextScheduleWait(now time.Time) time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()

	var (
		nearest time.Duration
		found   bool
	)
	for id, ts := range d.tickets {
		at, ok := d.pendingScheduleLocked(id, ts.ticket)
		if !ok {
			continue
		}
		// An overdue deadline is negative, so "no deadline yet" is a separate
		// flag rather than a sentinel duration.
		if until := at.Sub(now); !found || until < nearest {
			nearest, found = until, true
		}
	}
	switch {
	case !found:
		return scheduleIdle
	case nearest < scheduleFloor:
		return scheduleFloor
	case nearest < scheduleRecheck:
		return nearest
	default:
		return scheduleRecheck
	}
}

// pendingScheduleLocked returns the deadline of a ticket the loop is waiting
// on: one in open whose scheduled_at parses and whose promotion nothing
// currently refuses. A malformed value is no schedule, so a hand-edited typo
// leaves the ticket where it is rather than running it at an instant nobody
// asked for. A refused ticket contributes no deadline; every path that ends
// a refusal signals the loop.
//
// A ticket whose promotion has failed carries a retry time, and the later of
// the two is the deadline, so a file the daemon cannot write does not hold the
// loop at its floor.
//
// Must be called with d.mu held.
func (d *Daemon) pendingScheduleLocked(id string, t *ticket.Ticket) (time.Time, bool) {
	if t.Status != ticket.StatusOpen {
		return time.Time{}, false
	}
	at, ok := t.Schedule()
	if !ok || d.scheduleSetRefusalLocked(id, t) != nil {
		return time.Time{}, false
	}
	if r, backing := d.scheduleRetry[id]; backing && r.at.After(at) {
		return r.at, true
	}
	return at, true
}

// promoteDueSchedules moves every ticket whose deadline has passed to todo.
func (d *Daemon) promoteDueSchedules(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()

	var due []string
	for id, ts := range d.tickets {
		if at, ok := d.pendingScheduleLocked(id, ts.ticket); ok && !at.After(now) {
			due = append(due, id)
		}
	}
	// A backoff outlives its ticket otherwise: the entry is only ever deleted by
	// a promotion or a schedule write, and a deleted ticket makes neither.
	for id := range d.scheduleRetry {
		if ts, ok := d.tickets[id]; !ok || ts.ticket.ScheduledAt == "" {
			delete(d.scheduleRetry, id)
		}
	}
	// Map order is random; promoting in id order gives two tickets due in the
	// same pass a stable queue order.
	slices.Sort(due)
	for _, id := range due {
		d.promoteScheduledLocked(id, now)
	}
}

// promoteScheduledLocked writes status todo and removes the schedule in one
// save, then hands the ticket to the ordinary reconciliation. It does not
// enqueue: auto_pick_up and the dependency graph decide that, exactly as they
// do for a ticket a person moved to todo. Must be called with d.mu held.
func (d *Daemon) promoteScheduledLocked(id string, now time.Time) {
	ts, ok := d.tickets[id]
	if !ok {
		return
	}
	log := d.ticketLog(id)

	// The cached ticket said it was due; the file is what a pickup would act on,
	// and the watcher is debounced, so every condition is asked again of a fresh
	// read.
	t2, err := ticket.ParseFile(ts.filePath)
	if err != nil {
		log.Error("scheduled pickup: re-reading ticket failed", "err", err)
		d.backOffScheduleLocked(id, now)
		return
	}
	at, ok := d.pendingScheduleLocked(id, t2)
	if !ok || at.After(now) {
		// The cache said due and the file disagrees. Adopt the file, so the next
		// pass does not read the same stale answer. This is a changed-file
		// observation too: a later watcher read may already see it cached.
		d.warnObservedWorkflowMismatchLocked(ts.ticket, t2)
		d.setTicketState(id, t2, ts.filePath)
		return
	}

	if err := t2.SetField("status", string(ticket.StatusTodo)); err != nil {
		log.Error("scheduled pickup: setting status failed", "err", err)
		d.backOffScheduleLocked(id, now)
		return
	}
	chain := t2.ScheduleTriggerChain()
	if err := t2.ClearSchedule(); err != nil {
		log.Error("scheduled pickup: clearing the schedule failed", "err", err)
		d.backOffScheduleLocked(id, now)
		return
	}
	if err := d.writeAttributedTicketLocked(t2, ts.filePath, notify.OriginDaemon, ticketWrite{triggerChain: chain}); err != nil {
		// The schedule is still on disk, so a later pass tries again.
		log.Error("scheduled pickup: write failed", "err", err)
		d.backOffScheduleLocked(id, now)
		return
	}
	delete(d.scheduleRetry, id)

	log.Info("scheduled pickup", "due", ticket.FormatSchedule(at), "pipeline", t2.Pipeline, "stage", t2.Stage)
	// Reconciliation queues the ticket when auto_pick_up is on and nothing blocks it.
	d.reconcileScheduleWriteLocked(id, t2, ts.filePath, chain)
}

// backOffScheduleLocked pushes a ticket whose promotion failed out to a later
// deadline, doubling the wait up to scheduleRetryMax. Without it a ticket the
// daemon cannot write stays due, and the loop takes both locks, scans the map
// twice and re-reads the file every scheduleFloor for as long as it exists.
// Must be called with d.mu held.
func (d *Daemon) backOffScheduleLocked(id string, now time.Time) {
	wait := scheduleRetryInitial
	if prev, ok := d.scheduleRetry[id]; ok {
		wait = min(prev.wait*2, scheduleRetryMax)
	}
	d.scheduleRetry[id] = scheduleBackoff{at: now.Add(wait), wait: wait}
}
