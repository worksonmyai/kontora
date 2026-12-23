package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/artifact"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/hook"
	"github.com/worksonmyai/kontora/internal/metrics"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/prompt"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
)

var (
	errWorkflowNoSpawn     = errors.New("workflow admission did not select an executable node")
	errWorkflowControlOnly = errors.New("workflow admission reached a wait or end node")
	errWorkflowLaunchScope = errors.New("authorize workflow agent launch")
)

type workflowExecutionKey struct{}

func workflowExecutionFrom(ctx context.Context) *executionRecord {
	rec, _ := ctx.Value(workflowExecutionKey{}).(*executionRecord)
	return rec
}

func workflowFingerprint(cfg *config.Config, t *ticket.Ticket, graph *config.WorkflowGraph) (string, error) {
	// An empty ticket resolves the selected contracts without incorporating
	// any live values or unrelated declarations into the definition.
	contracts, err := config.CaptureWorkflowFields(graph, &ticket.Ticket{})
	if err != nil {
		return "", err
	}
	normalized := *graph
	normalized.SummaryPrompt = ""
	normalized.Nodes = slices.Clone(graph.Nodes)
	normalized.Edges = slices.Clone(graph.Edges)
	slices.SortFunc(normalized.Nodes, func(a, b config.WorkflowNode) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(normalized.Edges, func(a, b config.WorkflowEdge) int {
		return strings.Compare(a.From.Node+"\x00"+a.From.Port+"\x00"+a.To, b.From.Node+"\x00"+b.From.Port+"\x00"+b.To)
	})
	stages := make(map[string]config.Stage)
	agents := make(map[string]config.Agent)
	var catalog string
	for i := range normalized.Nodes {
		node := &normalized.Nodes[i]
		node.FinalOutcome = false
		if node.Type == "artifact" {
			catalog = artifact.Version
			node.Title = node.ArtifactTitle()
			node.Format = node.ArtifactFormat()
			name, err := node.ArtifactAgent(cfg, t.Path, t.Agent)
			if err != nil {
				return "", err
			}
			node.Agent = name
			node.Runtime = cmp.Or(node.Runtime, "auto")
			node.Style = cmp.Or(node.Style, "native")
		}
		node.Verdicts = slices.Clone(node.Verdicts)
		slices.Sort(node.Verdicts)
		node.Inputs = slices.Clone(node.Inputs)
		slices.Sort(node.Inputs)
		if node.When != nil && len(node.When.In) > 1 {
			when := *node.When
			when.In = slices.Clone(when.In)
			slices.SortFunc(when.In, func(a, b any) int {
				if alias, ok := strings.CutPrefix(when.Field, "ticket_fields."); ok {
					return pluginwire.CompareTicketFieldValues(graph.FieldSchemas[alias].Field, a, b)
				}
				if when.Field == "exit_code" {
					return cmp.Compare(a.(int), b.(int))
				}
				return strings.Compare(a.(string), b.(string))
			})
			node.When = &when
		}
	}
	type boundMode struct {
		Identity          string
		Produces, Accepts map[string]pluginwire.Contract
	}
	bound := make(map[string]boundMode)
	actionPlugins := make(map[string]config.Plugin)
	for _, node := range normalized.Nodes {
		if len(node.Bindings) != 0 {
			bound[node.ID] = boundMode{}
			for _, binding := range node.Bindings {
				bound[binding.Node] = boundMode{}
			}
		}
		if node.Type == "action" {
			name, _, _ := strings.CutLast(node.Mode, "/")
			actionPlugins[name] = cfg.Plugins[name]
		}
		if !node.RunsAgent() {
			continue
		}
		if node.Type == "agent" {
			stages[node.Stage] = cfg.Stages[node.Stage]
		}
		name := node.Agent
		if node.Type == "agent" && t.Agent != "" {
			name = t.Agent
		}
		agent, ok := cfg.Agents[name]
		if !ok {
			return "", fmt.Errorf("unknown workflow agent %q", name)
		}
		if err := cfg.ValidateStageTools(stages[node.Stage], agent); err != nil {
			return "", fmt.Errorf("workflow node %q, agent %q: %w", node.ID, name, err)
		}
		agents[name] = agent
	}
	// Pin only participants. An unrelated wait can still pick up new code.
	for _, node := range normalized.Nodes {
		if _, ok := bound[node.ID]; ok {
			if node.PackageIdentity == "" {
				return "", fmt.Errorf("workflow node %q has no package identity for bindings", node.ID)
			}
			bound[node.ID] = boundMode{node.PackageIdentity, node.Produces, node.Accepts}
		}
	}
	hooks := make(map[string][]config.Hook)
	for _, event := range []string{config.HookWorktreeCreated, config.HookStageStart, config.HookStageEnd} {
		hooks[event] = cfg.HooksFor(t.Path, event)
	}
	data, err := json.Marshal(struct {
		Graph           config.WorkflowGraph
		Stages          map[string]config.Stage
		Agents          map[string]config.Agent
		Override        string
		Hooks           map[string][]config.Hook
		SystemPrompt    string
		ResumePrompt    string
		Environment     map[string]string
		ActionPlugins   map[string]config.Plugin        `json:",omitempty"`
		BoundModes      map[string]boundMode            `json:",omitempty"`
		FieldContracts  map[string]ticket.WorkflowField `json:",omitempty"`
		ArtifactCatalog string                          `json:",omitempty"`
	}{normalized, stages, agents, t.Agent, hooks, cfg.SystemPrompt, cfg.ResumePrompt, cfg.Environment, actionPlugins, bound, contracts, catalog})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func (d *Daemon) initializeWorkflow(cfg *config.Config, t *ticket.Ticket, graph *config.WorkflowGraph) error {
	pause := func(reason string) error {
		_ = t.SetField("status", string(ticket.StatusPaused))
		_ = t.SetField("last_error", reason)
		return errWorkflowNoSpawn
	}
	fingerprint, err := workflowPickupFingerprint(cfg, t, graph)
	if err != nil {
		return pause(err.Error())
	}
	if rec, loadErr := loadExecution(cfg, t.ID); !errors.Is(loadErr, os.ErrNotExist) {
		if loadErr != nil {
			return pause("cannot read the previous workflow invocation: " + loadErr.Error())
		}
		if rec.GraphBefore != nil {
			return pause("previous workflow invocation has not been resolved; use Retry")
		}
	}
	if workflowConditionJournalExists(cfg, t.ID) {
		return pause("resolve the workflow condition journal before another evaluation can start")
	}
	state, stage, err := workflowPickupCursor(t, graph, fingerprint, newSessionID)
	if err != nil {
		return pause(err.Error())
	}
	if err := checkSavedActionCheckout(t); err != nil {
		return pause(err.Error())
	}
	if reservation := workflowReservation(t); reservation != nil {
		if err := d.validateWaitProgress(t, reservation); err != nil {
			return pause(err.Error())
		}
	}
	after, err := advanceWorkflowPickup(graph, stage, state)
	if err != nil {
		return pause(err.Error())
	}
	if err := adoptedDefinitionRejected(t, fingerprint, after); err != nil {
		return pause(err.Error())
	}
	selected := after.Next != nil
	prepareActionAdvance(cfg, t, &after, t.GraphState == nil)
	if err := d.installControlAdvance(t, after); err != nil {
		return err
	}
	if selected && t.Status == ticket.StatusPaused {
		return errWorkflowNoSpawn
	}
	if after.Next == nil && after.Condition == nil {
		if after.Rejected {
			return errWorkflowNoSpawn
		}
		return errWorkflowControlOnly
	}
	return nil
}

func workflowPickupFingerprint(cfg *config.Config, t *ticket.Ticket, graph *config.WorkflowGraph) (string, error) {
	if t.AnnotationReturnStatus != "" || t.IsAgentEpic() {
		return "", errors.New("graph workflows do not support annotation runs or epic supervisors")
	}
	return workflowFingerprint(cfg, t, graph)
}

func workflowPickupCursor(t *ticket.Ticket, graph *config.WorkflowGraph, fingerprint string, newID func() string) (*ticket.GraphState, string, error) {
	state, stage := t.GraphState, t.Stage
	if state == nil {
		if stage != "" && stage != graph.Entry {
			return nil, "", fmt.Errorf("a new graph workflow must start at its entry %q; saved stage is %q; use workflow-restart", graph.Entry, stage)
		}
		fields, err := config.CaptureWorkflowFields(graph, t)
		if err != nil {
			return nil, "", err
		}
		return &ticket.GraphState{Version: workflowStateVersion(graph), ExecutionID: newID(), DefinitionFingerprint: fingerprint, TicketFields: fields}, "", nil
	}
	// Never adopt a changed selection, or repair a missing snapshot from
	// the current ticket, even if the stored fingerprint still matches.
	if err := config.ValidateWorkflowFields(graph, state); err != nil {
		return nil, "", err
	}
	if t.InvocationID != "" {
		return nil, "", errors.New("previous workflow invocation has not been resolved")
	}
	if state.PendingDeployment != nil {
		return nil, "", errors.New("deployment wait registration is pending; restore the expected checkout and use Retry")
	}
	if state.DefinitionFingerprint != fingerprint {
		// Wait journals and releases are matched by fingerprint.
		if state.Wait != nil {
			return nil, "", errors.New("workflow definition changed while the workflow waits; restore the definition or use workflow-restart")
		}
		if state.WorkResult != nil {
			return nil, "", errors.New("workflow definition changed after saving artifact work evidence; restore the definition or use workflow-restart")
		}
		if state.Inputs != nil {
			return nil, "", errors.New("workflow definition changed after freezing action inputs; restore the definition or use workflow-restart")
		}
		if len(state.PluginResults) != 0 || len(state.FrozenBindings) != 0 {
			return nil, "", errors.New("workflow definition changed after accepting plugin results; restore the definition or use workflow-restart")
		}
		state = adoptWorkflowDefinition(state, graph, fingerprint)
	}
	if err := pipeline.ValidateArtifactEvidence(t, graph); err != nil {
		return nil, "", err
	}
	if err := validateSavedActionInputs(t, graph); err != nil {
		return nil, "", err
	}
	if node, ok := graph.Node(stage); ok && node.Type == "end" {
		return nil, "", errors.New("workflow is at an end node; use workflow-restart")
	}
	return state, stage, nil
}

// adoptWorkflowDefinition continues a saved execution under an edited
// definition. AdvanceGraph still rejects a cursor, loop count or result that
// the new graph cannot hold.
func adoptWorkflowDefinition(state *ticket.GraphState, graph *config.WorkflowGraph, fingerprint string) *ticket.GraphState {
	state = state.Clone()
	state.DefinitionFingerprint = fingerprint
	state.NodeTemplates = nil
	state.LoopLimits = nil
	if state.Version == 1 {
		state.Version = workflowStateVersion(graph)
	}
	return state
}

// adoptedDefinitionRejected keeps the saved state unchanged when the edited
// definition cannot continue it, so restoring the old definition still works.
func adoptedDefinitionRejected(t *ticket.Ticket, fingerprint string, after pipeline.GraphAdvance) error {
	if !after.Rejected || t.GraphState == nil || t.GraphState.DefinitionFingerprint == fingerprint {
		return nil
	}
	return fmt.Errorf("workflow definition changed and cannot continue at node %q: %s; restore the definition or use workflow-restart", t.Stage, after.Reason)
}

var errWorkflowWaitNotReady = errors.New("workflow wait must be released or re-armed before continuation")

// advanceWorkflowPickup interprets the cursor without committing transitions,
// registering waits or starting an invocation.
func advanceWorkflowPickup(graph *config.WorkflowGraph, stage string, state *ticket.GraphState) (pipeline.GraphAdvance, error) {
	state = state.Clone()
	ready := state.Wait
	if ready != nil {
		if ready.Phase != "ready" || ready.Disarmed || !state.Continuation {
			return pipeline.GraphAdvance{}, errWorkflowWaitNotReady
		}
		state.Wait = nil
	}
	populateWorkflowDisplay(state, graph)
	after := pipeline.AdvanceGraph(graph, stage, state, nil)
	if ready != nil {
		after.State.Wait = ready
	}
	return after, nil
}

// Call only for a new execution or after verifying its definition fingerprint.
func populateWorkflowDisplay(state *ticket.GraphState, graph *config.WorkflowGraph) {
	if state.NodeTemplates == nil {
		state.NodeTemplates = make(map[string]string)
		for _, node := range graph.Nodes {
			if node.Type == "agent" {
				state.NodeTemplates[node.ID] = node.Stage
			} else if node.Type == "artifact" && node.Template != "" {
				state.NodeTemplates[node.ID] = node.Template
			}
		}
	}
	if state.LoopLimits == nil {
		state.LoopLimits = make(map[string]int)
		for _, node := range graph.Nodes {
			if node.Type == "loop" {
				state.LoopLimits[node.ID] = node.Max
			}
		}
	}
}

func installGraphAdvance(t *ticket.Ticket, after pipeline.GraphAdvance) error {
	if err := t.SetField("graph_state", after.State); err != nil {
		return err
	}
	if err := t.SetField("stage", after.Stage); err != nil {
		return err
	}
	status := after.Status
	if after.Next != nil || after.Condition != nil {
		status = ticket.StatusTodo
	}
	if err := t.SetField("status", string(status)); err != nil {
		return err
	}
	return t.SetField("last_error", after.Reason)
}

func (d *Daemon) bindAgentExecution(t *ticket.Ticket, p spawnAgentParams, params *RunnerParams, epicID string) (*executionRecord, error) {
	configureTicketInteraction(params, p, epicID)
	rec := p.boundExecution
	if rec == nil {
		return d.bindExecution(t, p, params, epicID)
	}
	if rec.Invocation.AllowOutputs {
		// A workflow binds the invocation before the checkout exists.
		rec.Invocation.Worktree = p.wtPath
	}
	maps.Copy(params.Env, rec.Invocation.Env())
	params.RequireTermination = true
	params.TerminalReported = func() bool { return terminalReported(rec.Invocation.ResultPath) }
	params.LogFile = graphLogPath(p.cfg, t)
	rec.Phase, rec.RunnerTermination = "running", process.TerminationUnknown
	return rec, saveExecution(p.cfg, rec)
}

// runAgentLaunch reauthorizes each attempt before dispatch, after hooks and
// launch preparation. The journaled runner also checks at the payload gate.
func (d *Daemon) runAgentLaunch(ctx context.Context, t *ticket.Ticket, p spawnAgentParams, params RunnerParams, rec *executionRecord) (process.Result, error) {
	if rec != nil && rec.Invocation.ExitCodeCompletion {
		params.ObservePayloadExit = true
		withScope := func(release func() error) error {
			if err := d.withExitCodeLaunchScope(ctx, t, p.filePath, rec, release); err != nil {
				return fmt.Errorf("%w: %w", errWorkflowLaunchScope, err)
			}
			return nil
		}
		if err := withScope(func() error { return nil }); err != nil {
			return process.Result{ExitCode: -1, ExitedAt: time.Now(), Termination: process.TerminationNotStarted}, err
		}
		if d.journalRunner {
			params.withLaunchScope = withScope
		}
	}
	if !p.annotation {
		if len(p.stageCfg.PluginTools) != 0 {
			revoke, err := d.bindPluginTools(ctx, t, p, &params, rec)
			if err != nil {
				return process.Result{ExitCode: -1, ExitedAt: time.Now(), Termination: process.TerminationNotStarted}, fmt.Errorf("%w: %w", errWorkflowLaunchScope, err)
			}
			defer revoke()
		}
		d.bindStageStart(ctx, p.cfg, t, &params)
	}
	if rec != nil && rec.NodeKind == "artifact" {
		if err := prepareArtifactDir(rec.Invocation); err != nil {
			return process.Result{ExitCode: -1, ExitedAt: time.Now(), Termination: process.TerminationNotStarted}, fmt.Errorf("%w: artifact directory: %w", errWorkflowLaunchScope, err)
		}
	}
	result, err := d.runTicketLaunch(ctx, t, p.filePath, params, ticketLaunchBinding{annotation: p.annotation})
	if rec != nil && launchStopConfirmed(result.Termination) && !errors.Is(err, process.ErrTerminationUncertain) && !ordinaryReservationRetained(ctx) {
		cleanupArtifactDir(rec)
	}
	return result, err
}

func workflowLaunchScopeRefused(result process.Result, err error) bool {
	return errors.Is(err, errWorkflowLaunchScope) && launchStopConfirmed(result.Termination) && !errors.Is(err, process.ErrTerminationUncertain)
}

func workflowTerminationUncertain(p spawnAgentParams, result process.Result, err error) bool {
	if errors.Is(err, process.ErrTerminationUncertain) {
		return true
	}
	return p.graphState != nil && result.Termination == process.TerminationUnknown
}

func recordRunnerResult(rec *executionRecord, result *process.Result, err error) {
	if rec != nil {
		rec.RunnerTermination = result.Termination
		if rec.GraphBefore != nil {
			preserveWorkflowInterruption(result, err)
		}
	}
}

func classifyGraphLaunch(p spawnAgentParams, run *agentRun) {
	if p.graphState != nil && run.Result.Termination == process.TerminationNotStarted {
		run.Outcome, run.OutcomeReason, run.ForcePause = "failed", "workflow agent did not start", true
	}
}

func graphLogPath(cfg *config.Config, t *ticket.Ticket) string {
	return session.GraphLogPath(expandTilde(cfg.LogsDir), t.ID, t.Stage, t.GraphState.VisitID, t.InvocationID)
}

func (d *Daemon) runGraphTicket(root, task context.Context, cfg *config.Config, log *slog.Logger, t *ticket.Ticket, path string) {
	node, ok := cfg.Pipelines[t.Pipeline].Graph.Node(t.Stage)
	switch {
	case !ok || t.GraphState == nil:
		d.pauseExecution(task, t, path, "workflow admission selected an invalid node")
	case node.CommandCondition():
		d.runGraphCondition(root, task, cfg, log, t, path, node)
	case node.Executable():
		d.runGraphExecutable(root, task, cfg, log, t, path, node)
	default:
		d.pauseExecution(task, t, path, "workflow admission selected an invalid executable node")
	}
}

func (d *Daemon) runGraphExecutable(root, task context.Context, cfg *config.Config, log *slog.Logger, t *ticket.Ticket, path string, node config.WorkflowNode) {
	resolved, err := cfg.Pipelines[t.Pipeline].ResolveFor(cfg, t.Path, t.Stage, t.Agent)
	if err != nil {
		d.pauseExecution(task, t, path, err.Error())
		return
	}
	var action actionCall
	if node.Type == "action" {
		action, err = d.prepareAction(cfg, node.Mode)
		if err != nil {
			d.pauseExecution(task, t, path, err.Error())
			return
		}
	}
	p := spawnAgentParams{cfg: cfg, ctx: root, log: log, ticketID: t.ID, filePath: path,
		agentName: resolved.Agent, pipelineName: t.Pipeline, stageName: node.ID, run: stageRunIndex(t, node.ID),
		branch: t.Branch, graphState: t.GraphState.Clone(), isPipeline: true, finalOutcome: resolved.FinalOutcome}
	if node.RunsAgent() {
		p.agentCfg = cfg.Agents[resolved.Agent]
		if node.Type == "artifact" {
			p.stageCfg = config.Stage{Timeout: node.Timeout}
		} else {
			p.stageCfg = cfg.Stages[resolved.Template]
		}
	}
	epicID, err := d.supervision(t, false)
	if err != nil {
		d.pauseExecution(task, t, path, err.Error())
		return
	}
	p.supervisionID, p.supervisionResolved = epicID, true
	params := RunnerParams{Env: make(map[string]string)}
	rec, err := d.bindExecution(t, p, &params, epicID)
	if err != nil {
		d.pauseExecution(task, t, path, "persist workflow invocation: "+err.Error())
		return
	}
	p.boundExecution = rec
	task = context.WithValue(task, workflowExecutionKey{}, rec)
	run := agentRun{Execution: rec, Outcome: "failed", ForcePause: true,
		Result: process.Result{ExitCode: -1, StartedAt: time.Now(), Termination: process.TerminationNotStarted}}
	stageStartCompleted := false
	finishFailure := func(reason string) {
		run.OutcomeReason = reason
		run.Result.ExitedAt = time.Now()
		d.finishGraphTicket(root, task, cfg, log, t, path, p, node, run, stageStartCompleted)
	}
	repoPath, wtPath, prepared := d.prepareWorktreeForAgent(task, prepareWorktreeParams{
		cfg: cfg, log: log, t: t, filePath: path, ticketID: t.ID, stageName: node.ID,
		agentName: resolved.Agent, branch: t.Branch, isPipeline: true})
	if !prepared {
		// A failed preparation may already have applied an operator-visible pause.
		if ordinaryReservationRetained(task) {
			d.pauseUncertainWorkflow(task, cfg, t, path, rec, "")
			return
		}
		finishFailure("workflow preparation interrupted")
		return
	}
	p.repoPath, p.wtPath = repoPath, wtPath
	if err := d.freezeEntryActionInputs(task, t, path, wtPath, node, rec); err != nil {
		finishFailure("freeze action inputs: " + err.Error())
		return
	}
	rec.Worktree = wtPath
	if err := saveExecution(cfg, rec); err != nil {
		finishFailure("persist workflow worktree: " + err.Error())
		return
	}
	hc := hook.Context{Event: config.HookStageStart, TicketID: t.ID, TicketFile: path,
		Worktree: wtPath, RepoPath: repoPath, Branch: t.Branch, Stage: node.ID, Agent: resolved.Agent}
	if err := d.runHooks(task, cfg, log, hc); err != nil {
		if ordinaryReservationRetained(task) {
			d.pauseUncertainWorkflow(task, cfg, t, path, rec, "")
			return
		}
		finishFailure("workflow stage_start: " + err.Error())
		return
	}
	stageStartCompleted = true
	if !d.executionCurrent(task, t, path) {
		finishFailure("workflow interrupted before launch")
		return
	}
	switch node.Type {
	case "check":
		run = d.runCheckNode(task, cfg, t, node, rec, path, wtPath)
	case "action":
		trace := new(actionTrace)
		task = context.WithValue(task, actionTraceKey{}, trace)
		defer trace.finish(task)
		run = d.runActionNode(task, cfg, t, node, rec, path, repoPath, wtPath, action)
	default:
		binary, lookupErr := d.agentLookup(p.agentCfg.Binary)
		if lookupErr != nil {
			finishFailure("workflow agent unavailable: " + lookupErr.Error())
			return
		}
		p.rendered, err = d.renderGraphAgentPrompt(t, p, node)
		if err != nil {
			finishFailure("render workflow prompt: " + err.Error())
			return
		}
		attempt, bound := d.runGraphAgent(task, t, p, binary)
		if bound == nil {
			return
		}
		rec, p.boundExecution = bound, bound
		task = context.WithValue(task, workflowExecutionKey{}, rec)
		if !attempt.started && attempt.run.Result.StartedAt.IsZero() {
			attempt.run.Result = run.Result
			attempt.run.Result.ExitedAt = time.Now()
		}
		run = attempt.run
		if run.Execution == nil {
			run.Execution = rec
		}
		if attempt.pauseReason != "" {
			run.ForcePause, run.Outcome, run.OutcomeReason = true, "failed", attempt.pauseReason
		}
		if !attempt.ok && run.OutcomeReason == "" {
			run.ForcePause, run.Outcome, run.OutcomeReason = true, "failed", "workflow invocation did not complete"
		}
	}
	if ordinaryReservationRetained(task) {
		d.handleUncertainWorkflowStop(root, task, p, t, run)
		return
	}
	d.finishGraphTicket(root, task, cfg, log, t, path, p, node, run, stageStartCompleted)
}

func (d *Daemon) renderGraphAgentPrompt(t *ticket.Ticket, p spawnAgentParams, node config.WorkflowNode) (string, error) {
	tmpl := p.stageCfg.Prompt
	if node.Type == "artifact" {
		tmpl = "## Ticket (context only)\n{{ .Ticket.Description }}"
	}
	rendered, err := d.renderTicketPrompt(p.cfg, tmpl, t, p.filePath, p.wtPath)
	if err != nil {
		return "", err
	}
	if node.Type == "artifact" {
		return artifactRunPrompt(p.cfg, node, t, rendered), nil
	}
	rec := p.boundExecution
	if h := rec.GraphBefore.Handoff; node.Handoff == config.WorkflowHandoffPrevious && h != nil &&
		h.ExecutionID == rec.Invocation.WorkflowExecutionID && h.DestinationVisitID == rec.Invocation.NodeVisitID {
		rendered += prompt.PreviousHandoff(h)
	}
	return rendered + buildOperationalAppendix(t.ID, p.filePath, p.wtPath, true, checkpointKind(p.agentCfg)), nil
}

func (d *Daemon) runGraphAgent(ctx context.Context, t *ticket.Ticket, p spawnAgentParams, binary string) (agentAttempt, *executionRecord) {
	p.inputFingerprint = resumeInputFingerprint(t)
	// Each page starts from a new, empty workspace, even after a restart.
	if p.boundExecution.NodeKind == "artifact" {
		return d.runAgentOnce(ctx, t, p, binary, nil), p.boundExecution
	}
	previous := d.resumableRecord(p)
	attempt := d.runAgentOnce(ctx, t, p, binary, previous)
	if previous == nil || attempt.pauseReason != "" || !resumeCanStartFresh(ctx, attempt) {
		return attempt, p.boundExecution
	}
	p.log.Warn("resume failed during startup; retrying with a fresh conversation", "stage", p.stageName)
	d.removeResumeRecord(p.cfg, t.ID, p.stageName)
	replacement, err := d.bindExecution(t, p, &RunnerParams{}, p.supervisionID)
	if err != nil {
		if errors.Is(err, errEpicExitCodeCompletion) {
			attempt.pauseReason = err.Error()
			return attempt, p.boundExecution
		}
		if !errors.Is(err, errExecutionChanged) {
			d.retainFinalizationReservation(ctx, t)
			p.log.Error("persist replacement workflow invocation", "err", err)
		}
		return agentAttempt{}, nil
	}
	p.boundExecution = replacement
	ctx = context.WithValue(ctx, workflowExecutionKey{}, replacement)
	return d.runAgentOnce(ctx, t, p, binary, nil), replacement
}

func graphAgentPrompts(agent config.Agent, rendered, brief string, inv session.Invocation, reviewEvidence bool) (string, string, string) {
	rendered += graphResultInstructions(inv)
	if !inv.AllowOutputs || inv.ArtifactDir != "" {
		return rendered, brief, ""
	}
	outputs := graphOutputInstructions
	if reviewEvidence {
		outputs += graphReviewInstructions
	}
	switch {
	case agent.IsPi():
		// Pi treats each --append-system-prompt value as a possible file path.
		return rendered, brief, outputs
	case agent.IsClaude():
		return rendered, brief + outputs, ""
	default:
		return rendered + outputs, brief, ""
	}
}

const graphOutputInstructions = "\n\n## Delivery outputs\n" +
	"Use outputs in a complete result to report verified results of authorized work. Omit outputs if there is nothing to report.\n" +
	"Read outputs.commit (sha, subject) from Git. Read outputs.pull_request (url, base_branch, head_branch, head_sha) from GitHub.\n" +
	"Use nonempty lists for the following outputs. Omit unused lists and fields.\n" +
	"- outputs.ci: name, url, sha, status (queued, running, passed, failed, cancelled, skipped, or other)\n" +
	"- outputs.artifacts: name, exactly one of url or path, optional media_type and sha256\n" +
	"- outputs.documents: title, exactly one of url or path, optional kind\n" +
	"- outputs.issues: title, url\n" +
	"- outputs.pushes: repository (destination HTTPS URL), branch, sha\n" +
	"- outputs.previews: url, sha, optional environment and expires_at\n" +
	"- outputs.deployments: environment, sha, url, optional deployed_at\n" +
	"- outputs.releases: tag, sha, url, optional version\n" +
	"Report full Git SHAs for the revisions you verified. Use 64 hex digits for SHA-256.\n" +
	"Use RFC 3339 timestamps with uppercase T and either uppercase Z or a numeric offset. Do not use leap seconds.\n" +
	"Use absolute HTTPS URLs without credentials or query strings. Omit signed or secret-bearing links rather than editing them.\n" +
	"Use clean worktree-relative paths. Submitting the result copies each reported regular file of up to 100 MiB, so it stays available after the worktree is removed.\n" +
	"On resume or retry, check which delivery actions already succeeded. Reuse verified results without repeating those writes.\n" +
	"Reporting grants no permission to write. A report cannot publish anything or release a workflow wait.\n"

const graphReviewInstructions = "\n## Optional review evidence\n" +
	"On success, Kontora uses the first local outputs.documents entry with kind: review as the review report.\n" +
	"Without that marker, Kontora uses the only local .md or .markdown document. Multiple candidates disable this fallback.\n" +
	"The report includes all local PNGs in outputs.artifacts (.png or media_type: image/png). Anyone with board access can read these files. Keep secrets out.\n" +
	"Limits: 64 KiB of UTF-8 Markdown, four PNGs of up to 16,777,216 pixels each, 8 MiB total.\n" +
	"Do not create a review report unless the task calls for one.\n"

func graphResultInstructions(inv session.Invocation) string {
	text := "\n\n## Workflow result\n"
	if inv.ExitCodeCompletion {
		text += "If you publish no result, a normal runner exit with status 0 can complete this node. End normally only when the assigned work is done.\n"
		text += "Use kontora_result or kontora result to publish an explicit result, including when you are blocked.\n"
	} else {
		text += fmt.Sprintf("Publish an invocation-bound version %d result with kontora_result or kontora result before ending.\n", inv.Version)
	}
	if inv.AllowStageFailure {
		text += stageFailureInstructions + "Kontora follows the failed edge or pauses at this visit if there is no failed edge.\n"
	}
	text += "Use complete only when this node's assigned work is done. A blocked result requires next_step. Workflow participation grants no Git or publication permissions.\n"
	if inv.Version == session.WaitResultVersion {
		text += "Use kontora wait or kontora_wait to suspend until a timer or condition is ready. Include continuation instructions. Publication is not confirmation that suspension committed.\n"
	}
	if len(inv.Verdicts) != 0 {
		verdicts, _ := json.Marshal(inv.Verdicts)
		text += fmt.Sprintf("A complete result must include one declared verdict: %s. A request for changes is complete with the matching verdict.\n", verdicts)
	}
	return text
}

func (d *Daemon) pauseUncertainWorkflow(ctx context.Context, cfg *config.Config, t *ticket.Ticket, path string, rec *executionRecord, timeoutDetail string) {
	rec.Phase = "recovery_required"
	if err := saveExecution(cfg, rec); err != nil {
		d.ticketLog(t.ID).Error("persist uncertain workflow", "err", err)
	}
	d.pauseExecution(context.WithoutCancel(ctx), t, path, "cannot confirm the previous workflow run stopped"+timeoutDetail)
}

func (d *Daemon) pauseInterruptedWorkflow(ctx context.Context, cfg *config.Config, t *ticket.Ticket, path string, p spawnAgentParams, node config.WorkflowNode, run agentRun) {
	rec := run.Execution
	run.ForcePause, run.Outcome, run.OutcomeReason = true, "failed", "workflow interrupted"
	if ctx.Err() == nil && errors.Is(run.Result.Interruption, context.DeadlineExceeded) {
		timeout := node.Timeout.Duration
		if node.RunsAgent() {
			timeout = p.stageCfg.Timeout.Duration
		}
		run.OutcomeReason = fmt.Sprintf("node %s timed out after %s", node.ID, timeout) + workflowTimeoutQuestion(run)
	}
	// The operator may have already paused the ticket, but the stopped run still counts.
	interruption := run.Result.Interruption
	if interruption == nil {
		interruption = ctx.Err()
	}
	measured := run
	if errors.Is(interruption, context.Canceled) {
		measured.Outcome = metrics.OutcomeCancelled
	}
	d.recordValidatedRun(context.WithoutCancel(ctx), node.ID, p.agentName, p.pipelineName, measured)
	if node.Type == "action" {
		// An operator pause can already have made the execution patch ineligible.
		rec.PendingHistory = newRunHistory(t, run, p.agentName, p.stageName, p.run)
	}
	rec.Phase = "recovery_required"
	if err := saveExecution(cfg, rec); err != nil {
		d.retainFinalizationReservation(ctx, t)
		return
	}
	_, err := d.patchExecution(context.WithoutCancel(ctx), t, path, func(current *ticket.Ticket) error {
		appendRunHistory(current, run, p.agentName, p.stageName, p.run)
		_ = current.SetField("status", string(ticket.StatusPaused))
		return current.SetField("last_error", run.OutcomeReason)
	})
	if errors.Is(err, errExecutionChanged) {
		d.explainChangedWorkflowRun(t, path, rec)
	} else if err != nil {
		d.retainFinalizationReservation(ctx, t)
	}
	if trace := actionTraceFrom(ctx); trace != nil {
		trace.recordSave(rec, err)
	}
}

func (d *Daemon) explainChangedWorkflowRun(snapshot *ticket.Ticket, path string, rec *executionRecord) {
	var saved bool
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(snapshot.ID)
		if errors.Is(err, app.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		current := st.Ticket
		if st.FilePath != path || current.InvocationID != rec.Invocation.ID || current.HasOwnershipMetadata() ||
			d.claimedElsewhere(current) || !executionGraphMatches(current, rec) {
			return nil
		}
		if slices.Contains([]ticket.Status{
			ticket.StatusPaused, ticket.StatusDone, ticket.StatusCancelled, ticket.StatusArchived, ticket.StatusLegacyClosed,
		}, current.Status) {
			return nil
		}

		before, after := executionOf(snapshot), executionOf(current)
		fields := changedWorkflowExecutionFields(before, after)
		var reason string
		if err := config.ValidateWorkflowFields(d.config().Pipelines[current.Pipeline].Graph, current.GraphState); err != nil {
			reason = err.Error()
		} else if len(fields) != 0 {
			reason = fmt.Sprintf("%s changed while node %q ran, so the run stopped without a result; restore the previous value before Retry", strings.Join(fields, ", "), rec.Invocation.Stage)
		} else if before.status != after.status {
			reason = workflowMoveStopReason(current.Status, rec.Invocation.Stage)
		} else {
			return nil
		}
		if len(fields) != 0 || current.IsRunning() {
			if err := current.SetField("status", string(ticket.StatusPaused)); err != nil {
				return err
			}
		}
		if err := current.SetField("last_error", reason); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		saved = true
		return nil
	})
	if err != nil {
		d.ticketLog(snapshot.ID).Error("explain stopped workflow", "err", err)
	}
	if saved {
		d.broadcastTicketUpdateLocking(snapshot.ID)
	}
}

func workflowMoveStopReason(status ticket.Status, node string) string {
	action := "Retry"
	if status == ticket.StatusOpen {
		action = "Run"
	}
	return fmt.Sprintf("the ticket moved to %s while node %q ran, so the run stopped without a result; %s checks that it stopped and starts the node again", status, node, action)
}

func changedWorkflowExecutionFields(before, after executionIdentity) []string {
	var fields []string
	for _, field := range []struct {
		key     string
		changed bool
	}{
		{"pipeline", before.pipeline != after.pipeline},
		{"stage", before.stage != after.stage},
		{"path", before.path != after.path},
		{"branch", before.branch != after.branch},
		{"base_branch", before.base != after.base},
		{"claimed_by", before.owner != after.owner},
		{"parent", before.parent != after.parent},
		{"epic_execution", before.epic != after.epic},
		{"kind", before.kind != after.kind},
		{"running_status", before.runningStatus != after.runningStatus},
		{"annotation_return_status", before.annotation != after.annotation},
		{"attempt", before.attempt != after.attempt},
		{"created", before.created != after.created},
		{"started_at", before.started != after.started},
		{"kontora", before.kontora != after.kontora},
		{"inputs", before.inputs != after.inputs},
		{"workflow ticket fields", before.fields != after.fields},
	} {
		if field.changed {
			fields = append(fields, field.key)
		}
	}
	return fields
}

func (d *Daemon) finishGraphTicket(root, task context.Context, cfg *config.Config, log *slog.Logger, t *ticket.Ticket, path string, p spawnAgentParams, node config.WorkflowNode, run agentRun, stageStartCompleted bool) {
	rec := run.Execution
	if rec == nil {
		return
	}
	rec.RunnerTermination = run.Result.Termination
	if d.preserveWorkflowOnShutdown(root, task, p, t, run) {
		return
	}
	if run.Result.Interruption != nil || task.Err() != nil {
		d.pauseInterruptedWorkflow(task, cfg, t, path, p, node, run)
		return
	}
	if err := d.beginFinalization(cfg, rec, run); err != nil {
		d.retainFinalizationReservation(task, t)
		log.Error("persist workflow finalization", "err", err)
		return
	}
	capture := freezeWorkflowCheckLog(cfg, log, t, node, run)
	var hookWarnings []string
	endHooksSucceeded := false
	if stageStartCompleted && task.Err() == nil && d.executionCurrent(task, t, path) {
		var hookErr error
		hookWarnings, hookErr = d.runHooksWithWarnings(task, cfg, log, hook.Context{Event: config.HookStageEnd,
			TicketID: t.ID, TicketFile: path, Worktree: p.wtPath, RepoPath: p.repoPath, Branch: t.Branch,
			Stage: node.ID, Agent: p.agentName, ExitCode: new(run.Result.ExitCode), RunOutcome: run.Outcome})
		endHooksSucceeded = hookErr == nil
		applyGraphEndHookError(log, node, &run, hookErr)
	}
	if ordinaryReservationRetained(task) {
		d.pauseUncertainWorkflow(task, cfg, t, path, rec, "")
		return
	}
	if task.Err() != nil {
		d.pauseInterruptedWorkflow(task, cfg, t, path, p, node, run)
		return
	}
	if node.Type == "artifact" && len(cfg.HooksFor(t.Path, config.HookStageEnd)) > 0 {
		recheckArtifactAfterHooks(&run)
	}
	completion := &pipeline.GraphCompletion{NodeID: node.ID, VisitID: t.GraphState.VisitID,
		InvocationID: rec.Invocation.ID, Outcome: run.Outcome, Verdict: run.Verdict, Port: run.ActionPort, ExitCode: run.Result.ExitCode,
		InfrastructureError: run.ForcePause, Interrupted: task.Err() != nil,
		Summary: run.ResultSummary, NextStep: run.NextStep, HookWarnings: hookWarnings}
	if node.Type == "action" && run.Outcome == "complete" {
		completion.Summary = run.OutcomeReason
		completion.Data = run.ActionData
	}
	var after pipeline.GraphAdvance
	if run.Outcome == "waiting" && !run.ForcePause {
		after = d.agentWaitAdvance(t, rec, run)
		run.WaitState = after.State.Wait.Clone()
	} else {
		state := t.GraphState.Clone()
		retainFinishedWait(state)
		after = pipeline.AdvanceGraph(cfg.Pipelines[t.Pipeline].Graph, t.Stage, state, completion)
	}
	applyGraphPauseReason(&after, &run)
	if after.Rejected {
		run.Outputs, run.Captures = nil, nil
	} else if result, ok := after.State.PluginResults[node.ID]; ok && result.InvocationID == rec.Invocation.ID {
		run.AcceptedResult = &result
	}
	if err := d.collectGraphReview(task, t, p, node, &run, endHooksSucceeded, after.Rejected); err != nil {
		d.pauseInterruptedWorkflow(task, cfg, t, path, p, node, run)
		return
	}
	finish := func(saved *ticket.Ticket) {
		// Recovery invokes this callback after commit, when the task context may already be cancelled.
		d.recordValidatedRun(context.WithoutCancel(root), node.ID, p.agentName, saved.Pipeline, run)
		d.finishWorkflowExit(root, saved, p, node, run)
	}
	saved, err := d.patchAgentExit(context.WithoutCancel(task), cfg, t, path, &run, func(current *ticket.Ticket) error {
		// Reload can replace a selected contract while the runner is active.
		// Keep the invocation journal for recovery rather than taking an edge.
		if err := config.ValidateWorkflowFields(d.config().Pipelines[current.Pipeline].Graph, current.GraphState); err != nil {
			return errExecutionChanged
		}
		if err := pipeline.ValidateArtifactEvidence(current, cfg.Pipelines[t.Pipeline].Graph); err != nil {
			return errExecutionChanged
		}
		attachGraphCheckLog(after, rec.Invocation.ID, capture)
		appendRunHistory(current, run, p.agentName, node.ID, p.run)
		if err := d.finishStageAdvance(current, after, &run); err != nil {
			return err
		}
		_ = current.SetField("attempt", 0)
		if err := setGraphExitSummary(current, cfg.Pipelines[t.Pipeline].Graph, node, run); err != nil {
			return err
		}
		if after.Status == ticket.StatusDone {
			return current.SetField("completed_at", time.Now())
		}
		return nil
	}, finish)
	if errors.Is(err, errExecutionChanged) {
		rec.Phase = "recovery_required"
		if err := saveExecution(cfg, rec); err != nil {
			d.retainFinalizationReservation(task, t)
			log.Error("persist stopped workflow", "err", err)
			return
		}
		d.explainChangedWorkflowRun(t, path, rec)
		return
	}
	if err != nil {
		log.Error("commit workflow transition", "err", err)
		return
	}
	d.completeFinalization(rec, saved)
}

func (d *Daemon) finishStageAdvance(current *ticket.Ticket, after pipeline.GraphAdvance, run *agentRun) error {
	reason := after.Reason
	prepareActionAdvance(d.config(), current, &after, false)
	if after.Reason != reason {
		applyGraphPauseReason(&after, run)
	}
	err := d.installControlAdvance(current, after)
	if _, ok := errors.AsType[*waitArmingError](err); !ok || after.Wait == nil || after.Wait.Mode != "deployment" {
		return err
	}
	// The stage finished. Retry must register the destination without repeating it.
	rec := run.Execution
	after.State.PendingDeployment = &ticket.DeploymentRegistration{
		NodeID: after.Wait.ID, InvocationID: rec.Invocation.ID, ActionPort: run.ActionPort,
		Repository: rec.RepoCommonDir, Worktree: launchWorktreePath(rec.Worktree), Branch: rec.Branch,
		LoopCountsBefore: maps.Clone(rec.GraphBefore.LoopCounts),
	}
	after.Reason = fmt.Sprintf("%v. Restore the expected checkout and use Retry to register the deployment wait.", err)
	return installGraphAdvance(current, after)
}

func applyGraphPauseReason(after *pipeline.GraphAdvance, run *agentRun) {
	if after.PausedInPlace && len(after.Edges) == 0 && (run.OutcomeReason == "" || run.OutcomeReason == fmt.Sprintf("agent exited with code %d", run.Result.ExitCode)) {
		if run.OutcomeReason == "" {
			run.OutcomeReason = after.Reason
		}
		return
	}
	if run.OutcomeReason == "" || (run.Outcome == "complete" && !run.ForcePause) {
		return
	}
	if after.Reason != "" {
		after.Reason += ": " + run.OutcomeReason
	} else if run.Outcome == "failed" && after.Status != "" && after.Status != ticket.StatusDone {
		after.Reason = run.OutcomeReason
	}
}

func applyGraphEndHookError(log *slog.Logger, node config.WorkflowNode, run *agentRun, err error) {
	if err == nil {
		return
	}
	if node.Type == "action" && run.ForcePause && run.OutcomeReason != "" {
		log.Warn("stage_end hooks failed after a failed action", "stage", node.ID, "err", err)
		return
	}
	reason := err.Error()
	if node.RunsAgent() && run.Outcome == "failed" && run.OutcomeReason != "" {
		reason = run.OutcomeReason + "; " + reason
	}
	run.ForcePause, run.Outcome, run.OutcomeReason = true, "failed", reason
}

func setGraphExitSummary(t *ticket.Ticket, graph *config.WorkflowGraph, node config.WorkflowNode, run agentRun) error {
	if node.Type == "artifact" {
		return restoreArtifactSummary(t, graph, run)
	}
	summary := runSummary(t.Summary, run.FinalMessage)
	_ = t.SetField("summary", summary)
	if node.FinalOutcome && graphTerminalSuccess(node, t.Status, run) {
		return writeFinalOutcome(t, summary, run)
	}
	return nil
}

func attachGraphCheckLog(after pipeline.GraphAdvance, invocation string, capture *ticket.GraphCheckHandoff) {
	if capture == nil || after.Rejected {
		return
	}
	for _, h := range []*ticket.GraphHandoff{after.State.Handoff, after.State.WorkHandoff} {
		if h != nil && h.Check != nil && h.InvocationID == invocation {
			h.Check = capture
		}
	}
}

func freezeWorkflowCheckLog(cfg *config.Config, log *slog.Logger, t *ticket.Ticket, node config.WorkflowNode, run agentRun) *ticket.GraphCheckHandoff {
	if node.Type != "check" || run.ForcePause || !cfg.Pipelines[t.Pipeline].Graph.UsesPreviousHandoff() {
		return nil
	}
	capture := &ticket.GraphCheckHandoff{ExitCode: run.Result.ExitCode}
	// Never fall back to the visit log; it can contain another attempt's output.
	path, err := filepath.Abs(graphLogPath(cfg, t))
	if err != nil {
		log.Warn("resolve workflow check log path", "err", err)
		return capture
	}
	capture.LogPath = path
	if run.Result.LogCaptureError != nil {
		log.Warn("workflow check log capture incomplete", "err", run.Result.LogCaptureError)
		return capture
	}
	capture.Output, capture.OutputAvailable, capture.OutputTruncated = readGraphHandoffOutput(path)
	return capture
}

const graphHandoffOutputLimit = 16 * 1024

func readGraphHandoffOutput(path string) (output string, available, truncated bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false, false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", false, false
	}
	data, err := io.ReadAll(io.LimitReader(f, graphHandoffOutputLimit+1))
	if err != nil {
		return "", false, false
	}
	truncated = len(data) > graphHandoffOutputLimit
	if truncated {
		data = data[:graphHandoffOutputLimit]
		// A raw byte limit can land inside a rune. Drop just that suffix;
		// malformed UTF-8 elsewhere is replaced below.
		for start := len(data) - 1; start >= len(data)-utf8.UTFMax+1; start-- {
			if utf8.RuneStart(data[start]) {
				if !utf8.FullRune(data[start:]) {
					data = data[:start]
				}
				break
			}
		}
	}
	output = strings.ToValidUTF8(string(data), "\uFFFD")
	if len(output) > graphHandoffOutputLimit {
		end := graphHandoffOutputLimit
		for !utf8.RuneStart(output[end]) {
			end--
		}
		output = output[:end]
		truncated = true
	}
	return output, true, truncated
}

func (d *Daemon) finishWorkflowExit(root context.Context, saved *ticket.Ticket, p spawnAgentParams, node config.WorkflowNode, run agentRun) {
	if saved.Status == ticket.StatusDone {
		d.removeWorktreeAt(p.log, saved, p.repoPath, p.wtPath)
	}
	if saved.Status == ticket.StatusTodo && root.Err() == nil {
		d.mu.Lock()
		if current, readErr := ticket.ParseFile(p.filePath); readErr == nil && executionOf(current) == executionOf(saved) {
			d.setTicketState(current.ID, current, p.filePath)
			d.enqueue(current)
		}
		d.mu.Unlock()
	}
	if graphTerminalSuccess(node, saved.Status, run) {
		d.startFinalSummary(root, saved, handleExitParams{cfg: p.cfg, log: p.log, ticketID: p.ticketID,
			filePath: p.filePath, agentName: p.agentName, repoPath: p.repoPath})
	}
}
