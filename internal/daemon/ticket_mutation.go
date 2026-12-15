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

// Lock order is the board mutation lock, its routing admission, automationMu
// (only for bot calls), then d.mu. Callbacks must use the scoped repository,
// not public daemon methods.
func (d *Daemon) withTicketMutationScope(ctx context.Context, origin notify.Origin, fn func(app.MutationRepository) error) error {
	dir := expandTilde(d.config().TicketsDir)
	var restored string
	err := ticket.WithOfflineWriteContext(ctx, dir, func() error {
		unlock, err := d.lockBotMutation(ctx)
		if err != nil {
			return err
		}
		defer unlock()
		if err := lockWithContext(ctx, &d.mu); err != nil {
			return err
		}
		defer d.mu.Unlock()
		repo := &daemonMutationRepository{d: d, disk: store.NewDiskRepo(dir), dir: dir, origin: origin, ctx: ctx}
		mutationErr := fn(repo)
		restored = repo.restoredAfterMutation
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

// ticketWrite carries independent attribution for the lifecycle observation of a write.
type ticketWrite struct {
	plugin       event.PluginWrite
	triggerChain []string
}

// Archive and restore dispatch their ticket events and dependency reconciliation after the mutation.
type archiveTransitionKey struct{}

type daemonMutationRepository struct {
	d                     *Daemon
	disk                  *store.DiskRepo
	dir                   string
	origin                notify.Origin
	ctx                   context.Context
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
	if err := r.d.checkTransferAdmissionLocked(id); err != nil {
		return nil, err
	}
	st, err := r.disk.GetRegular(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil, app.ErrNotFound
	}
	return st, err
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
	if err := st.CheckReviewPrecondition(current.Ticket); err != nil {
		return err
	}
	if err := ticket.RejectImportedOwnership(current.Ticket); err != nil {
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
	write := ticketWrite{triggerChain: botTriggerChain(r.ctx)}
	if name := pluginWriter(r.ctx); name != "" && current.Ticket.Status != t.Status {
		write.plugin = event.PluginWrite{Name: name, Kind: event.StatusChanged}
	}
	modTime, err := r.d.writeOrdinaryTicketFile(t, st.FilePath, r.origin, write)
	if err != nil {
		return err
	}
	r.wrote = true
	if guarded {
		workflowWrite.expect(&app.StoredTicket{Ticket: t, FilePath: st.FilePath})
	}
	r.updateSavedTicket(current.Ticket, &ticketState{ticket: t, filePath: st.FilePath, modTime: modTime}, write)
	return nil
}

func (r *daemonMutationRepository) updateSavedTicket(current *ticket.Ticket, next *ticketState, write ticketWrite) {
	t := next.ticket
	archiveTransition := r.ctx.Value(archiveTransitionKey{}) == t.ID
	var cached *ticketState
	if archiveTransition {
		cached = r.d.tickets[t.ID]
		r.d.tickets[t.ID] = next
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
	if r.ctx.Value(terminalTransitionKey{}) == t.ID {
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
