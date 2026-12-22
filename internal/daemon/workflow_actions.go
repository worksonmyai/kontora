package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"reflect"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func (d *Daemon) isGraphTicket(t *ticket.Ticket) bool {
	return t.GraphState != nil || d.config().Pipelines[t.Pipeline].IsGraph()
}

func (d *Daemon) workflowActionTicket(repo app.MutationRepository, id string) (*app.StoredTicket, error) {
	st, err := repo.Get(id)
	if err != nil {
		return nil, err
	}
	if err := d.checkWorkflowActionLocked(st.Ticket, false); err != nil {
		return nil, err
	}
	return st, nil
}

func (d *Daemon) checkWorkflowActionLocked(t *ticket.Ticket, reconcile bool) error {
	id := t.ID
	if err := refuseActionRun(t, "change the workflow of"); err != nil {
		return err
	}
	if !t.Kontora || !d.config().Pipelines[t.Pipeline].IsGraph() || t.IsRunning() || t.Status == ticket.StatusArchived {
		return fmt.Errorf("%w: workflow controls require an initialized, stopped graph ticket", web.ErrInvalidState)
	}
	if d.launchBlocksRecovery(id) {
		return fmt.Errorf("%w: previous ticket launch is not confirmed stopped", web.ErrInvalidState)
	}
	reservation, retained := d.recoveredReservations[id]
	_, running := d.running[id]
	_, live := d.liveRuns[id]
	_, reviewing := d.plannotator[id]
	// Uncertain termination retains live-run metadata after the runner returns.
	if reviewing || (!reconcile && d.workflowProbeActiveLocked(id)) || (live || running) && (!reconcile || !retained || reservation.finishing) {
		return fmt.Errorf("%w: wait for execution and review to stop", web.ErrInvalidState)
	}
	return nil
}

type workflowRunWriteKey struct{}

type workflowRunWrite struct {
	before *app.StoredTicket
	retry  bool
}

func (w *workflowRunWrite) expect(st *app.StoredTicket) {
	w.before = &app.StoredTicket{FilePath: st.FilePath, Ticket: st.Ticket.Clone()}
}

func (w *workflowRunWrite) check(instance string, current, proposed *app.StoredTicket) error {
	before := w.before.Ticket
	t := current.Ticket
	if current.FilePath != w.before.FilePath || executionOf(t) != executionOf(before) || !reflect.DeepEqual(t.GraphState, before.GraphState) {
		return fmt.Errorf("%w: ticket claim or workflow execution changed; reload the ticket and try again", app.ErrInvalidState)
	}
	if next := proposed.Ticket.GraphState; next != nil && len(next.TicketFields) != 0 && graphExecutionChanged(before, proposed.Ticket) && t.PluginFieldRevision() != before.PluginFieldRevision() {
		return fmt.Errorf("%w: ticket fields changed; reload the ticket and try again", app.ErrInvalidState)
	}
	if w.retry {
		return claimRearmedPluginWait(instance, before, proposed.Ticket)
	}
	return nil
}

func (d *Daemon) overrideWorkflowStageLocked(cfg *config.Config, repo app.MutationRepository, st *app.StoredTicket, target *string) (bool, error) {
	t := st.Ticket
	if err := app.ValidateWorkflowIdentity(cfg, t); err != nil {
		return false, err
	}
	if err := d.checkWorkflowActionLocked(t, false); err != nil {
		return false, err
	}
	if t.HasOwnershipMetadata() || d.claimedElsewhere(t) {
		return false, fmt.Errorf("%w: workflow is owned by another instance or orchestrator", web.ErrInvalidState)
	}
	if t.Kind == ticket.KindEpic {
		return false, fmt.Errorf("%w: cannot override an epic's stage", web.ErrInvalidState)
	}
	if t.GraphState != nil && t.GraphState.PendingDeployment != nil {
		return false, fmt.Errorf("%w: deployment wait registration is pending; use Retry or workflow-restart", web.ErrInvalidState)
	}
	if err := d.checkWorkflowOverrideStoppedLocked(cfg, st); err != nil {
		return false, err
	}
	graph := cfg.Pipelines[t.Pipeline].Graph
	fingerprint, err := workflowFingerprint(cfg, t, graph)
	if err != nil {
		return false, fmt.Errorf("%w: %v", web.ErrInvalidState, err)
	}
	state := t.GraphState
	if state == nil {
		if target == nil && t.Stage != "" && t.Stage != graph.Entry {
			return false, fmt.Errorf("%w: stage %q predates the graph execution; use set-stage to select a node or workflow-restart to start at %q", web.ErrInvalidState, t.Stage, graph.Entry)
		}
		fields, err := config.CaptureWorkflowFields(graph, t)
		if err != nil {
			return false, fmt.Errorf("%w: %w", web.ErrInvalidState, err)
		}
		if len(fields) != 0 {
			st.GuardFile = true
		}
		state = &ticket.GraphState{Version: workflowStateVersion(graph), ExecutionID: newSessionID(), DefinitionFingerprint: fingerprint, TicketFields: fields}
	} else if err := config.ValidateWorkflowFields(graph, state); err != nil {
		return false, fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	} else if state.DefinitionFingerprint != fingerprint {
		return false, fmt.Errorf("%w: workflow definition changed; restore it or use workflow-restart", web.ErrInvalidState)
	}
	if err := pipeline.ValidateArtifactEvidence(t, graph); err != nil {
		return false, fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	}
	var selection pipeline.GraphSelection
	if target == nil {
		selection, err = pipeline.SkipGraphNode(graph, t.Stage, state)
	} else {
		selection, err = pipeline.SelectGraphNode(graph, t.Stage, state, *target)
	}
	if err != nil {
		return false, fmt.Errorf("%w: %v", web.ErrInvalidState, err)
	}
	if selection.State == nil {
		return false, nil
	}
	if node, ok := graph.Node(selection.Stage); ok && node.Type == "action" {
		if err := bindActionInputs(cfg, t, selection.State, node, false); err != nil {
			return false, fmt.Errorf("%w: freeze inputs for action %q: %v", web.ErrInvalidState, node.ID, err)
		}
	}
	populateWorkflowDisplay(selection.State, graph)
	return d.saveWorkflowSelection(cfg, repo, st, selection, target == nil)
}

func (d *Daemon) saveWorkflowSelection(cfg *config.Config, repo app.MutationRepository, st *app.StoredTicket, selection pipeline.GraphSelection, skip bool) (bool, error) {
	t := st.Ticket
	if err := t.SetField("graph_state", selection.State); err != nil {
		return false, err
	}
	if err := t.SetField("stage", selection.Stage); err != nil {
		return false, err
	}
	if skip {
		if err := d.applyWorkflowSkip(cfg, t, selection.Status); err != nil {
			return false, err
		}
	}
	if err := repo.Save(st); err != nil {
		return false, err
	}
	if skip {
		d.updateWorkflowSkipQueueLocked(cfg, repo, t, selection.Status)
	}
	return true, nil
}

func (d *Daemon) updateWorkflowSkipQueueLocked(cfg *config.Config, repo app.MutationRepository, t *ticket.Ticket, status ticket.Status) {
	if status == ticket.StatusTodo && pickupDependenciesResolved(cfg, repo, t.Deps) {
		d.enqueueReadyLocked(t, true)
	} else {
		d.removeQueuedLocked(t.ID)
	}
}

func (d *Daemon) checkWorkflowOverrideStoppedLocked(cfg *config.Config, st *app.StoredTicket) error {
	t, id := st.Ticket, st.Ticket.ID
	if _, retained := d.recoveredReservations[id]; retained || d.executions[id] != nil || d.workflowPluginPolls[id] != nil || d.workflowProbeRecoveryPendingLocked(id) {
		return fmt.Errorf("%w: previous workflow run or probe has not stopped or retired", web.ErrInvalidState)
	}
	if _, err := loadExecution(cfg, id); t.InvocationID != "" || !errors.Is(err, os.ErrNotExist) || workflowConditionJournalExists(cfg, id) {
		return fmt.Errorf("%w: previous workflow invocation or condition is unresolved; inspect ticket detail and logs, and use retry only to resume work", web.ErrInvalidState)
	}
	if workflowControlPending(cfg, id) {
		return d.workflowControlJournalConflict(id)
	}
	s := t.GraphState
	if s == nil {
		return nil
	}
	if w := s.Wait; w != nil {
		if !w.Disarmed {
			return fmt.Errorf("%w: pause the workflow wait before changing nodes", web.ErrInvalidState)
		}
		if w.Phase != "pending" && w.Phase != "ready" {
			return fmt.Errorf("%w: previous workflow probe is not confirmed stopped", web.ErrInvalidState)
		}
		switch {
		case ticket.IsPluginWaitKind(w.Kind):
			if d.pluginReleasePending(t) {
				return workflowReleaseConflict("plugin wait has a release journal to replay")
			}
		case w.Kind == "human" || w.Kind == "deployment":
			return d.checkWorkflowOverrideReleaseLocked(t, st.FilePath)
		}
	} else if s.Continuation && t.Status == ticket.StatusTodo {
		return fmt.Errorf("%w: pause the workflow continuation before changing nodes", web.ErrInvalidState)
	}
	return nil
}

func (d *Daemon) checkWorkflowOverrideReleaseLocked(t *ticket.Ticket, path string) error {
	err := d.scanBoardWorkflowEvents(func(event *workflowEvent) error {
		for _, application := range event.Applications {
			if application.matchesWaitRevision(t, path) {
				return workflowReleaseConflict("wait already has an accepted release receipt")
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, web.ErrInvalidState) {
		return workflowReleaseConflict(fmt.Sprintf("cannot confirm release state: %v", err))
	}
	return err
}

func (d *Daemon) applyWorkflowSkip(cfg *config.Config, t *ticket.Ticket, status ticket.Status) error {
	if status == ticket.StatusTodo {
		if _, err := app.ApplyNotifyDefaults(cfg, t); err != nil {
			return err
		}
		if err := t.SetField("attempt", 0); err != nil {
			return err
		}
	}
	if err := t.SetField("status", string(status)); err != nil {
		return err
	}
	if status == ticket.StatusDone {
		if err := t.SetField("completed_at", d.waitNow().UTC()); err != nil {
			return err
		}
	}
	if err := t.SetField("last_error", ""); err != nil {
		return err
	}
	return t.ClearSchedule()
}

func (d *Daemon) retryTicketRequest(ctx context.Context, id string, explicit bool) error {
	write := &workflowRunWrite{retry: true}
	if explicit {
		ctx = context.WithValue(ctx, workflowRunWriteKey{}, write)
	}
	_, err := d.buildServiceContext(ctx).RetryWithSetup(id, func(scoped app.MutationRepository, st *app.StoredTicket) error {
		if d.launchBlocksPickup(id) {
			return fmt.Errorf("%w: ticket launch termination is unconfirmed; inspect its launch journal", app.ErrInvalidState)
		}
		t, cfg := st.Ticket, d.config()
		if err := resumeSupervisor(t); err != nil {
			return err
		}
		if !explicit {
			if t.Status == ticket.StatusOpen {
				return fmt.Errorf("%w: ticket moved to open; try moving it to todo again", app.ErrInvalidState)
			}
			// Moving a ticket does not authorize re-arming a wait.
			if workflowWait(t) != nil {
				return fmt.Errorf("%w: use Retry to re-arm the workflow wait", app.ErrInvalidState)
			}
			if workflowConditionJournalExists(cfg, id) || d.workflowProbeActiveLocked(id) {
				return fmt.Errorf("%w: use Retry to check the previous workflow run", app.ErrInvalidState)
			}
			return nil
		}
		if !cfg.Pipelines[t.Pipeline].IsGraph() {
			return nil
		}
		if err := d.checkWorkflowActionLocked(t, true); err != nil {
			return err
		}
		graph := cfg.Pipelines[t.Pipeline].Graph
		if t.GraphState != nil {
			if err := config.ValidateWorkflowFields(graph, t.GraphState); err != nil {
				return fmt.Errorf("%w: %w", app.ErrInvalidState, err)
			}
		}
		if s := t.GraphState; s != nil && s.Wait == nil && (len(s.PluginResults) != 0 || len(s.FrozenBindings) != 0) {
			fingerprint, err := workflowFingerprint(cfg, t, graph)
			if err != nil || fingerprint != s.DefinitionFingerprint {
				return fmt.Errorf("%w: workflow definition changed after accepting plugin results; restore the definition or use workflow-restart", app.ErrInvalidState)
			}
		}
		if err := pipeline.ValidateArtifactEvidence(t, graph); err != nil {
			return fmt.Errorf("%w: %w", app.ErrInvalidState, err)
		}
		if err := validateSavedActionInputs(t, graph); err != nil {
			return fmt.Errorf("%w: %w", app.ErrInvalidState, err)
		}
		if err := checkSavedActionCheckout(t); err != nil {
			return fmt.Errorf("%w: %w", app.ErrInvalidState, err)
		}
		write.expect(st)
		if err := d.prepareWorkflowRunLocked(cfg, scoped, st, true); err != nil {
			return err
		}
		return d.prepareDeploymentRetryLocked(cfg, st)
	})
	return mapAppError(err)
}

func (d *Daemon) prepareDeploymentRetryLocked(cfg *config.Config, st *app.StoredTicket) error {
	t := st.Ticket
	s := t.GraphState
	if s == nil || s.PendingDeployment == nil {
		return nil
	}
	if err := d.checkWorkflowOverrideStoppedLocked(cfg, st); err != nil {
		return err
	}
	graph, err := validatedWaitGraph(cfg, t)
	if err != nil {
		return fmt.Errorf("%w: %w", app.ErrInvalidState, err)
	}
	node := savedDeploymentDestination(graph, t)
	if node == nil || d.claimedElsewhere(t) {
		return fmt.Errorf("%w: cannot verify the saved transition to deployment wait %q", app.ErrInvalidState, t.Stage)
	}
	// The history used to verify the route must still be current after Git returns.
	st.GuardFile = true
	w, err := d.armControlWait(t, node, s)
	if err != nil {
		return fmt.Errorf("%w: arm deployment wait %q: %w", app.ErrInvalidState, t.Stage, err)
	}
	if err := validateDeploymentCheckout(cfg, t, w); err != nil {
		return fmt.Errorf("%w: %w", app.ErrInvalidState, err)
	}
	// Retry re-arms this wait and increments the revision in the same save.
	w.Disarmed = true
	s.Wait, s.PendingDeployment = w, nil
	return t.SetField("graph_state", s)
}

func validateDeploymentCheckout(cfg *config.Config, t *ticket.Ticket, w *ticket.WorkflowWait) error {
	p := t.GraphState.PendingDeployment
	expected := worktree.Checkout{Repository: p.Repository, Path: p.Worktree, Branch: p.Branch}
	actual := worktree.Checkout{Repository: w.Repository, Path: launchWorktreePath(w.Worktree), Branch: w.Branch}
	if t.Branch != p.Branch || actual != expected {
		return fmt.Errorf("restore branch %q in the original worktree %q before Retry", p.Branch, p.Worktree)
	}
	recorded, err := readTicketCheckout(cfg, t.ID)
	if err != nil {
		return fmt.Errorf("read ticket checkout: %w", err)
	}
	if recorded == nil || *recorded != expected {
		return errors.New("the recorded ticket checkout does not match the completed run")
	}
	return worktree.CheckBranch(expandTilde(t.Path), w.Worktree, w.Branch)
}

func savedDeploymentDestination(graph *config.WorkflowGraph, t *ticket.Ticket) *config.WorkflowNode {
	s := t.GraphState
	p := s.PendingDeployment
	if t.Status != ticket.StatusPaused || s.Wait != nil || s.Continuation || s.Revision == 0 || p.NodeID != t.Stage || len(t.History) == 0 {
		return nil
	}
	last := len(t.History) - 1
	h := t.History[last]
	if t.IsImportedHistory(last) || h.Kind != "" || h.WorkflowExecutionID != s.ExecutionID || h.DefinitionFingerprint != s.DefinitionFingerprint ||
		h.InvocationID != p.InvocationID || h.RunOutcome == ticket.RunOutcomeComplete && h.ExitCode != 0 {
		return nil
	}
	return replayDeploymentDestination(graph, t, h)
}

func replayDeploymentDestination(graph *config.WorkflowGraph, t *ticket.Ticket, h ticket.HistoryEntry) *config.WorkflowNode {
	s := t.GraphState
	p := s.PendingDeployment
	first := len(s.Transitions)
	for first > 0 && s.Transitions[first-1].Revision == s.Revision {
		first--
	}
	// Replay only the pure graph traversal. Different ports can lead to the
	// same wait, including through conditions and loops in this revision.
	before := &ticket.GraphState{Version: s.Version, ExecutionID: s.ExecutionID, DefinitionFingerprint: s.DefinitionFingerprint,
		Visit: s.Visit, VisitID: s.VisitID, Revision: s.Revision - 1, LoopCounts: p.LoopCountsBefore, TicketFields: maps.Clone(s.TicketFields)}
	if node, ok := graph.Node(h.Stage); ok && node.Type == "artifact" {
		if pipeline.ValidateArtifactEvidence(t, graph) != nil {
			return nil
		}
		before.WorkResult, before.WorkHandoff = s.WorkResult.Clone(), s.WorkHandoff.Clone()
		before.Transitions, before.Overrides, before.PluginResults = s.Transitions[:first], s.Overrides, s.PluginResults
	}
	if node, ok := graph.Node(h.Stage); ok && len(node.Bindings) != 0 {
		// Only control nodes ran between this invocation and the deployment wait.
		before.PluginResults, before.Transitions, before.Overrides = s.PluginResults, s.Transitions[:first], s.Overrides
		before.FrozenBindings = make(map[string]ticket.PluginResult, len(node.Bindings))
		for name, binding := range node.Bindings {
			before.FrozenBindings[name] = s.PluginResults[binding.Node]
		}
		if _, err := app.ValidateWorkflowBindings(graph, t, before, node); err != nil {
			return nil
		}
	}
	completion := &pipeline.GraphCompletion{
		NodeID: h.Stage, VisitID: h.NodeVisitID, InvocationID: h.InvocationID, Outcome: string(h.RunOutcome),
		ExitCode: h.ExitCode, Verdict: h.Verdict, Port: p.ActionPort,
	}
	if h.PluginResult != nil && h.PluginResult.Data != "" {
		completion.Data = []byte(h.PluginResult.Data)
	}
	after := pipeline.AdvanceGraph(graph, h.Stage, before, completion)
	if after.Wait == nil || after.Wait.Mode != "deployment" || after.Stage != t.Stage || !reflect.DeepEqual(after.State.LastResult, s.LastResult) ||
		!reflect.DeepEqual(after.State.WorkResult, s.WorkResult) || !reflect.DeepEqual(after.State.WorkHandoff, s.WorkHandoff) ||
		!deploymentActionResultMatches(h, s, after.State) ||
		!reflect.DeepEqual(after.Edges, s.Transitions[first:]) || !maps.Equal(after.State.LoopCounts, s.LoopCounts) {
		return nil
	}
	return after.Wait
}

func deploymentActionResultMatches(h ticket.HistoryEntry, saved, replay *ticket.GraphState) bool {
	result, ok := replay.PluginResults[h.Stage]
	if !ok {
		return h.PluginResult == nil
	}
	return h.PluginResult != nil && result == *h.PluginResult && result == saved.PluginResults[h.Stage]
}

func (d *Daemon) settleOpenWorkflowInvocation(ctx context.Context, id string) error {
	write := &workflowRunWrite{}
	ctx = context.WithValue(ctx, workflowRunWriteKey{}, write)
	return d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		return d.settleOpenWorkflowInvocationLocked(d.config(), repo, st, write)
	})
}

func (d *Daemon) settleOpenWorkflowInvocationLocked(cfg *config.Config, repo app.MutationRepository, st *app.StoredTicket, write *workflowRunWrite) error {
	t := st.Ticket
	if !hasOpenWorkflowInvocation(cfg, t) {
		return nil
	}
	if err := d.checkOpenWorkflowRunLocked(t); err != nil {
		return err
	}
	write.expect(st)
	return d.prepareWorkflowRunLocked(cfg, repo, st, false)
}

func hasOpenWorkflowInvocation(cfg *config.Config, t *ticket.Ticket) bool {
	return t.Status == ticket.StatusOpen && t.Kontora && t.InvocationID != "" && t.GraphState != nil &&
		t.GraphState.Wait == nil && cfg.Pipelines[t.Pipeline].IsGraph()
}

func (d *Daemon) checkOpenWorkflowRunLocked(t *ticket.Ticket) error {
	if d.launchBlocksPickup(t.ID) {
		return fmt.Errorf("%w: ticket launch termination is unconfirmed; inspect its launch journal", app.ErrInvalidState)
	}
	return d.checkWorkflowActionLocked(t, true)
}

func (d *Daemon) WorkflowRestart(id string) error {
	return d.workflowRestart(context.Background(), id)
}

func (d *Daemon) workflowRestart(ctx context.Context, id string) error {
	release, err := d.ordinaryMutationAdmissionContext(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	var saved *ticket.Ticket
	write := &workflowRunWrite{}
	ctx = context.WithValue(ctx, workflowRunWriteKey{}, write)
	err = d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if err := d.checkWorkflowActionLocked(t, true); err != nil {
			return err
		}
		cfg := d.config()
		graph := cfg.Pipelines[t.Pipeline].Graph
		fingerprint, err := workflowFingerprint(cfg, t, graph)
		if err != nil {
			return err
		}
		fields, err := config.CaptureWorkflowFields(graph, t)
		if err != nil {
			return fmt.Errorf("%w: %w", web.ErrInvalidState, err)
		}
		write.expect(st)
		if err := d.prepareWorkflowRunLocked(cfg, repo, st, false); err != nil {
			return err
		}
		state := &ticket.GraphState{Version: workflowStateVersion(graph), ExecutionID: newSessionID(), DefinitionFingerprint: fingerprint, TicketFields: fields}
		populateWorkflowDisplay(state, graph)
		state.RetainExecution(t.GraphState)
		after := pipeline.AdvanceGraph(graph, "", state, nil)
		if err := d.commitWorkflowRestartLocked(cfg, repo, st, after); err != nil {
			return err
		}
		saved = t.Clone()
		return nil
	})
	if err != nil {
		return mapAppError(err)
	}
	d.reconcileWorkflowRestart(saved)
	return nil
}

// commitWorkflowRestartLocked installs a new execution and keeps the branch,
// worktree, history and artifact numbering of the ticket.
func (d *Daemon) commitWorkflowRestartLocked(cfg *config.Config, repo app.MutationRepository, st *app.StoredTicket, after pipeline.GraphAdvance) error {
	t := st.Ticket
	if err := d.finishControlAdvance(t, after); err != nil {
		if _, ok := errors.AsType[*waitArmingError](err); ok {
			return fmt.Errorf("%w: %v", web.ErrInvalidState, err)
		}
		return err
	}
	for _, field := range []string{"invocation_id", "started_at", "completed_at", "summary", "final_summary", "last_log", ticket.FieldRunTrigger} {
		if err := t.DeleteField(field); err != nil {
			return err
		}
	}
	if err := t.ClearSchedule(); err != nil {
		return err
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
	d.cancelWorkflowProbeLocked(t.ID)
	d.signalWorkflowWait()
	return nil
}

func (d *Daemon) reconcileWorkflowRestart(saved *ticket.Ticket) {
	if saved.Status == ticket.StatusTodo {
		(&daemonRuntime{d: d}).Enqueue(saved)
	}
	(&daemonRuntime{d: d}).ReconcileDependencies(saved.ID)
	d.broadcastTicketUpdateLocking(saved.ID)
}

func (d *Daemon) prepareWorkflowRunLocked(cfg *config.Config, repo app.MutationRepository, st *app.StoredTicket, retry bool) error {
	t := st.Ticket
	id := t.ID
	if t.HasOwnershipMetadata() {
		return fmt.Errorf("%w: workflow is managed by an orchestrator", web.ErrInvalidState)
	}
	probePending := d.workflowProbeActiveLocked(id) || d.workflowProbeRecoveryPendingLocked(id)
	if d.workflowPluginPolls[id] != nil || d.launchHeld[id] != nil {
		return fmt.Errorf("%w: wait for the previous workflow launch to stop", web.ErrInvalidState)
	}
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
			if probePending {
				return fmt.Errorf("%w: previous workflow probe has not finished", web.ErrInvalidState)
			}
			return d.reconcileConditionForRunLocked(cfg, st, retry)
		}
		if retained {
			return fmt.Errorf("%w: previous workflow run is still reserved", web.ErrInvalidState)
		}
		if d.claimedElsewhere(t) {
			if !d.stoppedClaimFromPreviousInstance(t) {
				return fmt.Errorf("%w: workflow is claimed by %q and has no local execution record; use that daemon if it still uses that name", web.ErrInvalidState, t.ClaimedBy)
			}
			if err := clearWorkflowClaim(t); err != nil {
				return err
			}
		}
		if probePending {
			return d.reconcileProbeForRunLocked(cfg, repo, st)
		}
		if w := workflowWait(t); w != nil && w.Phase != "pending" && w.Phase != "ready" {
			return fmt.Errorf("%w: previous workflow probe is not confirmed stopped", web.ErrInvalidState)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: read previous workflow invocation: %v", web.ErrInvalidState, err)
	}
	if workflowConditionJournalExists(cfg, id) || probePending {
		return fmt.Errorf("%w: workflow has conflicting journals for previous work", web.ErrInvalidState)
	}
	return d.reconcileInvocationForRunLocked(cfg, repo, st, rec)
}

func (d *Daemon) reconcileInvocationForRunLocked(cfg *config.Config, repo app.MutationRepository, st *app.StoredTicket, rec *executionRecord) error {
	t, id := st.Ticket, st.Ticket.ID
	acknowledged := rec.Phase == "acknowledged" && workflowAcknowledgementMatches(t, rec)
	if err := d.checkInvocationRecovery(t, rec, acknowledged); err != nil {
		return err
	}
	if acknowledged {
		d.reconcileWorkflowAcknowledgementLocked(t, rec, func(next *ticket.Ticket) error {
			return repo.Save(&app.StoredTicket{Ticket: next, FilePath: st.FilePath})
		})
		if _, err := os.Lstat(executionPath(cfg, id)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: could not finish reconciling the previous workflow invocation", web.ErrInvalidState)
		}
		return nil
	}
	cleanupArtifactDir(rec)
	d.removeResumeRecord(cfg, id, t.Stage)
	return d.retireInterruptedWorkflowLocked(cfg, repo, st, rec)
}

func (d *Daemon) checkInvocationRecovery(t *ticket.Ticket, rec *executionRecord, acknowledged bool) error {
	renamed := rec.Instance != d.instanceName
	if renamed {
		adopted := acknowledged && t.ClaimedBy == "" && t.InvocationID == "" && t.GraphState.Revision == rec.RecoveryState.Revision
		if rec.Instance == "" || t.ClaimedBy != rec.Instance && !adopted {
			return fmt.Errorf("%w: local invocation journal does not match the workflow claim", web.ErrInvalidState)
		}
	} else if d.claimedElsewhere(t) {
		return fmt.Errorf("%w: workflow is claimed by %q, not the owner of the local invocation journal", web.ErrInvalidState, t.ClaimedBy)
	}
	if acknowledged {
		return nil
	}
	if rec.Phase != "recovery_required" || t.InvocationID != rec.Invocation.ID || t.GraphState == nil ||
		t.GraphState.Revision >= math.MaxUint64-1 || !executionLifecycleMatches(t, rec) {
		return fmt.Errorf("%w: previous invocation journal does not match an interrupted workflow", web.ErrInvalidState)
	}
	if rec.HookTermination == "pending" {
		return fmt.Errorf("%w: previous workflow hook is not confirmed stopped", web.ErrInvalidState)
	}
	if !d.workflowInvocationStopped(t, rec) {
		return fmt.Errorf("%w: previous workflow invocation is not confirmed stopped", web.ErrInvalidState)
	}
	return nil
}

func (d *Daemon) workflowInvocationStopped(t *ticket.Ticket, rec *executionRecord) bool {
	if rec.RunnerTermination == process.TerminationNotStarted || rec.RunnerTermination == process.TerminationProcessGroupGone {
		return true
	}
	if rec.Instance != d.instanceName {
		return d.stoppedLaunchFromPreviousInstance(t, rec)
	}
	return d.journalRunner && d.ticketLaunchStopped(t)
}

func (d *Daemon) reconcileConditionForRunLocked(cfg *config.Config, st *app.StoredTicket, retry bool) error {
	t := st.Ticket
	j, err := loadWorkflowCondition(cfg, t.ID)
	if err != nil {
		return fmt.Errorf("%w: read previous workflow condition: %v", web.ErrInvalidState, err)
	}
	if d.claimedElsewhere(t) || j.Instance != d.instanceName || !j.matches(t, st.FilePath) || j.Fingerprint != t.GraphState.DefinitionFingerprint {
		return fmt.Errorf("%w: previous condition journal does not match the workflow", web.ErrInvalidState)
	}
	if retry {
		fingerprint, err := workflowFingerprint(cfg, t, cfg.Pipelines[t.Pipeline].Graph)
		if err != nil {
			return err
		}
		if fingerprint != j.Fingerprint {
			return fmt.Errorf("%w: workflow definition changed; restart to use the current definition", web.ErrInvalidState)
		}
	}
	if j.Result == nil || j.Result.TerminationUncertain || j.Result.EvaluationID != j.EvaluationID || j.Result.NodeID != j.NodeID {
		stopped, err := d.conditionLaunchStopped(j)
		if !stopped && err == nil && j.Window != nil {
			err = d.confirmConditionWindow(cfg, j, false)
			stopped = err == nil
		}
		if err != nil || !stopped {
			return fmt.Errorf("%w: previous workflow condition is not confirmed stopped", web.ErrInvalidState)
		}
	}
	return d.finishRecoveredConditionLocked(cfg, t)
}

func (d *Daemon) retireInterruptedWorkflowLocked(cfg *config.Config, repo app.MutationRepository, st *app.StoredTicket, rec *executionRecord) error {
	t := st.Ticket
	id := t.ID
	after := t.GraphState.Clone()
	after.Revision++
	after.LastResult = nil
	if after.Wait != nil && after.Wait.Phase == "ready" {
		// Restore the continuation without making it eligible between the two saves.
		after.Continuation = true
		after.Wait.Disarmed = true
	}
	rec.RecoveryState = after
	if t.Status == ticket.StatusOpen {
		rec.RecoveryStatus = ticket.StatusOpen
	}
	rec.Phase = "acknowledged"
	if err := d.installRecoveryAcknowledgement(t, rec); err != nil {
		return err
	}
	if err := saveExecution(cfg, rec); err != nil {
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

func clearWorkflowClaim(t *ticket.Ticket) error {
	if err := t.DeleteField("claimed_by"); err != nil {
		return err
	}
	if t.ClaimedBy != "" {
		return fmt.Errorf("%w: cannot clear inherited workflow claim %q", web.ErrInvalidState, t.ClaimedBy)
	}
	return nil
}

func (d *Daemon) installRecoveryAcknowledgement(t *ticket.Ticket, rec *executionRecord) error {
	if rec.Instance != d.instanceName && t.ClaimedBy == rec.Instance {
		if err := clearWorkflowClaim(t); err != nil {
			return err
		}
	}
	if err := t.SetField("graph_state", rec.RecoveryState.Clone()); err != nil {
		return err
	}
	if err := t.SetField("invocation_id", ""); err != nil {
		return err
	}
	status, reason := ticket.StatusPaused, "previous workflow run stopped; retry the node or restart the workflow"
	if rec.RecoveryStatus == ticket.StatusOpen {
		status, reason = ticket.StatusOpen, ""
	}
	if err := t.SetField("status", string(status)); err != nil {
		return err
	}
	if err := t.SetField("last_error", reason); err != nil {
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
	h.OutcomeReason = "workflow run stopped before saving a transition"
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
	if state.Revision != after.Revision || t.InvocationID != "" {
		if rec.RecoveryStatus == ticket.StatusOpen {
			if t.Status != ticket.StatusOpen || state.Revision != rec.GraphBefore.Revision || t.InvocationID != rec.Invocation.ID {
				return false
			}
		} else if t.Status != ticket.StatusPaused && t.Status != ticket.StatusTodo && !t.IsRunning() {
			return false
		}
	}
	return sameWorkflowEvidence(state, after) && sameWorkflowEvidence(after, rec.GraphBefore) &&
		after.Revision-1 == rec.GraphBefore.Revision && after.ExecutionID == rec.GraphBefore.ExecutionID &&
		after.VisitID == rec.GraphBefore.VisitID && after.DefinitionFingerprint == rec.GraphBefore.DefinitionFingerprint &&
		state.ExecutionID == after.ExecutionID && state.VisitID == after.VisitID &&
		state.DefinitionFingerprint == after.DefinitionFingerprint && executionLifecycleMatches(identity, rec) &&
		(t.InvocationID == "" || t.InvocationID == rec.Invocation.ID) &&
		(state.Revision == after.Revision || state.Revision+1 == after.Revision)
}

func (d *Daemon) reconcileWorkflowAcknowledgementLocked(t *ticket.Ticket, rec *executionRecord, save func(*ticket.Ticket) error) bool {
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
	before := t.Clone()
	var err error
	if !committed {
		err = d.installRecoveryAcknowledgement(t, rec)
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
		if err := save(t); err != nil {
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
