package daemon

import (
	"context"
	"errors"
	"reflect"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/metrics"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
)

const workflowRestartReason = "daemon stopped before saving a workflow transition"

func (d *Daemon) preserveWorkflowOnShutdown(root, task context.Context, p spawnAgentParams, t *ticket.Ticket, run agentRun) bool {
	stopped := run.Result.Termination
	interrupted := errors.Is(run.Result.Interruption, context.Canceled) || stopped == process.TerminationNotStarted && run.Result.Interruption == nil
	if root.Err() == nil || task.Err() == nil || !interrupted || !launchStopConfirmed(stopped) || run.Outcome == "complete" && !run.ForcePause {
		return false
	}
	run.Outcome, run.OutcomeReason = metrics.OutcomeCancelled, workflowRestartReason
	d.recordValidatedRun(context.WithoutCancel(root), p.stageName, p.agentName, p.pipelineName, run)
	rec := run.Execution
	rec.PendingHistory = newRunHistory(t, run, p.agentName, p.stageName, p.run)
	// Startup must verify that the active binding still matches the ticket and launch journal.
	if err := saveExecution(p.cfg, rec); err != nil {
		d.retainFinalizationReservation(task, t)
		p.log.Error("persist workflow shutdown", "err", err)
	}
	return true
}

func (d *Daemon) handleUncertainWorkflowStop(root, task context.Context, p spawnAgentParams, t *ticket.Ticket, run agentRun) {
	rec := run.Execution
	interruption := run.Result.Interruption
	if root.Err() != nil && errors.Is(interruption, context.Canceled) && !errors.Is(interruption, context.DeadlineExceeded) &&
		(rec.NodeKind == "agent" || rec.NodeKind == "artifact") && rec.Phase == "running" && rec.HookTermination != "pending" && d.launchRecordsWindow(t.ID, rec) {
		// Startup needs the original ticket claim to recover the visit.
		rec.PendingHistory = newRunHistory(t, run, p.agentName, p.stageName, p.run)
		if err := saveExecution(p.cfg, rec); err != nil {
			p.log.Error("persist uncertain workflow shutdown", "err", err)
		}
		return
	}
	if rec.NodeKind == "action" {
		rec.PendingHistory = newRunHistory(t, run, p.agentName, p.stageName, p.run)
	}
	d.pauseUncertainWorkflow(task, p.cfg, t, p.filePath, rec, workflowTimeoutQuestion(run))
}

func workflowTimeoutQuestion(run agentRun) string {
	if run.PendingQuestion != nil && errors.Is(run.Result.Interruption, context.DeadlineExceeded) {
		return pendingQuestionSuffix(*run.PendingQuestion)
	}
	return ""
}

func matchingRecoveryGraph(cfg *config.Config, t *ticket.Ticket) bool {
	graph := cfg.Pipelines[t.Pipeline].Graph
	if graph == nil {
		return false
	}
	fingerprint, err := workflowPickupFingerprint(cfg, t, graph)
	return err == nil && fingerprint == t.GraphState.DefinitionFingerprint
}

// prepareGraphReplayLocked returns true only for a matching frozen transition.
// A successful pause also returns false: its journal still requires recovery.
func (d *Daemon) prepareGraphReplayLocked(cfg *config.Config, t *ticket.Ticket, path string, rec *executionRecord) (bool, error) {
	pause := func(reason string) (bool, error) {
		return false, d.pauseGraphRecoveryLocked(t, path, rec, reason, false)
	}
	graph := cfg.Pipelines[t.Pipeline].Graph
	paused := fieldPausedTransitionMatches(t, rec)
	tr := rec.Transition
	saved := rec.Phase == "transition" && tr != nil && tr.GraphState != nil
	if saved && !reflect.DeepEqual(rec.GraphBefore.TicketFields, tr.GraphState.TicketFields) {
		return pause("workflow ticket fields changed in the saved transition")
	}
	if err := config.ValidateWorkflowFields(graph, rec.GraphBefore); err != nil {
		if paused {
			return false, nil
		}
		if saved && (executionMatches(t, rec) || preparingExecutionMatches(t, rec)) {
			// Keep the completed transition (including its review receipt) out
			// of interrupted-work Retry while the contract is unavailable.
			rec.TransitionFieldPause = "workflow recovery: restore the ticket field contract to replay the saved transition: " + err.Error()
			if err := saveExecution(cfg, rec); err != nil {
				d.reserveRecoveredExecutionLocked(t)
				return false, err
			}
			return false, d.pauseRecoveryLocked(t, path, rec.TransitionFieldPause)
		}
		return pause(err.Error())
	}
	if rec.GraphBefore.WorkResult != nil && executionGraphMatches(t, rec) {
		if err := pipeline.ValidateArtifactEvidence(t, graph); err != nil {
			return pause("workflow recovery: " + err.Error())
		}
	}
	if rec.Phase != "transition" {
		if err := freezeWorkflowRestartRecovery(cfg, t, rec); err != nil {
			d.ticketLog(t.ID).Error("persist workflow restart recovery", "err", err)
			d.reserveRecoveredExecutionLocked(t)
			return false, nil
		}
	}
	matches := paused || executionMatches(t, rec) || preparingExecutionMatches(t, rec)
	if rec.Phase != "transition" || rec.Transition == nil || rec.Transition.GraphState == nil || !matches {
		return pause(interruptedWorkflowRecoveryReason(t, rec))
	}
	if err := verifyArtifactTransition(t, rec); err != nil {
		return pause("workflow recovery: " + err.Error())
	}
	return true, nil
}

// Freeze the ticket update before replacing the active binding. A second restart
// can replay it without appending another history row or consuming a graph edge.
func freezeWorkflowRestartRecovery(cfg *config.Config, t *ticket.Ticket, rec *executionRecord) error {
	switch rec.Phase {
	case "preparing", "bound", "running":
	default:
		return nil
	}
	if !t.Kontora || (!executionMatches(t, rec) && !preparingExecutionMatches(t, rec)) || !matchingRecoveryGraph(cfg, t) {
		return nil
	}
	next := t.Clone()
	state := next.GraphState
	if state.Wait != nil && (state.Wait.Phase != "ready" || state.Wait.Disarmed) {
		return nil
	}
	state.Continuation = state.Continuation || rec.ContinuationPending || rec.Continuation || state.Wait != nil
	status := ticket.StatusTodo
	history := ticket.HistoryEntry{Stage: rec.Invocation.Stage, Agent: rec.Agent, Run: rec.Run,
		InvocationID: rec.Invocation.ID, ExitCode: -1}
	if rec.PendingHistory != nil {
		history = *rec.PendingHistory
	}
	history.RunOutcome = ticket.RunOutcomeFailed
	history.OutcomeReason = workflowRestartReason
	if rec.Phase == "running" && (rec.NodeKind == "agent" || rec.NodeKind == "artifact") {
		report, reported, err := readGraphReport(rec.Invocation)
		if err == nil && rec.NodeKind == "artifact" && report.Outcome == "complete" {
			_, err = session.VerifyArtifact(rec.Invocation, report.Outputs)
		}
		switch {
		case reported && err != nil:
			history.RunOutcome, history.OutcomeReason, history.NextStep = ticket.RunOutcomeProtocolError, err.Error(), ""
			status = ticket.StatusPaused
		case err == nil && report.Outcome == "blocked":
			history.RunOutcome, history.OutcomeReason, history.NextStep = ticket.RunOutcomeBlocked, blockedReportReason(report), report.NextStep
			status = ticket.StatusPaused
		}
		if status == ticket.StatusPaused {
			retainFinishedWait(state)
		}
	}
	if err := next.SetField("graph_state", state); err != nil {
		return err
	}
	if err := next.SetField("status", string(status)); err != nil {
		return err
	}
	if status == ticket.StatusPaused {
		if err := next.SetField("last_error", history.OutcomeReason); err != nil {
			return err
		}
	}
	if err := next.SetField("history", append(next.History, history)); err != nil {
		return err
	}
	rec.RestartRecovery = true
	return persistTransition(cfg, rec, next)
}
