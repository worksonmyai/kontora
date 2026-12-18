package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/tmux"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// ticketActionExecution is the live part of an in-place action in this
// process. The durable reservation is the ticket's action_run field.
type ticketActionExecution struct {
	ticketID, actionID string
	cancel             context.CancelFunc
	mu                 sync.Mutex
	stopReason         string
}

func (e *ticketActionExecution) stop(reason string) {
	e.mu.Lock()
	if e.stopReason == "" {
		e.stopReason = reason
	}
	e.mu.Unlock()
	e.cancel()
}

func (e *ticketActionExecution) stopped() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopReason
}

const actionStage = "action"

var actionIDPattern = regexp.MustCompile(`^act-[0-9a-f]{16}$`)

func newActionID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "act-" + hex.EncodeToString(b[:])
}

func actionDir(cfg *config.Config, ticketID, actionID string) string {
	return filepath.Join(expandTilde(cfg.LogsDir), ticketID, "actions", actionID)
}

type actionPaths struct{ dir, prompt, result, log, terminal, piSessions string }

func actionPathsFor(cfg *config.Config, ticketID, actionID string) actionPaths {
	dir := actionDir(cfg, ticketID, actionID)
	return actionPaths{dir: dir, prompt: filepath.Join(dir, "prompt.txt"), result: filepath.Join(dir, "result.json"),
		log: filepath.Join(dir, "agent.log"), terminal: filepath.Join(dir, "terminal.json"), piSessions: filepath.Join(dir, "pi-sessions")}
}

// startTicketAction reserves the verified source and checkout, then runs the
// action in the background. The caller holds ordinary mutation admission.
func (d *Daemon) startTicketAction(ctx context.Context, plan *followUpPlan) (web.FollowUpResult, error) {
	lifetime := d.actionLifetime.Load()
	if lifetime == nil || (*lifetime).Err() != nil {
		return web.FollowUpResult{}, fmt.Errorf("%w: the daemon is not running", web.ErrInvalidState)
	}
	checkout, id := plan.checkout, plan.source.ID
	now := time.Now().UTC()
	run := &ticket.ActionRun{
		ID: newActionID(), Template: plan.preview.Template, Agent: plan.preview.Agent, State: ticket.ActionReserved,
		Instance: d.instanceName, Invocation: newSessionID(), Repository: checkout.repository, Worktree: checkout.worktree,
		Branch: checkout.branch, Head: checkout.head, Delivery: plan.preview.Delivery.Clone(), StartedAt: &now,
	}
	runCtx, cancel := context.WithCancel(*lifetime)
	exec := &ticketActionExecution{ticketID: id, actionID: run.ID, cancel: cancel}
	var status string
	err := d.withTicketMutationScope(ctx, notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		if revision, err := followUpSourceRevision(st.Ticket); err != nil || revision != plan.sourceRevision {
			return errors.Join(fmt.Errorf("%w: ticket %s changed after the preview; preview the action again", web.ErrInvalidState, id), err)
		}
		if reason := d.actionSourceIneligibleLocked(st.Ticket); reason != "" {
			return fmt.Errorf("%w: %s", web.ErrInvalidState, reason)
		}
		if holder, occupied := d.branchHolderLocked(checkout.repository + "\x00" + checkout.branch); occupied {
			return fmt.Errorf("%w: ticket %s took branch %s after the preview", web.ErrInvalidState, holder, checkout.branch)
		}
		if d.availablePoolSlotsLocked(d.sem) <= 0 {
			return fmt.Errorf("%w: every agent slot is busy; try again when a run finishes", web.ErrInvalidState)
		}
		if err := st.Ticket.SetField("action_run", run); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		d.sem.used++
		if d.actionRuns == nil {
			d.actionRuns = make(map[string]*ticketActionExecution)
		}
		d.actionRuns[id] = exec
		status = string(st.Ticket.Status)
		return nil
	})
	if err != nil {
		cancel()
		return web.FollowUpResult{}, err
	}
	d.broadcastTicketUpdateLocking(id)
	prompt := actionPrompt(plan.preview, id, run)
	d.background.Go(func() { d.runTicketAction(runCtx, exec, run, prompt) })
	return web.FollowUpResult{Mode: web.FollowUpInPlace, ID: id, Status: status, Action: run.ID}, nil
}

func actionPrompt(p web.FollowUpPreview, ticketID string, run *ticket.ActionRun) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are running the %s action on ticket %s in its existing checkout %s on branch %s at %s.\n", p.Template, ticketID, run.Worktree, run.Branch, run.Head)
	b.WriteString("This is a follow-up run, not a stage of the ticket's workflow. Do not change the ticket's status.\n\n")
	if ref := run.Delivery; ref != nil {
		fmt.Fprintf(&b, "It continues from the %s the ticket reported: %s%s.\n\n", strings.ReplaceAll(ref.Kind, "_", " "), ref.URL, ref.SHA)
	}
	fmt.Fprintf(&b, "# %s\n\n%s\n\n", p.Title, strings.TrimSpace(p.Body))
	fmt.Fprintf(&b, "Before ending, publish a result with `kontora result --input-file <absolute JSON file> %s`. The JSON must contain outcome (complete or blocked), summary, next_step when blocked, and outputs.commit or outputs.pull_request when you made one. A successful process exit does not prove that the task is complete.\n", ticketID)
	return b.String()
}

type actionOutcome struct {
	outcome        ticket.RunOutcome
	reason         string
	summary        string
	nextStep       string
	outputs        *session.Result
	captures       []runoutput.Capture
	exitCode       int
	notStarted     bool
	stoppedByOwner bool
}

func (d *Daemon) runTicketAction(ctx context.Context, exec *ticketActionExecution, run *ticket.ActionRun, prompt string) {
	cfg := d.config()
	paths := actionPathsFor(cfg, exec.ticketID, run.ID)
	log := d.ticketLog(exec.ticketID).With("action", run.ID)
	notStarted := func(reason string) {
		d.finishTicketAction(exec, run, actionOutcome{outcome: ticket.RunOutcomeFailed, reason: reason, summary: "Action did not start: " + reason, exitCode: -1, notStarted: true})
	}
	if err := os.MkdirAll(paths.dir, 0o700); err != nil {
		notStarted("cannot create the action directory: " + err.Error())
		return
	}
	head, dirty, err := checkoutState(ctx, run.Worktree)
	if err == nil {
		err = worktree.CheckBranch(run.Worktree, run.Worktree, run.Branch)
	}
	switch {
	case err != nil:
		notStarted("checkout check failed: " + err.Error())
		return
	case head != run.Head || dirty:
		notStarted("the checkout changed after the preview")
		return
	}
	agentCfg, ok := cfg.Agents[run.Agent]
	if !ok {
		notStarted("unknown agent " + run.Agent)
		return
	}
	binary, err := d.agentLookup(agentCfg.Binary)
	if err != nil {
		notStarted("agent binary unavailable: " + err.Error())
		return
	}
	if err := os.WriteFile(paths.prompt, []byte(prompt), 0o600); err != nil {
		notStarted("cannot write the prompt: " + err.Error())
		return
	}
	params, err := d.actionRunnerParams(cfg, agentCfg, binary, exec.ticketID, run, paths, prompt)
	if err != nil {
		notStarted(err.Error())
		return
	}
	// Once the state is running, only verified termination may release it.
	if err := d.patchActionRun(run, func(current *ticket.ActionRun) error {
		if current.State != ticket.ActionReserved || ctx.Err() != nil {
			return errors.Join(errExecutionChanged, ctx.Err())
		}
		current.State = ticket.ActionRunning
		return nil
	}); err != nil {
		notStarted("cancelled before launch")
		return
	}
	log.Info("starting in-place action", "agent", run.Agent, "worktree", run.Worktree)
	result, runnerErr := d.runner(ctx, params)
	if errors.Is(runnerErr, process.ErrTerminationUncertain) || !launchStopConfirmed(result.Termination) {
		log.Error("action termination unconfirmed; reservation retained", "err", runnerErr)
		d.retainActionSlot(exec)
		if lifetime := d.actionLifetime.Load(); lifetime != nil && (*lifetime).Err() != nil {
			// Startup recovery inspects the terminal.
			return
		}
		reason := "the agent's termination is not confirmed"
		if runnerErr != nil {
			reason += ": " + runnerErr.Error()
		}
		d.markActionRecovery(run, reason)
		return
	}
	d.finishTicketAction(exec, run, d.actionResult(ctx, exec, run, paths, result, runnerErr))
}

func (d *Daemon) actionRunnerParams(cfg *config.Config, agentCfg config.Agent, binary, ticketID string, run *ticket.ActionRun, paths actionPaths, prompt string) (RunnerParams, error) {
	channels := newClaudeHookChannels(agentCfg, false)
	args, settings, sessionID, err := buildAgentArgs(agentCfg, prompt, "", channels.idle, channels.compact, "", "", "", nil, false)
	if err != nil {
		return RunnerParams{}, fmt.Errorf("build agent args: %w", err)
	}
	if settings != "" {
		name := "agent-settings.json"
		if agentCfg.IsPi() {
			name = "agent-extension.mjs"
		}
		target := filepath.Join(paths.dir, name)
		data, readErr := os.ReadFile(settings)
		if readErr == nil {
			readErr = durableConfigWrite(target, data, 0o600)
		}
		_ = os.Remove(settings)
		if readErr != nil {
			return RunnerParams{}, readErr
		}
		for i := range args {
			if args[i] == settings {
				args[i] = target
			}
		}
	}
	sessionDir := ""
	if agentCfg.IsPi() {
		sessionDir = paths.piSessions
		if err := os.MkdirAll(sessionDir, 0o700); err != nil {
			return RunnerParams{}, err
		}
		args = append(args, "--session-dir", sessionDir)
	}
	env := agentEnv(cfg, agentCfg, d.configPath, run.Agent, actionStage, ticketID)
	maps.Copy(env, actionInvocation(ticketID, run, paths).Env())
	return RunnerParams{
		Binary: binary, Args: args, Dir: run.Worktree,
		TicketID: "run", SessionName: "kontora-action-" + ticketID, LogFile: paths.log,
		FailurePatterns: append([]string(nil), agentCfg.FailurePatterns...), Interactive: agentCfg.IsClaude(),
		IdleChannel: channels.idle, CompactChannel: channels.compact, SessionID: sessionID, SessionDir: sessionDir, Env: env,
		RequireTermination: true, StableWindowIdentity: true,
		TerminalReported: func() bool { return terminalReported(paths.result) },
		OnWindowCreated: func(identity tmux.WindowIdentity) error {
			if identity.WindowID == "" {
				return errors.New("runner supplied no window identity")
			}
			data, err := json.Marshal(identity)
			if err != nil {
				return err
			}
			return durableConfigWrite(paths.terminal, data, 0o600)
		},
	}, nil
}

func (d *Daemon) actionResult(ctx context.Context, exec *ticketActionExecution, run *ticket.ActionRun, paths actionPaths, result process.Result, runnerErr error) actionOutcome {
	out := actionOutcome{exitCode: result.ExitCode}
	report, reportErr := session.ReadResult(paths.result, session.GraphResultVersion)
	switch {
	case exec != nil && exec.stopped() != "":
		out.outcome, out.reason, out.stoppedByOwner = ticket.RunOutcomeFailed, exec.stopped(), true
	case result.Termination == process.TerminationNotStarted:
		out.outcome, out.reason, out.notStarted = ticket.RunOutcomeFailed, "agent did not start", true
	case reportErr == nil:
		return reportedActionOutcome(report, result.ExitCode, actionInvocation(exec.ticketID, run, paths))
	case runnerErr != nil:
		out.outcome, out.reason = ticket.RunOutcomeFailed, "runner failed: "+runnerErr.Error()
	case ctx.Err() != nil:
		out.outcome, out.reason = ticket.RunOutcomeFailed, "interrupted: the daemon stopped"
	case result.ExitCode != 0:
		out.outcome, out.reason = ticket.RunOutcomeFailed, fmt.Sprintf("agent exited with code %d", result.ExitCode)
	default:
		out.outcome, out.reason = ticket.RunOutcomeProtocolError, "no result: "+reportErr.Error()
	}
	return out
}

func reportedActionOutcome(report session.Result, exitCode int, inv session.Invocation) actionOutcome {
	out := actionOutcome{outputs: &report, summary: report.Summary, nextStep: report.NextStep, exitCode: exitCode, outcome: ticket.RunOutcomeComplete}
	if report.Outcome != "complete" {
		out.outcome = ticket.RunOutcomeBlocked
	}
	out.captures, _ = session.ReadCaptures(inv, report.Outputs)
	return out
}

// actionInvocation is the result context the action's agent received.
func actionInvocation(ticketID string, run *ticket.ActionRun, paths actionPaths) session.Invocation {
	return session.Invocation{Version: session.GraphResultVersion, ID: run.Invocation, TicketID: ticketID, Stage: actionStage,
		ResultPath: paths.result, AllowOutputs: true, Worktree: run.Worktree, WorkflowExecutionID: run.ID}
}

// patchActionRun changes the reservation only while it is still this action's.
func (d *Daemon) patchActionRun(run *ticket.ActionRun, patch func(*ticket.ActionRun) error) error {
	id := ""
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		for ticketID, ts := range d.tickets {
			if ts.ticket.ActionRun != nil && ts.ticket.ActionRun.ID == run.ID {
				id = ticketID
			}
		}
		if id == "" {
			return errExecutionChanged
		}
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		current := st.Ticket.ActionRun.Clone()
		if current == nil || current.ID != run.ID {
			return errExecutionChanged
		}
		if err := patch(current); err != nil {
			return err
		}
		if err := st.Ticket.SetField("action_run", current); err != nil {
			return err
		}
		return repo.Save(st)
	})
	if err == nil {
		d.broadcastTicketUpdateLocking(id)
	}
	return err
}

func (d *Daemon) markActionRecovery(run *ticket.ActionRun, reason string) {
	if err := d.patchActionRun(run, func(current *ticket.ActionRun) error {
		current.State, current.Error = ticket.ActionRecoveryRequired, reason
		return nil
	}); err != nil && !errors.Is(err, errExecutionChanged) {
		d.log.Error("saving action recovery state", "action", run.ID, "err", err)
	}
}

func (d *Daemon) releaseActionSlot(exec *ticketActionExecution) {
	if exec == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.actionRuns[exec.ticketID] == exec {
		delete(d.actionRuns, exec.ticketID)
		d.sem.used--
		d.queueCond.Broadcast()
	}
}

// retainActionSlot stops tracking an action as live, so Release can settle
// it, but keeps its agent slot: the agent may still run.
func (d *Daemon) retainActionSlot(exec *ticketActionExecution) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.actionRuns[exec.ticketID] != exec {
		return
	}
	delete(d.actionRuns, exec.ticketID)
	if d.retainedActionSlots == nil {
		d.retainedActionSlots = make(map[string]string)
	}
	d.retainedActionSlots[exec.actionID] = exec.ticketID
}

func (d *Daemon) releaseRetainedActionSlot(actionID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.retainedActionSlots[actionID]; ok {
		delete(d.retainedActionSlots, actionID)
		d.sem.used--
		d.queueCond.Broadcast()
	}
}

// finishTicketAction records the action's own history entry and releases the
// reservation. It keeps the checkout and the earlier outcome, reports the
// resulting HEAD and changes, and returns the ticket to Human review. A second
// call for the same action finds no reservation and writes nothing.
func (d *Daemon) finishTicketAction(exec *ticketActionExecution, run *ticket.ActionRun, out actionOutcome) {
	defer d.releaseActionSlot(exec)
	head, dirty, stateErr := checkoutState(context.Background(), run.Worktree)
	now := time.Now().UTC()
	entry := ticket.HistoryEntry{
		Kind: ticket.KindAction, Template: run.Template, Stage: actionStage, Agent: run.Agent,
		InvocationID: run.Invocation, RunOutcome: out.outcome, OutcomeReason: out.reason, ExitCode: out.exitCode,
		StartedAt: run.StartedAt, CompletedAt: &now, Summary: out.summary, NextStep: out.nextStep,
		Action: &ticket.ActionHistory{ID: run.ID, Worktree: run.Worktree, Branch: run.Branch, Head: run.Head, ResultHead: head, Dirty: dirty, Delivery: run.Delivery.Clone()},
	}
	if out.outputs != nil && out.outputs.Outputs != nil && session.ValidateOutputs(out.outputs.Outputs) == nil {
		entry.Outputs = out.outputs.Outputs.Clone()
		entry.Captures = slices.Clone(out.captures)
	}
	if entry.Summary == "" {
		entry.Summary = out.reason
	}
	var id string
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		for ticketID, ts := range d.tickets {
			if ts.ticket.ActionRun != nil && ts.ticket.ActionRun.ID == run.ID {
				id = ticketID
			}
		}
		if id == "" {
			return errExecutionChanged
		}
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if t.ActionRun == nil || t.ActionRun.ID != run.ID {
			return errExecutionChanged
		}
		if err := t.SetField("history", append(t.History, entry)); err != nil {
			return err
		}
		if err := t.DeleteField("action_run"); err != nil {
			return err
		}
		if !out.notStarted {
			if t.Status != ticket.StatusHumanReview {
				if err := t.SetField("status", string(ticket.StatusHumanReview)); err != nil {
					return err
				}
			}
		}
		appendSystemNote(t, actionNote(run, entry, stateErr))
		return repo.Save(st)
	})
	if errors.Is(err, errExecutionChanged) {
		return
	}
	if err != nil {
		d.log.Error("finishing in-place action; reservation kept", "action", run.ID, "err", err)
		return
	}
	d.broadcastTicketUpdateLocking(id)
}

func actionNote(run *ticket.ActionRun, entry ticket.HistoryEntry, stateErr error) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Action %s (%s) finished: %s", run.ID, run.Template, entry.RunOutcome)
	if entry.Summary != "" {
		fmt.Fprintf(&b, ". %s", entry.Summary)
	}
	if stateErr != nil {
		fmt.Fprintf(&b, "\n\nThe checkout state is unknown: %v", stateErr)
		return b.String()
	}
	changes := "no uncommitted changes"
	if entry.Action.Dirty {
		changes = "uncommitted changes"
	}
	fmt.Fprintf(&b, "\n\nCheckout %s on %s: HEAD was %s and is now %s, %s.", run.Worktree, run.Branch, shortSHA(run.Head), shortSHA(entry.Action.ResultHead), changes)
	return b.String()
}

// recoverTicketActions settles the reservations an earlier daemon left behind
// before the scheduler starts. It never launches an agent again.
func (d *Daemon) recoverTicketActions() {
	d.mu.Lock()
	var runs []*ticket.ActionRun
	for _, ts := range d.tickets {
		if a := ts.ticket.ActionRun; a != nil && (a.Instance == "" || a.Instance == d.instanceName) {
			if _, live := d.actionRuns[ts.ticket.ID]; !live {
				runs = append(runs, a.Clone())
			}
		}
	}
	d.mu.Unlock()
	for _, run := range runs {
		if err := d.settleOrphanedAction(run, false); err != nil {
			d.log.Warn("in-place action needs recovery", "action", run.ID, "err", err)
			d.markActionRecovery(run, err.Error())
		}
	}
}

// settleOrphanedAction finishes an action no process in this daemon runs.
// confirmed means an operator checked that the agent stopped.
func (d *Daemon) settleOrphanedAction(run *ticket.ActionRun, confirmed bool) error {
	cfg := d.config()
	var ticketID string
	d.mu.Lock()
	for id, ts := range d.tickets {
		if ts.ticket.ActionRun != nil && ts.ticket.ActionRun.ID == run.ID {
			ticketID = id
		}
	}
	d.mu.Unlock()
	if ticketID == "" {
		return errExecutionChanged
	}
	paths := actionPathsFor(cfg, ticketID, run.ID)
	if run.State == ticket.ActionReserved {
		d.finishTicketAction(nil, run, actionOutcome{outcome: ticket.RunOutcomeFailed, reason: "the daemon restarted before the action started", exitCode: -1, notStarted: true})
		return nil
	}
	data, err := os.ReadFile(paths.terminal)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if !confirmed {
			return errors.New("no terminal was recorded for the agent; check that it stopped, then release the action")
		}
	case err != nil:
		return fmt.Errorf("reading the action terminal: %w", err)
	default:
		var identity tmux.WindowIdentity
		if err := json.Unmarshal(data, &identity); err != nil {
			return fmt.Errorf("reading the action terminal: %w", err)
		}
		present, err := d.windows.inspectIdentity(identity)
		if err == nil && present && !confirmed {
			err = d.windows.killIdentity(identity)
			if err == nil {
				present, err = d.windows.inspectIdentity(identity)
			}
		}
		if err != nil {
			return fmt.Errorf("inspecting the action terminal: %w", err)
		}
		if present {
			return errors.New("the action's tmux window still exists; stop it before releasing the action")
		}
	}
	// A result the agent published before the restart is still its answer.
	out := actionOutcome{outcome: ticket.RunOutcomeFailed, reason: "interrupted by a daemon restart", exitCode: -1}
	if confirmed {
		out.reason = "released after the operator confirmed that the agent stopped"
	}
	if report, err := session.ReadResult(paths.result, session.GraphResultVersion); err == nil {
		out = reportedActionOutcome(report, -1, actionInvocation(ticketID, run, paths))
	}
	d.finishTicketAction(nil, run, out)
	return nil
}

func (d *Daemon) actionTicket(id, actionID string) (*ticket.Ticket, error) {
	if !ticket.IsSafeID(id) || !actionIDPattern.MatchString(actionID) {
		return nil, web.ErrTicketNotFound
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ts, ok := d.tickets[id]
	if !ok {
		return nil, web.ErrTicketNotFound
	}
	return ts.ticket.Clone(), nil
}

// StopTicketAction cancels an action this daemon runs. Its result records the stop.
func (d *Daemon) StopTicketAction(_ context.Context, id, actionID string) error {
	t, err := d.actionTicket(id, actionID)
	if err != nil {
		return err
	}
	if t.ActionRun == nil || t.ActionRun.ID != actionID {
		return fmt.Errorf("%w: action %s does not hold ticket %s", web.ErrInvalidState, actionID, id)
	}
	d.mu.Lock()
	exec := d.actionRuns[id]
	d.mu.Unlock()
	if exec == nil || exec.actionID != actionID {
		return fmt.Errorf("%w: this daemon does not run action %s; release it after checking that its agent stopped", web.ErrInvalidState, actionID)
	}
	exec.stop("stopped by the operator")
	return nil
}

// ReleaseTicketAction settles an action whose termination was uncertain,
// after the operator confirmed that its agent stopped.
func (d *Daemon) ReleaseTicketAction(_ context.Context, id, actionID string) error {
	t, err := d.actionTicket(id, actionID)
	if err != nil {
		return err
	}
	run := t.ActionRun
	if run == nil || run.ID != actionID {
		return fmt.Errorf("%w: action %s does not hold ticket %s", web.ErrInvalidState, actionID, id)
	}
	d.mu.Lock()
	_, live := d.actionRuns[id]
	d.mu.Unlock()
	if live {
		return fmt.Errorf("%w: action %s is running in this daemon; stop it instead", web.ErrInvalidState, actionID)
	}
	if run.Instance != "" && run.Instance != d.instanceName {
		return fmt.Errorf("%w: instance %s started action %s", web.ErrInvalidState, run.Instance, actionID)
	}
	if err := d.settleOrphanedAction(run, true); err != nil {
		return fmt.Errorf("%w: %v", web.ErrInvalidState, err)
	}
	d.releaseRetainedActionSlot(actionID)
	return nil
}

const actionLogLimit = 1 << 20

// TicketActionLog returns the end of an action's agent log. Only an action
// recorded on the ticket can be read.
func (d *Daemon) TicketActionLog(id, actionID string) (string, error) {
	t, err := d.actionTicket(id, actionID)
	if err != nil {
		return "", err
	}
	owned := t.ActionRun != nil && t.ActionRun.ID == actionID
	for _, h := range t.History {
		owned = owned || h.Kind == ticket.KindAction && h.Action != nil && h.Action.ID == actionID
	}
	if !owned {
		return "", web.ErrLogNotFound
	}
	f, err := os.Open(actionPathsFor(d.config(), id, actionID).log)
	if errors.Is(err, os.ErrNotExist) {
		return "", web.ErrLogNotFound
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > actionLogLimit {
		if _, err := f.Seek(-actionLogLimit, io.SeekEnd); err != nil {
			return "", err
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, actionLogLimit))
	return string(data), err
}
