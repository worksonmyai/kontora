package daemon

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

func lockWithContext(ctx context.Context, mu *sync.Mutex) error {
	if ctx.Done() == nil {
		mu.Lock()
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if mu.TryLock() {
			if err := ctx.Err(); err != nil {
				mu.Unlock()
				return err
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (d *Daemon) withTicketMutation(fn func(app.MutationRepository) error) error {
	return d.withTicketMutationOrigin(notify.OriginRequest, fn)
}

func (d *Daemon) withTicketMutationOrigin(origin notify.Origin, fn func(app.MutationRepository) error) error {
	return d.withTicketMutationScope(context.Background(), origin, fn)
}

func (d *Daemon) withTicketMutationContext(ctx context.Context, fn func(app.MutationRepository) error) error {
	return d.withTicketMutationScope(ctx, notify.OriginRequest, fn)
}

func (d *Daemon) lockTicketAdmission(ctx context.Context) (func(), error) {
	unlockBot, err := d.lockBotMutation(ctx)
	if err != nil {
		return nil, err
	}
	if err := lockWithContext(ctx, &d.mu); err != nil {
		unlockBot()
		return nil, err
	}
	return func() {
		d.mu.Unlock()
		unlockBot()
	}, nil
}

type peerTransitionKey struct{}

func (d *Daemon) MovePeerTicket(ctx context.Context, id, status string) error {
	return d.moveTicket(context.WithValue(ctx, peerTransitionKey{}, id), id, status)
}

func (d *Daemon) SkipPeerStage(ctx context.Context, id, expectedKind string) (web.TicketInfo, error) {
	return d.changeTicketStage(context.WithValue(ctx, peerTransitionKey{}, id), id, nil, expectedKind)
}

// A graph can start at a control node that leads straight to Done.
func (d *Daemon) RestartPeerWorkflow(ctx context.Context, id string) error {
	return d.workflowRestart(context.WithValue(ctx, peerTransitionKey{}, id), id)
}

func (d *Daemon) RestartPeerWorkflowFrom(ctx context.Context, id string, req web.WorkflowRestartFromRequest) (web.TicketInfo, error) {
	return d.workflowRestartFrom(context.WithValue(ctx, peerTransitionKey{}, id), id, req)
}

// Move chooses Run or Retry from disk, even when the watcher has not caught up.
// Wait for any writer and check the caller's revision before preparing either
// operation. The selected mutation checks the entire board and rereads the ticket.
func (d *Daemon) readTicketForMove(ctx context.Context, id string) (*ticket.Ticket, error) {
	dir := expandTilde(d.config().TicketsDir)
	var t *ticket.Ticket
	err := ticket.WithBoardMutationContext(ctx, dir, func() error {
		if err := ticket.CheckBoardControl(dir); err != nil {
			return err
		}
		unlock, err := d.lockTicketAdmission(ctx)
		if err != nil {
			return err
		}
		defer unlock()
		pluginWrite, _ := ctx.Value(pluginTicketWriteKey{}).(*pluginTicketWrite)
		st, err := d.readMutationTicketLocked(store.NewDiskRepo(dir), pluginWrite, id)
		if err != nil {
			return err
		}
		t = st.Ticket
		return nil
	})
	return t, mapAppError(err)
}

// Lock order is the board mutation lock, its routing admission, automationMu
// (only for bot calls), then d.mu. Callbacks must use the scoped repository,
// not public daemon methods.
func (d *Daemon) withTicketMutationScope(ctx context.Context, origin notify.Origin, fn func(app.MutationRepository) error) error {
	dir := expandTilde(d.config().TicketsDir)
	var restored string
	err := ticket.WithOfflineWriteContext(ctx, dir, func() error {
		unlock, err := d.lockTicketAdmission(ctx)
		if err != nil {
			return err
		}
		defer unlock()
		disk := store.NewDiskRepo(dir)
		if _, bulk := ctx.Value(archiveTransitionKey{}).(ticketBatch); bulk {
			disk = store.NewArchiveDiskRepo(dir)
		}
		repo := &daemonMutationRepository{d: d, disk: disk, dir: dir, origin: origin, ctx: ctx}
		repo.pluginWrite, _ = ctx.Value(pluginTicketWriteKey{}).(*pluginTicketWrite)
		mutationErr := fn(repo)
		restored = repo.restoredAfterMutation
		if mutationErr != nil && repo.pluginWrite != nil && repo.wrote {
			// A link can fail on its second ticket after the first was saved.
			return fmt.Errorf("%w: %w", ticket.ErrPublished, mutationErr)
		}
		return mutationErr
	})
	if restored != "" {
		d.mu.Lock()
		if ts := d.tickets[restored]; ts != nil && ts.ticket.Status != ticket.StatusArchived {
			d.broadcastTicketRestored(restored)
		}
		d.mu.Unlock()
	}
	return err
}

func (d *Daemon) buildService() *app.Service {
	return d.buildServiceContext(context.Background())
}

func (d *Daemon) buildServiceContext(ctx context.Context) *app.Service {
	repo := store.NewDaemonRepo(store.DaemonRepoCallbacks{
		WithMutation: func(fn func(app.MutationRepository) error) error {
			return d.withTicketMutationContext(ctx, fn)
		},
		PathLookup: func(id string) (string, error) {
			if err := lockWithContext(ctx, &d.mu); err != nil {
				return "", err
			}
			defer d.mu.Unlock()
			if ts := d.tickets[id]; ts != nil {
				return ts.filePath, nil
			}
			return "", app.ErrNotFound
		},
	})
	return app.New(d.config, &daemonServiceRepository{DaemonRepo: repo, d: d, ctx: ctx}, &daemonRuntime{d: d})
}

type daemonServiceRepository struct {
	*store.DaemonRepo
	d   *Daemon
	ctx context.Context
}

func (r *daemonServiceRepository) List() ([]*app.StoredTicket, error) {
	if err := lockWithContext(r.ctx, &r.d.mu); err != nil {
		return nil, err
	}
	defer r.d.mu.Unlock()
	result := make([]*app.StoredTicket, 0, len(r.d.tickets))
	for _, ts := range r.d.tickets {
		result = append(result, &app.StoredTicket{Ticket: ts.ticket.Clone(), FilePath: ts.filePath})
	}
	return result, nil
}

// ticketWrite carries event details that the ticket diff cannot supply.
type ticketWrite struct {
	plugin       event.PluginWrite
	triggerChain []string
	simpleExit   *simpleStageExit
}

type simpleStageExitKey struct{}

type simpleStageExit struct {
	run    int
	failed bool
}

// Ordinary runs have no invocation history. Only the guarded exit write
// can distinguish a finished stage from an operator changing the status.
func withSimpleStageExit(ctx context.Context, t *ticket.Ticket, run agentRun, index int, hookErr error) context.Context {
	if run.Execution != nil || t.IsAgentEpic() {
		return ctx
	}
	exit := simpleStageExit{run: index, failed: run.Result.ExitCode != 0 || run.pauses() || hookErr != nil}
	return context.WithValue(ctx, simpleStageExitKey{}, exit)
}

func setTicketRunTrigger(t *ticket.Ticket, chain []string) error {
	if !continuesTicketRun(t) && !isTerminalOverride(t.Status) {
		chain = nil
	}
	return t.SetRunTriggerChain(chain)
}

// Archive and restore dispatch their ticket events and dependency reconciliation after the mutation.
type archiveTransitionKey struct{}

// ticketBatch replaces the single ticket ID in a transition key for a bulk archive.
type ticketBatch map[string]bool

func inTransition(ctx context.Context, key any, id string) bool {
	switch value := ctx.Value(key).(type) {
	case string:
		return value == id
	case ticketBatch:
		return value[id]
	}
	return false
}

type daemonMutationRepository struct {
	d                     *Daemon
	disk                  *store.DiskRepo
	dir                   string
	origin                notify.Origin
	ctx                   context.Context
	pluginWrite           *pluginTicketWrite
	wrote                 bool
	restoredAfterMutation string
}

func (r *daemonMutationRepository) Resolve(id string) (string, error) {
	if _, err := r.Get(id); err != nil {
		return "", err
	}
	return id, nil
}

func (r *daemonMutationRepository) Get(id string) (*app.StoredTicket, error) {
	return r.d.readMutationTicketLocked(r.disk, r.pluginWrite, id)
}

func (d *Daemon) readMutationTicketLocked(disk *store.DiskRepo, pluginWrite *pluginTicketWrite, id string) (*app.StoredTicket, error) {
	if err := d.checkTransferAdmissionLocked(id); err != nil {
		return nil, err
	}
	st, err := disk.GetRegular(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil, app.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// Save reads the file again through Get. Run and workflow release can
	// accept a request without saving a ticket, so check the first read too.
	if err := ticket.RejectImportedOwnership(st.Ticket); err != nil {
		return nil, err
	}
	if pluginWrite != nil {
		if err := pluginWrite.check(d, st.Ticket); err != nil {
			return nil, err
		}
	}
	return st, nil
}

func (r *daemonMutationRepository) List() ([]*app.StoredTicket, error) {
	tickets, err := r.disk.List()
	if err != nil {
		return nil, err
	}
	visible := tickets[:0]
	for _, st := range tickets {
		if err := r.d.checkTransferAdmissionLocked(st.Ticket.ID); err == nil {
			visible = append(visible, st)
		}
	}
	return visible, nil
}

func (d *Daemon) guardParentChangeLocked(t *ticket.Ticket) error {
	if err := app.ValidateParentChange(t); err != nil {
		return err
	}
	id := t.ID
	_, live := d.liveRuns[id]
	if d.running[id] != nil || d.executions[id] != nil || live || d.launchBlocksRecovery(id) {
		return fmt.Errorf("%w: cannot change parent of ticket %s until execution stops", app.ErrInvalidState, id)
	}
	return nil
}

func (r *daemonMutationRepository) checkReviewTransition(current *ticket.Ticket, proposed *app.StoredTicket) error {
	// Move, Skip and a workflow restart can finish a review. Only review-complete checks the revision the peer inspected.
	if current.Status == ticket.StatusHumanReview && proposed.Ticket.Status == ticket.StatusDone && r.ctx.Value(peerTransitionKey{}) == current.ID {
		return fmt.Errorf("%w: inspect the Final Outcome and use review-complete to finish Human review", app.ErrInvalidState)
	}
	return proposed.CheckReviewPrecondition(current)
}

func (r *daemonMutationRepository) Save(st *app.StoredTicket) error {
	if st == nil || st.Ticket == nil {
		return fmt.Errorf("missing ticket")
	}
	if err := ticket.RejectImportedOwnership(st.Ticket); err != nil {
		return err
	}
	if filepath.Clean(filepath.Dir(st.FilePath)) != filepath.Clean(r.dir) || !ticket.IsCanonicalPath(st.FilePath, st.Ticket.ID) {
		return fmt.Errorf("ticket path outside repository")
	}
	current, err := r.Get(st.Ticket.ID)
	if err != nil {
		return err
	}
	if err := st.CheckFilePrecondition(current); err != nil {
		return err
	}
	if err := r.checkReviewTransition(current.Ticket, st); err != nil {
		return err
	}
	if cached, ok := r.d.tickets[st.Ticket.ID]; ok && filepath.Clean(cached.filePath) != filepath.Clean(st.FilePath) {
		return fmt.Errorf("ticket path changed")
	}
	if current.Ticket.Parent != st.Ticket.Parent {
		if err := r.d.guardParentChangeLocked(current.Ticket); err != nil {
			return err
		}
	}
	workflowWrite, _ := r.ctx.Value(workflowRunWriteKey{}).(*workflowRunWrite)
	guarded := workflowWrite != nil && workflowWrite.before != nil && workflowWrite.before.Ticket.ID == st.Ticket.ID
	if guarded {
		if err := workflowWrite.check(r.d.instanceName, current, st); err != nil {
			return err
		}
	}
	if err := r.pauseParkedContinuation(current.Ticket, st.Ticket); err != nil {
		return err
	}
	write := r.attribution(current.Ticket, st.Ticket)
	if err := prepareRunTrigger(current.Ticket, st.Ticket, write.triggerChain); err != nil {
		return err
	}
	data, err := st.Ticket.Marshal()
	if err != nil {
		return err
	}
	t, err := ticket.ParseBytes(data)
	if err != nil {
		return err
	}
	if t.ID != st.Ticket.ID {
		return fmt.Errorf("ticket id does not match destination")
	}
	if err := ticket.RejectImportedOwnership(t); err != nil {
		return err
	}
	// Once the first save succeeds, finish the mutation rather than interrupt a multi-ticket write.
	if !r.wrote {
		if err := r.ctx.Err(); err != nil {
			return err
		}
	}
	modTime, err := r.d.writeOrdinaryTicketFile(t, st.FilePath, r.origin, write)
	if err != nil {
		return err
	}
	r.wrote = true
	if r.pluginWrite != nil {
		r.pluginWrite.revisions[t.ID] = pluginTicketRevision(t)
	}
	if guarded {
		workflowWrite.expect(&app.StoredTicket{Ticket: t, FilePath: st.FilePath})
	}
	next := &ticketState{ticket: t, filePath: st.FilePath, modTime: modTime}
	if continuesTicketRun(t) {
		next.triggerChain = t.RunTriggerChain()
	}
	r.updateSavedTicket(current.Ticket, next, write)
	return nil
}

func prepareRunTrigger(before, after *ticket.Ticket, chain []string) error {
	if before.Status != after.Status || continuesTicketRun(before) != continuesTicketRun(after) ||
		len(chain) != 0 && graphExecutionChanged(before, after) {
		return setTicketRunTrigger(after, chain)
	}
	return nil
}

func (r *daemonMutationRepository) attribution(before, after *ticket.Ticket) ticketWrite {
	write := ticketWrite{triggerChain: botTriggerChain(r.ctx)}
	if exit, ok := r.ctx.Value(simpleStageExitKey{}).(simpleStageExit); ok {
		write.simpleExit = &exit
	}
	if r.ctx.Value(schedulePromotionKey{}) != nil {
		// Even an empty schedule chain supersedes the cached run's ancestry.
		write.triggerChain = before.ScheduleTriggerChain()
	} else if len(write.triggerChain) == 0 && (r.origin == notify.OriginDaemon || r.origin == notify.OriginObserved) {
		if prior := r.d.tickets[after.ID]; prior != nil {
			write.triggerChain = prior.triggerChain
		} else if continuesTicketRun(before) {
			// Startup can recover a renamed instance's claim before the board scan.
			write.triggerChain = before.RunTriggerChain()
		}
	}
	if name := pluginWriter(r.ctx); name != "" {
		// An unseen status change on disk does not belong to the plugin.
		write.plugin = event.PluginWrite{Name: name, Kind: event.TicketUpdated}
		if before.Status != after.Status {
			write.plugin.Kind = event.StatusChanged
		}
	}
	return write
}

func continuesTicketRun(t *ticket.Ticket) bool {
	return t.Status == ticket.StatusTodo || t.IsRunning() || t.GraphState != nil && t.GraphState.Wait != nil && !t.GraphState.Wait.Disarmed
}

func (r *daemonMutationRepository) updateSavedTicket(current *ticket.Ticket, next *ticketState, write ticketWrite) {
	t := next.ticket
	archiveTransition := inTransition(r.ctx, archiveTransitionKey{}, t.ID)
	var cached *ticketState
	if archiveTransition {
		cached = r.d.tickets[t.ID]
		r.d.installTicketLocked(t.ID, next)
		if cached != nil && cached.ticket.Status == ticket.StatusArchived && t.Status != ticket.StatusArchived {
			r.restoredAfterMutation = t.ID
		}
	} else {
		cached = r.d.replaceTicketStateLocked(t.ID, next)
	}
	var previous *ticket.Ticket
	if cached != nil {
		previous = cached.ticket
	}
	r.d.reconcileSavedScheduleLocked(previous, t)
	if inTransition(r.ctx, terminalTransitionKey{}, t.ID) {
		r.d.authorizeTerminalCleanupLocked(r.d.ticketLog(t.ID), current, t, next.filePath)
	}
	if !archiveTransition {
		r.d.reconcileDependenciesLocked(t.ID)
		r.d.signalWorkflowWait()
	}
	r.d.signalSupervisors()
	if t.Kind == ticket.KindEpic {
		r.d.rederiveEpicLocked(t.ID, "", epicPluginChange{triggerChain: write.triggerChain})
	} else {
		r.d.rederiveEpicMoveLocked(previous, t, epicPluginChange{
			writer: write.plugin.Name, beforeChild: current, triggerChain: write.triggerChain,
		})
	}
}

// A save can adopt disk edits the watcher has not seen; the self-write then
// suppresses the watcher event. Compare against what the scheduler last saw,
// not the pre-save disk read, to catch assignment drift even on a body edit.
func (d *Daemon) reconcileSavedScheduleLocked(before, after *ticket.Ticket) {
	if after.ScheduledAt == "" && (before == nil || before.ScheduledAt == "") {
		return
	}
	d.warnObservedWorkflowMismatchLocked(before, after)
	var beforeAt time.Time
	var wasPending bool
	if before != nil {
		beforeAt, wasPending = d.pendingScheduleLocked(before.ID, before)
	}
	afterAt, pending := d.pendingScheduleLocked(after.ID, after)
	if wasPending != pending || !beforeAt.Equal(afterAt) {
		d.signalSchedule()
	}
}

// A failed pickup can park a ready continuation before binding it. Disarm
// it so Retry is offered; leave the saved visit and wake evidence intact.
func (r *daemonMutationRepository) pauseParkedContinuation(current, target *ticket.Ticket) error {
	if state := target.GraphState; r.origin == notify.OriginDaemon && current.Status != ticket.StatusPaused &&
		target.Status == ticket.StatusPaused && target.InvocationID == "" && state != nil && state.Continuation &&
		state.Wait != nil && state.Wait.Phase == "ready" && !state.Wait.Disarmed && state.Revision != math.MaxUint64 {
		_, err := app.PauseWorkflowWait(target)
		return err
	}
	return nil
}

func (d *Daemon) mutateTicket(id string, mutate func(*ticket.Ticket) error) error {
	return d.mutateTicketContext(context.Background(), id, mutate)
}

func (d *Daemon) mutateTicketContext(ctx context.Context, id string, mutate func(*ticket.Ticket) error) error {
	if err := d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		if err := mutate(st.Ticket); err != nil {
			return err
		}
		return repo.Save(st)
	}); err != nil {
		return mapAppError(err)
	}
	d.broadcastTicketUpdateLocking(id)
	return nil
}
