package daemon

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) isGraphTicket(t *ticket.Ticket) bool {
	return t.GraphState != nil || d.config().Pipelines[t.Pipeline].IsGraph()
}

func (d *Daemon) workflowActionTicket(repo app.MutationRepository, id string, recovery bool) (*app.StoredTicket, error) {
	st, err := repo.Get(id)
	if err != nil {
		return nil, err
	}
	t := st.Ticket
	if !t.Kontora || !d.config().Pipelines[t.Pipeline].IsGraph() || t.IsRunning() || t.Status == ticket.StatusArchived {
		return nil, fmt.Errorf("%w: workflow controls require an initialized, stopped graph ticket", web.ErrInvalidState)
	}
	if d.launchBlocksRecovery(id) {
		return nil, fmt.Errorf("%w: previous ticket launch is not confirmed stopped", web.ErrInvalidState)
	}
	reservation, retained := d.recoveredReservations[id]
	_, running := d.running[id]
	_, live := d.liveRuns[id]
	_, reviewing := d.plannotator[id]
	// Uncertain termination retains live-run metadata after the runner returns.
	if reviewing || (!recovery && d.workflowProbeActiveLocked(id)) || (live || running) && (!recovery || !retained || reservation.finishing) {
		return nil, fmt.Errorf("%w: wait for execution and review to stop", web.ErrInvalidState)
	}
	return st, nil
}

// workflowRetryService checks probe termination under the same lock as re-arming.
// A move to todo is not an explicit authorization to re-arm a wait.
func (d *Daemon) workflowRetryService(ctx context.Context, id string, rearmWait bool) *app.Service {
	return d.buildServiceContext(ctx, func(scoped app.MutationRepository) error {
		st, err := scoped.Get(id)
		if err != nil {
			return err
		}
		if d.launchBlocksPickup(id) {
			return fmt.Errorf("%w: ticket launch termination is unconfirmed; inspect its launch journal", app.ErrInvalidState)
		}
		if d.workflowProbeActiveLocked(id) {
			return fmt.Errorf("%w: wait for the workflow probe to stop before retry", app.ErrInvalidState)
		}
		if workflowConditionJournalExists(d.config(), id) {
			return fmt.Errorf("%w: cannot retry while a workflow condition journal exists", app.ErrInvalidState)
		}
		if state := st.Ticket.GraphState; !rearmWait && state != nil && state.Wait != nil {
			return fmt.Errorf("%w: use retry to re-arm the workflow wait", app.ErrInvalidState)
		}
		return nil
	})
}

func (d *Daemon) WorkflowRestart(id string) error {
	release, err := d.ordinaryMutationAdmission(id)
	if err != nil {
		return err
	}
	defer release()
	var saved *ticket.Ticket
	err = d.withTicketMutation(func(repo app.MutationRepository) error {
		st, err := d.workflowActionTicket(repo, id, true)
		if err != nil {
			return err
		}
		t := st.Ticket
		if d.claimedElsewhere(t) {
			return fmt.Errorf("%w: workflow is claimed by %s", web.ErrInvalidState, t.ClaimedBy)
		}
		w := workflowWait(t)
		if d.workflowProbeActiveLocked(id) || d.workflowProbeRecoveryPendingLocked(id) ||
			w != nil && w.Phase != "pending" && w.Phase != "ready" {
			return fmt.Errorf("%w: previous workflow probe is not confirmed stopped", web.ErrInvalidState)
		}
		cfg := d.config()
		graph := cfg.Pipelines[t.Pipeline].Graph
		fingerprint, err := workflowFingerprint(cfg, t, graph)
		if err != nil {
			return err
		}
		if err := d.reconcileWorkflowRestartLocked(cfg, repo, st); err != nil {
			return err
		}
		state := &ticket.GraphState{Version: workflowStateVersion(graph), ExecutionID: newSessionID(), DefinitionFingerprint: fingerprint}
		populateWorkflowDisplay(state, graph)
		state.RetainExecution(t.GraphState)
		after := pipeline.AdvanceGraph(graph, "", state, nil)
		if err := d.finishControlAdvance(t, after); err != nil {
			return err
		}
		for _, field := range []string{"invocation_id", "started_at", "completed_at", "summary", "final_summary", "last_log", "scheduled_at"} {
			if err := t.DeleteField(field); err != nil {
				return err
			}
		}
		if err := t.SetField("attempt", 0); err != nil {
			return err
		}
		if _, err := app.ApplyNotifyDefaults(cfg, t); err != nil {
			return err
		}
		if after.Status == ticket.StatusDone {
			if err := t.SetField("completed_at", time.Now()); err != nil {
				return err
			}
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		d.cancelWorkflowProbeLocked(id)
		d.signalWorkflowWait()
		saved = t.Clone()
		return nil
	})
	if err != nil {
		return mapAppError(err)
	}
	if saved.Status == ticket.StatusTodo {
		(&daemonRuntime{d: d}).Enqueue(saved)
	}
	(&daemonRuntime{d: d}).ReconcileDependencies(id)
	d.broadcastTicketUpdateLocking(id)
	return nil
}

func (d *Daemon) reconcileWorkflowRestartLocked(cfg *config.Config, repo app.MutationRepository, st *app.StoredTicket) error {
	t := st.Ticket
	id := t.ID
	reservation, retained := d.recoveredReservations[id]
	if reservation.finishing || reservation.pendingCondition != nil || reservation.conditionFinalization {
		return fmt.Errorf("%w: previous workflow run is still finalizing", web.ErrInvalidState)
	}
	rec, err := loadExecution(cfg, id)
	if errors.Is(err, os.ErrNotExist) {
		if t.InvocationID != "" {
			return fmt.Errorf("%w: previous workflow invocation journal is missing", web.ErrInvalidState)
		}
		if workflowConditionJournalExists(cfg, id) {
			return d.reconcileConditionRestartLocked(cfg, st)
		}
		if retained {
			return fmt.Errorf("%w: previous workflow run is still reserved", web.ErrInvalidState)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: read previous workflow invocation: %v", web.ErrInvalidState, err)
	}
	if rec.Instance != d.instanceName || workflowConditionJournalExists(cfg, id) {
		return fmt.Errorf("%w: previous invocation journal does not match the workflow", web.ErrInvalidState)
	}
	if rec.Phase == "acknowledged" && workflowAcknowledgementMatches(t, rec) {
		d.reconcileWorkflowAcknowledgementLocked(t, st.FilePath, rec)
		if _, err := os.Lstat(executionPath(cfg, id)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: could not finish reconciling the previous workflow invocation", web.ErrInvalidState)
		}
		return nil
	}
	if rec.Phase != "recovery_required" || t.InvocationID != rec.Invocation.ID || t.GraphState == nil ||
		t.GraphState.Revision == math.MaxUint64 || !executionLifecycleMatches(t, rec) {
		return fmt.Errorf("%w: previous invocation journal does not match an interrupted workflow", web.ErrInvalidState)
	}
	if rec.HookTermination == "pending" {
		return fmt.Errorf("%w: previous workflow hook is not confirmed stopped", web.ErrInvalidState)
	}
	if rec.RunnerTermination != process.TerminationNotStarted && rec.RunnerTermination != process.TerminationProcessGroupGone &&
		(!d.journalRunner || !d.ticketLaunchStopped(t)) {
		return fmt.Errorf("%w: previous workflow invocation is not confirmed stopped", web.ErrInvalidState)
	}
	return d.acknowledgeWorkflowExecutionLocked(cfg, repo, id, st, rec)
}

func (d *Daemon) reconcileConditionRestartLocked(cfg *config.Config, st *app.StoredTicket) error {
	t := st.Ticket
	j, err := loadWorkflowCondition(cfg, t.ID)
	if err != nil {
		return fmt.Errorf("%w: read previous workflow condition: %v", web.ErrInvalidState, err)
	}
	if j.Instance != d.instanceName || !j.matches(t, st.FilePath) || j.Fingerprint != t.GraphState.DefinitionFingerprint {
		return fmt.Errorf("%w: previous condition journal does not match the workflow", web.ErrInvalidState)
	}
	if j.Result == nil || j.Result.TerminationUncertain || j.Result.EvaluationID != j.EvaluationID || j.Result.NodeID != j.NodeID {
		stopped, err := d.conditionLaunchStopped(j)
		if err != nil || !stopped {
			return fmt.Errorf("%w: previous workflow condition is not confirmed stopped", web.ErrInvalidState)
		}
	}
	return d.finishRecoveredConditionLocked(cfg, t)
}

func (d *Daemon) WorkflowRecover(id, executionID string, revision uint64) error {
	release, err := d.ordinaryMutationAdmission(id)
	if err != nil {
		return err
	}
	defer release()
	err = d.withTicketMutation(func(repo app.MutationRepository) error {
		if d.launchBlocksRecovery(id) {
			return fmt.Errorf("%w: ticket launch termination is unconfirmed; inspect its launch journal", web.ErrInvalidState)
		}
		cfg := d.config()
		if workflowConditionJournalExists(cfg, id) {
			return d.recoverWorkflowConditionLocked(repo, id, executionID, revision)
		}
		st, err := d.workflowActionTicket(repo, id, true)
		if err != nil {
			return err
		}
		t := st.Ticket
		state := t.GraphState
		if state == nil || executionID == "" || state.ExecutionID != executionID || state.Revision != revision || revision == math.MaxUint64 {
			return fmt.Errorf("%w: stale workflow recovery identity or revision", web.ErrInvalidState)
		}
		fingerprint, err := workflowFingerprint(cfg, t, cfg.Pipelines[t.Pipeline].Graph)
		if err != nil || fingerprint != state.DefinitionFingerprint {
			return fmt.Errorf("%w: workflow definition changed; restore the execution configuration before recovery", web.ErrInvalidState)
		}
		if handled, err := d.recoverWorkflowProbeLocked(t, st.FilePath, executionID, revision); handled || err != nil {
			return err
		}
		rec, err := loadExecution(cfg, id)
		if err != nil {
			return fmt.Errorf("%w: read workflow recovery journal: %v", web.ErrInvalidState, err)
		}
		if rec.GraphBefore == nil || rec.Instance != d.instanceName || rec.Invocation.ID != t.InvocationID ||
			rec.Invocation.WorkflowExecutionID != executionID || rec.Invocation.NodeVisitID != state.VisitID ||
			rec.Invocation.DefinitionFingerprint != fingerprint || !executionLifecycleMatches(t, rec) || rec.Phase == "transition" {
			return fmt.Errorf("%w: workflow recovery journal does not match the current execution", web.ErrInvalidState)
		}
		return d.acknowledgeWorkflowExecutionLocked(cfg, repo, id, st, rec)
	})
	if err == nil {
		d.signalWorkflowWait()
		d.broadcastTicketUpdateLocking(id)
	}
	return mapAppError(err)
}

func (d *Daemon) acknowledgeWorkflowExecutionLocked(cfg *config.Config, repo app.MutationRepository, id string, st *app.StoredTicket, rec *executionRecord) error {
	t := st.Ticket
	after := t.GraphState.Clone()
	after.Revision++
	after.LastResult = nil
	if after.Wait != nil && after.Wait.Phase == "ready" {
		// Binding consumed continuation intent. Restore it, but let Retry re-arm
		// the wait so acknowledgement alone cannot run the visit.
		after.Continuation = true
		after.Wait.Disarmed = true
	}
	rec.RecoveryState = after
	rec.Phase = "acknowledged"
	if err := saveExecution(cfg, rec); err != nil {
		return err
	}
	if err := installRecoveryAcknowledgement(t, rec); err != nil {
		return err
	}
	if err := repo.Save(st); err != nil {
		return err
	}
	if err := os.Remove(executionPath(cfg, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	delete(d.pendingFinalizations, rec.Invocation.ID)
	d.releaseRecoveredExecutionLocked(id)
	return nil
}

func (d *Daemon) recoverWorkflowConditionLocked(repo app.MutationRepository, id, executionID string, revision uint64) error {
	st, err := repo.Get(id)
	if err != nil {
		return err
	}
	t, cfg := st.Ticket, d.config()
	state := t.GraphState
	if !t.Kontora || t.HasOwnershipMetadata() || state == nil || executionID == "" || state.ExecutionID != executionID || state.Revision != revision || revision == math.MaxUint64 {
		return fmt.Errorf("%w: stale workflow recovery identity or revision", web.ErrInvalidState)
	}
	reservation, retained := d.recoveredReservations[id]
	if d.plannotator[id] != nil || ((d.running[id] != nil || t.IsRunning()) && (!retained || reservation.finishing)) {
		return fmt.Errorf("%w: wait for execution and review to stop", web.ErrInvalidState)
	}
	j, err := loadWorkflowCondition(cfg, id)
	if err != nil {
		return fmt.Errorf("%w: read workflow condition journal: %v", web.ErrInvalidState, err)
	}
	if (j.Phase != "recovery_required" && j.Phase != "acknowledged") || j.Instance != d.instanceName || !sameJournalTicketPath(j.Path, st.FilePath) {
		return fmt.Errorf("%w: workflow condition journal is not awaiting acknowledgement on this instance", web.ErrInvalidState)
	}
	if d.journalRunner {
		if err := d.confirmConditionWindow(cfg, j, false); err != nil {
			return fmt.Errorf("%w: workflow condition window is not confirmed gone: %v", web.ErrInvalidState, err)
		}
	}
	if j.Phase != "acknowledged" {
		j.Phase = "acknowledged"
		if err := saveWorkflowCondition(cfg, j); err != nil {
			return err
		}
	}
	return d.finishConditionAcknowledgementLocked(cfg, t, st.FilePath, j)
}

func installRecoveryAcknowledgement(t *ticket.Ticket, rec *executionRecord) error {
	if err := t.SetField("graph_state", rec.RecoveryState.Clone()); err != nil {
		return err
	}
	if err := t.SetField("invocation_id", ""); err != nil {
		return err
	}
	if err := t.SetField("status", string(ticket.StatusPaused)); err != nil {
		return err
	}
	if err := t.SetField("last_error", "workflow recovery acknowledged; retry the node or restart the workflow explicitly"); err != nil {
		return err
	}
	return preserveWorkflowRecoveryHistory(t, rec)
}

func preserveWorkflowRecoveryHistory(t *ticket.Ticket, rec *executionRecord) error {
	if rec.PendingHistory == nil && (rec.GraphBefore == nil || rec.GraphBefore.Wait == nil || rec.GraphBefore.Wait.Phase != "ready") {
		return nil
	}
	for _, h := range t.History {
		if h.InvocationID == rec.Invocation.ID {
			return nil
		}
	}
	// Recovery must not record a successful node transition. A retained ready
	// wait may have no pending result after cancellation or a crash; keep an
	// unknown-exit row so Retry cannot mistake the older waiting predecessor.
	h := ticket.HistoryEntry{Stage: rec.Invocation.Stage, Agent: rec.Agent, Run: rec.Run,
		InvocationID: rec.Invocation.ID, ExitCode: -1}
	if rec.PendingHistory != nil {
		h = *rec.PendingHistory
	}
	h.RunOutcome = ticket.RunOutcomeFailed
	h.OutcomeReason = "workflow recovery acknowledged without a committed node transition"
	setGraphHistoryProvenance(&h, rec)
	return t.SetField("history", append(t.History, h))
}

func workflowAcknowledgementMatches(t *ticket.Ticket, rec *executionRecord) bool {
	state, after := t.GraphState, rec.RecoveryState
	if state == nil || after == nil || rec.GraphBefore == nil || after.Revision == 0 {
		return false
	}
	identity := t.Clone()
	identity.GraphState = rec.GraphBefore
	return after.Revision-1 == rec.GraphBefore.Revision && after.ExecutionID == rec.GraphBefore.ExecutionID &&
		after.VisitID == rec.GraphBefore.VisitID && after.DefinitionFingerprint == rec.GraphBefore.DefinitionFingerprint &&
		state.ExecutionID == after.ExecutionID && state.VisitID == after.VisitID &&
		state.DefinitionFingerprint == after.DefinitionFingerprint && executionLifecycleMatches(identity, rec) &&
		(t.InvocationID == "" || t.InvocationID == rec.Invocation.ID) &&
		(state.Revision == after.Revision || state.Revision+1 == after.Revision)
}

func (d *Daemon) reconcileWorkflowAcknowledgementLocked(t *ticket.Ticket, path string, rec *executionRecord) bool {
	if rec.Phase != "acknowledged" {
		return false
	}
	state, after := t.GraphState, rec.RecoveryState
	if !workflowAcknowledgementMatches(t, rec) {
		d.reserveRecoveredExecutionLocked(t)
		return true
	}
	cfg := d.config()
	// Replaying a saved acknowledgement does not run the old definition.
	if !cfg.Pipelines[t.Pipeline].IsGraph() {
		d.reserveRecoveredExecutionLocked(t)
		return true
	}
	committed := state.Revision == after.Revision && t.InvocationID == ""
	if !committed && t.Status != ticket.StatusPaused && t.Status != ticket.StatusTodo && !t.IsRunning() {
		d.reserveRecoveredExecutionLocked(t)
		return true
	}
	before := t.Clone()
	var err error
	if !committed {
		err = installRecoveryAcknowledgement(t, rec)
	} else {
		// A saved acknowledgement may still lack the pending history.
		err = preserveWorkflowRecoveryHistory(t, rec)
	}
	if err != nil {
		*t = *before
		d.reserveRecoveredExecutionLocked(t)
		return true
	}
	if !committed || len(t.History) != len(before.History) {
		if err := d.writeTicketLocked(t, path, notify.OriginRequest); err != nil {
			*t = *before
			d.reserveRecoveredExecutionLocked(t)
			return true
		}
	}
	if err := os.Remove(executionPath(d.config(), t.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		d.reserveRecoveredExecutionLocked(t)
		return true
	}
	d.releaseRecoveredExecutionLocked(t.ID)
	return true
}
