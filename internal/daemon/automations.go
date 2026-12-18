package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

type automationExecution struct {
	run      automation.Run
	ctx      context.Context
	cancel   context.CancelFunc
	reserved bool
}

type automationDispatchJob struct {
	key string
	run func(context.Context) bool
}

func WithAutomationRoot(root string) Option { return func(d *Daemon) { d.automationRoot = root } }

func (d *Daemon) startAutomations(primary string) func() {
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	scope := primary
	if d.configPath != "" {
		scope = d.configPath
		if resolved, err := filepath.EvalSymlinks(scope); err == nil {
			scope = resolved
		}
		if absolute, err := filepath.Abs(scope); err == nil {
			scope = absolute
		}
	}
	d.automationExecutions = map[string]*automationExecution{}
	d.automationStore, d.automationErr = automation.Open(d.automationRoot, scope)
	if d.automationErr == nil {
		d.automationErr = d.lockAutomationLogs()
	}
	if d.automationErr == nil {
		d.automationErr = d.automationStore.Reconcile(d.config().Automations, time.Now())
	}
	if d.automationErr == nil {
		d.automationErr = d.refreshAutomationEventRoutesLocked()
	}
	if d.automationErr != nil {
		d.log.Error("automations unavailable", "err", d.automationErr)
	}
	return func() {
		d.automationMu.Lock()
		defer d.automationMu.Unlock()
		for _, execution := range d.automationExecutions {
			execution.cancel()
		}
		d.automationEventRoutes.Store(nil)
		if d.automationStore != nil {
			_ = d.automationStore.Close()
			d.automationStore = nil
		}
		if d.automationLogLock != nil {
			_ = d.automationLogLock.Close()
			d.automationLogLock = nil
		}
	}
}

func (d *Daemon) automationAvailableLocked() error {
	if d.automationErr != nil {
		if errors.Is(d.automationErr, automation.ErrUnavailable) {
			return d.automationErr
		}
		return fmt.Errorf("%w: %v", automation.ErrUnavailable, d.automationErr)
	}
	if d.automationStore == nil {
		return automation.ErrUnavailable
	}
	return nil
}

func (d *Daemon) signalAutomations() {
	select {
	case d.automationWake <- struct{}{}:
	default:
	}
}
func (d *Daemon) automationChanged() {
	d.broadcastAutomationsUpdated()
	d.signalAutomations()
}

func (d *Daemon) broadcastAutomationsUpdated() {
	if d.broker != nil {
		d.broker.Broadcast(web.TicketEvent{Type: "automations_updated"})
	}
}

func (d *Daemon) ListAutomations() ([]automation.Definition, error) {
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return nil, err
	}
	rows, err := d.automationStore.List()
	for i := range rows {
		rows[i] = d.automationDecorate(rows[i])
	}
	return rows, err
}

func (d *Daemon) GetAutomation(id string) (automation.Definition, error) {
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return automation.Definition{}, err
	}
	row, err := d.automationStore.Get(id)
	if err != nil {
		return row, err
	}
	return d.automationDecorate(row), nil
}

func (d *Daemon) automationDecorate(row automation.Definition) automation.Definition {
	row.Project, _, _ = d.config().ProjectFor(row.Path)
	return row
}

func (d *Daemon) AutomationRuns(id string) ([]automation.Run, error) {
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return nil, err
	}
	return d.automationStore.Runs(id)
}

// botRuns includes history from automations that have since been detached or deleted.
func (d *Daemon) botRuns(id string) ([]automation.Run, error) {
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return nil, err
	}
	return d.automationStore.BotRuns(id)
}

func (d *Daemon) RunAutomation(id, requestID string, input json.RawMessage) (automation.Run, error) {
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return automation.Run{}, err
	}
	return d.runAutomationLocked(context.Background(), id, "manual", requestID, input)
}

func (d *Daemon) runPluginAutomation(ctx context.Context, key, requestID string, input json.RawMessage) (automation.Run, error) {
	if err := lockWithContext(ctx, &d.automationMu); err != nil {
		return automation.Run{}, err
	}
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return automation.Run{}, err
	}
	id, err := d.automationStore.IDForKey(key)
	if errors.Is(err, automation.ErrNotFound) {
		return automation.Run{}, fmt.Errorf("%w: %q", err, key)
	}
	if err != nil {
		return automation.Run{}, err
	}
	if err := ctx.Err(); err != nil {
		return automation.Run{}, err
	}
	if requestID == "" {
		requestID = "plugin:" + rand.Text()
	}
	return d.runAutomationLocked(ctx, id, "plugin", requestID, input)
}

func (d *Daemon) runAutomationLocked(ctx context.Context, id, trigger, requestID string, input json.RawMessage) (automation.Run, error) {
	run, err := d.acceptChainedAutomationLocked(id, trigger, requestID, pluginWriter(ctx), time.Time{}, time.Time{}, time.Now(), input, botTriggerChain(ctx))
	if err == nil {
		d.automationChanged()
	}
	return run, err
}

func (d *Daemon) acceptAutomationLocked(id, trigger, requestID string, scheduledFor, next, now time.Time, input json.RawMessage) (automation.Run, error) {
	return d.acceptChainedAutomationLocked(id, trigger, requestID, "", scheduledFor, next, now, input, nil)
}

func (d *Daemon) acceptChainedAutomationLocked(id, trigger, requestID, plugin string, scheduledFor, next, now time.Time, input json.RawMessage, chain []string) (automation.Run, error) {
	// Reserve one hop for the run itself before preparing its launch or
	// replacing any older run. This also covers event-triggered admissions.
	if len(chain) >= maxTriggerChainDepth || slices.Contains(chain, id) {
		return automation.Run{}, fmt.Errorf("%w: trigger chain is full or already contains automation %s", automation.ErrConflict, id)
	}
	var occupied automation.Run
	decide := func(overlap string, unfinished []automation.Run) automation.Admission {
		if trigger == "schedule" && now.Sub(scheduledFor) > time.Minute {
			return automation.Admission{SkipReason: "scheduled slot missed during downtime"}
		}
		var pending []automation.Run
		for _, previous := range unfinished {
			if execution := d.automationExecutions[id]; execution != nil && execution.run.N == previous.N || previous.Phase != "queued" {
				occupied = previous
			} else {
				pending = append(pending, previous)
			}
		}
		if occupied.N == 0 && len(pending) > 0 {
			occupied = pending[len(pending)-1]
			pending = pending[:len(pending)-1]
		}
		decision := automation.Admission{}
		if occupied.N != 0 {
			switch overlap {
			case "skip":
				decision.SkipReason = "an earlier run is unfinished"
			case "queue":
				if len(pending) > 0 {
					decision.SkipReason = "overlap queue is full"
				}
			case "replace":
				for _, previous := range pending {
					decision.Supersede = append(decision.Supersede, previous.N)
				}
				if occupied.Phase == "queued" {
					decision.StopQueued = append(decision.StopQueued, occupied.N)
				}
			}
		}
		return decision
	}
	cfg := d.config()
	completions := automationCompletions{daemon: d}
	run, replay, err := d.automationStore.AllocateWithOptions(id, trigger, requestID, scheduledFor, next, now, automation.AllocationOptions{
		Plugin: plugin, Input: input, TriggerChain: chain, Decide: decide, Completion: completions.prepare,
		NumberFloor: func(key string, spec automation.Spec) uint64 { return automationNumberFloor(cfg, key, spec) },
		Prepare: func(run automation.Run) (automation.PreparedRun, error) {
			return d.prepareAutomationAdmission(run, cfg)
		},
	})
	if err != nil || replay {
		return run, err
	}
	completions.publish()
	if run.Phase == "terminal" {
		return run, nil
	}
	if occupied.N == 0 {
		d.queueAutomationLocked(run)
		return run, nil
	}
	if run.Spec.Overlap == "replace" {
		if _, err := d.stopAutomationLocked(id, occupied.N, "replaced by a newer run"); err != nil {
			return run, err
		}
	}
	return run, nil
}

func (d *Daemon) skipAutomationLocked(run automation.Run, reason string) (automation.Run, error) {
	return d.updateAutomationRun(run.AutomationID, run.N, skipAutomation(reason))
}

func skipAutomation(reason string) func(*automation.Run) error {
	return func(current *automation.Run) error {
		if current.Phase != "terminal" {
			current.Phase, current.Outcome, current.Result, current.CompletedAt = "terminal", "skipped", reason, time.Now()
		}
		return nil
	}
}

func (d *Daemon) StopAutomation(id string, n uint64) (automation.Run, error) {
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return automation.Run{}, err
	}
	run, err := d.stopAutomationLocked(id, n, "stopped by user")
	if err == nil {
		d.automationChanged()
	}
	return run, err
}

func (d *Daemon) stopAutomationLocked(id string, n uint64, reason string) (automation.Run, error) {
	return d.stopAutomationAtRevisionLocked(id, n, reason, 0)
}

func (d *Daemon) stopAutomationAtRevisionLocked(id string, n uint64, reason string, revision uint64) (automation.Run, error) {
	run, err := d.automationStore.GetRun(id, n)
	if err != nil {
		return run, err
	}
	if revision != 0 && run.Revision != revision {
		return run, automation.ErrConflict
	}
	if run.Phase == "terminal" {
		return run, nil
	}
	// The runner can save a new revision without taking automationMu.
	update := func(change func(*automation.Run) error) (automation.Run, error) {
		return d.updateAutomationRun(id, n, func(current *automation.Run) error {
			if revision != 0 && current.Revision != revision {
				return automation.ErrConflict
			}
			return change(current)
		})
	}
	if run.Phase == "recovery_required" {
		run, err = update(func(r *automation.Run) error { r.Phase = "stopping"; r.StopReason = reason; return nil })
		if err == nil {
			d.background.Go(func() { d.recoverAutomationRun(run) })
		}
		return run, err
	}
	execution := d.automationExecutions[id]
	if execution != nil && execution.run.N == n {
		run, err = update(func(current *automation.Run) error {
			if current.Phase != "terminal" {
				current.StopReason = reason
				current.Phase = "stopping"
			}
			return nil
		})
		if err == nil && run.Phase != "terminal" {
			execution.cancel()
		}
		return run, err
	}
	if run.Phase == "queued" || (run.Phase == "stopping" && run.StartedAt.IsZero() && run.WindowID == "") {
		return update(func(current *automation.Run) error {
			if current.Phase != "terminal" {
				current.StopReason = reason
			}
			return skipAutomation(reason)(current)
		})
	}
	return run, fmt.Errorf("%w: interrupted execution needs termination recovery", automation.ErrConflict)
}

func (d *Daemon) queueAutomationLocked(run automation.Run) {
	if d.automationRecoveryBlocked {
		return
	}
	if _, exists := d.automationExecutions[run.AutomationID]; exists {
		return
	}
	ctx, cancel := context.WithCancel(withBotTriggerChain(context.Background(), run))
	execution := &automationExecution{run: run, ctx: ctx, cancel: cancel}
	d.automationExecutions[run.AutomationID] = execution
	d.mu.Lock()
	d.automationJobs = append(d.automationJobs, &automationDispatchJob{key: run.InvocationID, run: func(parent context.Context) bool {
		stop := context.AfterFunc(parent, cancel)
		defer stop()
		d.automationMu.Lock()
		execution.reserved = true
		d.automationMu.Unlock()
		return d.executeAutomation(execution)
	}})
	d.queueCond.Broadcast()
	d.mu.Unlock()
}

func (d *Daemon) automationLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	defer func() {
		d.automationMu.Lock()
		defer d.automationMu.Unlock()
		for _, e := range d.automationExecutions {
			e.cancel()
		}
	}()
	for {
		if err := d.automationTick(time.Now()); err != nil && !errors.Is(err, automation.ErrUnavailable) {
			d.log.Error("automation scheduling failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-d.automationWake:
		}
	}
}

func (d *Daemon) automationTick(now time.Time) error {
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return err
	}
	rows, err := d.automationStore.SchedulingRows()
	if err != nil {
		return err
	}
	for _, row := range rows {
		due := row.Enabled && !row.Next.IsZero() && !row.Next.After(now)
		if due {
			schedule, err := automation.Compile(row.Schedule, row.Timezone)
			if err != nil {
				return err
			}
			next := schedule.Next(now)
			if interval, err := time.ParseDuration(row.Schedule); err == nil && interval > 0 {
				steps := int64(now.Sub(row.Next)/interval) + 1
				next = row.Next.Add(time.Duration(steps * int64(interval)))
			}
			if next.IsZero() {
				continue
			}
			if _, err := d.acceptAutomationLocked(row.ID, "schedule", "schedule:"+row.Next.UTC().Format(time.RFC3339Nano), row.Next, next, now, nil); err != nil {
				return err
			}
			d.automationChanged()
		}
		if _, occupied := d.automationExecutions[row.ID]; occupied {
			continue
		}
		ready := row.Ready
		if due {
			// Admission can supersede an earlier queued run.
			ready, err = d.automationStore.ReadyRun(row.ID)
			if err != nil {
				return err
			}
		}
		if ready.N != 0 {
			d.queueAutomationLocked(ready)
		}
	}
	return nil
}

func (d *Daemon) reconcileAutomationConfigLocked(next *config.Config) error {
	before, err := d.automationStore.SchedulingRows()
	if err != nil {
		return err
	}
	if err := d.automationStore.Reconcile(next.Automations, time.Now()); err != nil {
		return err
	}
	deleted := map[string]bool{}
	for _, row := range before {
		if _, exists := next.Automations[row.Key]; !exists {
			deleted[row.ID] = true
		}
	}
	if len(deleted) > 0 {
		runs, err := d.automationStore.UnfinishedRuns()
		if err != nil {
			return err
		}
		for _, run := range runs {
			if !deleted[run.AutomationID] {
				continue
			}
			if _, err := d.stopAutomationLocked(run.AutomationID, run.N, "automation deleted"); err != nil {
				if errors.Is(err, automation.ErrUnavailable) {
					return err
				}
				d.log.Warn("deleted automation still needs recovery", "automation", run.AutomationID, "err", err)
			}
		}
	}
	return d.refreshAutomationEventRoutesLocked()
}

func automationPrivateDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}

func automationRunDir(cfg *config.Config, run automation.Run) string {
	if run.ResultPath != "" {
		return filepath.Dir(run.ResultPath)
	}
	return filepath.Join(config.ExpandTilde(cfg.LogsDir), "automations", run.Key, fmt.Sprint(run.N))
}
