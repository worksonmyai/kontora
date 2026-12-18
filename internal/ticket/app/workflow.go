package app

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/ticket"
)

var ErrUnknownPipeline = errors.New("unknown pipeline")

// WorkflowAssignmentMismatch reports a known format or cursor mismatch in a
// saved ticket. With no graph state, an empty or matching entry is ambiguous
// on a cold start, not evidence that the definition used to be a legacy list.
// This is a diagnostic, not a check that a run is currently ready to start.
func WorkflowAssignmentMismatch(cfg *config.Config, t *ticket.Ticket) string {
	return workflowAssignmentMismatch(cfg, t, t.Pipeline)
}

func workflowAssignmentMismatch(cfg *config.Config, t *ticket.Ticket, name string) string {
	definition, defined := cfg.Pipelines[name]
	if graph := definition.Graph; graph != nil {
		if t.IsAgentEpic() || t.AnnotationReturnStatus != "" {
			return "graph workflows do not support epic supervisors or annotation runs"
		}
		if t.GraphState == nil {
			if t.Stage != "" && t.Stage != graph.Entry {
				return fmt.Sprintf("saved stage %q does not match graph entry %q", t.Stage, graph.Entry)
			}
		} else if _, ok := graph.Node(t.Stage); !ok {
			return fmt.Sprintf("saved graph cursor %q does not exist in the definition", t.Stage)
		}
		return ""
	}
	if t.GraphState != nil {
		if name != "" && !defined {
			return "saved graph execution has no defined pipeline"
		}
		return "saved graph execution cannot run as a legacy list or standalone run"
	}
	if name == "" {
		return "" // Standalone runs have no pipeline cursor to diagnose.
	}
	if !defined || len(definition.Legacy) == 0 {
		return "pipeline is not defined"
	}
	if t.Stage != "" && t.AnnotationReturnStatus == "" && stageIndex(definition.Legacy, t.Stage) < 0 && !builtinReworkCursor(cfg, t.Stage) {
		return fmt.Sprintf("saved stage %q does not exist in the legacy list", t.Stage)
	}
	return ""
}

func builtinReworkCursor(cfg *config.Config, stage string) bool {
	return cfg.ReworkIsBuiltin && stage == config.ReworkStageName
}

// ValidatePipelineEdit checks a name-only reassignment without resetting the
// ticket. Call it with fresh state, before changing the pipeline or any other
// fields. Initialization is the supported way to assign a fresh cursor.
func ValidatePipelineEdit(cfg *config.Config, t *ticket.Ticket, target string) error {
	if target == t.Pipeline {
		return nil
	}
	if t.Kind == ticket.KindEpic && target != "" {
		return fmt.Errorf("%w: epics have no pipeline", ErrInvalidState)
	}
	definition, defined := cfg.Pipelines[target]
	if target != "" && !defined {
		return fmt.Errorf("%w %q", ErrUnknownPipeline, target)
	}
	if reason := pipelineEditMismatch(cfg, t, target, definition); reason != "" {
		guidance := "keep the existing execution on a compatible definition"
		if t.NeverRan() && (!t.Kontora || t.Status == ticket.StatusOpen) {
			guidance = "use the dashboard initialization form to assign a fresh stage, or create a new draft"
			if !t.Kontora && t.ScheduledAt == "" && workflowAssignmentMismatch(cfg, t, target) == "" {
				guidance = "use kontora init --pipeline or the dashboard initialization form to initialize the draft"
			}
		}
		return fmt.Errorf("%w: cannot change pipeline from %q to %q: %s; %s. See the workflow migration guide: kontora skills show pipelines 'Migrate a pipeline safely'", ErrInvalidState, t.Pipeline, target, reason, guidance)
	}
	return nil
}

func pipelineEditMismatch(cfg *config.Config, t *ticket.Ticket, target string, definition config.PipelineDefinition) string {
	if reason := workflowAssignmentMismatch(cfg, t, target); reason != "" {
		return reason
	}
	if t.InvocationID != "" || t.HasWorkflowWaitAuthority() || t.AnnotationReturnStatus != "" {
		return "an invocation, workflow wait, or annotation still owns this execution"
	}
	if target == "" && t.Stage != "" && !builtinReworkCursor(cfg, t.Stage) {
		return fmt.Sprintf("saved stage %q cannot be carried into a standalone run", t.Stage)
	}
	graph := definition.Graph
	if graph == nil {
		return ""
	}
	if t.GraphState == nil {
		// An ordinary edit does not initialize graph state or re-arm a
		// schedule. In particular a same-spelled legacy stage is not a new
		// graph entry merely because the operator selected a different name.
		if t.ScheduledAt != "" {
			return "a saved schedule without graph state cannot be carried into a graph by a pipeline-only edit"
		}
		if t.Stage != "" {
			return fmt.Sprintf("saved stage %q without graph state cannot be carried into a graph by a pipeline-only edit", t.Stage)
		}
		if t.StartedAt != nil || t.ClaimedBy != "" || len(t.History) > 0 || t.ImportedHistoryCount > 0 {
			return "saved run evidence without graph state cannot be carried into a graph"
		}
		return ""
	}
	if source := cfg.Pipelines[t.Pipeline].Graph; source != nil {
		before, known := source.Node(t.Stage)
		after, _ := graph.Node(t.Stage)
		if known && before.Type != after.Type {
			return fmt.Sprintf("saved graph cursor %q changes node type from %q to %q", t.Stage, before.Type, after.Type)
		}
		if known && before.CommandCondition() != after.CommandCondition() {
			// Retry can resume a command condition, but not a declarative one.
			return fmt.Sprintf("saved graph cursor %q changes between a command and a declarative condition", t.Stage)
		}
	}
	if err := pipeline.ValidateSavedGraphAssignment(graph, t.Stage, t.GraphState); err != nil {
		return err.Error()
	}
	return ""
}

// ValidateWorkflowIdentity prevents saved graph evidence from being interpreted
// as a legacy pipeline or standalone run. It also applies to execution edits.
func ValidateWorkflowIdentity(cfg *config.Config, t *ticket.Ticket) error {
	definition := cfg.Pipelines[t.Pipeline]
	if !definition.IsGraph() {
		if t.GraphState != nil {
			return fmt.Errorf("%w: graph execution cannot run as a legacy pipeline or standalone ticket; use workflow-restart with a graph pipeline", ErrInvalidState)
		}
		return nil
	}
	if t.IsAgentEpic() || t.AnnotationReturnStatus != "" {
		return fmt.Errorf("%w: graph workflows do not support epic supervisors or annotation runs", ErrInvalidState)
	}
	return nil
}

// ValidateWorkflowReentry checks the shared, disk-visible admission rules.
// The daemon must also check the effective definition, invocation journal and
// termination evidence before starting work. This function never resets state.
func ValidateWorkflowReentry(cfg *config.Config, t *ticket.Ticket) error {
	if err := ValidateWorkflowIdentity(cfg, t); err != nil {
		return err
	}
	definition := cfg.Pipelines[t.Pipeline]
	if !definition.IsGraph() {
		return nil
	}
	if t.InvocationID != "" {
		return fmt.Errorf("%w: workflow invocation %q is unresolved; with the daemon running, use Run or Retry in the dashboard, or \"kontora retry %s\"", ErrInvalidState, t.InvocationID, t.ID)
	}
	graph := definition.Graph
	if t.GraphState == nil {
		if t.Stage != "" && t.Stage != graph.Entry {
			return fmt.Errorf("%w: a new graph workflow must start at entry %q; saved stage is %q; use workflow-restart", ErrInvalidState, graph.Entry, t.Stage)
		}
		return nil
	}
	state := t.GraphState
	if (state.Version != 1 && state.Version != 2) || state.ExecutionID == "" || state.DefinitionFingerprint == "" {
		return fmt.Errorf("%w: invalid graph execution identity", ErrInvalidState)
	}
	if state.Revision == math.MaxUint64 {
		return fmt.Errorf("%w: graph revision overflow", ErrInvalidState)
	}
	if state.Wait != nil {
		if err := validateWorkflowWait(t); err != nil {
			return err
		}
		if state.Wait.Disarmed || state.Wait.Phase != "ready" || !state.Continuation {
			return fmt.Errorf("%w: workflow wait owns the next transition; use retry to re-arm a paused wait", ErrInvalidState)
		}
	}
	node, ok := graph.Node(t.Stage)
	if !ok {
		return fmt.Errorf("%w: unknown graph cursor %q", ErrInvalidState, t.Stage)
	}
	if node.Type == "end" {
		return fmt.Errorf("%w: workflow is at an end node; use set-stage to select an executable node and keep the current execution, or use workflow-restart to start at entry with a fresh execution", ErrInvalidState)
	}
	for id, count := range state.LoopCounts {
		loop, ok := graph.Node(id)
		if !ok || loop.Type != "loop" || count < 0 || count > loop.Max {
			return fmt.Errorf("%w: invalid graph loop count for %q", ErrInvalidState, id)
		}
	}
	return nil
}

func retryWorkflow(cfg *config.Config, t *ticket.Ticket) error {
	if t.GraphState != nil && t.GraphState.Wait != nil {
		return retryWorkflowWait(cfg, t)
	}
	if err := ValidateWorkflowReentry(cfg, t); err != nil {
		return err
	}
	definition := cfg.Pipelines[t.Pipeline]
	if !definition.IsGraph() {
		return nil
	}
	cursor := t.Stage
	if cursor == "" && t.GraphState == nil {
		cursor = definition.Graph.Entry
	}
	node, ok := definition.Graph.Node(cursor)
	if !ok || (!node.Executable() && !node.CommandCondition()) {
		return fmt.Errorf("%w: retry requires an executable graph node or command condition; use workflow-restart", ErrInvalidState)
	}
	if t.GraphState == nil {
		return nil
	}
	state := t.GraphState.Clone()
	if !node.CommandCondition() {
		state.LastResult = nil
	}
	state.Revision++
	return t.SetField("graph_state", state)
}

// PauseWorkflowWait disarms authority without changing its deadline or identity.
// The caller must save the ticket before stopping any live probe.
func PauseWorkflowWait(t *ticket.Ticket) (bool, error) {
	if !t.HasWorkflowWaitAuthority() {
		return false, nil
	}
	state := t.GraphState.Clone()
	if state.Revision == math.MaxUint64 {
		return true, fmt.Errorf("%w: graph revision overflow", ErrInvalidState)
	}
	if state.Wait != nil {
		state.Wait.Disarmed = true
	}
	state.Revision++
	return true, t.SetField("graph_state", state)
}

func cancelWorkflowWait(t *ticket.Ticket) error {
	if !t.HasWorkflowWaitAuthority() {
		return nil
	}
	state := t.GraphState.Clone()
	if state.Revision == math.MaxUint64 {
		return fmt.Errorf("%w: graph revision overflow", ErrInvalidState)
	}
	if state.Wait != nil {
		state.WaitHistory = append(state.WaitHistory, *state.Wait.Clone())
	}
	state.Wait = nil
	state.Continuation = false
	state.Wake = nil
	state.Revision++
	return t.SetField("graph_state", state)
}

func validateWorkflowWait(t *ticket.Ticket) error {
	state := t.GraphState
	w := state.Wait
	validKind := w.Kind == "timer" || w.Kind == "check" || w.Kind == "human" || w.Kind == "deployment" || ticket.IsPluginWaitKind(w.Kind)
	needsVisit := w.Kind == "timer" || w.Kind == "check"
	if state.Version != 2 || w.ID == "" || w.ExecutionID != state.ExecutionID ||
		w.NodeID != t.Stage || w.VisitID != state.VisitID || (needsVisit && w.VisitID == "") || !validKind {
		return fmt.Errorf("%w: invalid workflow wait identity", ErrInvalidState)
	}
	return nil
}

// ValidateDeliveryWaitEvidence checks what the host must have frozen at entry,
// regardless of the GitHub plugin's descriptor. Callers still check live workspace identity.
func ValidateDeliveryWaitEvidence(graph *config.WorkflowGraph, w *ticket.WorkflowWait) error {
	if w.Kind != "github/checks" {
		return nil
	}
	if !w.DeliveryCommitRequired {
		// Older saved waits only recorded the source in the workflow definition.
		if graph == nil {
			return nil
		}
		node, _ := graph.Node(w.NodeID)
		repo, err := node.GitHubDeliveryRepo()
		if err != nil || repo == "" {
			return err
		}
	}
	if w.RequiredCommit == "" {
		return fmt.Errorf("GitHub checks in delivery mode require a commit frozen at entry; use workflow-restart to arm the wait again")
	}
	if w.Worktree == "" {
		return fmt.Errorf("GitHub checks in delivery mode require a worktree with branch %q checked out; use workflow-restart to arm the wait again", w.Branch)
	}
	return nil
}

func retryWorkflowWait(cfg *config.Config, t *ticket.Ticket) error {
	if err := validateWorkflowWait(t); err != nil {
		return err
	}
	w := t.GraphState.Wait
	if w.Phase != "pending" && w.Phase != "ready" {
		return fmt.Errorf("%w: workflow wait %q has unresolved state (phase %q); with the daemon running, use Retry in the dashboard or \"kontora retry %s\"", ErrInvalidState, w.ID, w.Phase, t.ID)
	}
	// Validate the execution independently of the wait's admission barrier.
	identity := t.Clone()
	identity.GraphState.Wait = nil
	identity.GraphState.Continuation = false
	if err := ValidateWorkflowReentry(cfg, identity); err != nil {
		return err
	}
	if err := ValidateDeliveryWaitEvidence(cfg.Pipelines[t.Pipeline].Graph, w); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidState, err)
	}
	// Pickup may pause after a wait fires but before it binds an invocation.
	// Retry can requeue that continuation, not a pending scheduler-owned wait.
	readyToRetry := t.Status == ticket.StatusPaused && w.Phase == "ready" && t.GraphState.Continuation
	if !w.Disarmed && !readyToRetry {
		return fmt.Errorf("%w: workflow wait is already armed", ErrInvalidState)
	}
	if w.PluginRetryBlockedByDeadline(time.Now()) {
		return fmt.Errorf("%w: after the plugin wait deadline, retry requires the last recorded probe to have returned without error; workflow-restart starts at entry", ErrInvalidState)
	}
	state := t.GraphState.Clone()
	state.Wait.Disarmed = false
	state.Revision++
	return t.SetField("graph_state", state)
}

func initStage(cfg *config.Config, t *ticket.Ticket, req InitRequest, reinit bool, previousPipeline, previousStage string) error {
	if t.Pipeline == "" {
		return nil
	}
	definition := cfg.Pipelines[t.Pipeline]
	stage := req.Stage
	if definition.IsGraph() {
		if t.GraphState != nil {
			if t.Pipeline != previousPipeline {
				return fmt.Errorf("%w: cannot change pipeline from %q to %q through init with a saved graph execution", ErrInvalidState, previousPipeline, t.Pipeline)
			}
			if reinit {
				if stage != "" && stage != previousStage {
					return fmt.Errorf("%w: cannot change saved graph cursor from %q to %q through init; use set-stage or workflow-restart", ErrInvalidState, previousStage, stage)
				}
				return nil
			}
		}
		if stage == "" {
			stage = definition.Graph.Entry
		}
		if stage != definition.Graph.Entry || (t.GraphState != nil && t.Stage != stage) {
			return fmt.Errorf("%w: graph initialization must start at entry %q; use workflow-restart for an existing execution", ErrInvalidState, definition.Graph.Entry)
		}
	} else if stage == "" {
		if len(definition.Legacy) == 0 {
			return fmt.Errorf("%w: pipeline %q has no stages", ErrInvalidState, t.Pipeline)
		}
		stage = definition.Legacy[0].Stage
		if reinit && previousStage != "" && t.Pipeline == previousPipeline {
			stage = previousStage
		}
	}
	return t.SetField("stage", stage)
}
