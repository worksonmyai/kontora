package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/hook"
	"github.com/worksonmyai/kontora/internal/metrics"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// Sentinel strings emitted by `plannotator review` on stdout. Plannotator
// signals the user's choice through one of these exact lines (see
// apps/hook/server/index.ts in the plannotator repo); anything else is treated
// as feedback for the rework stage.
const (
	plannotatorApprovedMarker  = "Code review completed — no changes requested."
	plannotatorCancelledMarker = "Review session closed without feedback."
)

// stageInPipeline reports whether a stage name appears in a pipeline definition.
func stageInPipeline(p config.Pipeline, stage string) bool {
	for _, step := range p {
		if step.Stage == stage {
			return true
		}
	}
	return false
}

// defaultPlannotatorLookup resolves the plannotator binary to an absolute
// path via process.LookupBinary — see there for fallback semantics.
func defaultPlannotatorLookup(binary string) (string, error) {
	return process.LookupBinary(binary)
}

// defaultPlannotatorSpawner runs plannotator as a subprocess and returns
// its stdout only after an uninterrupted, successful exit.
func defaultPlannotatorSpawner(ctx context.Context, params PlannotatorParams) (string, error) {
	var stdout bytes.Buffer
	result, err := process.Run(ctx, process.RunParams{
		Binary:  params.Binary,
		Args:    params.Args,
		Dir:     params.Dir,
		Timeout: params.Timeout,
		Stdout:  &stdout,
		Env:     envPairs(withCommonPath(params.Env)),
	})
	if err != nil {
		return "", err
	}
	if result.Interruption != nil {
		return "", fmt.Errorf("plannotator interrupted: %w", result.Interruption)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("plannotator exited with code %d", result.ExitCode)
	}
	return stdout.String(), nil
}

// plannotatorReview identifies an in-flight review, not a durable review record.
// Remember changes seen by this daemon even if the ticket later returns to the
// same state. At feedback time also check the disk ticket and the Git diff.
type plannotatorReview struct {
	identity           plannotatorTicketIdentity
	filePath, repoPath string
	branch, base       string
	invalidated        atomic.Bool
	diff               plannotatorDiff // guarded by d.mu
}

type plannotatorTicketIdentity struct {
	executionIdentity
	created, completed       time.Time
	historyLen, importedRuns int
}

func plannotatorIdentity(t *ticket.Ticket) plannotatorTicketIdentity {
	return plannotatorTicketIdentity{
		executionIdentity: executionOf(t),
		created:           derefTime(t.Created).UTC(),
		completed:         derefTime(t.CompletedAt).UTC(),
		historyLen:        len(t.History),
		importedRuns:      t.ImportedHistoryCount,
	}
}

// observePlannotatorTarget is called for successful writes and watcher-adopted
// edits. A nil ticket records removal. Do not compare the body or other fields
// unrelated to the reviewed execution, and don't clear invalidation on a match.
func (d *Daemon) observePlannotatorTarget(id string, t *ticket.Ticket) {
	if value, ok := d.plannotatorReviews.Load(id); ok {
		review := value.(*plannotatorReview)
		if t == nil || plannotatorIdentity(t) != review.identity {
			review.invalidated.Store(true)
		}
	}
}

func (d *Daemon) plannotatorReviewRefusal(t *ticket.Ticket) error {
	if t.Status != ticket.StatusHumanReview {
		return fmt.Errorf("%w: ticket %s is in status %s, review needs %s", web.ErrInvalidState, t.ID, t.Status, ticket.StatusHumanReview)
	}
	if d.isGraphTicket(t) {
		return fmt.Errorf("%w: Plannotator cannot start a review for graph workflows", web.ErrInvalidState)
	}
	return nil
}

// StartPlannotatorReview opens the ticket's diff in a disposable worktree.
// Only a successful exit makes stdout a review decision.
//
// Synchronous errors:
//   - web.ErrTicketNotFound: unknown ticket
//   - web.ErrInvalidState: the ticket uses a graph workflow or is not in human_review
//   - web.ErrPlannotatorInFlight: a previous invocation is still running
//   - web.ErrPlannotatorBinary: the plannotator binary is not on PATH
//
// After the session starts, failures go over SSE as plannotator_finished(outcome=error).
func (d *Daemon) StartPlannotatorReview(id string) error {
	return d.startPlannotatorReview(context.Background(), id)
}

func (d *Daemon) startPlannotatorReview(requestCtx context.Context, id string) error {
	log := d.ticketLog(id)

	if !ticket.IsSafeID(id) {
		return fmt.Errorf("%w: unsafe ticket id", web.ErrTicketNotFound)
	}

	d.mu.Lock()
	ts, ok := d.tickets[id]
	if !ok {
		d.mu.Unlock()
		return web.ErrTicketNotFound
	}
	refusal := d.plannotatorReviewRefusal(ts.ticket)
	d.mu.Unlock()
	if refusal != nil {
		return refusal
	}

	cfg := d.config()
	binaryPath, err := d.plannotatorLookup(cfg.Plannotator.Binary)
	if err != nil {
		return fmt.Errorf("%w: %s", web.ErrPlannotatorBinary, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var review *plannotatorReview
	err = d.withTicketMutationContext(requestCtx, func(repo app.MutationRepository) error {
		if _, running := d.plannotator[id]; running {
			return web.ErrPlannotatorInFlight
		}
		if d.tickets[id] == nil {
			return web.ErrTicketNotFound
		}
		// Capture the disk target and register the observer under the same lock
		// as moves; the cache may not yet reflect a completed board edit.
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if err := d.plannotatorReviewRefusal(t); err != nil {
			return err
		}
		_, repoPath, err := d.resolvePath(t)
		if err != nil {
			return fmt.Errorf("resolve path: %w", err)
		}
		review = &plannotatorReview{
			identity: plannotatorIdentity(t), filePath: st.FilePath, repoPath: repoPath,
			branch: ticketBranch(cfg, t), base: ticketBase(t),
		}
		d.plannotatorReviews.Store(id, review)
		d.plannotator[id] = cancel
		return nil
	})
	if err != nil {
		cancel()
		return mapAppError(err)
	}

	d.broker.Broadcast(web.TicketEvent{
		Type:   "plannotator_started",
		Ticket: web.TicketInfo{ID: id},
	})

	// The whole run uses the settings the review started with, so a reload
	// mid-review cannot change the timeout or the reviews directory.
	go d.runPlannotator(ctx, log, cfg.Plannotator, id, binaryPath, review)

	return nil
}

func (d *Daemon) deferPlannotatorPickupLocked(id string, explicit bool) {
	d.plannotatorDeferred[id] = d.plannotatorDeferred[id] || explicit
}

// releasePlannotator ends a ticket's Plannotator session and replaces the pickup
// the open session cost it. runTicket drops such a pickup rather than queueing
// behind a session that may stay open for as long as its timeout allows, so
// without this the ticket would sit in todo until something else moved it.
//
// A ticket that is running needs no offer, and its run owns the cached ticket
// this would otherwise read.
func (d *Daemon) releasePlannotator(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if cancel, ok := d.plannotator[id]; ok {
		cancel()
		delete(d.plannotator, id)
		d.plannotatorReviews.Delete(id)
		// A schedule on this ticket was held back for as long as the session was
		// open, and its deadline was left out of the timer's scan.
		d.signalSchedule()
	}
	explicit, deferred := d.plannotatorDeferred[id]
	delete(d.plannotatorDeferred, id)
	if !deferred {
		return
	}
	if _, running := d.running[id]; running {
		return
	}
	if ts, ok := d.tickets[id]; ok && ts.ticket.Status == ticket.StatusTodo {
		d.enqueueLocked(ts.ticket, explicit)
	}
}

func (d *Daemon) runPlannotator(ctx context.Context, log *slog.Logger, pcfg config.Plannotator, id, binaryPath string, review *plannotatorReview) {
	defer d.releasePlannotator(id)

	reviewWt, cleanup, diff, err := setupPlannotatorWorktree(log, review.repoPath, review.branch, review.base)
	if err != nil {
		log.Error("plannotator: setup review worktree failed", "err", err)
		d.broker.Broadcast(web.TicketEvent{
			Type:    "plannotator_finished",
			Ticket:  web.TicketInfo{ID: id},
			Outcome: web.PlannotatorOutcomeError,
			Message: "setup review worktree: " + err.Error(),
		})
		return
	}
	defer cleanup()
	d.mu.Lock()
	review.diff = diff
	d.mu.Unlock()

	params := PlannotatorParams{
		Binary:  binaryPath,
		Args:    []string{"review"},
		Dir:     reviewWt,
		Env:     map[string]string{"PLANNOTATOR_REMOTE": "0"},
		Timeout: pcfg.Timeout.Duration,
	}

	stdout, err := d.plannotatorSpawner(ctx, params)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		log.Error("plannotator: process failed", "err", err)
		d.broker.Broadcast(web.TicketEvent{
			Type:    "plannotator_finished",
			Ticket:  web.TicketInfo{ID: id},
			Outcome: web.PlannotatorOutcomeError,
			Message: err.Error(),
		})
		return
	}

	switch strings.TrimSpace(stdout) {
	case "", plannotatorApprovedMarker:
		log.Info("plannotator: approved")
		d.broker.Broadcast(web.TicketEvent{
			Type:    "plannotator_finished",
			Ticket:  web.TicketInfo{ID: id},
			Outcome: web.PlannotatorOutcomeApproved,
		})
		return
	case plannotatorCancelledMarker:
		log.Info("plannotator: cancelled by user")
		d.broker.Broadcast(web.TicketEvent{
			Type:    "plannotator_finished",
			Ticket:  web.TicketInfo{ID: id},
			Outcome: web.PlannotatorOutcomeCancelled,
		})
		return
	}

	if tErr := d.transitionToRework(ctx, id, config.ExpandTilde(pcfg.ReviewsDir), stdout); tErr != nil {
		log.Error("plannotator: transition to rework failed", "err", tErr)
		d.broker.Broadcast(web.TicketEvent{
			Type:    "plannotator_finished",
			Ticket:  web.TicketInfo{ID: id},
			Outcome: web.PlannotatorOutcomeError,
			Message: "transition: " + tErr.Error(),
		})
		return
	}

	log.Info("plannotator: feedback captured, ticket moved to rework", "bytes", len(stdout))
	d.broker.Broadcast(web.TicketEvent{
		Type:    "plannotator_finished",
		Ticket:  web.TicketInfo{ID: id},
		Outcome: web.PlannotatorOutcomeRework,
	})
}

// Rework must read and save under the board mutation lock so a concurrent edit
// cannot be replaced by a snapshot from before that edit.
func (d *Daemon) transitionToRework(ctx context.Context, id, reviewsDir, feedback string) error {
	err := d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		if _, ok := d.tickets[id]; !ok {
			return web.ErrTicketNotFound
		}
		st, err := repo.Get(id)
		if err != nil {
			return fmt.Errorf("re-read ticket: %w", err)
		}
		t2 := st.Ticket
		if t2.Status != ticket.StatusHumanReview {
			return fmt.Errorf("%w: ticket moved to %s while the review was open", web.ErrInvalidState, t2.Status)
		}
		if d.isGraphTicket(t2) {
			return fmt.Errorf("%w: Plannotator rework is unavailable for graph workflows; use the configured review loop", web.ErrInvalidState)
		}
		if value, ok := d.plannotatorReviews.Load(id); ok {
			review := value.(*plannotatorReview)
			if review.invalidated.Load() || st.FilePath != review.filePath || plannotatorIdentity(t2) != review.identity ||
				ticketBranch(d.config(), t2) != review.branch {
				return fmt.Errorf("%w: ticket review target changed while the review was open", web.ErrInvalidState)
			}
			diff, err := resolvePlannotatorDiff(review.repoPath, review.branch, review.base)
			if err != nil {
				return fmt.Errorf("%w: cannot verify reviewed diff: %w", web.ErrInvalidState, err)
			}
			if diff != review.diff {
				return fmt.Errorf("%w: reviewed diff changed while the review was open", web.ErrInvalidState)
			}
		}
		if t2.Pipeline == "" && !t2.IsAgentEpic() && !d.config().ReworkIsBuiltin {
			return fmt.Errorf("%w: standalone review requires the built-in rework stage", web.ErrInvalidState)
		}
		if err := t2.SetField("stage", config.ReworkStageName); err != nil {
			return fmt.Errorf("set stage: %w", err)
		}
		if err := t2.SetField("status", string(ticket.StatusTodo)); err != nil {
			return fmt.Errorf("set status: %w", err)
		}
		if err := t2.SetField("attempt", 0); err != nil {
			return fmt.Errorf("reset attempt: %w", err)
		}
		if err := t2.SetField("last_error", ""); err != nil {
			return fmt.Errorf("clear last_error: %w", err)
		}
		if _, err := app.ApplyNotifyDefaults(d.config(), t2); err != nil {
			return err
		}
		if err := storeReviewFeedback(reviewsDir, id, feedback, func() error { return repo.Save(st) }); err != nil {
			return err
		}
		d.enqueue(t2)
		d.broadcastTicketUpdate(id)
		return nil
	})
	return mapAppError(err)
}

// A queued run must see the feedback as soon as the ticket enters todo. Restore
// the previous file if the ticket save fails so a rejected review cannot replace it.
func storeReviewFeedback(dir, id, feedback string, save func() error) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir reviews_dir: %w", err)
	}
	path := filepath.Join(dir, id+".md")
	prior, err := pendingReworkFeedback(dir, id)
	if err != nil {
		return fmt.Errorf("read previous review: %w", err)
	}
	if err := atomicWriteFile(path, []byte(feedback), 0o644); err != nil {
		return fmt.Errorf("write review: %w", err)
	}
	if err := save(); err != nil {
		var restoreErr error
		if prior != nil {
			restoreErr = atomicWriteFile(path, []byte(prior.body), 0o644)
		} else {
			restoreErr = os.Remove(path)
		}
		return errors.Join(fmt.Errorf("write ticket: %w", err), restoreErr)
	}
	return nil
}

// runReworkStage executes the built-in rework stage and returns a successful
// ticket to human_review.
func (d *Daemon) runReworkStage(ctx, taskCtx context.Context, cfg *config.Config, log *slog.Logger, ticketID string, t *ticket.Ticket, filePath string) {
	agentName := d.reworkAgent(cfg, t)
	agentCfg, ok := cfg.Agents[agentName]
	if !ok {
		log.Error("rework: unknown agent", "agent", agentName)
		d.pauseExecution(taskCtx, t, filePath, fmt.Sprintf("rework: unknown agent %q", agentName))
		return
	}

	binaryPath, err := d.agentLookup(agentCfg.Binary)
	if err != nil {
		log.Error("rework: agent binary lookup failed", "binary", agentCfg.Binary, "err", err)
		// spawnAgentRun records a failed run for the same case, so this path does
		// too: a rework stage broken at the config level must not be invisible in
		// kontora.stage.runs.
		d.recordReworkRun(taskCtx, agentName, t.Pipeline, process.Result{}, err, 0)
		d.pauseExecution(taskCtx, t, filePath, fmt.Sprintf("rework: agent binary unavailable: %s", err))
		return
	}

	log.Info("rework picked up", "agent", agentName)
	d.broadcastTicketUpdateLocking(ticketID)

	if err := taskCtx.Err(); err != nil {
		log.Info("rework cancelled before worktree creation")
		return
	}

	repoName, repoPath, err := d.resolvePath(t)
	if err != nil {
		log.Error("rework: resolve path failed", "err", err)
		d.pauseExecution(taskCtx, t, filePath, "rework: resolve path failed: "+err.Error())
		return
	}

	branch := ticketBranch(cfg, t)
	if err := d.GuardTicketLaunch(ticketID, "", "", launchWorktreePath(d.worktrees.Path(repoName, ticketID))); err != nil {
		d.pauseExecution(taskCtx, t, filePath, "rework cannot prepare worktree: "+err.Error())
		return
	}
	wtPath, created, err := d.createTicketWorktree(cfg, worktree.CreateOpts{
		RepoPath: repoPath, RepoName: repoName, TaskID: ticketID,
		Branch: branch, Base: ticketBase(t),
	})
	if err != nil {
		log.Error("rework: create worktree failed", "err", err)
		d.pauseExecution(taskCtx, t, filePath, "rework: create worktree failed: "+err.Error())
		return
	}
	// The rework stage builds its worktree itself rather than through
	// prepareWorktreeForAgent, so it fires the lifecycle hooks itself too.
	reworkHookCtx := hook.Context{
		TicketID:   ticketID,
		TicketFile: filePath,
		Worktree:   wtPath,
		RepoPath:   repoPath,
		Branch:     branch,
		Stage:      config.ReworkStageName,
		Agent:      agentName,
	}
	if !d.runWorktreeCreatedHooks(taskCtx, cfg, log, t, filePath, reworkHookCtx, created) {
		return
	}
	t, err = d.patchExecution(taskCtx, t, filePath, func(fresh *ticket.Ticket) error {
		clearExecutionSummaries(fresh, t, true)
		return nil
	})
	if err != nil {
		log.Error("rework: setup failed", "err", err)
		return
	}

	stageCfg := cfg.Stages[config.ReworkStageName]
	feedback, err := pendingReworkFeedback(expandTilde(cfg.Plannotator.ReviewsDir), ticketID)
	if err != nil {
		log.Error("rework: read feedback failed", "err", err)
		d.pauseExecution(taskCtx, t, filePath, "rework: read feedback failed: "+err.Error())
		return
	}
	rendered, err := d.renderTicketPrompt(cfg, stageCfg.Prompt, t, filePath, wtPath)
	if err != nil {
		log.Error("rework: render prompt failed", "err", err)
		d.pauseExecution(taskCtx, t, filePath, "rework: render prompt failed: "+err.Error())
		return
	}
	if rendered != "" {
		rendered += buildOperationalAppendix(t.ID, filePath, wtPath, true, "")
	}
	if feedback != nil && !strings.Contains(rendered, feedback.body) {
		feedback = nil
	}

	p := spawnAgentParams{cfg: cfg, ctx: ctx, log: log, ticketID: ticketID, filePath: filePath, agentName: agentName,
		pipelineName: t.Pipeline, stageName: config.ReworkStageName, wtPath: wtPath, repoPath: repoPath, branch: branch,
		run: stageRunIndex(t, config.ReworkStageName), agentCfg: agentCfg}
	epicID, scopeErr := d.invocationScope(t, p)
	if scopeErr != nil {
		d.pauseExecution(taskCtx, t, filePath, scopeErr.Error())
		return
	}
	rendered += supervisedInstructions(epicID) + resultRecoveryPrompt(false, epicID)
	// Rework spawns its agent here rather than through runAgentOnce, so the
	// stage model and effort are resolved on this path too.
	model := stageCfg.Model.For(agentName, agentCfg)
	effort := stageCfg.Effort.For(agentName, agentCfg)
	effModel, effEffort := agentCfg.Effective(model, effort)
	channels := newClaudeHookChannels(agentCfg, false)
	args, settingsFile, sessionID, err := buildAgentArgs(agentCfg, rendered, stageBrief(cfg.SystemPrompt, ticketID, config.ReworkStageName), channels.idle, channels.compact, model, effort, "", nil, false)
	if err != nil {
		log.Error("rework: build agent args failed", "err", err)
		d.pauseExecution(taskCtx, t, filePath, "rework: build agent args failed: "+err.Error())
		return
	}
	if settingsFile != "" {
		defer os.Remove(settingsFile)
	}

	stageStartCtx := reworkHookCtx
	stageStartCtx.Event = config.HookStageStart
	if hookErr := d.runHooks(taskCtx, cfg, log, stageStartCtx); hookErr != nil {
		// The stage is over before the agent ran. Every other way this path ends
		// records a run, so a rework blocked by its own hook must not be the one
		// case missing from kontora.stage.runs.
		d.recordReworkRun(taskCtx, agentName, t.Pipeline, process.Result{}, hookErr, 0)
		d.pauseReworkUnlessCancelled(taskCtx, t, filePath, hookErr)
		return
	}

	params := d.buildRunnerParams(cfg, agentCfg, stageCfg, binaryPath, args, wtPath, ticketID,
		agentName, config.ReworkStageName, config.ReworkStageName, sessionID, channels, checkpointSetup{})
	execution, bindErr := d.bindExecution(t, p, &params, epicID)
	if bindErr != nil {
		d.pauseExecution(taskCtx, t, filePath, "persist rework invocation: "+bindErr.Error())
		return
	}
	runIndex := stageRunIndex(t, config.ReworkStageName)
	// Rework always opens a session of its own, so nothing in it belongs to an
	// earlier run and the scope carries no prior usage.
	scope := runScope{startedAt: time.Now()}
	capture, rawID := captureRunnerParams(log, cfg.LogsDir, ticketID, config.ReworkStageName, params, false)
	d.setLiveRun(ticketID, liveRun{stage: config.ReworkStageName, agent: agentName, run: runIndex, params: capture,
		startedAt: scope.startedAt, rawPath: capture.LogFile})
	// The built-in rework stage calls the runner directly and never reaches
	// spawnAgentRun, so it records its own stage run. Without this every
	// built-in rework run would be invisible.
	started := time.Now()
	logStart := fileSize(capture.LogFile)
	result, runnerErr := d.runTicketLaunch(taskCtx, t, filePath, capture, ticketLaunchBinding{})
	if errors.Is(runnerErr, process.ErrTerminationUncertain) {
		d.retainUncertainExecution(taskCtx, t, execution)
		log.Error("rework termination unconfirmed; execution state retained", "err", runnerErr)
		return
	}
	d.clearLiveRun(ticketID)
	run := agentRun{Result: result, Model: effModel, Effort: effEffort, Execution: execution, RawLogID: rawID}
	attempt := agentAttempt{run: run}
	if execution == nil {
		elapsed := time.Since(started)
		defer func() { d.recordStageRun(taskCtx, p, attempt, elapsed) }()
	}
	if runnerErr == nil {
		runnerErr = result.Interruption
	}
	defer func() {
		d.recordStoppedInvocation(ctx, taskCtx, filePath, agentName, config.ReworkStageName, runIndex, run)
	}()
	failure := ""
	if runnerErr != nil {
		failure = "rework: runner failed: " + runnerErr.Error()
		run.ForcePause = true
	}
	classifyExecution(execution, &run, failure)
	stageEndCtx := reworkHookCtx
	stageEndCtx.Event = config.HookStageEnd
	stageEndCtx.ExitCode = &result.ExitCode
	stageEndCtx.RunOutcome = run.Outcome
	guard := exitGuardParams{log: log, ticketID: ticketID, filePath: filePath,
		execution: execution, claim: executionFrom(taskCtx), snapshot: t}
	if !d.checkReworkRunnerExit(taskCtx, cfg, guard, stageEndCtx, runnerErr) {
		return
	}

	usage, usageComplete := d.materializeAgentLogs(log, params, stageEventsPath(cfg, ticketID, config.ReworkStageName, runIndex), scope)
	d.recordTokens(taskCtx, config.ReworkStageName, agentName, usage, usageComplete)
	sessionKind, sessionRef := runSessionRef(cfg, ticketID, params, scope.startedAt)
	run.SessionKind, run.SessionRef = sessionKind, sessionRef
	attempt = d.validateAgentAttempt(taskCtx, p, logDetectionParams(params, capture), logStart, scope.startedAt, run)
	if !attempt.ok {
		d.runStageEndHooksAfterFailure(taskCtx, p, attempt)
		d.pauseExecution(taskCtx, t, filePath, attempt.pauseReason)
		return
	}
	run = attempt.run
	stageEndCtx.RunOutcome = run.Outcome

	if reworkInterrupted(ctx, taskCtx, log) {
		return
	}

	if _, ok := d.readTicketForExit(guard); !ok {
		return
	}
	run.FinalMessage = finalAssistantMessage(log, params, scope.startedAt)
	if err := d.beginFinalization(cfg, execution, run); err != nil {
		log.Error("persist rework finalization", "err", err)
		return
	}
	hookErr := d.runHooks(taskCtx, cfg, log, stageEndCtx)
	if taskCtx.Err() != nil {
		log.Info("rework: interrupted during stage_end hooks")
		return
	}

	if hookErr != nil {
		attempt.ok = false
	}
	d.finalizeRework(ctx, taskCtx, p, run, hookErr, guard, feedback)
}

// checkReworkRunnerExit checks ownership and handles runner failures that have
// no bound invocation to finalize.
func (d *Daemon) checkReworkRunnerExit(taskCtx context.Context, cfg *config.Config, guard exitGuardParams, stageEndCtx hook.Context, runnerErr error) bool {
	if taskCtx.Err() == nil {
		if _, ok := d.readTicketForExit(guard); !ok {
			return false
		}
	}

	if guard.execution == nil && runnerErr != nil && taskCtx.Err() == nil {
		guard.log.Error("rework: runner failed", "err", runnerErr)
		// The stage_start hooks have run, so their counterpart runs on this path
		// too. The pause belongs to the runner: a hook failure here only reaches
		// the log.
		if hookErr := d.runHooks(taskCtx, cfg, guard.log, stageEndCtx); hookErr != nil {
			guard.log.Warn("rework: stage_end hooks failed after a failed run", "err", hookErr)
		}
		d.pauseExecution(taskCtx, guard.snapshot, guard.filePath, "rework: runner failed: "+runnerErr.Error())
		return false
	}
	return true
}

// recordReworkRun reports the built-in rework stage's run, matching what
// recordStageRun reports for every stage that goes through spawnAgentRun. It
// defaults the same way too: only a run that reached the agent and came back
// clean is a success, so a path that ends before the runner is a failure rather
// than a silent success.
//
// The rework stage does not go through handleAgentExit, so it produces no
// kontora.stage.transitions; its outcome is the whole record of what it did.
func (d *Daemon) recordReworkRun(taskCtx context.Context, agentName, pipelineName string, result process.Result, runnerErr error, elapsed time.Duration) {
	outcome := metrics.OutcomeFailure
	switch {
	case taskCtx.Err() != nil:
		outcome = metrics.OutcomeCancelled
	case runnerErr == nil && result.ExitCode == 0:
		outcome = metrics.OutcomeSuccess
	}
	d.metrics.StageRun(taskCtx, metrics.StageAttrs{
		Stage:    config.ReworkStageName,
		Agent:    agentName,
		Pipeline: pipelineName,
		Outcome:  outcome,
		ExitCode: result.ExitCode,
	}, elapsed)
}

// reworkAgent picks the agent to use for the rework stage. Priority:
//  1. explicit agent override on the ticket
//  2. the agent recorded on the most recent history entry
//  3. the default agent from config
func (d *Daemon) reworkAgent(cfg *config.Config, t *ticket.Ticket) string {
	if t.Agent != "" {
		return t.Agent
	}
	for _, h := range slices.Backward(t.History) {
		if a := h.Agent; a != "" {
			return a
		}
	}
	return cfg.DefaultAgent
}

type plannotatorDiff struct {
	commit, mergeBase string
}

func resolvePlannotatorDiff(repoPath, branch, base string) (plannotatorDiff, error) {
	baseRef, err := worktree.ResolveBase(repoPath, base)
	if err != nil {
		return plannotatorDiff{}, fmt.Errorf("resolve base branch: %w", err)
	}
	ref := "refs/heads/" + branch
	tip, err := runGit(repoPath, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return plannotatorDiff{}, fmt.Errorf("resolve review branch: %w", err)
	}
	commit := strings.TrimSpace(tip)
	mergeBase, err := runGit(repoPath, "merge-base", "--", baseRef, commit)
	if err != nil {
		return plannotatorDiff{}, fmt.Errorf("merge-base: %w", err)
	}
	mergeBase = strings.TrimSpace(mergeBase)
	if mergeBase == "" {
		return plannotatorDiff{}, errors.New("merge-base returned empty sha")
	}
	return plannotatorDiff{commit: commit, mergeBase: mergeBase}, nil
}

// setupPlannotatorWorktree creates a disposable detached worktree at the
// merge-base of the ticket branch and the ticket's base branch, or the repo's
// default branch when unset, then applies
// the branch's diff on top as unstaged changes. Plannotator's default
// "unstaged" view then shows everything the agent committed without the
// daemon having to touch the ticket branch itself.
//
// Resolve the local branch in repoPath, so the ticket's normal worktree need
// not exist. Cleanup only touches the auxiliary directory for this session.
func setupPlannotatorWorktree(log *slog.Logger, repoPath, branch, base string) (string, func(), plannotatorDiff, error) {
	reviewed, err := resolvePlannotatorDiff(repoPath, branch, base)
	if err != nil {
		return "", nil, plannotatorDiff{}, err
	}

	auxDir, err := os.MkdirTemp("", "kontora-plannotator-")
	if err != nil {
		return "", nil, plannotatorDiff{}, fmt.Errorf("create review directory: %w", err)
	}
	reviewPath := filepath.Join(auxDir, "worktree")
	if _, err := runGit(repoPath, "worktree", "add", "--detach", reviewPath, reviewed.mergeBase); err != nil {
		_ = os.RemoveAll(auxDir)
		return "", nil, plannotatorDiff{}, fmt.Errorf("worktree add: %w", err)
	}

	cleanup := sync.OnceFunc(func() {
		if _, err := runGit(repoPath, "worktree", "remove", "--force", reviewPath); err != nil {
			log.Warn("plannotator: worktree remove failed", "err", err, "path", reviewPath)
		}
		if err := os.RemoveAll(auxDir); err != nil {
			log.Warn("plannotator: auxiliary directory removal failed", "err", err, "path", auxDir)
		}
	})

	// Use the pinned endpoints even if a ref moves while preparing the checkout.
	diff, err := runGit(repoPath, "diff", "--binary", reviewed.mergeBase, reviewed.commit, "--")
	if err != nil {
		cleanup()
		return "", nil, plannotatorDiff{}, fmt.Errorf("git diff: %w", err)
	}

	if strings.TrimSpace(diff) != "" {
		applyCmd := exec.Command("git", "apply")
		applyCmd.Dir = reviewPath
		applyCmd.Stdin = strings.NewReader(diff)
		if out, err := applyCmd.CombinedOutput(); err != nil {
			cleanup()
			return "", nil, plannotatorDiff{}, fmt.Errorf("git apply: %s: %w", strings.TrimSpace(string(out)), err)
		}
	}

	return reviewPath, cleanup, reviewed, nil
}

// runGit runs git in dir and returns stdout. On failure the error includes
// stderr so operators can diagnose without turning on debug logging.
func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(stderr.String()), err)
	}
	return stdout.String(), nil
}
