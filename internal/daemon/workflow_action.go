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
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type actionCall func(context.Context, pluginwire.ActionInput, func(context.Context) error) (pluginwire.ActionResult, error)

func (d *Daemon) prepareAction(cfg *config.Config, mode string) (actionCall, error) {
	workflowEventsMu.Lock()
	defer workflowEventsMu.Unlock()
	if d.config() != cfg {
		return nil, fmt.Errorf("configuration changed before preparing action %q", mode)
	}
	plugin := d.plugins()
	if plugin == nil {
		return nil, fmt.Errorf("no plugin registry for action %q", mode)
	}
	if live, ok := plugin.(*registry.Registry); ok {
		return live.PrepareAction(mode), nil
	}
	return func(ctx context.Context, input pluginwire.ActionInput, before func(context.Context) error) (pluginwire.ActionResult, error) {
		if err := before(ctx); err != nil {
			return pluginwire.ActionResult{}, err
		}
		return plugin.Action(ctx, mode, input)
	}, nil
}

func (d *Daemon) runActionNode(ctx context.Context, cfg *config.Config, t *ticket.Ticket, node config.WorkflowNode, rec *executionRecord, path, repoPath, worktree string, call actionCall) (run agentRun) {
	run = agentRun{Execution: rec, Outcome: "failed", ForcePause: true,
		Result: process.Result{ExitCode: -1, StartedAt: time.Now(), Termination: process.TerminationNotStarted}}
	defer func() { run.Result.ExitedAt = time.Now() }()

	logPath := graphLogPath(cfg, t)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		run.OutcomeReason = "prepare action log: " + err.Error()
		return run
	}
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		run.OutcomeReason = "open action log: " + err.Error()
		return run
	}
	defer func() {
		if err := log.Close(); err != nil {
			d.ticketLog(t.ID).Warn("close action log", "err", err)
		}
	}()

	var j *launchjournal.Journal
	var intent launchjournal.Record
	var invoked bool
	callCtx, cancel := context.WithTimeout(ctx, node.Timeout.Duration)
	defer cancel()
	result, err := call(callCtx, pluginwire.ActionInput{
		Mode: node.Mode, Settings: node.With, TicketID: t.ID, NodeID: node.ID,
		ExecutionID: rec.Invocation.WorkflowExecutionID, VisitID: rec.Invocation.NodeVisitID,
		InvocationID: rec.Invocation.ID, Worktree: worktree, RepoPath: repoPath, Branch: t.Branch, BaseBranch: t.BaseBranch,
	}, func(dispatchCtx context.Context) error {
		current := func() bool {
			return d.config() == cfg && d.executionCurrent(dispatchCtx, t, path) && d.config() == cfg
		}
		if !current() {
			return errExecutionChanged
		}
		if err := d.checkTicketLaunchInputs(dispatchCtx, cfg, t, worktree, false); err != nil {
			return err
		}
		if d.journalRunner || d.launches.Load() != nil {
			var err error
			j, intent, err = d.recordActionLaunch(t, worktree)
			if err != nil {
				return err
			}
		}
		// Lua can start children before it returns any result to the daemon.
		rec.Phase, rec.RunnerTermination = "running", process.TerminationUnknown
		if err := saveExecution(cfg, rec); err != nil {
			return fmt.Errorf("persist action launch: %w", err)
		}
		if !current() {
			return errExecutionChanged
		}
		invoked = true
		return nil
	})
	if j != nil && intent.Generation != "" && !errors.Is(err, process.ErrTerminationUncertain) {
		err = errors.Join(err, d.stopActionLaunch(j, intent))
	}
	if errors.Is(err, process.ErrTerminationUncertain) {
		run.Result.Termination, rec.RunnerTermination = process.TerminationUnknown, process.TerminationUnknown
		d.retainUncertainExecution(ctx, t, rec)
	} else if invoked {
		run.Result.Termination = process.TerminationProcessGroupGone
	}
	if callCtx.Err() != nil {
		run.Result.Interruption = callCtx.Err()
	}
	preserveWorkflowInterruption(&run.Result, err)
	if err != nil {
		run.OutcomeReason = err.Error()
		if _, logErr := fmt.Fprintln(log, run.OutcomeReason); logErr != nil {
			d.ticketLog(t.ID).Warn("write action log", "err", logErr)
		}
		return run
	}
	if _, err := fmt.Fprintf(log, "%s\n%s\n", result.Summary, result.Output); err != nil {
		d.ticketLog(t.ID).Warn("write action log", "err", err)
	}
	summary, _, _ := pluginWaitOutput(result.Summary, "")
	run.Outcome, run.ActionPort, run.OutcomeReason, run.ForcePause = "complete", result.Port, summary, false
	run.Result.ExitCode = 0
	return run
}
