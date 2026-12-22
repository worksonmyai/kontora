package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

var errExecutionChanged = errors.New("ticket execution changed")

type executionIdentity struct {
	id, pipeline, stage, path, branch, base, owner, epic, parent, invocation string
	kind                                                                     ticket.Kind
	annotation, status, runningStatus                                        ticket.Status
	attempt                                                                  int
	created, started                                                         string
	kontora                                                                  bool
	workflow, visit, definition, fields                                      string
	revision                                                                 uint64
	inputs                                                                   [32]byte
}

// Track the execution snapshot, never the editable plugin_fields subtree.
func workflowFieldsDigest(s *ticket.GraphState) string {
	if s == nil || len(s.TicketFields) == 0 && s.WorkResult == nil && s.WorkHandoff == nil {
		return ""
	}
	// Keep the journal digest unchanged for graphs without artifact evidence.
	var snapshot any = s.TicketFields
	if s.WorkResult != nil || s.WorkHandoff != nil {
		snapshot = []any{s.TicketFields, s.WorkResult, s.WorkHandoff}
	}
	data, _ := json.Marshal(snapshot)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func executionOf(t *ticket.Ticket) executionIdentity {
	var workflow, visit, definition string
	var revision uint64
	if t.GraphState != nil {
		workflow, visit, definition = t.GraphState.ExecutionID, t.GraphState.VisitID, t.GraphState.DefinitionFingerprint
		revision = t.GraphState.Revision
	}
	return executionIdentity{
		workflow: workflow, visit: visit, definition: definition, revision: revision, fields: workflowFieldsDigest(t.GraphState),
		id: t.ID, pipeline: t.Pipeline, stage: t.Stage, path: t.Path, created: ticketGeneration(t),
		branch: t.Branch, base: t.BaseBranch, owner: t.ClaimedBy,
		epic: t.EpicExecution, parent: t.Parent, kind: t.Kind,
		annotation: t.AnnotationReturnStatus, status: t.Status, runningStatus: t.RunningStatus,
		attempt: t.Attempt, invocation: t.InvocationID,
		started: derefTime(t.StartedAt).UTC().Format(time.RFC3339Nano), kontora: t.Kontora, inputs: launchInputsDigest(t),
	}
}

// The pointer is a daemon-local token, not a durable invocation identifier.
type executionClaim struct {
	expected     executionIdentity
	snapshot     *ticket.Ticket
	cardProgress web.WorkflowCardProgress
	stageStarted sync.Once
	triggerChain []string
}
type executionContextKey struct{}

func executionFrom(ctx context.Context) *executionClaim {
	claim, _ := ctx.Value(executionContextKey{}).(*executionClaim)
	return claim
}

func (d *Daemon) executionMatchesLocked(ctx context.Context, snapshot, current *ticket.Ticket) bool {
	expected := executionOf(snapshot)
	if claim := executionFrom(ctx); claim != nil {
		if d.executions[current.ID] != claim {
			return false
		}
		expected = claim.expected
	}
	return !current.HasOwnershipMetadata() && current.IsRunning() && executionOf(current) == expected
}

func (d *Daemon) patchExecution(ctx context.Context, snapshot *ticket.Ticket, filePath string, patch func(*ticket.Ticket) error) (*ticket.Ticket, error) {
	var saved *ticket.Ticket
	// Check cancellation with the claim below. Once accepted, save the exit
	// and its events together even if the task stops during the write.
	err := d.withTicketMutationScope(context.WithoutCancel(ctx), notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(snapshot.ID)
		if err != nil {
			return err
		}
		if ctx.Err() != nil || st.FilePath != filePath || !d.executionMatchesLocked(ctx, snapshot, st.Ticket) {
			return errExecutionChanged
		}
		if err := patch(st.Ticket); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		saved = st.Ticket.Clone()
		return nil
	})
	if err == nil {
		d.broadcastTicketUpdateLocking(snapshot.ID)
	}
	return saved, err
}

func clearExecutionSummaries(current, snapshot *ticket.Ticket, final bool) {
	if current.Summary == snapshot.Summary {
		_ = current.SetField("summary", "")
	}
	if final && current.FinalSummary == snapshot.FinalSummary {
		_ = current.SetField("final_summary", "")
	}
}

func (d *Daemon) pauseExecution(ctx context.Context, snapshot *ticket.Ticket, filePath, reason string) {
	_, err := d.patchExecution(ctx, snapshot, filePath, func(t *ticket.Ticket) error {
		_ = t.SetField("status", string(ticket.StatusPaused))
		_ = t.SetField("last_error", reason)
		appendSystemNote(t, reason)
		return nil
	})
	if err != nil && !errors.Is(err, errExecutionChanged) {
		d.ticketLog(snapshot.ID).Error("pause execution", "err", err)
	}
}

// Errors wrapping process.ErrTerminationUncertain retain execution reservations.
type ExecutionPreparer func(context.Context, string, string) error

func WithExecutionPreparer(fn ExecutionPreparer) Option {
	return func(d *Daemon) { d.executionPreparer = fn; d.executionPreparerExplicit = true }
}

func (d *Daemon) executionCurrent(ctx context.Context, snapshot *ticket.Ticket, filePath string) bool {
	err := d.withTicketMutation(func(repo app.MutationRepository) error {
		st, err := repo.Get(snapshot.ID)
		if err != nil {
			return err
		}
		if ctx.Err() != nil || st.FilePath != filePath || !d.executionMatchesLocked(ctx, snapshot, st.Ticket) {
			return errExecutionChanged
		}
		if s := st.Ticket.GraphState; s != nil && s.WorkResult != nil {
			return pipeline.ValidateArtifactEvidence(st.Ticket, d.config().Pipelines[st.Ticket.Pipeline].Graph)
		}
		return nil
	})
	return err == nil
}

func (d *Daemon) prepareExecution(ctx context.Context, snapshot *ticket.Ticket, filePath string) bool {
	if !d.executionCurrent(ctx, snapshot, filePath) {
		return false
	}
	if err := d.prepareTicketLaunch(snapshot); err != nil {
		d.pauseExecution(ctx, snapshot, filePath, "cannot replace the previous ticket terminal: "+err.Error())
		return false
	}
	if d.executionPreparer != nil {
		if err := d.executionPreparer(ctx, d.tmuxSession, snapshot.ID); err != nil {
			d.pauseExecution(ctx, snapshot, filePath, "replacement cleanup failed; inspect the prior tmux window: "+err.Error())
			if errors.Is(err, process.ErrTerminationUncertain) {
				retainOrdinaryReservation(ctx)
			}
			return false
		}
	}
	return d.executionCurrent(ctx, snapshot, filePath)
}

// legacyPickupStage is called only for non-empty, non-graph pipeline names.
func legacyPickupStage(cfg *config.Config, t *ticket.Ticket, stages config.Pipeline) (stage string, builtinRework bool, err error) {
	if len(stages) == 0 {
		return "", false, fmt.Errorf("unknown pipeline %q", t.Pipeline)
	}
	stage = t.Stage
	if stage == "" {
		stage = stages[0].Stage
	}
	// A configured rework step is an ordinary step. A ticket parked by
	// Plannotator can also run the built-in stage outside the pipeline.
	builtinRework = cfg.ReworkIsBuiltin && stage == config.ReworkStageName && !stageInPipeline(stages, stage)
	return stage, builtinRework, nil
}

var errWorkflowDefinitionChanged = errors.New("workflow definition changed; inspect the saved execution before restarting")

func (d *Daemon) initializeExecution(cfg *config.Config, t *ticket.Ticket, now time.Time) error {
	if err := validateWorkflowLaunchInputs(cfg, t); err != nil {
		return err
	}
	definition := cfg.Pipelines[t.Pipeline]
	if t.GraphState != nil && !definition.IsGraph() {
		if err := config.ValidateWorkflowFields(nil, t.GraphState); err != nil {
			return err
		}
		return errWorkflowDefinitionChanged
	}
	runningStatus := ticket.StatusInProgress
	if definition.IsGraph() {
		if err := d.initializeWorkflow(cfg, t, definition.Graph); err != nil {
			return err
		}
	}
	if t.AnnotationReturnStatus == "" {
		_ = t.SetField("branch", effectiveClaimBranch(cfg, t))
		if t.IsAgentEpic() {
			_ = t.SetField("completed_at", nil)
		}
	}
	if t.AnnotationReturnStatus == "" && !t.IsAgentEpic() && t.Pipeline != "" && !definition.IsGraph() {
		stage, builtinRework, err := legacyPickupStage(cfg, t, definition.Legacy)
		if err != nil {
			return err
		}
		if t.Stage == "" {
			_ = t.SetField("stage", stage)
		}
		if !builtinRework {
			action, err := pipeline.Evaluate(t, definition.Legacy, pipeline.Event{Kind: pipeline.EventPickedUp, Timestamp: now})
			if err != nil {
				return err
			}
			if err := d.applyAction(t, action); err != nil {
				return err
			}
			runningStatus = t.Status
		}
	}
	if err := t.SetRunningStatus(runningStatus); err != nil {
		return err
	}
	// Older hand-written tickets can lack a generation. Persist it with the
	// claim, before any opted-in runner or hook sees the ticket.
	if t.Created == nil || t.Created.IsZero() {
		if _, project, ok := cfg.ProjectFor(t.Path); ok && project.ReviewEvidence {
			if err := t.SetField("created", now.UTC()); err != nil {
				return err
			}
		}
	}
	_ = t.SetField("started_at", now.Format(time.RFC3339Nano))
	return t.SetField("claimed_by", d.instanceName)
}

func (d *Daemon) initializeClaim(cfg *config.Config, stored *app.StoredTicket, repo app.MutationRepository) error {
	err := d.initializeExecution(cfg, stored.Ticket, time.Now())
	if !errors.Is(err, errWorkflowNoSpawn) && !errors.Is(err, errWorkflowControlOnly) {
		return err
	}
	// Save the ticket before runTicket treats control-only admission as a success.
	if saveErr := repo.Save(stored); saveErr != nil {
		return saveErr
	}
	return err
}

func (d *Daemon) reportUnstartedClaim(t *ticket.Ticket, path string, err error) {
	if errors.Is(err, errWorkflowNoSpawn) || errors.Is(err, errWorkflowControlOnly) {
		d.broadcastTicketUpdateLocking(t.ID)
	} else if !errors.Is(err, errExecutionChanged) {
		d.pauseTicket(t, path, err.Error())
	}
}

func effectiveClaimBranch(cfg *config.Config, t *ticket.Ticket) string {
	if cfg.BranchNamingFor(t.Path).Mode == config.BranchNamingModeSlug && t.Branch == "" {
		if branch, generated := generatedTicketBranch(cfg, t); generated {
			return branch
		}
	}
	return ticketBranch(cfg, t)
}

func (d *Daemon) claimExecution(ctx context.Context, cfg *config.Config, id string, log *slog.Logger) (context.Context, context.CancelFunc, *ticket.Ticket, string, string, error) {
	explicit := pickupExplicit(ctx)
	d.mu.Lock()
	ts, ok := d.claimablePickupLocked(id, log, explicit)
	if !ok {
		d.mu.Unlock()
		return nil, nil, nil, "", "", errExecutionChanged
	}
	before := ts.ticket.Clone()
	d.mu.Unlock()
	identity, err := pickupRepositoryIdentity(cfg, before)
	if err != nil {
		d.pauseTicket(before, ts.filePath, err.Error())
		return nil, nil, nil, "", "", err
	}
	taskCtx, cancel := context.WithCancel(ctx)
	var snapshot *ticket.Ticket
	var filePath, branchKey string
	var claim *executionClaim
	err = d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if ctx.Err() != nil || !d.pickupEligible(t) || t.ActionRun != nil {
			return errExecutionChanged
		}
		if t.Path != before.Path || t.Branch != before.Branch || t.AnnotationReturnStatus != before.AnnotationReturnStatus {
			return errExecutionChanged
		}
		if _, running := d.running[id]; running || d.launchBlocksPickup(id) {
			return errExecutionChanged
		}
		if _, reviewing := d.plannotator[id]; reviewing {
			d.deferPlannotatorPickupLocked(id, explicit)
			return errExecutionChanged
		}
		// A restart can replace the execution after this worker read its config
		// or ticket snapshot. Claim only against current state.
		if !dispatchPoolMatches(ctx, t) || cfg != d.config() || graphExecutionChanged(before, t) || launchInputsDigest(before) != launchInputsDigest(t) {
			d.setTicketState(id, t.Clone(), st.FilePath)
			d.enqueueLocked(t, explicit)
			return errExecutionChanged
		}
		if !pickupDependenciesResolved(cfg, repo, t.Deps) {
			return errExecutionChanged
		}
		if claimNeedsFileGuard(cfg, t) {
			st.GuardFile = true
		}
		if err := d.initializeClaim(cfg, st, repo); err != nil {
			return err
		}
		if identity != "" {
			branchKey = identity + "\x00" + t.Branch
			if holder, exists := d.branchHolderLocked(branchKey); exists && holder != id {
				return fmt.Errorf("branch %s in use by ticket %s", t.Branch, holder)
			}
		}
		if err := d.recordUnlaunchedClaimLocked(t); err != nil {
			return fmt.Errorf("persist ticket non-start evidence: %w", err)
		}
		claim = &executionClaim{
			expected:     executionOf(t),
			cardProgress: workflowCardPosition(cfg.Pipelines[t.Pipeline].Graph, t.Stage, t.GraphState),
		}
		d.running[id] = cancel
		d.executions[id] = claim
		if branchKey != "" {
			d.runningBranches[branchKey] = id
		}
		if err := repo.Save(st); err != nil {
			delete(d.running, id)
			delete(d.executions, id)
			if branchKey != "" {
				delete(d.runningBranches, branchKey)
			}
			return err
		}
		// A plugin can queue the ticket while pickup resolves the repository.
		// Use the chain committed with the claim, not the earlier snapshot.
		claim.triggerChain = d.tickets[id].triggerChain
		snapshot = t.Clone()
		claim.snapshot = snapshot
		filePath = st.FilePath
		return nil
	})
	if err != nil {
		cancel()
		d.reportUnstartedClaim(before, ts.filePath, err)
		return nil, nil, nil, "", "", err
	}
	taskCtx = context.WithValue(taskCtx, executionContextKey{}, claim)
	d.broadcastTicketUpdateLocking(id)
	return taskCtx, cancel, snapshot, filePath, branchKey, nil
}

func claimNeedsFileGuard(cfg *config.Config, t *ticket.Ticket) bool {
	graph := cfg.Pipelines[t.Pipeline].Graph
	return t.GraphState != nil && t.GraphState.Continuation || graph != nil && len(graph.TicketFields) != 0
}

func pickupRepositoryIdentity(cfg *config.Config, before *ticket.Ticket) (string, error) {
	if err := validateWorkflowLaunchInputs(cfg, before); err != nil {
		return "", err
	}
	if before.AnnotationReturnStatus != "" && !before.HasCheckoutInput() {
		return "", nil
	}
	identity, err := worktree.CommonDir(expandTilde(before.Path))
	if err != nil {
		return "", fmt.Errorf("resolve repository identity: %w", err)
	}
	return identity, nil
}

func graphExecutionChanged(before, current *ticket.Ticket) bool {
	a, b := before.GraphState, current.GraphState
	return (a == nil) != (b == nil) || a != nil && (a.ExecutionID != b.ExecutionID || a.Revision != b.Revision)
}

func pickupDependenciesResolved(cfg *config.Config, repo app.MutationRepository, deps []string) bool {
	for _, dep := range deps {
		if dep == "" {
			continue
		}
		other, err := repo.Get(dep)
		if errors.Is(err, app.ErrNotFound) && secondaryDependencyResolved(cfg, dep) {
			continue
		}
		if err != nil || !ticket.IsDependencyResolved(other.Ticket.Status) {
			return false
		}
	}
	return true
}

func refuseActionRun(t *ticket.Ticket, verb string) error {
	if err := ticket.RefuseActionRun(t, verb); err != nil {
		return fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	}
	return nil
}
