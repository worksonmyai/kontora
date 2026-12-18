package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/hook"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// runHooks runs the hooks configured for hc.Event and returns the failure of
// the first one whose on_failure resolved to pause, or nil. A hook set to warn
// is logged and does not stop the sequence.
//
// The ticket is left untouched: what a failure does to it differs by event, so
// each call site applies its own policy to the returned error.
func (d *Daemon) runHooks(ctx context.Context, cfg *config.Config, log *slog.Logger, hc hook.Context) error {
	_, err := d.runHooksWithWarnings(ctx, cfg, log, hc)
	return err
}

func (d *Daemon) runHooksWithWarnings(ctx context.Context, cfg *config.Config, log *slog.Logger, hc hook.Context) ([]string, error) {
	return runHookSpecs(ctx, cfg, log, hc, d.hookSpecs(cfg, hc.RepoPath, hc.Event))
}

// Snapshot the entire sequence before starting it. In particular a reload while
// a shell command is running must not dispatch its successors to a new plugin.
func (d *Daemon) hookSpecs(cfg *config.Config, repo, event string) []hook.Spec {
	hooks := cfg.HooksFor(repo, event)
	specs := make([]hook.Spec, len(hooks))
	for i, h := range hooks {
		specs[i] = hook.Spec{
			Name:    h.Name,
			Run:     h.Run,
			Timeout: h.TimeoutOrDefault(),
			Fatal:   h.Fatal(event),
		}
	}
	return d.appendPluginHooks(specs, event)
}

func runHookSpecs(ctx context.Context, cfg *config.Config, log *slog.Logger, hc hook.Context, specs []hook.Spec) ([]string, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	rec := workflowExecutionFrom(ctx)
	if rec != nil {
		previous := rec.HookTermination
		rec.Worktree = hc.Worktree
		rec.HookTermination = "pending"
		if err := saveExecution(cfg, rec); err != nil {
			rec.HookTermination = previous
			return nil, fmt.Errorf("journal hook start: %w", err)
		}
		hc.RequireTermination = true
	}
	hc.Project, _, _ = cfg.ProjectFor(hc.RepoPath)

	out, closeOut := openHookLog(cfg, log, hc.TicketID)
	defer closeOut()

	log.Info("running hooks", "event", hc.Event, "count", len(specs))
	var warnings []string
	err := hook.Run(ctx, specs, hc, out, func(name string, warn error) {
		warnings = append(warnings, name)
		log.Warn("hook failed, continuing", "event", hc.Event, "err", warn)
	})
	if errors.Is(err, process.ErrTerminationUncertain) {
		retainOrdinaryReservation(ctx)
	} else if rec != nil {
		rec.HookTermination = "confirmed"
		if saveErr := saveExecution(cfg, rec); saveErr != nil {
			rec.HookTermination = "pending"
			retainOrdinaryReservation(ctx)
			err = errors.Join(err, fmt.Errorf("journal hook termination: %w", saveErr))
		}
	}
	if err != nil && ctx.Err() == nil {
		log.Error("hook failed", "event", hc.Event, "err", err)
	}
	return warnings, err
}

// runWorktreeCreatedHooks fires the worktree_created event for the worktree the
// caller is about to run a stage in, and reports whether it may proceed. It
// fires for a worktree the caller has just created, and for one an earlier
// pickup left unprepared; a worktree whose hooks have finished is left alone.
//
// A failure under a pause policy removes that worktree before pausing the
// ticket, so a retry creates it again and runs the hook again rather than
// reusing a half-prepared one. When the removal fails — the worktree is dirty,
// or git refuses it — the unprepared marker stays on disk instead, so the retry
// runs the hooks again on the worktree that is still there. A cancelled ticket
// is left to the caller's own cancellation handling.
func (d *Daemon) runWorktreeCreatedHooks(taskCtx context.Context, cfg *config.Config, log *slog.Logger,
	t *ticket.Ticket, filePath string, hc hook.Context, created bool,
) bool {
	hc.Event = config.HookWorktreeCreated
	specs := d.hookSpecs(cfg, hc.RepoPath, hc.Event)
	if len(specs) == 0 {
		return true
	}
	if !created {
		if !worktreeUnprepared(cfg, hc.TicketID, hc.Worktree) {
			return true
		}
		log.Warn("worktree left unprepared by an earlier run, running its hooks again", "path", hc.Worktree)
	}

	// The marker is planted before the hooks rather than after they fail: a
	// daemon that dies mid-hook leaves the same half-prepared worktree behind as
	// one whose hook exited non-zero.
	marker := unpreparedMarkerPath(cfg, hc.TicketID)
	if err := writeWorktreeMarker(marker, hc.Worktree); err != nil {
		d.pauseExecution(taskCtx, t, filePath, err.Error())
		return false
	}
	_, hookErr := runHookSpecs(taskCtx, cfg, log, hc, specs)
	if hookErr == nil {
		if err := removeWorktreeMarker(marker); err != nil {
			d.pauseExecution(taskCtx, t, filePath, err.Error())
			return false
		}
		return true
	}
	if workflowExecutionFrom(taskCtx) != nil || errors.Is(hookErr, process.ErrTerminationUncertain) {
		d.pauseExecution(taskCtx, t, filePath, hookErr.Error())
		return false
	}
	if taskCtx.Err() != nil {
		return false
	}

	if !d.executionCurrent(taskCtx, t, filePath) {
		return false
	}
	reason := hookErr.Error()
	var removed bool
	err := d.GuardTicketLaunch(hc.TicketID, "", "", launchWorktreePath(hc.Worktree))
	if err == nil {
		removed, err = d.removeKnownTicketWorktree(cfg, t, hc.RepoPath, hc.Worktree, hc.Branch)
	}
	d.logRemoveResult(log, removed, err)
	if err == nil {
		if err := removeWorktreeMarker(marker); err != nil {
			log.Warn("unprepared marker not cleared", "path", marker, "err", err)
		}
	} else {
		reason += fmt.Sprintf(" (worktree kept at %s: %s; its hooks run again on the next pickup)", hc.Worktree, err)
	}
	d.pauseExecution(taskCtx, t, filePath, reason)
	return false
}

// runStageEndHooksAfterFailure pairs the stage_start hooks of a run that ends
// without reaching handleAgentExit — a runner failure, or an agent error behind
// a clean exit. Without it a stage_start hook that starts something has nothing
// to stop it on exactly the paths where the ticket is left paused.
//
// The ticket is already being paused for the run's own failure, so a failure
// here only reaches the log: it cannot make the outcome worse, and it must not
// replace the reason the run failed.
func (d *Daemon) runStageEndHooksAfterFailure(taskCtx context.Context, p spawnAgentParams, attempt agentAttempt) {
	if p.annotation || taskCtx.Err() != nil {
		return
	}
	if claim := executionFrom(taskCtx); claim != nil && !d.executionCurrent(taskCtx, claim.snapshot, p.filePath) {
		return
	}
	if _, ok := d.readTicketForExit(exitGuardParams{log: p.log, ticketID: p.ticketID, filePath: p.filePath,
		execution: attempt.run.Execution, claim: executionFrom(taskCtx)}); !ok {
		return
	}
	exitCode := attempt.run.Result.ExitCode
	hookErr := d.runHooks(taskCtx, p.cfg, p.log, hook.Context{
		Event:      config.HookStageEnd,
		TicketID:   p.ticketID,
		TicketFile: p.filePath,
		Worktree:   p.wtPath,
		RepoPath:   p.repoPath,
		Branch:     p.branch,
		Stage:      p.stageName,
		Agent:      p.agentName,
		ExitCode:   &exitCode,
		RunOutcome: attempt.run.Outcome,
	})
	if hookErr != nil {
		p.log.Warn("stage_end hooks failed after a failed run", "stage", p.stageName, "err", hookErr)
	}
}

// hookLogPath is where every hook of a ticket appends its output. It sits in a
// directory of its own rather than beside the stage logs: matchFailurePatterns
// scans a stage log for the agent's failure regexes, and a stage named "hooks"
// would otherwise write to the same file hook output goes to.
func hookLogPath(cfg *config.Config, ticketID string) string {
	return filepath.Join(expandTilde(cfg.LogsDir), ticketID, "hooks", "hooks.log")
}

// openHookLog returns the writer hook output is appended to and a function that
// closes it. A log that cannot be opened costs the output, not the run.
func openHookLog(cfg *config.Config, log *slog.Logger, ticketID string) (io.Writer, func()) {
	path := hookLogPath(cfg, ticketID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Warn("hook log directory unavailable", "path", path, "err", err)
		return io.Discard, func() {}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.Warn("hook log unavailable", "path", path, "err", err)
		return io.Discard, func() {}
	}
	return f, func() { _ = f.Close() }
}

// createTicketWorktree keeps checkout and hook preparation separate: if a hook
// is interrupted its deliberate edits must not be mistaken for a partial add.
func (d *Daemon) createTicketWorktree(cfg *config.Config, opts worktree.CreateOpts) (string, bool, error) {
	return d.createTicketWorktreeContext(context.Background(), cfg, opts)
}

func (d *Daemon) createTicketWorktreeContext(ctx context.Context, cfg *config.Config, opts worktree.CreateOpts) (string, bool, error) {
	creating := filepath.Join(expandTilde(cfg.LogsDir), opts.TaskID, "worktree.creating")
	if opts.PullRequest != nil || opts.ExistingBranch != nil {
		data, err := os.ReadFile(creating)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", false, fmt.Errorf("reading worktree creation marker: %w", err)
		}
		if opts.PullRequest != nil {
			pr := *opts.PullRequest
			pr.InterruptedAdd = string(data)
			opts.PullRequest = &pr
		} else {
			b := *opts.ExistingBranch
			b.InterruptedAdd = string(data)
			opts.ExistingBranch = &b
		}
	}
	opts.BeforeAdd = func(path string) error {
		return writeWorktreeMarker(creating, path)
	}
	path, created, err := d.worktrees.CreateContext(ctx, opts)
	if err != nil {
		return "", false, err
	}
	data, err := os.ReadFile(creating)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", false, fmt.Errorf("reading worktree creation marker: %w", err)
	}
	pendingAdd := string(data) == path
	if pendingAdd && !created {
		if err := worktree.CheckInterruptedCheckout(path); err != nil {
			return "", false, fmt.Errorf("%w: inspect interrupted checkout at %s before retrying: %w", worktree.ErrRecoveryRequired, path, err)
		}
	}
	if err := rememberTicketCheckout(cfg, opts, path); err != nil {
		return "", false, fmt.Errorf("recording ticket checkout: %w", err)
	}
	if !pendingAdd {
		return path, created, nil
	}
	if len(d.hookSpecs(cfg, opts.RepoPath, config.HookWorktreeCreated)) != 0 {
		if err := writeWorktreeMarker(unpreparedMarkerPath(cfg, opts.TaskID), path); err != nil {
			return "", false, err
		}
	}
	// The checkout record and, when needed, the hook marker are on disk before
	// we retire the add marker. Persist that unlink before running any hooks.
	if err := removeWorktreeMarker(creating); err != nil {
		return "", false, err
	}
	return path, created, nil
}

func ticketCheckoutPath(cfg *config.Config, ticketID string) string {
	return filepath.Join(expandTilde(cfg.LogsDir), ticketID, "worktree.checkout.json")
}

func rememberTicketCheckout(cfg *config.Config, opts worktree.CreateOpts, path string) error {
	common, err := worktree.CommonDir(opts.RepoPath)
	if err != nil {
		return err
	}
	data, err := json.Marshal(worktree.Checkout{Repository: common, Path: launchWorktreePath(path), Branch: opts.Branch})
	if err != nil {
		return err
	}
	return writeWorktreeMarker(ticketCheckoutPath(cfg, opts.TaskID), string(data))
}

func readTicketCheckout(cfg *config.Config, ticketID string) (*worktree.Checkout, error) {
	data, err := os.ReadFile(ticketCheckoutPath(cfg, ticketID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var checkout worktree.Checkout
	if err := json.Unmarshal(data, &checkout); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(checkout.Repository) || !filepath.IsAbs(checkout.Path) || checkout.Branch == "" {
		return nil, fmt.Errorf("invalid ticket checkout identity")
	}
	return &checkout, nil
}

// unpreparedMarkerPath names the worktree whose worktree_created hooks have not
// finished. It holds the worktree path, so a marker left over from a worktree
// that has since been replaced does not make the new one look unprepared.
//
// It lives in logs_dir next to the resume records for the same reason those do:
// it points at a machine-local directory, and it must survive a daemon restart.
func unpreparedMarkerPath(cfg *config.Config, ticketID string) string {
	return filepath.Join(expandTilde(cfg.LogsDir), ticketID, "worktree.unprepared")
}

// worktreeUnprepared reports whether wtPath is the worktree an earlier run left
// with its worktree_created hooks unfinished.
func worktreeUnprepared(cfg *config.Config, ticketID, wtPath string) bool {
	data, err := os.ReadFile(unpreparedMarkerPath(cfg, ticketID))
	return err == nil && strings.TrimSpace(string(data)) == wtPath
}

func writeWorktreeMarker(path, contents string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating worktree marker directory: %w", err)
	}
	f, err := os.CreateTemp(dir, ".worktree-marker-*")
	if err != nil {
		return fmt.Errorf("creating worktree marker: %w", err)
	}
	defer os.Remove(f.Name())
	_, writeErr := f.WriteString(contents)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("writing worktree marker: %w", err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("installing worktree marker: %w", err)
	}
	// Another log writer may have created the directory hierarchy without
	// syncing it. Persist those entries as well as the marker's own entry.
	dir, err = filepath.Abs(dir)
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return fmt.Errorf("resolving worktree marker directory: %w", err)
	}
	for {
		if err := syncWorktreeMarkerDir(dir); err != nil {
			return fmt.Errorf("syncing worktree marker directory %s: %w", dir, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

func removeWorktreeMarker(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clearing worktree marker: %w", err)
	}
	if err := syncWorktreeMarkerDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("syncing worktree marker removal: %w", err)
	}
	return nil
}

func syncWorktreeMarkerDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
