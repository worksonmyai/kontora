package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/tmux"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func (d *Daemon) ticketLaunchJournal() (*launchjournal.Journal, error) {
	if j := d.launches.Load(); j != nil {
		return j, nil
	}
	cfg := d.config()
	return launchjournal.Open(cfg.LogsDir, cfg.TicketsDir, d.lockPath)
}

type launchAuthority struct {
	missing   bool
	execution executionIdentity
}

func (d *Daemon) readLaunchAuthority(id string) (launchAuthority, error) {
	return d.readRecordedLaunchAuthority(launchjournal.Record{TicketID: id})
}

// A former local name is evidence only for the exact claim bound to this
// record. It does not authorize other tickets or later claims of the same name.
func (d *Daemon) readRecordedLaunchAuthority(r launchjournal.Record) (launchAuthority, error) {
	board := expandTilde(d.config().TicketsDir)
	if err := ticket.CheckBoardControl(board); err != nil {
		return launchAuthority{}, err
	}
	if pending, err := store.HasPendingTransfer(board, r.TicketID); err != nil || pending {
		return launchAuthority{}, errors.Join(errExecutionChanged, err)
	}
	path := filepath.Join(board, r.TicketID+".md")
	t, err := ticket.ParseFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return launchAuthority{missing: true}, nil
	}
	if err != nil {
		return launchAuthority{}, err
	}
	if t.ID != r.TicketID || !ticket.IsCanonicalPath(path, t.ID) || t.HasOwnershipMetadata() {
		return launchAuthority{}, errExecutionChanged
	}
	if r.Instance != "" && r.Instance != d.instanceName {
		if !matchesLaunchClaim(t, r.Instance, r.Started, r.Invocation) {
			return launchAuthority{}, errExecutionChanged
		}
	} else if d.claimedElsewhere(t) {
		return launchAuthority{}, errExecutionChanged
	}
	return launchAuthority{execution: executionOf(t)}, nil
}

func matchesLaunchClaim(t *ticket.Ticket, owner, started, invocation string) bool {
	return owner != "" && t.ClaimedBy == owner && t.StartedAt != nil && !t.StartedAt.IsZero() &&
		t.StartedAt.UTC().Format(time.RFC3339Nano) == started && t.InvocationID == invocation
}

// ResolveTicketTerminal never falls back to a session or window name.
func (d *Daemon) ResolveTicketTerminal(id string) (tmux.WindowIdentity, error) {
	if !ticket.IsSafeID(id) {
		return tmux.WindowIdentity{}, launchjournal.ErrNoTerminal
	}
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return tmux.WindowIdentity{}, err
	}
	before, err := d.readLaunchAuthority(id)
	if err != nil || before.missing {
		return tmux.WindowIdentity{}, errors.Join(launchjournal.ErrNoTerminal, err)
	}
	record, err := j.Load(id)
	if err != nil {
		return tmux.WindowIdentity{}, errors.Join(launchjournal.ErrNoTerminal, err)
	}
	if record.Started != "" && record.Started != before.execution.started || record.State == launchjournal.Ready && record.Invocation != before.execution.invocation {
		return tmux.WindowIdentity{}, launchjournal.ErrNoTerminal
	}
	identity, err := j.ResolveWith(id, d.windows.inspectIdentity)
	if err != nil {
		return tmux.WindowIdentity{}, err
	}
	if after, err := d.readLaunchAuthority(id); err != nil || after != before {
		return tmux.WindowIdentity{}, errors.Join(launchjournal.ErrNoTerminal, errExecutionChanged, err)
	}
	if after, err := j.Load(id); err != nil || after != record {
		return tmux.WindowIdentity{}, errors.Join(launchjournal.ErrNoTerminal, launchjournal.ErrChanged, err)
	}
	return identity, nil
}

type ticketLaunchBinding struct {
	evaluation, poll string
	annotation       bool
}

// Record non-start before the ticket claim is visible. An intent replaces this
// evidence before invoking tmux. Keep any earlier failure shell until verified stop.
func (d *Daemon) recordUnlaunchedClaimLocked(t *ticket.Ticket) error {
	if !d.journalRunner {
		return nil
	}
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return err
	}
	r, err := j.Load(t.ID)
	var previous *launchjournal.Record
	switch {
	case errors.Is(err, os.ErrNotExist):
		r = launchjournal.Record{TicketID: t.ID, Generation: newSessionID(), State: launchjournal.Stopped}
	case err != nil:
		return err
	case r.State == launchjournal.Stopped || r.State == launchjournal.DebugShell:
		previous = new(r)
	default:
		return launchjournal.ErrReserved
	}
	r.ClaimStarted, r.ClaimOwner = executionOf(t).started, t.ClaimedBy
	r.ClaimBinding = d.unlaunchedClaimBinding(t)
	return j.Replace(previous, r)
}

// A fresh claim can precede worktree creation. If there is no checkout to
// bind yet, the marker still proves non-start but cannot authorize a rename
// replay against whatever checkout happens to exist later.
func (d *Daemon) unlaunchedClaimBinding(t *ticket.Ticket) launchjournal.ClaimBinding {
	if t.Path == "" || t.Branch == "" || t.GraphState != nil || t.IsAgentEpic() || t.AnnotationReturnStatus != "" {
		return launchjournal.ClaimBinding{}
	}
	repo := expandTilde(t.Path)
	common, err := worktree.CommonDir(repo)
	if err != nil {
		return launchjournal.ClaimBinding{}
	}
	checkout, err := worktree.FindWorktreeForBranch(repo, t.Branch)
	if err != nil || checkout == "" || worktree.CheckBranch(repo, checkout, t.Branch) != nil {
		return launchjournal.ClaimBinding{}
	}
	if t.HasCheckoutInput() && launchWorktreePath(checkout) != launchWorktreePath(d.worktrees.Path(filepath.Base(repo), t.ID)) {
		return launchjournal.ClaimBinding{}
	}
	return launchjournal.ClaimBinding{Repository: common, Branch: t.Branch, Worktree: launchWorktreePath(checkout), Pipeline: t.Pipeline, Stage: t.Stage}
}

func (d *Daemon) ticketLaunchResources(t *ticket.Ticket, dir string, annotation bool) (common, branch, checkout string, err error) {
	repo := expandTilde(t.Path)
	checkout = launchWorktreePath(dir)
	if annotation {
		if repo == "" {
			return "", "", "", nil
		}
		name, _, err := d.resolvePath(t)
		if err != nil {
			return "", "", "", err
		}
		if checkout != launchWorktreePath(d.worktrees.Path(name, t.ID)) {
			return "", "", "", nil
		}
	}
	if repo != "" {
		common, err = worktree.CommonDir(repo)
		if err != nil {
			return "", "", "", fmt.Errorf("resolve ticket launch repository: %w", err)
		}
	}
	return common, ticketBranch(d.config(), t), checkout, nil
}

// runTicketLaunch is deliberately not the general runner: automations and
// DirectRunner retain their own lifecycle/evidence contracts.
func (d *Daemon) runTicketLaunch(ctx context.Context, t *ticket.Ticket, path string, p RunnerParams, binding ticketLaunchBinding) (process.Result, error) {
	notStarted := process.Result{ExitCode: -1, ExitedAt: time.Now(), Termination: process.TerminationNotStarted}
	checkFields := func() error {
		if t.GraphState == nil {
			return nil
		}
		return config.ValidateWorkflowFields(d.config().Pipelines[t.Pipeline].Graph, t.GraphState)
	}
	authority := d.launchAuthorityCheck(ctx, t, path, binding.poll != "", checkFields)
	if err := d.checkTicketLaunchInputs(ctx, d.config(), t, p.Dir, binding.poll != ""); err != nil {
		return notStarted, err
	}
	if err := checkFields(); err != nil {
		return notStarted, err
	}
	if !d.journalRunner {
		if (t.HasCheckoutInput() || t.GraphState != nil && len(t.GraphState.TicketFields) > 0) && !authority() {
			return notStarted, errExecutionChanged
		}
		return d.runner(ctx, p)
	}
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return notStarted, err
	}
	common, branch, worktreePath, err := d.ticketLaunchResources(t, p.Dir, binding.annotation && !t.HasCheckoutInput())
	if err != nil {
		return notStarted, err
	}
	if !authority() {
		return notStarted, errExecutionChanged
	}
	// The invocation may have been bound after the original snapshot was taken.
	current, err := d.readLaunchAuthority(t.ID)
	if err != nil || current.missing {
		return notStarted, errors.Join(errExecutionChanged, err)
	}
	r := launchjournal.Record{TicketID: t.ID, Generation: newSessionID(), State: launchjournal.Intent, Instance: d.instanceName,
		Repository: common, Branch: branch, Worktree: worktreePath, Supervisor: t.IsAgentEpic(),
		Started: current.execution.started, Invocation: current.execution.invocation, Evaluation: binding.evaluation, Poll: binding.poll}
	if err := d.persistLaunchIntent(j, r); err != nil {
		return notStarted, err
	}
	if !authority() {
		return d.finishTicketLaunch(j, r, tmux.WindowIdentity{}, notStarted, errExecutionChanged, false)
	}
	var captured tmux.WindowIdentity
	d.bindLaunchCallbacks(&p, j, r, &captured, authority)
	if t.GraphState != nil {
		// Reload can publish after BeforeRelease. Keep the final field check
		// and gate signal under d.mu, already held by the exit-code scope.
		scope := p.withLaunchScope
		p.withLaunchScope = func(release func() error) error {
			checkedRelease := func() error {
				if err := checkFields(); err != nil {
					return err
				}
				return release()
			}
			if scope != nil {
				return scope(checkedRelease)
			}
			d.mu.Lock()
			defer d.mu.Unlock()
			return checkedRelease()
		}
	}
	result, runErr := d.runner(ctx, p)
	// Only a nonzero payload exit can hand off to a live failure shell.
	debug := !p.RequireTermination && runErr == nil && result.ExitCode > 0 && result.Termination == process.TerminationUnknown
	if !p.RequireTermination && runErr == nil && result.ExitCode == 0 && result.Termination == process.TerminationUnknown && captured != (tmux.WindowIdentity{}) {
		// The wrapper can still be exiting after publishing its exit file.
		if err := d.stopRecordedWindow(j, t.ID, r.Generation, captured, true); err != nil {
			runErr = err
		} else {
			result.Termination = process.TerminationWindowGone
		}
	}
	return d.finishTicketLaunch(j, r, captured, result, runErr, debug)
}

func (d *Daemon) launchAuthorityCheck(ctx context.Context, t *ticket.Ticket, path string, polling bool, checkFields func() error) func() bool {
	return func() bool {
		if checkFields() != nil {
			return false
		}
		if !polling {
			return d.executionCurrent(ctx, t, path)
		}
		current, err := d.readLaunchAuthority(t.ID)
		return ctx.Err() == nil && err == nil && !current.missing && current.execution == executionOf(t)
	}
}

func (d *Daemon) recordActionLaunch(t *ticket.Ticket, checkout string) (*launchjournal.Journal, launchjournal.Record, error) {
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return nil, launchjournal.Record{}, err
	}
	common, branch, checkout, err := d.ticketLaunchResources(t, checkout, false)
	if err != nil {
		return nil, launchjournal.Record{}, err
	}
	r := launchjournal.Record{TicketID: t.ID, Generation: newSessionID(), State: launchjournal.Intent, Instance: d.instanceName,
		Repository: common, Branch: branch, Worktree: checkout, Started: executionOf(t).started, Invocation: t.InvocationID}
	if err := d.persistLaunchIntent(j, r); err != nil {
		return nil, launchjournal.Record{}, err
	}
	return j, r, nil
}

func (d *Daemon) stopActionLaunch(j *launchjournal.Journal, intent launchjournal.Record) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := d.readLaunchAuthority(intent.TicketID); err != nil {
		return errors.Join(process.ErrTerminationUncertain, err)
	}
	stopped := intent
	stopped.State = launchjournal.Stopped
	if err := j.Replace(&intent, stopped); err != nil {
		return errors.Join(process.ErrTerminationUncertain, fmt.Errorf("persist action launch stop: %w", err))
	}
	return nil
}

func (d *Daemon) persistLaunchIntent(j *launchjournal.Journal, r launchjournal.Record) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.GuardTicketLaunch("", r.Repository, r.Branch, r.Worktree); err != nil {
		return err
	}
	previous, err := j.Load(r.TicketID)
	var expected *launchjournal.Record
	if err == nil && previous.State == launchjournal.Stopped {
		expected = &previous
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.Join(process.ErrTerminationUncertain, launchjournal.ErrReserved, err)
	}
	if err := j.Replace(expected, r); err != nil {
		// The rename may have succeeded before directory sync failed, so the intent may still reserve resources.
		if latest, loadErr := j.Load(r.TicketID); loadErr == nil && latest.Generation == r.Generation {
			err = errors.Join(process.ErrTerminationUncertain, err)
		}
		return fmt.Errorf("persist ticket launch intent: %w", err)
	}
	return nil
}

func (d *Daemon) bindLaunchCallbacks(p *RunnerParams, j *launchjournal.Journal, r launchjournal.Record, captured *tmux.WindowIdentity, authority func() bool) {
	var created launchjournal.Record
	callback := p.OnWindowCreated
	p.StableWindowIdentity = true
	p.RequireTermination = p.RequireTermination || p.Interactive
	p.OnWindowCreated = func(id tmux.WindowIdentity) error {
		*captured = id
		next := r
		next.State, next.Window = launchjournal.Created, id
		d.mu.Lock()
		err := j.Replace(&r, next)
		d.mu.Unlock()
		if err != nil {
			return err
		}
		if callback != nil {
			if err := callback(id); err != nil {
				return err
			}
		}
		created = next
		if !authority() {
			return errExecutionChanged
		}
		return nil
	}
	beforeRelease := p.BeforeRelease
	p.BeforeRelease = func() error {
		if beforeRelease != nil {
			if err := beforeRelease(); err != nil {
				return err
			}
		}
		if !authority() {
			return errExecutionChanged
		}
		if current, err := j.Load(r.TicketID); err != nil || current != created || created.State != launchjournal.Created {
			return errors.Join(launchjournal.ErrChanged, err)
		}
		return nil
	}
	ready := p.OnReady
	p.OnReady = func() {
		if !authority() {
			return
		}
		d.mu.Lock()
		next := created
		next.State = launchjournal.Ready
		err := j.Replace(&created, next)
		d.mu.Unlock()
		if err != nil {
			d.ticketLog(r.TicketID).Error("publish ticket terminal", "err", err)
			return
		}
		if ready != nil {
			ready()
		}
	}
}

func (d *Daemon) finishTicketLaunch(j *launchjournal.Journal, intent launchjournal.Record, captured tmux.WindowIdentity, result process.Result, runErr error, debug bool) (process.Result, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	latest, err := j.Load(intent.TicketID)
	if err == nil && (latest.Generation != intent.Generation || latest.HasWindow() && latest.Window != captured) {
		err = launchjournal.ErrChanged
	}
	if err == nil {
		stop := (result.Termination == process.TerminationNotStarted && captured == (tmux.WindowIdentity{}) && !latest.HasWindow()) ||
			(result.Termination == process.TerminationWindowGone && captured != (tmux.WindowIdentity{}))
		next := latest
		switch {
		case stop:
			next.State, next.Window = launchjournal.Stopped, captured
		case debug && latest.HasWindow():
			next.State = launchjournal.DebugShell
		default:
			err = launchjournal.ErrReserved
		}
		if err == nil && next != latest {
			// A recorded launch may be stopped even after our ticket is deleted,
			// but never write recovery under changed board/foreign authority.
			if _, err = d.readLaunchAuthority(intent.TicketID); err == nil {
				err = j.Replace(&latest, next)
			}
		}
	}
	if err != nil {
		result.Termination = process.TerminationUnknown
		return result, errors.Join(runErr, process.ErrTerminationUncertain, fmt.Errorf("ticket launch %s: %w; inspect the launch journal under logs_dir/ticket-launches-v1", intent.Generation, err))
	}
	return result, runErr
}

// stopRecordedWindow checks exact identity, then rechecks the full record and
// ticket authority after each tmux operation. It never holds d.mu across tmux.
func (d *Daemon) stopRecordedWindow(j *launchjournal.Journal, id, generation string, identity tmux.WindowIdentity, kill bool) error {
	_, err := d.stopRecordedWindowWithInspection(j, id, generation, identity, kill, d.windows.inspectIdentity)
	return err
}

func (d *Daemon) stopRecordedWindowWithInspection(j *launchjournal.Journal, id, generation string, identity tmux.WindowIdentity, kill bool, inspect func(tmux.WindowIdentity) (bool, error)) (launchjournal.Record, error) {
	before, err := j.Load(id)
	if err != nil || before.Generation != generation || !before.HasWindow() || before.Window != identity || before.State == launchjournal.Stopped {
		return launchjournal.Record{}, errors.Join(launchjournal.ErrChanged, err)
	}
	authority, err := d.readRecordedLaunchAuthority(before)
	if err != nil {
		return launchjournal.Record{}, err
	}
	check := func() error {
		latest, err := j.Load(id)
		if err != nil || latest != before {
			return errors.Join(launchjournal.ErrChanged, err)
		}
		after, err := d.readRecordedLaunchAuthority(before)
		if err != nil || after != authority {
			return errors.Join(errExecutionChanged, err)
		}
		return nil
	}
	present, err := inspect(identity)
	if err = errors.Join(err, check()); err != nil {
		return launchjournal.Record{}, err
	}
	if present && kill {
		if err := d.windows.killIdentity(identity); err != nil {
			return launchjournal.Record{}, err
		}
		if err := check(); err != nil {
			return launchjournal.Record{}, err
		}
		present, err = inspect(identity)
		if err = errors.Join(err, check()); err != nil {
			return launchjournal.Record{}, err
		}
	}
	if present {
		return launchjournal.Record{}, launchjournal.ErrReserved
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := check(); err != nil {
		return launchjournal.Record{}, err
	}
	next := before
	next.State = launchjournal.Stopped
	return next, j.Replace(&before, next)
}

func (d *Daemon) prepareTicketLaunch(t *ticket.Ticket) error {
	if !d.journalRunner {
		return nil
	}
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return err
	}
	r, err := j.Load(t.ID)
	if errors.Is(err, os.ErrNotExist) || err == nil && r.State == launchjournal.Stopped {
		return nil
	}
	if err == nil && r.State == launchjournal.DebugShell {
		return d.stopRecordedWindow(j, t.ID, r.Generation, r.Window, true)
	}
	return errors.Join(launchjournal.ErrReserved, err)
}

func (d *Daemon) reconcileTicketLaunchLoop(ctx context.Context) {
	ticks := time.NewTicker(time.Second)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
			if err := d.reconcileTicketLaunchesContext(ctx, false); err != nil && ctx.Err() == nil {
				d.log.Error("reconcile ticket launches", "err", err)
			}
		}
	}
}

func (d *Daemon) reconcileTicketLaunches(startup bool) error {
	return d.reconcileTicketLaunchesWithInspection(context.Background(), startup, d.windows.inspectIdentity)
}

// Startup also reconciles records for deleted tickets. Later passes only
// verify absence, never kill a live shell.
func (d *Daemon) reconcileTicketLaunchesContext(ctx context.Context, startup bool) error {
	inspect := d.windows.inspectIdentity
	if !startup {
		inspect = func(id tmux.WindowIdentity) (bool, error) {
			return tmux.InspectWindowIdentityContext(ctx, id)
		}
	}
	return d.reconcileTicketLaunchesWithInspection(ctx, startup, inspect)
}

// A stopped launch can still release capacity after the first poll that saw it.
func (d *Daemon) heldLaunchIDs() map[string]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	held := make(map[string]bool)
	for id := range d.launchHeld {
		held[id] = true
	}
	for id := range d.recoveredReservations {
		held[id] = true
	}
	for id, probe := range d.workflowProbes {
		if probe != nil && probe.retained {
			held[id] = true
		}
	}
	return held
}

func (d *Daemon) reconcileTicketLaunchesWithInspection(ctx context.Context, startup bool, inspect func(tmux.WindowIdentity) (bool, error)) error {
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return err
	}
	var records []launchjournal.Record
	if startup {
		records, err = j.List()
	} else {
		records, err = j.ListForReconciliation(d.heldLaunchIDs())
	}
	if err != nil {
		return err
	}
	for _, r := range records {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if r.State == launchjournal.Stopped {
			if !startup {
				d.mu.Lock()
				_, retained := d.recoveredReservations[r.TicketID]
				probe := d.workflowProbes[r.TicketID]
				held := d.launchHeld[r.TicketID] != nil || retained || probe != nil && probe.retained
				d.mu.Unlock()
				if !held {
					continue
				}
			}
			d.recoverRenamedOrdinaryClaim(ctx, j, r, startup)
			if !startup {
				d.reconcileStoppedLaunch(j, r)
			}
			continue
		}
		if !startup {
			d.mu.Lock()
			probe := d.workflowProbes[r.TicketID]
			_, retained := d.recoveredReservations[r.TicketID]
			active := d.running[r.TicketID] != nil && !retained || probe != nil && !probe.retained
			d.mu.Unlock()
			if active || !r.HasWindow() {
				continue
			}
		}
		err := launchjournal.ErrReserved
		if r.HasWindow() {
			var stopped launchjournal.Record
			stopped, err = d.stopRecordedWindowWithInspection(j, r.TicketID, r.Generation, r.Window, startup && !d.skipOrphanCleanup, inspect)
			if err == nil {
				r = stopped
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && startup {
			d.ticketLog(r.TicketID).Warn("ticket launch remains unresolved; inspect logs_dir/ticket-launches-v1", "generation", r.Generation, "state", r.State, "err", err)
			if r.ReservesSlot() {
				d.mu.Lock()
				pool := d.sem
				if r.Supervisor {
					pool = d.epicSem
				}
				if _, exists := d.launchHeld[r.TicketID]; !exists {
					pool.used++
					d.launchHeld[r.TicketID] = pool
				}
				d.mu.Unlock()
			}
		}
		d.recoverRenamedOrdinaryClaim(ctx, j, r, startup)
		if err == nil && !startup {
			d.reconcileStoppedLaunch(j, r)
		}
	}
	return nil
}

// Bound invocations and hooks have separate durable state; a window stop does
// not authorize taking over their journals under a different instance name.
func (d *Daemon) recoverRenamedOrdinaryClaim(ctx context.Context, j *launchjournal.Journal, r launchjournal.Record, startup bool) {
	if r.Supervisor || r.Invocation != "" || r.Poll != "" || r.Evaluation != "" ||
		!d.isOtherInstance(r.Instance) && !d.isOtherInstance(r.ClaimOwner) {
		return
	}
	err := d.withTicketMutationScope(ctx, notify.OriginObserved, func(repo app.MutationRepository) error {
		if d.running[r.TicketID] != nil || d.workflowProbes[r.TicketID] != nil {
			return nil
		}
		st, err := repo.Get(r.TicketID)
		if err != nil {
			if errors.Is(err, app.ErrNotFound) {
				return nil
			}
			return err
		}
		t := st.Ticket
		status, reason, err := d.renamedOrdinaryClaimDisposition(j, r, t)
		if err != nil || status == "" {
			return err
		}
		fresh, err := repo.Get(r.TicketID)
		if err != nil || fresh.Ticket.HasOwnershipMetadata() || executionOf(fresh.Ticket) != executionOf(t) {
			return errors.Join(errExecutionChanged, err)
		}
		if err := fresh.Ticket.SetField("status", string(status)); err != nil {
			return err
		}
		if reason != "" {
			if err := fresh.Ticket.SetField("last_error", reason); err != nil {
				return err
			}
		}
		if err := repo.Save(fresh); err != nil {
			return err
		}
		if !startup && status == ticket.StatusTodo {
			d.enqueueAutomatic(fresh.Ticket)
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		d.ticketLog(r.TicketID).Warn("recover claim from former local instance name", "err", err)
	}
}

func (d *Daemon) isOtherInstance(owner string) bool {
	return owner != "" && owner != d.instanceName
}

// renamedOrdinaryClaimDisposition runs inside the ticket mutation scope.
func (d *Daemon) renamedOrdinaryClaimDisposition(j *launchjournal.Journal, r launchjournal.Record, t *ticket.Ticket) (ticket.Status, string, error) {
	cfg := d.config()
	if !t.Kontora || !t.IsRunning() || t.HasOwnershipMetadata() || t.Kind == ticket.KindEpic ||
		t.GraphState != nil || cfg.Pipelines[t.Pipeline].IsGraph() || t.AnnotationReturnStatus != "" {
		return "", "", nil
	}
	launched := d.isOtherInstance(r.Instance) && matchesLaunchClaim(t, r.Instance, r.Started, "")
	unlaunched := d.isOtherInstance(r.ClaimOwner) && matchesLaunchClaim(t, r.ClaimOwner, r.ClaimStarted, "")
	if !launched && !unlaunched {
		return "", "", nil
	}
	if _, err := os.Lstat(executionPath(cfg, t.ID)); !errors.Is(err, os.ErrNotExist) || workflowConditionJournalExists(cfg, t.ID) {
		return "", "", nil
	}
	epic, err := d.supervision(t, false)
	if epic != "" || err != nil {
		return "", "", err
	}
	current, err := j.Load(t.ID)
	if err != nil || current != r {
		return "", "", errors.Join(launchjournal.ErrChanged, err)
	}
	reason := func(detail string) (ticket.Status, string, error) {
		return ticket.StatusPaused, fmt.Sprintf("instance rename: %s; inspect launch %s before Retry", detail, r.Generation), nil
	}
	if r.State != launchjournal.Stopped {
		return reason("previous launch termination is unconfirmed")
	}
	// Absence, even after killing a live window, says nothing about whether
	// the payload had already exited (the window may contain a failure shell).
	if launched || !unlaunched {
		return reason("previous launch already stopped or its payload exit is unknown")
	}
	if !d.matchesUnlaunchedClaimBinding(t, r.ClaimBinding) {
		return reason("cannot verify the recorded worktree, branch and stage for this claim")
	}
	return ticket.StatusTodo, "", nil
}

func (d *Daemon) matchesUnlaunchedClaimBinding(t *ticket.Ticket, b launchjournal.ClaimBinding) bool {
	if b.Repository == "" || b.Branch == "" || b.Worktree == "" || d.unlaunchedClaimBinding(t) != b {
		return false
	}
	cfg := d.config()
	if t.Pipeline != "" {
		p := cfg.Pipelines[t.Pipeline].Legacy
		stage, builtinRework, err := legacyPickupStage(cfg, t, p)
		if err != nil || stage != b.Stage || !builtinRework && !stageInPipeline(p, stage) {
			return false
		}
	}
	return true
}

func (d *Daemon) reconcileStoppedLaunch(j *launchjournal.Journal, r launchjournal.Record) {
	d.mu.Lock()
	defer d.mu.Unlock()
	current, err := j.Load(r.TicketID)
	if err != nil || current != r || current.State != launchjournal.Stopped {
		return
	}
	_, retained := d.recoveredReservations[r.TicketID]
	if probe := d.workflowProbes[r.TicketID]; d.running[r.TicketID] != nil && !retained || probe != nil && !probe.retained {
		return
	}
	authority, err := d.readLaunchAuthority(r.TicketID)
	if errors.Is(err, errExecutionChanged) && current.Instance != "" && current.Instance != d.instanceName {
		authority, err = d.readRecordedLaunchAuthority(current)
	}
	if err != nil {
		return
	}
	if pool := d.launchHeld[r.TicketID]; pool != nil {
		pool.used--
		delete(d.launchHeld, r.TicketID)
	}
	defer d.queueCond.Broadcast()
	if owner := authority.execution.owner; owner != "" && owner != d.instanceName {
		return
	}
	if r.Poll != "" {
		if p := d.workflowProbes[r.TicketID]; authority.missing && p != nil && p.retained && p.pollID == r.Poll {
			delete(d.workflowProbes, r.TicketID)
			d.sem.used--
		}
		if !authority.missing {
			d.recoverWorkflowProbesLocked(r.TicketID)
		}
		return
	}
	if authority.missing {
		rec, err := loadExecution(d.config(), r.TicketID)
		if errors.Is(err, os.ErrNotExist) || err == nil && rec.HookTermination != "pending" {
			d.releaseRecoveredExecutionLocked(r.TicketID)
		}
		return
	}
	d.reconcileStoppedTicketLocked(r, authority, retained)
}

func (d *Daemon) reconcileStoppedTicketLocked(r launchjournal.Record, authority launchAuthority, retained bool) {
	id := r.TicketID
	path := filepath.Join(expandTilde(d.config().TicketsDir), id+".md")
	t, err := readTicketWithID(path, id)
	if err != nil {
		d.reserveUnparsedExecutionLocked(path)
		return
	}
	if executionOf(t) != authority.execution {
		return
	}
	if retained {
		_, _ = d.reconcileRetainedExecutionLocked(t, path)
		return // Retained recovery handles its own publication and queueing.
	}
	if t.IsRunning() && t.Kontora && !t.IsPassiveEpic() {
		if handled, err := d.reconcileExecutionLocked(t, path); err != nil {
			return
		} else if !handled {
			before := t.Clone()
			_ = t.SetField("status", string(ticket.StatusTodo))
			if err := d.writeTicketLocked(t, path, notify.OriginObserved); err != nil {
				*t = *before
				d.reserveRecoveredExecutionLocked(t)
			}
		}
		d.setTicketState(id, t, path)
	}
	if t.Status == ticket.StatusTodo && *d.config().AutoPickUp {
		d.enqueueAutomatic(t)
	}
}

func launchWorktreePath(path string) string {
	if path == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	return path
}

func (d *Daemon) launchBlocksPickup(id string) bool {
	return d.launchBlocks(id, d.journalRunner)
}

func (d *Daemon) launchBlocksRecovery(id string) bool {
	return d.launchBlocks(id, false)
}

func (d *Daemon) launchBlocks(id string, allowDebug bool) bool {
	if !d.journalRunner && d.launches.Load() == nil {
		return false
	}
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return true
	}
	r, err := j.Load(id)
	return !errors.Is(err, os.ErrNotExist) && (err != nil || r.State != launchjournal.Stopped &&
		(!allowDebug || r.ReservesSlot() || r.Instance != "" && r.Instance != d.instanceName))
}

// Call GuardTicketLaunch while holding the mutation's admission lock or from inside its transaction.
func (d *Daemon) GuardTicketLaunch(id, repository, branch, worktree string) error {
	if !d.journalRunner && d.launches.Load() == nil {
		return nil
	}
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return err
	}
	records, err := j.List()
	if err != nil {
		return err
	}
	for _, r := range records {
		if r.State != launchjournal.Stopped && (r.TicketID == id || r.Protects(repository, branch, worktree)) {
			return fmt.Errorf("%w: %s (%s); inspect the ticket launch journal", launchjournal.ErrReserved, r.TicketID, r.State)
		}
	}
	return nil
}

func (d *Daemon) conditionLaunchStopped(condition *workflowConditionJournal) (bool, error) {
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return false, err
	}
	r, err := j.Load(condition.TicketID)
	if errors.Is(err, os.ErrNotExist) || err == nil && r.Evaluation != condition.EvaluationID {
		// No launch record matches this evaluation; check the condition journal's own window evidence.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if r.State != launchjournal.Stopped || condition.Window != nil && r.Window != *condition.Window {
		return false, process.ErrTerminationUncertain
	}
	return true, nil
}

func (d *Daemon) launchRecordsWindow(id string, rec *executionRecord) bool {
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return false
	}
	r, err := j.Load(id)
	return err == nil && r.HasWindow() && r.Invocation == rec.Invocation.ID
}

func (d *Daemon) stoppedLaunchFromPreviousInstance(t *ticket.Ticket, rec *executionRecord) bool {
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return false
	}
	r, err := j.Load(t.ID)
	return err == nil && r.State == launchjournal.Stopped && r.Poll == "" && r.Evaluation == "" &&
		r.Instance == rec.Instance && r.Invocation == rec.Invocation.ID && matchesLaunchClaim(t, r.Instance, r.Started, r.Invocation)
}

func (d *Daemon) stoppedClaimFromPreviousInstance(t *ticket.Ticket) bool {
	if !d.isOtherInstance(t.ClaimedBy) {
		return false
	}
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return false
	}
	r, err := j.Load(t.ID)
	if err != nil || r.State != launchjournal.Stopped || r.Supervisor || r.Poll != "" || r.Evaluation != "" {
		return false
	}
	// The stopped launch can retain an invocation ID that the ticket has cleared.
	return matchesLaunchClaim(t, r.Instance, r.Started, "") || matchesLaunchClaim(t, r.ClaimOwner, r.ClaimStarted, "")
}

// Keep a stopped tombstone until the next generation so crash recovery does
// not confuse a missing journal with positive evidence. An existing stopped
// workflow result remains usable on upgrade if it belongs to this invocation.
func (d *Daemon) ticketLaunchStopped(t *ticket.Ticket) bool {
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return false
	}
	r, err := j.Load(t.ID)
	matchingLaunch := false
	if err == nil {
		if r.State != launchjournal.Stopped {
			return false
		}
		matchingLaunch = r.Poll == "" && r.Evaluation == "" && (r.Instance == "" || r.Instance == d.instanceName) &&
			r.Started == executionOf(t).started
		if matchingLaunch && r.Invocation == t.InvocationID {
			return true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	claimStopped := err == nil && (r.ClaimOwner == "" || r.ClaimOwner == d.instanceName) && r.ClaimStarted == executionOf(t).started
	rec, err := loadExecution(d.config(), t.ID)
	if err != nil || rec.Instance != d.instanceName {
		return claimStopped
	}
	// A claim tombstone predates dispatch. Older action journals also marked a running action not started.
	if actionLaunchUnconfirmed(rec) {
		return false
	}
	if claimStopped || matchingLaunch && stoppedLaunchMatchesWorkflowRecovery(t, rec, r.Invocation) {
		return true
	}
	if preparingExecutionMatches(t, rec) && rec.RunnerTermination == process.TerminationNotStarted {
		return true
	}
	// An interrupted action's binding remains valid after pausing.
	pausedAction := rec.NodeKind == "action" && rec.Phase == "recovery_required" && t.Status == ticket.StatusPaused &&
		t.InvocationID == rec.Invocation.ID && executionLifecycleMatches(t, rec)
	if !executionMatches(t, rec) && !committedExecutionMatches(t, rec) && !pausedAction {
		return false
	}
	return launchStopConfirmed(rec.RunnerTermination)
}

func stoppedLaunchMatchesWorkflowRecovery(t *ticket.Ticket, rec *executionRecord, stoppedInvocation string) bool {
	if rec.GraphBefore == nil {
		return false
	}
	committed := committedExecutionMatches(t, rec)
	if stoppedInvocation == rec.Invocation.ID && committed {
		return true
	}
	// The replacement must write its own launch intent before dispatch.
	return rec.PreviousInvocationID != nil && stoppedInvocation == *rec.PreviousInvocationID &&
		(executionMatches(t, rec) || preparingExecutionMatches(t, rec) || committed)
}

func actionLaunchUnconfirmed(rec *executionRecord) bool {
	return rec.NodeKind == "action" && (rec.Phase == "running" && rec.RunnerTermination != process.TerminationProcessGroupGone ||
		rec.Phase == "recovery_required" && rec.RunnerTermination == process.TerminationUnknown)
}

func (d *Daemon) launchBranchHolder(key string) (string, bool) {
	if !d.journalRunner && d.launches.Load() == nil {
		return "", false
	}
	j, err := d.ticketLaunchJournal()
	if err != nil {
		return "unreadable launch journal", true
	}
	records, err := j.List()
	if err != nil {
		return "unreadable launch journal", true
	}
	for _, r := range records {
		if r.State != launchjournal.Stopped && r.Repository != "" && r.Branch != "" && key == r.Repository+"\x00"+r.Branch {
			return r.TicketID, true
		}
	}
	return "", false
}
