package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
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
	if err := pipeline.ValidateArtifactEvidence(t, graph); err != nil {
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
	return validateWorkflowReentry(cfg, t, false)
}

func validateWorkflowReentry(cfg *config.Config, t *ticket.Ticket, rearmWait bool) error {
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
		if pipeline.RequiresWorkProducer(graph, graph.Entry) {
			return fmt.Errorf("%w: graph entry %q requires a preceding work producer", ErrInvalidState, graph.Entry)
		}
		return nil
	}
	return validateSavedReentry(graph, t, rearmWait)
}

func validateSavedReentry(graph *config.WorkflowGraph, t *ticket.Ticket, rearmWait bool) error {
	state := t.GraphState
	if err := config.ValidateWorkflowFields(graph, state); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidState, err)
	}
	if state.PendingDeployment != nil {
		return fmt.Errorf("%w: deployment wait registration requires Retry with the daemon running", ErrInvalidState)
	}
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
		if !rearmWait && (state.Wait.Disarmed || state.Wait.Phase != "ready" || !state.Continuation) {
			return fmt.Errorf("%w: workflow wait owns the next transition; use retry to re-arm a paused wait", ErrInvalidState)
		}
	}
	node, ok := graph.Node(t.Stage)
	if !ok {
		return fmt.Errorf("%w: unknown graph cursor %q", ErrInvalidState, t.Stage)
	}
	// A saved first visit or operator override starts a fresh path. A later
	// artifact may legitimately have only named results from earlier waits.
	if node.Type == "artifact" && state.WorkResult == nil && freshGraphPath(state) && pipeline.RequiresWorkProducer(graph, node.ID) {
		return fmt.Errorf("%w: artifact %q requires a preceding work producer; use workflow-restart", ErrInvalidState, node.ID)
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
	if state.Wait != nil {
		if err := ValidateWorkflowWaitEvidence(graph, t, state); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidState, err)
		}
	} else if err := pipeline.ValidateArtifactEvidence(t, graph); err != nil {
		return fmt.Errorf("%w: %w; use workflow-restart", ErrInvalidState, err)
	} else if _, err := ValidateWorkflowBindings(graph, t, state, node); err != nil {
		return fmt.Errorf("%w: node %q: %w; use workflow-restart", ErrInvalidState, node.ID, err)
	}
	return nil
}

func freshGraphPath(state *ticket.GraphState) bool {
	if len(state.Transitions) == 0 {
		return true
	}
	return len(state.Overrides) != 0 && state.Overrides[len(state.Overrides)-1].Revision >= state.Transitions[len(state.Transitions)-1].Revision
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
	if state.PendingDeployment != nil {
		// No wait has been armed. Keep the revision of the completed run.
		if t.Status == ticket.StatusPaused {
			return true, fmt.Errorf("%w: deployment wait registration is already paused", ErrInvalidState)
		}
		return true, nil
	}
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
		state.FrozenBindings = nil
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

// ValidateWorkflowWaitEvidence checks the saved requirements without consulting a replacement plugin.
// The daemon checks the live checkout separately. During replay, state can be the journal's destination.
func ValidateWorkflowWaitEvidence(graph *config.WorkflowGraph, t *ticket.Ticket, state *ticket.GraphState) error {
	w := state.Wait
	if w == nil {
		return nil
	}
	if t == nil {
		return errors.New("workflow wait evidence requires the saved ticket")
	}
	if graph != nil {
		// During release replay validate the destination path, not the old cursor.
		atWait := *t
		atWait.Stage, atWait.GraphState = w.NodeID, state
		if err := pipeline.ValidateArtifactEvidence(&atWait, graph); err != nil {
			return fmt.Errorf("%w; use workflow-restart to arm the wait again", err)
		}
	}
	if !ticket.IsPluginWaitKind(w.Kind) {
		return nil
	}
	if graph == nil {
		return fmt.Errorf("plugin wait %q requires its workflow definition", w.Kind)
	}
	if err := validatePluginWaitInputs(graph, t, state, w); err != nil {
		return fmt.Errorf("%w; use workflow-restart to arm the wait again", err)
	}
	return nil
}

func validatePluginWaitInputs(graph *config.WorkflowGraph, t *ticket.Ticket, state *ticket.GraphState, w *ticket.WorkflowWait) error {
	node, ok := graph.Node(w.NodeID)
	if !ok || node.Type != "wait" || node.Mode != w.Kind || w.ExecutionID != state.ExecutionID || w.VisitID != state.VisitID {
		return fmt.Errorf("invalid plugin wait identity")
	}
	if _, err := ValidateWorkflowBindings(graph, t, state, node); err != nil {
		return err
	}
	repo, err := node.GitHubDeliveryRepo()
	if err != nil {
		return err
	}
	githubDelivery := w.DeliveryCommitRequired || repo != ""
	if githubDelivery {
		if w.RequiredCommit == "" {
			return fmt.Errorf("GitHub checks in delivery mode require a commit frozen at entry")
		}
		if w.Worktree == "" {
			return fmt.Errorf("GitHub checks in delivery mode require a worktree with branch %q checked out", w.Branch)
		}
	}
	inputs := w.Inputs
	if len(node.Inputs) != 0 && (inputs == nil || !slices.Equal(inputs.Bindings, node.Inputs)) {
		return fmt.Errorf("plugin wait %q requires inputs %v frozen at entry", w.Kind, node.Inputs)
	}
	if inputs == nil {
		// Older GitHub waits saved the commit on the wait and the producer only on the graph.
		if !githubDelivery || w.Repository == "" || state.Visit == 0 {
			return nil
		}
		inputs = &ticket.WorkflowInputs{Bindings: []string{"delivery.commit"}, Commit: w.RequiredCommit, Repository: w.Repository, Producer: state.LastResult}
	}
	return validateFrozenInputs(t, state, w, inputs, repo, len(node.Inputs) != 0)
}

// ValidateWorkflowBindings checks the saved selection against the producer's
// last exit. During journal replay, state can be ahead of t.GraphState.
func ValidateWorkflowBindings(graph *config.WorkflowGraph, t *ticket.Ticket, state *ticket.GraphState, node config.WorkflowNode) (map[string]json.RawMessage, error) {
	values, err := pipeline.ValidateFrozenBindings(state, node)
	if err != nil || len(values) == 0 {
		return nil, err
	}
	if graph == nil || t == nil {
		return nil, errors.New("workflow bindings require the saved ticket and workflow definition")
	}
	for _, name := range slices.Sorted(maps.Keys(node.Bindings)) {
		result := state.PluginResults[node.Bindings[name].Node]
		producer, ok := graph.Node(result.NodeID)
		if !ok || producer.Mode != result.Mode || !matchesPluginExit(t, state, producer, result) {
			return nil, fmt.Errorf("binding %q does not match the latest result from node %q", name, result.NodeID)
		}
	}
	return values, nil
}

func matchesPluginExit(t *ticket.Ticket, state *ticket.GraphState, node config.WorkflowNode, result ticket.PluginResult) bool {
	// An override starts a new path. Keep the old edges for display only.
	for _, edge := range slices.Backward(state.Transitions) {
		if n := len(state.Overrides); n != 0 && edge.Revision <= state.Overrides[n-1].Revision {
			return false
		}
		if edge.From != node.ID {
			continue
		}
		if edge.Port != result.Port {
			return false
		}
		if node.Type == "wait" {
			return result.WaitID != "" && edge.PluginResult != nil && *edge.PluginResult == result
		}
		return node.Type == "action" && matchesPluginInvocation(t, result)
	}
	return false
}

func matchesPluginInvocation(t *ticket.Ticket, result ticket.PluginResult) bool {
	for i, h := range slices.Backward(t.History) {
		if t.IsImportedHistory(i) {
			break
		}
		if h.Kind != "" || h.WorkflowExecutionID != result.ExecutionID || h.Stage != result.NodeID {
			continue
		}
		return result.InvocationID != "" && h.InvocationID == result.InvocationID && h.NodeVisitID == result.VisitID &&
			h.DefinitionFingerprint == result.DefinitionFingerprint && h.RunOutcome == ticket.RunOutcomeComplete &&
			h.ExitCode == 0 && h.PluginResult != nil && *h.PluginResult == result
	}
	return false
}

func validateFrozenInputs(t *ticket.Ticket, state *ticket.GraphState, w *ticket.WorkflowWait, inputs *ticket.WorkflowInputs, repo string, explicit bool) error {
	if err := pluginwire.CheckList("wait inputs", inputs.Bindings, pluginwire.ValidWorkflowInput); err != nil {
		return err
	}
	delivery := w.DeliveryCommitRequired || repo != "" || slices.Contains(inputs.Bindings, "delivery.commit")
	commit := delivery || slices.Contains(inputs.Bindings, "commit")
	if commit && (inputs.Commit == "" || inputs.Commit != w.RequiredCommit) {
		return fmt.Errorf("plugin wait %q requires a commit frozen at entry", w.Kind)
	}
	if (commit || slices.Contains(inputs.Bindings, "worktree")) && (w.Worktree == "" || inputs.Repository == "" || inputs.Repository != w.Repository) {
		return fmt.Errorf("plugin wait %q requires the worktree and repository frozen at entry", w.Kind)
	}
	previous := slices.Contains(inputs.Bindings, "previous.outputs")
	if !delivery && !previous {
		return nil
	}
	p := inputs.Producer
	if p == nil || !reflect.DeepEqual(p, state.LastResult) || (explicit && !reflect.DeepEqual(p, state.Producer)) {
		return fmt.Errorf("plugin wait %q has no matching producer", w.Kind)
	}
	outputs := waitProducerOutputs(t, state, p)
	if outputs == nil || (previous && !inputs.Outputs.Equal(outputs)) {
		return fmt.Errorf("plugin wait %q requires the preceding executable's accepted outputs", w.Kind)
	}
	if err := session.ValidateOutputs(outputs); err != nil {
		return fmt.Errorf("invalid producer outputs: %w", err)
	}
	if !delivery {
		return nil
	}
	return validateWaitDelivery(outputs, inputs, w.Branch, repo, explicit)
}

func validateWaitDelivery(outputs *runoutput.Outputs, inputs *ticket.WorkflowInputs, branch, repo string, explicit bool) error {
	pr := outputs.PullRequest
	if explicit && (pr.URL == "") != (inputs.DeliveryRepository == "") {
		return fmt.Errorf("delivery pull request repository changed since wait entry")
	}
	sha := outputs.Commit.SHA
	if pr != (runoutput.PullRequest{}) {
		matches := func(name string) bool {
			return name == "" || strings.HasPrefix(strings.ToLower(pr.URL), "https://"+strings.ToLower(name)+"/pull/")
		}
		if pr.HeadBranch != branch || !matches(repo) || !matches(inputs.DeliveryRepository) {
			return fmt.Errorf("delivery pull request does not match the wait repository or branch")
		}
		sha = pr.HeadSHA
	}
	if !strings.EqualFold(sha, inputs.Commit) {
		return fmt.Errorf("delivery.commit does not match the preceding executable's report")
	}
	return nil
}

func waitProducerOutputs(t *ticket.Ticket, state *ticket.GraphState, p *ticket.GraphResult) *runoutput.Outputs {
	if p.Outcome != "complete" || p.ExitCode == nil || *p.ExitCode != 0 || p.NodeID == "" || p.VisitID == "" || p.InvocationID == "" {
		return nil
	}
	// Only the work result authenticated against the recorded artifact path
	// and accepted history can cross visits. Never select by history position.
	if p.VisitID != state.VisitID && !reflect.DeepEqual(p, state.WorkResult) {
		return nil
	}
	for i := len(t.History) - 1; i >= 0 && !t.IsImportedHistory(i); i-- {
		h := &t.History[i]
		if h.Kind != "" || h.WorkflowExecutionID != state.ExecutionID || h.DefinitionFingerprint != state.DefinitionFingerprint ||
			h.Stage != p.NodeID || h.NodeVisitID != p.VisitID || h.InvocationID != p.InvocationID {
			continue
		}
		if h.RunOutcome != ticket.RunOutcomeComplete || h.ExitCode != 0 {
			return nil
		}
		return h.Outputs
	}
	return nil
}

func retryWorkflowWait(cfg *config.Config, t *ticket.Ticket) error {
	if err := validateWorkflowReentry(cfg, t, true); err != nil {
		return err
	}
	w := t.GraphState.Wait
	if w.Phase != "pending" && w.Phase != "ready" {
		return fmt.Errorf("%w: workflow wait %q has unresolved state (phase %q); with the daemon running, use Retry in the dashboard or \"kontora retry %s\"", ErrInvalidState, w.ID, w.Phase, t.ID)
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
