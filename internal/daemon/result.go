package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/metrics"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/worktree"
)

const resultRecoveryInstructions = `

## Before reporting blocked
A blocked result is a last resort. The user usually cannot fix the obstacle from a paused ticket.
The user cannot answer a stopped run, and retrying without a change usually hits the same obstacle.

Try practical fixes within your permissions. Finish work that does not depend on the obstacle.
Reuse recorded decisions and available evidence. Do not waive required checks or bypass permission limits.
If the user can resolve a required decision through a live channel, ask one concrete question.
Explain what you tried and what decision, approval, access, or evidence you need.
Wait for the reply in the same invocation, within the stage deadline. Continue if the reply resolves the obstacle.
If no live reply is possible or the obstacle remains, report blocked instead of ending as if the work completed.
In summary, state what you finished, what you tried, and why you cannot continue.
In next_step, name what would let you resume.
`

func agentResultPrompt(p spawnAgentParams, epicID string) string {
	if p.supervisorTurn != nil {
		return ""
	}
	recovery := resultRecoveryPrompt(p.boundExecution != nil, epicID)
	if p.boundExecution == nil && p.isPipeline && epicID != "" {
		return stageFailureInstructions + recovery
	}
	return recovery
}

func resultRecoveryPrompt(graph bool, epicID string) string {
	if graph || epicID != "" {
		return resultRecoveryInstructions
	}
	return ""
}

const stageFailureInstructions = `Use outcome "failed" to apply the stage's failure policy even on exit 0. Include only outcome and a nonblank summary explaining the failure. Use blocked if you need intervention.
`

const unattendedEnv = "KONTORA_UNATTENDED"

const unattendedInstructions = `

## Unattended run
No operator is listening. Do not ask live questions, wait for replies, or poll for approval.
Use recorded decisions and available evidence. Choose safe, reversible defaults for routine operational details.
Stay within the assigned scope and permissions. Never assume approval, bypass safeguards, or waive required checks.
Try permitted fixes and run all feasible checks. Record unavailable checks and their impact separately from failures.
Finish independent work before stopping. Only request input if a missing decision, approval, access, or evidence prevents required work.
`

const unattendedBlocked = `If required work remains blocked, publish a blocked result before exiting. Do not report complete.
In summary, state what you finished, what you tried, and why you cannot continue.
In next_step, give the exact question or action the operator must resolve and how to resume.
`

// The merged launch environment is authoritative. Pin the default too, so a
// tmux server's inherited environment cannot change Pi's mode behind the daemon.
func unattendedRun(env map[string]string) bool {
	if _, ok := env[unattendedEnv]; !ok {
		env[unattendedEnv] = ""
	}
	return env[unattendedEnv] == "1"
}

// At binding time the prompt includes the resume, supervision and result
// instructions. Only Pi's session directory follows it in the argument list.
func configureTicketInteraction(params *RunnerParams, p spawnAgentParams, epicID string) {
	if !unattendedRun(params.Env) {
		return
	}
	end := len(params.Args)
	if params.SessionDir != "" {
		end -= 2
	}
	if end <= 0 {
		return
	}
	prompt := params.Args[end-1]
	recovery := resultRecoveryPrompt(p.boundExecution != nil, epicID)
	if p.supervisorTurn == nil {
		if recovery == "" && !strings.Contains(prompt, "\n## Operational Context\n") {
			// With an empty stage prompt the last argument belongs to the command.
			return
		}
		prompt = strings.TrimSuffix(prompt, recovery)
	}
	// Match only the daemon's own clarification text, never a section of
	// arbitrary ticket content between two headings.
	_, appendix, _ := strings.Cut(buildOperationalAppendix(p.ticketID, "", "", false, ""), "\n## User clarifications\n")
	clarifications, _, _ := strings.Cut(appendix, "\nIMPORTANT:")
	prompt = strings.ReplaceAll(prompt, "\n## User clarifications\n"+clarifications, "")
	prompt += unattendedInstructions + "Read the current ticket and its notes before acting, including on retry. Record assumptions separately from operator answers.\n"
	switch {
	case p.supervisorTurn != nil:
		prompt += "For a required operator decision, yield with a question and next_step. End the turn.\n"
	case recovery != "":
		prompt += "Save the required question and your recommendation in a ticket note before reporting blocked. A note alone cannot restart a run.\n" + unattendedBlocked
		if p.boundExecution != nil {
			prompt += "Do not use timers or probes to wait for answers. Kontora follows the blocked edge or pauses for operator retry.\n"
		}
	default:
		prompt += "If required work cannot continue, record the missing input in a ticket note and follow the stage's failure instructions.\n"
	}
	params.Args[end-1] = prompt
}

// executionRecord survives independently of optional conversation resume records.
type executionRecord struct {
	Invocation           session.Invocation          `json:"invocation"`
	PreviousInvocationID *string                     `json:"previous_invocation_id,omitempty"`
	EpicID               string                      `json:"epic_id"`
	Instance             string                      `json:"instance"`
	Worktree             string                      `json:"worktree"`
	Pipeline             string                      `json:"pipeline"`
	TicketStage          string                      `json:"ticket_stage"`
	Status               ticket.Status               `json:"status,omitempty"`
	RunningStatus        ticket.Status               `json:"running_status,omitempty"`
	Attempt              int                         `json:"attempt"`
	Branch               string                      `json:"branch"`
	RepoPath             string                      `json:"repo_path"`
	RepoCommonDir        string                      `json:"repo_common_dir,omitempty"`
	Phase                string                      `json:"phase"`
	Agent                string                      `json:"agent"`
	Run                  int                         `json:"run"`
	PendingHistory       *ticket.HistoryEntry        `json:"pending_history,omitempty"`
	Transition           *executionTransition        `json:"transition,omitempty"`
	TransitionFieldPause string                      `json:"transition_field_pause,omitempty"`
	GraphBefore          *ticket.GraphState          `json:"graph_before,omitempty"`
	NodeKind             string                      `json:"node_kind,omitempty"`
	Template             string                      `json:"template,omitempty"`
	HookTermination      string                      `json:"hook_termination,omitempty"`
	RunnerTermination    process.TerminationEvidence `json:"runner_termination,omitempty"`
	RecoveryState        *ticket.GraphState          `json:"recovery_state,omitempty"`
	RecoveryStatus       ticket.Status               `json:"recovery_status,omitempty"`
	RestartRecovery      bool                        `json:"restart_recovery,omitempty"`
	ContinuationPending  bool                        `json:"continuation_pending,omitempty"`
	Continuation         bool                        `json:"continuation,omitempty"`
	Inputs               string                      `json:"inputs,omitempty"` // Input fingerprint at launch; empty in older records.
}

type executionTransition struct {
	Status       ticket.Status       `json:"status"`
	Stage        string              `json:"stage"`
	Attempt      int                 `json:"attempt"`
	CompletedAt  *time.Time          `json:"completed_at,omitempty"`
	LastError    string              `json:"last_error"`
	Summary      string              `json:"summary"`
	FinalSummary string              `json:"final_summary,omitempty"`
	History      ticket.HistoryEntry `json:"history"`
	ReviewOwner  string              `json:"review_owner,omitempty"`
	GraphState   *ticket.GraphState  `json:"graph_state,omitempty"`
	// SupervisorState replays a supervisor turn's saved wait and decisions.
	SupervisorState *ticket.SupervisorState `json:"supervisor_state,omitempty"`
}

func executionPath(cfg *config.Config, id string) string {
	return filepath.Join(expandTilde(cfg.LogsDir), id, "invocation.json")
}

func saveExecution(cfg *config.Config, rec *executionRecord) error {
	path := executionPath(cfg, rec.Invocation.TicketID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return atomicWriteFile(path, data, 0o600)
}

func loadExecution(cfg *config.Config, id string) (*executionRecord, error) {
	data, err := os.ReadFile(executionPath(cfg, id))
	if err != nil {
		return nil, err
	}
	var rec executionRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	if rec.Invocation.TicketID != id || rec.Invocation.ID == "" || (rec.EpicID == "" && rec.GraphBefore == nil) {
		return nil, fmt.Errorf("invalid active invocation")
	}
	if _, err := session.InvocationFromEnv(func(key string) string { return rec.Invocation.Env()[key] }); err != nil {
		return nil, err
	}
	graphVersion := rec.Invocation.Version == session.GraphResultVersion || rec.Invocation.Version == session.WaitResultVersion
	if graphVersion && rec.GraphBefore == nil {
		return nil, fmt.Errorf("graph invocation has no graph state")
	}
	if rec.GraphBefore != nil && ((rec.Invocation.Version != session.GraphResultVersion && rec.Invocation.Version != session.WaitResultVersion) ||
		rec.Invocation.WorkflowExecutionID != rec.GraphBefore.ExecutionID || rec.Invocation.NodeVisitID != rec.GraphBefore.VisitID ||
		rec.Invocation.DefinitionFingerprint != rec.GraphBefore.DefinitionFingerprint) {
		return nil, fmt.Errorf("invalid graph invocation identity")
	}
	expected, err := filepath.Abs(filepath.Join(expandTilde(cfg.LogsDir), id, "results", rec.Invocation.ID+".json"))
	if err != nil {
		return nil, err
	}
	if rec.Invocation.ResultPath != expected {
		return nil, fmt.Errorf("invalid invocation artifact path")
	}
	return &rec, nil
}

func (d *Daemon) acceptObservedTicket(t *ticket.Ticket, path string) bool {
	if t.ID == "" {
		return false
	}
	if !ticket.IsCanonicalPath(path, t.ID) {
		d.log.Warn("ignoring non-canonical ticket file", "path", path, "id", t.ID)
		return false
	}
	if t.HasOwnershipMetadata() {
		d.log.Error("external managed ticket requires its owning daemon", "ticket", t.ID)
		return false
	}
	return true
}

func sameObservedFile(before, after os.FileInfo, beforeErr, afterErr error) bool {
	return beforeErr == nil && afterErr == nil && os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

func (d *Daemon) supervision(t *ticket.Ticket, annotation bool) (string, error) {
	if annotation {
		return "", nil
	}
	if t.IsAgentEpic() {
		return t.ID, nil
	}
	if t.Parent == "" {
		return "", nil
	}
	if !ticket.IsSafeID(t.Parent) {
		return "", fmt.Errorf("read supervision scope: unsafe parent ID")
	}
	parent, err := ticket.ParseFile(filepath.Join(expandTilde(d.config().TicketsDir), t.Parent+".md"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read supervision scope: %w", err)
	}
	if parent.ID == t.Parent && parent.IsAgentEpic() {
		return parent.ID, nil
	}
	return "", nil
}

var errEpicExitCodeCompletion = errors.New("completion: exit_code is not supported for children of activated epics; use an agent node that requires a result")

func (d *Daemon) validateCompletionScope(t *ticket.Ticket, inv session.Invocation, epicID string) error {
	if !inv.ExitCodeCompletion {
		return nil
	}
	freshEpicID, err := d.supervision(t, false)
	if err != nil {
		return err
	}
	if freshEpicID != "" || epicID != "" {
		return errEpicExitCodeCompletion
	}
	return nil
}

func (d *Daemon) bindExecution(t *ticket.Ticket, p spawnAgentParams, params *RunnerParams, epicID string) (*executionRecord, error) {
	clearInvocationEnv(params)
	node, graph, err := executionGraphNode(t, p)
	if err != nil {
		return nil, err
	}
	if epicID == "" && !graph {
		return nil, nil
	}
	if !graph || node.Type == "agent" {
		if err := validateSupervisedAgent(p.agentCfg); err != nil {
			return nil, err
		}
	}
	supervisor := epicID == t.ID && p.supervisorTurn != nil
	inv, commonDir, err := newInvocation(t, p, supervisor)
	if err != nil {
		return nil, err
	}
	inv.AllowStageFailure = !supervisor && p.isPipeline
	rec := &executionRecord{Invocation: inv, EpicID: epicID, Instance: d.instanceName,
		Worktree: p.wtPath, Pipeline: t.Pipeline, TicketStage: t.Stage, Attempt: t.Attempt,
		Branch: t.Branch, RepoPath: t.Path, RepoCommonDir: commonDir, Phase: "preparing", Agent: p.agentName, Run: p.run,
		Status: t.Status, RunningStatus: t.RunningStatus, Inputs: resumeInputFingerprint(t)}
	if graph {
		bindGraphInvocation(rec, t, p, node)
	}
	inv = rec.Invocation
	if err := d.persistExecutionBinding(t, p, rec, graph); err != nil {
		return nil, err
	}
	maps.Copy(params.Env, inv.Env())
	if supervisor {
		maps.Copy(params.Env, d.supervisorToolEnv(t.ID, inv.ID))
	}
	params.RequireTermination = true
	if !graph || node.Type == "agent" {
		params.TerminalReported = func() bool { return terminalReported(inv.ResultPath) }
	}
	return rec, nil
}

func (d *Daemon) persistExecutionBinding(t *ticket.Ticket, p spawnAgentParams, rec *executionRecord, graph bool) error {
	expected := executionOf(t)
	return d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(t.ID)
		if err != nil {
			return err
		}
		current := st.Ticket
		claim := d.executions[t.ID]
		if st.FilePath != p.filePath || !current.IsRunning() || d.claimedElsewhere(current) || current.HasOwnershipMetadata() ||
			executionOf(current) != expected || (claim != nil && claim.expected != expected) || !executionGraphMatches(current, rec) {
			return errExecutionChanged
		}
		if graph {
			if err := config.ValidateWorkflowFields(d.config().Pipelines[current.Pipeline].Graph, current.GraphState); err != nil {
				return err
			}
		}
		if err := d.validateCompletionScope(current, rec.Invocation, rec.EpicID); err != nil {
			return err
		}
		// The previous identity distinguishes an interrupted binding from a different invocation.
		rec.PreviousInvocationID = new(current.InvocationID)
		if err := saveExecution(p.cfg, rec); err != nil {
			return err
		}
		if err := commitInvocationBinding(current, rec, p.supervisorTurn); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		*t = *current
		if claim != nil {
			// Binding rotates only the invocation, not the daemon-local claim.
			claim.expected = executionOf(current)
		}
		// A runner may start only after the ticket binding and launch commit are written.
		if !graph {
			rec.Phase = "running"
		}
		return saveExecution(p.cfg, rec)
	})
}

// clearInvocationEnv removes inherited result and supervisor context.
func clearInvocationEnv(params *RunnerParams) {
	if params.Env == nil {
		params.Env = make(map[string]string)
	}
	for key := range (session.Invocation{}).Env() {
		params.Env[key] = ""
	}
	params.Env[supervisorURLEnv], params.Env[supervisorTokenEnv] = "", ""
	params.TerminalReported = nil
}

func newInvocation(t *ticket.Ticket, p spawnAgentParams, supervisor bool) (session.Invocation, string, error) {
	id := newSessionID()
	resultPath, err := filepath.Abs(filepath.Join(expandTilde(p.cfg.LogsDir), p.ticketID, "results", id+".json"))
	if err != nil {
		return session.Invocation{}, "", err
	}
	commonDir, err := worktree.CommonDir(expandTilde(t.Path))
	if err != nil {
		return session.Invocation{}, "", err
	}
	inv := session.Invocation{Version: 1, ID: id, TicketID: p.ticketID, Stage: p.stageName, ResultPath: resultPath}
	if supervisor {
		inv.Version = session.SupervisorResultVersion
	}
	return inv, commonDir, nil
}

func commitInvocationBinding(current *ticket.Ticket, rec *executionRecord, turn *supervisorTurn) error {
	if rec.Invocation.Version == session.SupervisorResultVersion {
		if err := startSupervisorTurnLocked(current, turn); err != nil {
			return err
		}
	}
	// Continuation is pending admission intent, not the bound invocation's provenance.
	// Recovery restores ready-wait admission explicitly if this invocation is interrupted.
	if rec.GraphBefore != nil && current.GraphState != nil && current.GraphState.Continuation {
		state := current.GraphState.Clone()
		state.Continuation = false
		if err := current.SetField("graph_state", state); err != nil {
			return err
		}
		rec.GraphBefore = state.Clone()
	}
	return current.SetField("invocation_id", rec.Invocation.ID)
}

func executionGraphNode(t *ticket.Ticket, p spawnAgentParams) (config.WorkflowNode, bool, error) {
	definition := p.cfg.Pipelines[t.Pipeline]
	if p.annotation || t.GraphState == nil || definition.Graph == nil {
		return config.WorkflowNode{}, false, nil
	}
	node, ok := definition.Graph.Node(p.stageName)
	if !ok || !node.Executable() {
		return config.WorkflowNode{}, true, fmt.Errorf("workflow node %q is not executable", p.stageName)
	}
	return node, true, nil
}

func bindGraphInvocation(rec *executionRecord, t *ticket.Ticket, p spawnAgentParams, node config.WorkflowNode) {
	rec.GraphBefore = t.GraphState.Clone()
	if p.graphState != nil {
		rec.GraphBefore = p.graphState.Clone()
	}
	rec.ContinuationPending = rec.GraphBefore.Continuation
	rec.Continuation = rec.ContinuationPending
	if rec.Continuation && rec.GraphBefore.Wake != nil {
		// A retained ready wait also authorizes recovery + Retry. Only a waiting
		// predecessor makes this invocation an intentional wake, not a new attempt.
		for _, h := range slices.Backward(t.History) {
			if h.Kind == "" && h.WorkflowExecutionID == rec.GraphBefore.ExecutionID && h.NodeVisitID == rec.GraphBefore.VisitID {
				rec.Continuation = h.RunOutcome == ticket.RunOutcomeWaiting && h.Wait != nil && h.Wait.ID == rec.GraphBefore.Wake.WaitID
				break
			}
		}
	}
	rec.NodeKind, rec.Template, rec.Phase = node.Type, node.Stage, "bound"
	rec.RunnerTermination = process.TerminationNotStarted
	rec.Invocation.Version = session.GraphResultVersion
	if node.Wake != nil {
		rec.Invocation.Version = session.WaitResultVersion
		rec.Invocation.WakeMax = node.Wake.Max
		rec.Invocation.CheckTimeout = node.Wake.CheckTimeout.Duration
		if rec.Invocation.CheckTimeout == 0 {
			rec.Invocation.CheckTimeout = time.Minute
		}
	}
	rec.Invocation.ExitCodeCompletion = node.Completion == config.WorkflowCompletionExitCode
	rec.Invocation.AllowStageFailure = node.Type == "agent"
	rec.Invocation.AllowOutputs = node.Type == "agent"
	if rec.Invocation.AllowOutputs {
		rec.Invocation.Worktree = rec.Worktree
	}
	rec.Invocation.Verdicts = slices.Clone(node.Verdicts)
	rec.Invocation.WorkflowExecutionID = rec.GraphBefore.ExecutionID
	rec.Invocation.NodeVisitID = rec.GraphBefore.VisitID
	rec.Invocation.DefinitionFingerprint = rec.GraphBefore.DefinitionFingerprint
}

func (d *Daemon) invocationScope(t *ticket.Ticket, p spawnAgentParams) (string, error) {
	if p.supervisionResolved {
		return p.supervisionID, nil
	}
	if !p.annotation && t.InvocationID != "" {
		rec, err := loadExecution(p.cfg, t.ID)
		if err == nil && rec.Phase == "recovered" && rec.Invocation.ID == t.InvocationID && rec.Instance == d.instanceName && rec.Pipeline == t.Pipeline && rec.TicketStage == t.Stage {
			return rec.EpicID, nil
		}
	}
	return d.supervision(t, p.annotation)
}

func terminalReported(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return !errors.Is(err, os.ErrNotExist)
}

func classifyExecution(rec *executionRecord, run *agentRun, failure string) {
	if rec == nil {
		return
	}
	run.Execution = rec
	rec.RunnerTermination = run.Result.Termination
	if rec.NodeKind == "check" || rec.NodeKind == "action" {
		return
	}
	if rec.Invocation.Version == session.SupervisorResultVersion {
		classifySupervisorExecution(rec, run, failure)
		return
	}
	if rec.Invocation.Version >= session.GraphResultVersion {
		classifyGraphExecution(rec, run, failure)
		return
	}
	report, absent, err := rec.Invocation.InspectResult()
	run.Reported = !absent
	switch {
	case err == nil && report.Outcome == "blocked":
		run.Outcome, run.OutcomeReason = "blocked", blockedReportReason(report)
	case failure != "":
		run.Outcome, run.OutcomeReason = "failed", failure
	case err == nil && report.Outcome == "failed":
		classifyReportedFailure(run, report)
	case run.Result.ExitCode != 0:
		run.Outcome, run.OutcomeReason = "failed", fmt.Sprintf("agent exited with code %d", run.Result.ExitCode)
	case err != nil:
		run.Outcome = "protocol_error"
		if absent {
			run.OutcomeReason = "result protocol: missing current-invocation report"
		} else {
			run.OutcomeReason = "result protocol: " + err.Error()
		}
	default:
		run.Outcome, run.OutcomeReason = "complete", report.Summary
	}
}

func classifyReportedFailure(run *agentRun, report session.Result) {
	run.ReportedFailure = true
	run.Outcome, run.OutcomeReason = "failed", report.Summary
	if run.Result.Interruption != nil {
		run.ForcePause = true
		run.OutcomeReason = run.Result.Interruption.Error()
	}
	if run.PendingQuestion != nil {
		run.ForcePause = true
		run.OutcomeReason += pendingQuestionSuffix(*run.PendingQuestion)
	}
}

func readGraphReport(inv session.Invocation) (session.Result, bool, error) {
	report, absent, err := inv.InspectResult()
	if absent {
		return session.Result{}, false, errors.New("result protocol: missing current-invocation report")
	}
	if err == nil {
		err = session.ValidateInvocationResult(report, inv)
	}
	if err != nil {
		return session.Result{}, true, fmt.Errorf("result protocol: %w", err)
	}
	return report, true, nil
}

func blockedReportReason(report session.Result) string {
	return report.Summary + " Next step: " + report.NextStep
}

func classifyGraphExecution(rec *executionRecord, run *agentRun, failure string) {
	report, reported, err := readGraphReport(rec.Invocation)
	run.Reported = reported
	run.Verdict = ""
	run.Outputs, run.Captures = nil, nil
	if err == nil {
		run.ResultSummary, run.NextStep = report.Summary, report.NextStep
	}
	switch {
	case err != nil:
		run.Outcome, run.OutcomeReason = "protocol_error", err.Error()
	case report.Outcome == "blocked":
		run.Outcome, run.OutcomeReason = "blocked", blockedReportReason(report)
	case failure != "":
		run.Outcome, run.OutcomeReason = "failed", failure
	case report.Outcome == "failed":
		classifyReportedFailure(run, report)
	case run.Result.ExitCode != 0:
		run.Outcome, run.OutcomeReason = "failed", fmt.Sprintf("agent exited with code %d", run.Result.ExitCode)
	case report.Outcome == "waiting":
		if rec.Invocation.Version != session.WaitResultVersion || rec.Invocation.WakeMax <= 0 || rec.GraphBefore.WakeCount >= rec.Invocation.WakeMax {
			run.Outcome, run.OutcomeReason = "protocol_error", "wait permission or wake allowance exhausted"
		} else {
			run.Outcome, run.OutcomeReason, run.WaitRequest, run.NextStep = "waiting", report.Summary, report.Wait, report.NextStep
		}
	default:
		run.Outcome, run.OutcomeReason, run.Verdict = "complete", report.Summary, report.Verdict
		run.Outputs = report.Outputs
		// A capture that does not match the accepted outputs stays unbound; the paths remain references.
		run.Captures, _ = session.ReadCaptures(rec.Invocation, report.Outputs)
	}
}

func watchRunnerReport(params *RunnerParams) func() bool {
	if params.TerminalReported == nil {
		return func() bool { return false }
	}
	var observed atomic.Bool
	inspect := params.TerminalReported
	params.TerminalReported = func() bool {
		if !observed.Load() && inspect() {
			observed.Store(true)
		}
		return observed.Load()
	}
	return observed.Load
}

func preserveReportObservation(run *agentRun, observed bool) {
	if observed && !run.Reported {
		run.Reported = true
		run.Outcome, run.OutcomeReason = "protocol_error", "result protocol: previously observed report is missing"
	}
}

// Only the live runner path can turn an absent report into a completion.
func applyLiveAgentCompletion(ctx context.Context, runnerErr error, attempt *agentAttempt) {
	if runnerErr != nil || ctx.Err() != nil || !attempt.ok {
		return
	}
	run := &attempt.run
	if run.Execution == nil || !run.Execution.Invocation.ExitCodeCompletion || run.ForcePause ||
		run.Outcome != "protocol_error" || run.Reported || run.Result.Interruption != nil || run.Result.ExitCode < 0 {
		return
	}
	if run.Result.Termination != process.TerminationProcessGroupGone && run.Result.Termination != process.TerminationWindowGone {
		return
	}
	if run.PendingQuestion != nil {
		run.OutcomeReason += pendingQuestionSuffix(*run.PendingQuestion)
		return
	}
	if !run.Result.NormalExit {
		run.ForcePause = true
		run.Outcome, run.OutcomeReason = "failed", fmt.Sprintf("runner status %d does not confirm a normal agent exit", run.Result.ExitCode)
		return
	}
	run.OutcomeReason = fmt.Sprintf("agent exited with code %d", run.Result.ExitCode)
	run.Outcome = "failed"
	if run.Result.ExitCode == 0 {
		run.Outcome = "complete"
	}
}

func sameWorkflowEvidence(a, b *ticket.GraphState) bool {
	return maps.Equal(a.FrozenBindings, b.FrozenBindings) && maps.Equal(a.PluginResults, b.PluginResults) &&
		reflect.DeepEqual(a.TicketFields, b.TicketFields)
}

func executionGraphMatches(t *ticket.Ticket, rec *executionRecord) bool {
	before, current := rec.GraphBefore, t.GraphState
	if before == nil || current == nil {
		return before == nil && current == nil
	}
	return current.Version == before.Version && current.ExecutionID == before.ExecutionID &&
		current.Revision == before.Revision && current.DefinitionFingerprint == before.DefinitionFingerprint &&
		current.VisitID == before.VisitID && current.Visit == before.Visit &&
		sameWorkflowEvidence(current, before) &&
		rec.Invocation.WorkflowExecutionID == before.ExecutionID && rec.Invocation.NodeVisitID == before.VisitID &&
		rec.Invocation.DefinitionFingerprint == before.DefinitionFingerprint
}

func executionLifecycleMatches(t *ticket.Ticket, rec *executionRecord) bool {
	return executionGraphMatches(t, rec) && t.Stage == rec.TicketStage && t.Pipeline == rec.Pipeline && t.Attempt == rec.Attempt &&
		t.Branch == rec.Branch && t.Path == rec.RepoPath && !t.HasOwnershipMetadata() &&
		(rec.Inputs == "" || rec.Inputs == resumeInputFingerprint(t))
}

// Missing active-state fields identify journals written before custom-active runs.
// Keep this separate from lifecycle matching: recovered todo tickets and
// committed transitions no longer carry the active pair.
func executionActiveStateMatches(t *ticket.Ticket, rec *executionRecord) bool {
	status := rec.Status
	if status == "" {
		status = ticket.StatusInProgress
	}
	return t.IsRunning() && t.Status == status && t.RunningStatus == rec.RunningStatus
}

func executionMatches(t *ticket.Ticket, rec *executionRecord) bool {
	return t.InvocationID == rec.Invocation.ID && executionActiveStateMatches(t, rec) && executionLifecycleMatches(t, rec)
}

func preparingExecutionBindingMatches(t *ticket.Ticket, rec *executionRecord) bool {
	return (rec.Phase == "preparing" || rec.Phase == "bound" || rec.Phase == "transition" && rec.RestartRecovery) &&
		rec.PreviousInvocationID != nil && t.InvocationID == *rec.PreviousInvocationID && executionLifecycleMatches(t, rec)
}

func preparingExecutionMatches(t *ticket.Ticket, rec *executionRecord) bool {
	return preparingExecutionBindingMatches(t, rec) && executionActiveStateMatches(t, rec)
}

// Only a pause recorded after stop confirmation can stand in for the active
// status during replay. Operator pauses must not authorize a saved result.
func fieldPausedTransitionMatches(t *ticket.Ticket, rec *executionRecord) bool {
	return rec.Phase == "transition" && rec.GraphBefore != nil && rec.Transition != nil &&
		rec.TransitionFieldPause != "" && t.Status == ticket.StatusPaused && t.LastError == rec.TransitionFieldPause &&
		(t.InvocationID == rec.Invocation.ID && executionLifecycleMatches(t, rec) || preparingExecutionBindingMatches(t, rec))
}

const fieldDriftReason = "workflow ticket field snapshot changed; inspect before Retry"

// A damaged field snapshot cannot authorize results or Retry, but it must
// not prevent parking the same stopped invocation. Keep all other checks.
func fieldDriftParkingMatches(t *ticket.Ticket, rec *executionRecord) bool {
	if t.GraphState == nil || rec.GraphBefore == nil || t.InvocationID != rec.Invocation.ID ||
		(t.IsRunning() && !executionActiveStateMatches(t, rec)) ||
		reflect.DeepEqual(t.GraphState.TicketFields, rec.GraphBefore.TicketFields) {
		return false
	}
	before := *rec.GraphBefore
	before.TicketFields = t.GraphState.TicketFields
	identity := *rec
	identity.GraphBefore = &before
	return executionLifecycleMatches(t, &identity)
}

func committedExecutionMatches(t *ticket.Ticket, rec *executionRecord) bool {
	tr := rec.Transition
	if rec.Phase != "transition" || tr == nil || t.InvocationID != "" || t.ID != rec.Invocation.TicketID ||
		t.Pipeline != rec.Pipeline || t.Branch != rec.Branch || t.Path != rec.RepoPath ||
		t.Status != tr.Status || t.RunningStatus != "" || t.Stage != tr.Stage || t.Attempt != tr.Attempt ||
		!reflect.DeepEqual(t.CompletedAt, tr.CompletedAt) || t.LastError != tr.LastError || t.Summary != tr.Summary ||
		!reflect.DeepEqual(t.GraphState, tr.GraphState) ||
		(rec.Invocation.Version == session.SupervisorResultVersion && !reflect.DeepEqual(t.SupervisorState, tr.SupervisorState)) {
		return false
	}
	matches := 0
	for _, h := range t.History {
		if h.InvocationID == rec.Invocation.ID {
			if !reflect.DeepEqual(h, tr.History) {
				return false
			}
			matches++
		}
	}
	return matches == 1
}

func (d *Daemon) beginFinalization(cfg *config.Config, rec *executionRecord, runs ...agentRun) error {
	if rec == nil {
		return nil
	}
	rec.Phase = "finalizing"
	if len(runs) != 0 {
		run := runs[0]
		if rec.GraphBefore != nil {
			rec.RunnerTermination = run.Result.Termination
		}
		started, ended := run.Result.StartedAt, run.Result.ExitedAt
		rec.PendingHistory = &ticket.HistoryEntry{Stage: rec.Invocation.Stage, Agent: rec.Agent, Run: rec.Run,
			StartedAt: &started, CompletedAt: &ended, ExitCode: run.Result.ExitCode, Model: run.Model, Effort: run.Effort,
			Summary: runSummary("", run.FinalMessage), SessionKind: run.SessionKind, SessionRef: run.SessionRef, RawLogID: run.RawLogID,
			RunOutcome: ticket.RunOutcome(run.Outcome), OutcomeReason: run.OutcomeReason, InvocationID: rec.Invocation.ID}
		rec.PendingHistory.Verdict, rec.PendingHistory.NextStep = run.Verdict, run.NextStep
		setGraphHistoryProvenance(rec.PendingHistory, rec)
	}
	return saveExecution(cfg, rec)
}

func persistTransition(cfg *config.Config, rec *executionRecord, t *ticket.Ticket) error {
	if rec == nil {
		return nil
	}
	var row ticket.HistoryEntry
	for i, h := range t.History {
		if h.InvocationID == rec.Invocation.ID {
			setGraphHistoryProvenance(&h, rec)
			row = h
			history := slices.Clone(t.History)
			history[i] = h
			if err := t.SetField("history", history); err != nil {
				return err
			}
			break
		}
	}
	if row.InvocationID == "" {
		return fmt.Errorf("finalization has no invocation history")
	}
	if rec.GraphBefore != nil && t.GraphState == nil {
		return fmt.Errorf("graph finalization has no graph state")
	}
	rec.Transition = &executionTransition{Status: t.Status, Stage: t.Stage, Attempt: t.Attempt,
		CompletedAt: t.CompletedAt, LastError: t.LastError, Summary: t.Summary, FinalSummary: t.FinalSummary, History: row, GraphState: t.GraphState.Clone()}
	if row.Review != nil {
		rec.Transition.ReviewOwner = reviewOwner(cfg, t)
		if rec.Transition.ReviewOwner == "" {
			return errExecutionChanged
		}
	}
	if rec.Invocation.Version == session.SupervisorResultVersion {
		rec.Transition.SupervisorState = t.SupervisorState.Clone()
	}
	rec.Phase = "transition"
	return saveExecution(cfg, rec)
}

func retireExecution(cfg *config.Config, rec *executionRecord) {
	if rec != nil {
		_ = os.Remove(executionPath(cfg, rec.Invocation.TicketID))
	}
}

func (run agentRun) canPublishLegacyReview() bool {
	return run.ReviewStage != "" && run.Result.ExitCode == 0 && run.Result.Interruption == nil &&
		!run.ForcePause && (run.Outcome == "" || run.Outcome == "complete")
}

// Once a standalone stage has local evidence, record later runs even when
// they submit nothing. Otherwise the previous report still looks current.
func (run agentRun) recordsHistory(t *ticket.Ticket, stage string) bool {
	if run.Execution != nil || run.Review != nil {
		return true
	}
	for i, h := range t.History {
		if !t.IsImportedHistory(i) && h.Stage == stage && h.Review != nil {
			return true
		}
	}
	return false
}

func appendRunHistory(t *ticket.Ticket, run agentRun, agent, stage string, index int) {
	if run.Execution != nil {
		for _, h := range t.History {
			if h.InvocationID == run.Execution.Invocation.ID {
				return
			}
		}
	} else if !run.recordsHistory(t, stage) {
		return
	}
	_ = t.SetField("history", append(t.History, *newRunHistory(t, run, agent, stage, index)))
}

func newRunHistory(t *ticket.Ticket, run agentRun, agent, stage string, index int) *ticket.HistoryEntry {
	started, ended := run.Result.StartedAt, run.Result.ExitedAt
	if started.IsZero() && t.StartedAt != nil {
		started = *t.StartedAt
	}
	if ended.IsZero() {
		ended = time.Now()
	}
	h := ticket.HistoryEntry{Stage: stage, Agent: agent, Run: index, Model: run.Model, Effort: run.Effort,
		ExitCode: run.Result.ExitCode, StartedAt: &started, CompletedAt: &ended,
		Summary: runSummary(t.Summary, run.FinalMessage), SessionKind: run.SessionKind, SessionRef: run.SessionRef, RawLogID: run.RawLogID,
		Review: run.Review}
	if run.Execution == nil {
		// Do not invent a verified completion. A fatal hook still needs to
		// emit stage.failed even if the runner itself exited successfully.
		if t.Status == ticket.StatusPaused && h.ExitCode == 0 {
			h.RunOutcome, h.OutcomeReason = ticket.RunOutcomeFailed, t.LastError
		}
		return &h
	}
	h.RunOutcome, h.OutcomeReason, h.InvocationID = ticket.RunOutcome(run.Outcome), run.OutcomeReason, run.Execution.Invocation.ID
	h.Verdict, h.NextStep, h.Wait = run.Verdict, run.NextStep, run.WaitState.Clone()
	if run.Outcome == "complete" && !run.ForcePause {
		h.Outputs = run.Outputs.Clone()
		h.Captures = slices.Clone(run.Captures)
		h.PluginResult = run.AcceptedResult.Clone()
	}
	setGraphHistoryProvenance(&h, run.Execution)
	return &h
}

func setGraphHistoryProvenance(h *ticket.HistoryEntry, rec *executionRecord) {
	if rec.GraphBefore == nil {
		return
	}
	h.WorkflowExecutionID = rec.Invocation.WorkflowExecutionID
	h.NodeVisitID = rec.Invocation.NodeVisitID
	h.DefinitionFingerprint = rec.Invocation.DefinitionFingerprint
	h.Template = rec.Template
	h.Wake = rec.GraphBefore.Wake.Clone()
	h.Continuation = rec.Continuation
}

// readTicketWithID binds a reread to the registered ticket, not just its path.
func readTicketWithID(path, id string) (*ticket.Ticket, error) {
	t, err := ticket.ParseFile(path)
	if err != nil {
		return nil, err
	}
	if t.ID != id {
		return nil, fmt.Errorf("%w: %s has ID %q, expected %q", errExecutionChanged, path, t.ID, id)
	}
	return t, nil
}

func (d *Daemon) reconcileRetainedExecutionLocked(t *ticket.Ticket, path string) (handled bool, err error) {
	id := t.ID
	if _, retained := d.recoveredReservations[id]; !retained {
		return false, nil
	}
	current := new(*t)
	reconciled, err := d.reconcileExecutionLocked(current, path)
	if err != nil {
		return true, err
	}
	recovered := false
	if !reconciled {
		recovered, err = d.recoverRetainedOrdinaryExecutionLocked(current, path)
		if err != nil {
			return true, err
		}
	}
	*t = *current
	d.installTicketLocked(id, newTicketState(t, path))
	if recovered {
		d.broadcastTicketUpdate(id)
	}
	if t.Status == ticket.StatusTodo && *d.config().AutoPickUp {
		d.enqueueAutomatic(t)
	}
	return true, nil
}

func (d *Daemon) recoverRetainedOrdinaryExecutionLocked(t *ticket.Ticket, path string) (bool, error) {
	expected := executionOf(t)
	if !d.confirmRecoveryTerminationLocked(t) {
		return false, nil
	}
	// Disk edits can arrive while termination confirmation blocks, even with d.mu held.
	current, err := readTicketWithID(path, expected.id)
	if err != nil {
		d.ticketLog(expected.id).Warn("retained execution recovery: reread refused", "err", err)
		return false, err
	}
	*t = *current
	if d.claimedElsewhere(t) || t.HasOwnershipMetadata() {
		return false, nil
	}
	if executionOf(t) != expected {
		if !t.IsRunning() || !t.Kontora {
			d.releaseRecoveredExecutionLocked(expected.id)
		}
		return false, nil
	}
	before := t.Clone()
	_ = t.SetField("status", string(ticket.StatusTodo))
	if d.writeTicketLocked(t, path, notify.OriginObserved) == nil {
		d.releaseRecoveredExecutionLocked(expected.id)
		return true, nil
	}
	*t = *before
	return false, nil
}

// reconcileExecutionLocked is shared by startup and stale self-claim recovery.
// Work on the reread ticket until recovery finishes: further reads can still
// fail, and t can point at the registered state.
func (d *Daemon) reconcileExecutionLocked(t *ticket.Ticket, path string) (bool, error) {
	current, err := readTicketWithID(path, t.ID)
	if err != nil {
		d.ticketLog(t.ID).Warn("execution recovery: reread refused", "err", err)
		d.reserveRecoveredExecutionLocked(t)
		return true, err
	}
	handled, err := d.reconcileRecoveryTicketLocked(current, path)
	if err != nil {
		d.ticketLog(t.ID).Warn("execution recovery refused", "err", err)
		return true, err
	}
	*t = *current
	return handled, nil
}

func (d *Daemon) reconcileRecoveryTicketLocked(t *ticket.Ticket, path string) (bool, error) {
	cfg := d.config()
	if d.launchBlocksRecovery(t.ID) || d.recoveredReservations[t.ID].finishing || d.reconcileClaimedExecutionLocked(cfg, t) {
		return true, nil
	}
	rec, err := loadExecution(cfg, t.ID)
	if handled, graphErr := d.reconcileGraphExecutionLocked(cfg, t, path, rec, err); handled || graphErr != nil {
		return handled, graphErr
	}
	return d.reconcileOrdinaryExecutionLocked(t, path, rec, err)
}

func (d *Daemon) reconcileOrdinaryExecutionLocked(t *ticket.Ticket, path string, rec *executionRecord, err error) (bool, error) {
	if (!t.IsRunning() || !t.Kontora) && errors.Is(err, os.ErrNotExist) {
		d.reconcileLegacyOverrideLocked(t)
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) && t.InvocationID == "" {
		epicID, scopeErr := d.supervision(t, t.AnnotationReturnStatus != "")
		if scopeErr == nil && epicID == "" {
			return d.journalRunner && !d.confirmRecoveryTerminationLocked(t), nil
		}
		if scopeErr != nil {
			if d.confirmRecoveryTerminationLocked(t) {
				return true, d.pauseRecoveryLocked(t, path, scopeErr.Error())
			}
			return true, nil
		}
		rec = &executionRecord{Invocation: session.Invocation{TicketID: t.ID}, EpicID: epicID, Instance: d.instanceName,
			TicketStage: t.Stage, Pipeline: t.Pipeline, Attempt: t.Attempt, Branch: t.Branch, RepoPath: t.Path, Phase: "legacy",
			Status: t.Status, RunningStatus: t.RunningStatus}
		err = nil
	}
	if err != nil {
		if d.confirmRecoveryTerminationLocked(t) {
			return true, d.pauseRecoveryLocked(t, path, "invocation recovery: "+err.Error())
		}
		return true, nil
	}
	if rec.Instance != d.instanceName || d.claimedElsewhere(t) {
		d.reserveRecoveredExecutionLocked(t)
		return true, nil
	}
	if t.InvocationID != "" && t.InvocationID != rec.Invocation.ID && !preparingExecutionBindingMatches(t, rec) {
		d.reserveRecoveredExecutionLocked(t)
		return true, nil
	}
	if rec.Phase == "recovered" && t.Status == ticket.StatusTodo && t.InvocationID == rec.Invocation.ID &&
		t.Stage == rec.TicketStage && t.Pipeline == rec.Pipeline && t.Attempt == rec.Attempt &&
		t.Branch == rec.Branch && t.Path == rec.RepoPath {
		d.releaseRecoveredExecutionLocked(t.ID)
		return true, nil
	}
	if !d.confirmRecoveryTerminationLocked(t) {
		return true, nil
	}
	return true, d.finishRecoveredExecutionLocked(t, path, rec)
}

// External claims prevent reconciliation, but do not prove our graph hooks stopped.
func (d *Daemon) reconcileClaimedExecutionLocked(cfg *config.Config, t *ticket.Ticket) bool {
	if !d.claimedElsewhere(t) && !t.HasOwnershipMetadata() {
		return false
	}
	if rec, err := loadExecution(cfg, t.ID); err == nil && rec.Instance == d.instanceName &&
		rec.GraphBefore != nil && rec.HookTermination == "pending" {
		d.reserveRecoveredExecutionLocked(t)
	}
	if j, err := loadWorkflowCondition(cfg, t.ID); err == nil && j.Instance == d.instanceName && (j.Phase == "launched" || j.Phase == "recovery_required") {
		d.reserveRecoveredExecutionLocked(t)
	}
	return true
}

// A false result leaves ordinary and inactive journal-less recovery to the caller.
func (d *Daemon) reconcileGraphExecutionLocked(cfg *config.Config, t *ticket.Ticket, path string, rec *executionRecord, err error) (bool, error) {
	if err != nil {
		missing := errors.Is(err, os.ErrNotExist)
		if missing {
			if handled, readErr := d.reconcileWorkflowConditionLocked(cfg, t, path); handled || readErr != nil {
				return handled, readErr
			}
		}
		if t.GraphState == nil {
			return false, nil
		}
		if missing {
			return d.reconcileMissingGraphExecutionLocked(cfg, t, path)
		}
		// An unreadable graph journal cannot prove that hook children stopped.
		d.reserveRecoveredExecutionLocked(t)
		return true, d.pauseRecoveryLocked(t, path, "workflow recovery: "+err.Error()+"; inspect before Retry", true)
	}
	if rec.GraphBefore == nil {
		return false, nil
	}
	if rec.Instance != d.instanceName || d.claimedElsewhere(t) {
		d.reserveRecoveredExecutionLocked(t)
		return true, nil
	}
	if t.InvocationID != "" && t.InvocationID != rec.Invocation.ID && !preparingExecutionBindingMatches(t, rec) {
		d.reserveRecoveredExecutionLocked(t)
		return true, nil
	}
	if d.reconcileWorkflowAcknowledgementLocked(t, rec, func(next *ticket.Ticket) error {
		return d.writeTicketLocked(next, path, notify.OriginRequest)
	}) {
		return true, nil
	}
	if rec.HookTermination == "pending" {
		return true, d.pauseGraphRecoveryLocked(t, path, rec, "workflow recovery: hook termination is unconfirmed; inspect hook processes before Retry", true)
	}
	if openWorkflowRecoveryMatches(t, rec) && !actionLaunchUnconfirmed(rec) && d.workflowInvocationStopped(t, rec) {
		return true, d.reconcileMovedOpenWorkflowLocked(t, path, rec)
	}
	if fieldPausedTransitionMatches(t, rec) {
		return true, d.finishRecoveredExecutionLocked(t, path, rec)
	}
	// ticketLaunchStopped requires intact execution evidence to use a journal
	// stop without a launch tombstone. A field-only mismatch permits parking only.
	if d.journalRunner && launchStopConfirmed(rec.RunnerTermination) && !actionLaunchUnconfirmed(rec) && fieldDriftParkingMatches(t, rec) {
		return true, d.pauseGraphRecoveryLocked(t, path, rec, fieldDriftReason, false)
	}
	if (!d.journalRunner && actionLaunchUnconfirmed(rec)) || !d.confirmRecoveryTerminationLocked(t) {
		return true, d.pauseGraphRecoveryLocked(t, path, rec, "workflow recovery: runner termination is unconfirmed; inspect before Retry", true)
	}
	return true, d.finishRecoveredExecutionLocked(t, path, rec)
}

func (d *Daemon) reconcileMissingGraphExecutionLocked(cfg *config.Config, t *ticket.Ticket, path string) (bool, error) {
	if t.InvocationID == "" {
		if !t.IsRunning() {
			return false, nil
		}
		if d.journalRunner && d.ticketLaunchStopped(t) {
			if err := config.ValidateWorkflowFields(cfg.Pipelines[t.Pipeline].Graph, t.GraphState); err != nil {
				return true, d.pauseRecoveryLocked(t, path, err.Error())
			}
			if matchingRecoveryGraph(cfg, t) {
				return false, nil
			}
			return true, d.pauseRecoveryLocked(t, path, "workflow definition changed; inspect before Retry")
		}
	}
	return true, d.pauseMissingGraphExecutionLocked(cfg, t, path)
}

func (d *Daemon) pauseMissingGraphExecutionLocked(cfg *config.Config, t *ticket.Ticket, path string) error {
	id := t.InvocationID
	if id == "" {
		id = newSessionID()
	}
	resultPath, err := filepath.Abs(filepath.Join(expandTilde(cfg.LogsDir), t.ID, "results", id+".json"))
	if err != nil {
		d.reserveRecoveredExecutionLocked(t)
		return err
	}
	rec := &executionRecord{Invocation: session.Invocation{Version: session.GraphResultVersion, ID: id, TicketID: t.ID,
		Stage: t.Stage, ResultPath: resultPath, WorkflowExecutionID: t.GraphState.ExecutionID,
		NodeVisitID: t.GraphState.VisitID, DefinitionFingerprint: t.GraphState.DefinitionFingerprint},
		Instance: d.instanceName, Pipeline: t.Pipeline, TicketStage: t.Stage, Attempt: t.Attempt,
		Branch: t.Branch, RepoPath: t.Path, GraphBefore: t.GraphState.Clone(), Status: t.Status, RunningStatus: t.RunningStatus,
		HookTermination: "pending", Inputs: resumeInputFingerprint(t)}
	return d.pauseGraphRecoveryLocked(t, path, rec, "workflow recovery: missing journal; effects are unknown; inspect before Retry", true)
}

func (d *Daemon) reconcileLegacyOverrideLocked(t *ticket.Ticket) {
	_, retained := d.recoveredReservations[t.ID]
	epicID, scopeErr := d.supervision(t, t.AnnotationReturnStatus != "")
	// Operator state does not prove that a journal-less supervised runner stopped.
	if (retained || epicID != "" || scopeErr != nil) && !d.confirmRecoveryTerminationLocked(t) {
		return
	}
	d.releaseRecoveredExecutionLocked(t.ID)
}

func (d *Daemon) finishRecoveredExecutionLocked(t *ticket.Ticket, path string, rec *executionRecord) error {
	cfg := d.config()
	fresh, readErr := readTicketWithID(path, t.ID)
	if readErr != nil {
		d.reserveRecoveredExecutionLocked(t)
		return readErr
	}
	*t = *fresh
	if d.claimedElsewhere(t) || t.HasOwnershipMetadata() {
		return nil
	}
	before := t.Clone()
	if committedExecutionMatches(t, rec) {
		d.completeRecoveredExecutionLocked(t, rec)
		return nil
	}
	pausedTransition := fieldPausedTransitionMatches(t, rec)
	if rec.GraphBefore != nil {
		if handled, err := d.prepareGraphRecoveryLocked(cfg, t, path, rec, pausedTransition); handled {
			return err
		}
	}
	if rec.reviewOwnerChanged(cfg, t) {
		return d.pauseGraphRecoveryLocked(t, path, rec, "workflow recovery: review ticket generation changed; inspect before Retry", false)
	}
	matches := pausedTransition || executionMatches(t, rec) || preparingExecutionMatches(t, rec)
	if rec.GraphBefore != nil && (rec.Phase != "transition" || rec.Transition == nil || rec.Transition.GraphState == nil || !matches) {
		return d.pauseGraphRecoveryLocked(t, path, rec, interruptedWorkflowRecoveryReason(t, rec), false)
	}
	if !matches {
		// An older journal can precede the first ticket binding. Never apply its reports.
		if rec.Phase == "running" && t.InvocationID == "" && executionActiveStateMatches(t, rec) && executionLifecycleMatches(t, rec) {
			_ = t.SetField("status", string(ticket.StatusTodo))
		}
		// Operator edits win, but only confirmed termination permits resource reuse.
		if t.InvocationID == rec.Invocation.ID || preparingExecutionBindingMatches(t, rec) {
			_ = t.SetField("invocation_id", "")
		}
		if err := d.writeTicketLocked(t, path, notify.OriginObserved); err != nil {
			d.ticketLog(t.ID).Error("invocation recovery: write failed", "err", err)
			*t = *before
			d.reserveRecoveredExecutionLocked(t)
			return nil
		}
		retireExecution(cfg, rec)
		delete(d.pendingFinalizations, rec.Invocation.ID)
		d.releaseRecoveredExecutionLocked(t.ID)
		return nil
	}
	if rec.Phase == "transition" && rec.Transition == nil {
		return d.pauseRecoveryLocked(t, path, "invocation recovery: missing transition; inspect before Retry")
	}
	if !d.applyRecoveredExecutionLocked(t, rec) {
		*t = *before
		return nil
	}
	if rec.Phase != "recovered" {
		_ = t.SetField("invocation_id", "")
	}
	if err := d.writeTicketLocked(t, path, notify.OriginObserved); err != nil {
		d.ticketLog(t.ID).Error("invocation recovery: write failed", "err", err)
		*t = *before
		d.reserveRecoveredExecutionLocked(t)
		return nil
	}
	d.completeRecoveredExecutionLocked(t, rec)
	return nil
}

func (d *Daemon) prepareGraphRecoveryLocked(cfg *config.Config, t *ticket.Ticket, path string, rec *executionRecord, pausedTransition bool) (bool, error) {
	tr := rec.Transition
	saved := rec.Phase == "transition" && tr != nil && tr.GraphState != nil
	if saved && !reflect.DeepEqual(rec.GraphBefore.TicketFields, tr.GraphState.TicketFields) {
		return true, d.pauseGraphRecoveryLocked(t, path, rec, "workflow ticket fields changed in the saved transition", false)
	}
	err := config.ValidateWorkflowFields(cfg.Pipelines[t.Pipeline].Graph, rec.GraphBefore)
	if err == nil {
		if rec.Phase != "transition" {
			if err := freezeWorkflowRestartRecovery(cfg, t, rec); err != nil {
				d.ticketLog(t.ID).Error("persist workflow restart recovery", "err", err)
				d.reserveRecoveredExecutionLocked(t)
				return true, nil
			}
		}
		return false, nil
	}
	if pausedTransition {
		return true, nil
	}
	if saved && (executionMatches(t, rec) || preparingExecutionMatches(t, rec)) {
		// Keep the completed transition (including its review receipt) out
		// of interrupted-work Retry while the contract is unavailable.
		rec.TransitionFieldPause = "workflow recovery: restore the ticket field contract to replay the saved transition: " + err.Error()
		if err := saveExecution(cfg, rec); err != nil {
			d.reserveRecoveredExecutionLocked(t)
			return true, err
		}
		return true, d.pauseRecoveryLocked(t, path, rec.TransitionFieldPause)
	}
	return true, d.pauseGraphRecoveryLocked(t, path, rec, err.Error(), false)
}

func (d *Daemon) completeRecoveredExecutionLocked(t *ticket.Ticket, rec *executionRecord) {
	cfg := d.config()
	if rec.Phase != "recovered" {
		if finish := d.takeFinalizationLocked(rec); finish != nil {
			d.reserveRecoveredExecutionLocked(t)
			reservation := d.recoveredReservations[t.ID]
			reservation.finishing = true
			d.recoveredReservations[t.ID] = reservation
			current := t.Clone()
			d.background.Go(func() {
				finish(current)
				d.mu.Lock()
				defer d.mu.Unlock()
				retireExecution(cfg, rec)
				d.releaseRecoveredExecutionLocked(current.ID)
			})
			return
		}
		if rec.Phase == "transition" && t.Status == ticket.StatusDone && !t.IsAgentEpic() {
			d.removeWorktreeAt(d.ticketLog(t.ID), t, rec.RepoPath, rec.Worktree)
		}
		retireExecution(cfg, rec)
	}
	d.releaseRecoveredExecutionLocked(t.ID)
}

func (d *Daemon) applyRecoveredExecutionLocked(t *ticket.Ticket, rec *executionRecord) bool {
	cfg := d.config()
	before := t.Clone()
	switch rec.Phase {
	case "preparing":
		// No runner could start before the launch commit. Ignore reports for this identity.
		if t.IsRunning() {
			_ = t.SetField("status", string(ticket.StatusTodo))
		}
	case "legacy":
		_ = t.SetField("status", string(ticket.StatusTodo))
	case "transition":
		tr := rec.Transition
		_ = t.SetField("status", string(tr.Status))
		_ = t.SetField("stage", tr.Stage)
		_ = t.SetField("attempt", tr.Attempt)
		if tr.CompletedAt == nil {
			_ = t.DeleteField("completed_at")
		} else {
			_ = t.SetField("completed_at", tr.CompletedAt.Format(time.RFC3339))
		}
		_ = t.SetField("last_error", tr.LastError)
		_ = t.SetField("summary", tr.Summary)
		if tr.FinalSummary != "" {
			_ = t.SetField("final_summary", tr.FinalSummary)
		}
		if rec.GraphBefore != nil {
			if err := t.SetField("graph_state", tr.GraphState.Clone()); err != nil {
				*t = *before
				d.reserveRecoveredExecutionLocked(t)
				return false
			}
		}
		if rec.Invocation.Version == session.SupervisorResultVersion {
			if err := setSupervisorState(t, tr.SupervisorState.Clone()); err != nil {
				*t = *before
				d.reserveRecoveredExecutionLocked(t)
				return false
			}
		}
		found := false
		for _, h := range t.History {
			if h.InvocationID == rec.Invocation.ID {
				found = true
				break
			}
		}
		if !found {
			_ = t.SetField("history", append(t.History, tr.History))
		}
	case "finalizing":
		_ = t.SetField("status", string(ticket.StatusPaused))
		_ = t.SetField("last_error", "invocation recovery: hook effects are unknown; inspect before Retry")
		if rec.PendingHistory != nil {
			h := *rec.PendingHistory
			h.RunOutcome = ticket.RunOutcomeFailed
			h.OutcomeReason = t.LastError
			found := false
			for _, existing := range t.History {
				if existing.InvocationID == rec.Invocation.ID {
					found = true
					break
				}
			}
			if !found {
				_ = t.SetField("history", append(t.History, h))
			}
		}
	case "running", "recovered":
		run := agentRun{}
		classifyExecution(rec, &run, "")
		// No runner status survived the crash. Use the existing unknown-status sentinel.
		run.Result.ExitCode = -1
		if run.Outcome == "blocked" || run.Outcome == "protocol_error" && run.Reported {
			_ = t.SetField("status", string(ticket.StatusPaused))
			_ = t.SetField("last_error", run.OutcomeReason)
			appendRunHistory(t, run, rec.Agent, rec.Invocation.Stage, rec.Run)
		} else {
			// A report alone does not prove that validation and shutdown completed.
			_ = t.SetField("status", string(ticket.StatusTodo))
			rec.Phase = "recovered"
			if err := saveExecution(cfg, rec); err != nil {
				*t = *before
				d.reserveRecoveredExecutionLocked(t)
				return false
			}
		}
	default:
		_ = t.SetField("status", string(ticket.StatusPaused))
		_ = t.SetField("last_error", "invocation recovery: invalid finalization phase")
	}
	return true
}

func interruptedWorkflowRecoveryReason(t *ticket.Ticket, rec *executionRecord) string {
	inv := rec.Invocation
	if rec.Phase == "recovery_required" && t.InvocationID == inv.ID {
		for i, h := range t.History {
			if !t.IsImportedHistory(i) && h.RunOutcome == ticket.RunOutcomeFailed && h.OutcomeReason != "" &&
				h.InvocationID == inv.ID && h.WorkflowExecutionID == inv.WorkflowExecutionID &&
				h.NodeVisitID == inv.NodeVisitID && h.DefinitionFingerprint == inv.DefinitionFingerprint {
				return h.OutcomeReason
			}
		}
		if t.Status == ticket.StatusPaused && t.LastError != "" && launchStopConfirmed(rec.RunnerTermination) && executionGraphMatches(t, rec) {
			return t.LastError
		}
	}
	return "workflow recovery: interrupted node or changed execution; inspect before Retry"
}

func openWorkflowRecoveryMatches(t *ticket.Ticket, rec *executionRecord) bool {
	return t.Status == ticket.StatusOpen && t.Kontora && t.InvocationID == rec.Invocation.ID &&
		t.GraphState != nil && t.GraphState.Wait == nil && executionLifecycleMatches(t, rec)
}

func (d *Daemon) reconcileMovedOpenWorkflowLocked(t *ticket.Ticket, path string, rec *executionRecord) error {
	current, err := readTicketWithID(path, t.ID)
	if err != nil {
		d.reserveRecoveredExecutionLocked(t)
		return err
	}
	if d.claimedElsewhere(current) || executionOf(current) != executionOf(t) || !openWorkflowRecoveryMatches(current, rec) {
		*t = *current
		d.reserveRecoveredExecutionLocked(t)
		return nil
	}
	*t = *current
	if rec.Phase != "recovery_required" {
		// The move superseded the old binding's result, even if a report exists.
		previous := rec.Transition
		rec.Phase, rec.Transition = "recovery_required", nil
		if err := saveExecution(d.config(), rec); err != nil {
			d.ticketLog(t.ID).Error("workflow recovery: save journal", "err", err)
			d.reserveRecoveredExecutionLocked(t)
			return nil
		}
		d.releaseSupersededReview(current, rec, previous)
	}
	if current.LastError == "" {
		next := current.Clone()
		_ = next.SetField("last_error", workflowMoveStopReason(next.Status, rec.Invocation.Stage))
		if err := d.writeTicketLocked(next, path, notify.OriginObserved); err != nil {
			d.ticketLog(t.ID).Error("workflow recovery: write failed", "err", err)
			d.reserveRecoveredExecutionLocked(t)
			return nil
		}
		*t = *next
	}
	d.releaseRecoveredExecutionLocked(t.ID)
	return nil
}

// Keep the binding and journal until the daemon can verify that Retry is safe.
func (d *Daemon) pauseGraphRecoveryLocked(t *ticket.Ticket, path string, rec *executionRecord, reason string, retain bool) error {
	current, err := readTicketWithID(path, t.ID)
	if err != nil {
		d.reserveRecoveredExecutionLocked(t)
		return err
	}
	if d.claimedElsewhere(current) || current.HasOwnershipMetadata() || executionOf(current) != executionOf(t) {
		*t = *current
		d.reserveRecoveredExecutionLocked(t)
		return nil
	}
	fieldDrift := !retain && fieldDriftParkingMatches(current, rec)
	if (!fieldDrift && !executionLifecycleMatches(current, rec)) ||
		(current.InvocationID != "" && current.InvocationID != rec.Invocation.ID && !preparingExecutionBindingMatches(current, rec)) ||
		(!current.IsRunning() && current.Status != ticket.StatusTodo && current.Status != ticket.StatusPaused) {
		*t = *current
		if retain {
			d.reserveRecoveredExecutionLocked(t)
		} else {
			d.releaseRecoveredExecutionLocked(t.ID)
		}
		return nil
	}
	if fieldDrift {
		reason = fieldDriftReason
		if err := config.ValidateWorkflowFields(d.config().Pipelines[current.Pipeline].Graph, current.GraphState); err != nil {
			reason = err.Error()
		}
	}
	bind := current.InvocationID == "" || ((rec.Phase == "bound" || rec.Phase == "recovery_required") &&
		rec.PreviousInvocationID != nil && current.InvocationID == *rec.PreviousInvocationID)
	if rec.NodeKind == "action" {
		switch {
		case rec.Phase == "bound" || rec.Phase == "preparing":
			rec.RunnerTermination = process.TerminationNotStarted
		case actionLaunchUnconfirmed(rec):
			rec.RunnerTermination = process.TerminationUnknown
		}
	}
	previous := rec.Transition
	rec.Phase = "recovery_required"
	if err := saveExecution(d.config(), rec); err != nil {
		d.ticketLog(t.ID).Error("workflow recovery: save journal", "err", err)
		d.reserveRecoveredExecutionLocked(t)
		return nil
	}
	d.releaseSupersededReview(current, rec, previous)
	*t = *current.Clone()
	_ = t.SetField("status", string(ticket.StatusPaused))
	_ = t.SetField("last_error", reason)
	if bind && executionLifecycleMatches(t, rec) {
		_ = t.SetField("invocation_id", rec.Invocation.ID)
	}
	if err := d.writeTicketLocked(t, path, notify.OriginObserved); err != nil {
		d.ticketLog(t.ID).Error("workflow recovery: write failed", "err", err)
		*t = *current
		d.reserveRecoveredExecutionLocked(t)
		return nil
	}
	if retain {
		d.reserveRecoveredExecutionLocked(t)
	} else {
		d.releaseRecoveredExecutionLocked(t.ID)
	}
	return nil
}

func (d *Daemon) pauseRecoveryLocked(t *ticket.Ticket, path, reason string, retain ...bool) error {
	current, err := readTicketWithID(path, t.ID)
	if err != nil {
		d.reserveRecoveredExecutionLocked(t)
		return err
	}
	if !current.IsRunning() || d.claimedElsewhere(current) || executionOf(current) != executionOf(t) || current.HasOwnershipMetadata() {
		*t = *current
		return nil
	}
	*t = *current.Clone()
	_ = t.SetField("status", string(ticket.StatusPaused))
	_ = t.SetField("last_error", reason)
	if err := d.writeTicketLocked(t, path, notify.OriginObserved); err != nil {
		d.ticketLog(t.ID).Error("invocation recovery: write failed", "err", err)
		*t = *current
		d.reserveRecoveredExecutionLocked(t)
		return nil
	}
	if len(retain) != 0 && retain[0] {
		d.reserveRecoveredExecutionLocked(t)
	} else {
		d.releaseRecoveredExecutionLocked(t.ID)
	}
	return nil
}

func (d *Daemon) confirmRecoveryTerminationLocked(t *ticket.Ticket) bool {
	if d.journalRunner {
		if d.ticketLaunchStopped(t) {
			return true
		}
		d.ticketLog(t.ID).Error("invocation recovery: no verified stop for this execution; inspect launch and workflow journals")
		d.reserveRecoveredExecutionLocked(t)
		return false
	}
	// Non-tmux runners do not require a tmux probe. Explicit test seams can
	// model termination for older injected runners.
	if d.windows.list == nil {
		return true
	}
	windows, err := d.windows.list(d.tmuxSession)
	if err == nil && slices.Contains(windows, t.ID) {
		err = d.windows.kill(d.tmuxSession, t.ID)
		if err == nil {
			windows, err = d.windows.list(d.tmuxSession)
		}
	}
	if err == nil && !slices.Contains(windows, t.ID) {
		return true
	}
	d.ticketLog(t.ID).Error("invocation recovery: termination unconfirmed; reservation retained", "err", err)
	d.reserveRecoveredExecutionLocked(t)
	return false
}

type recoveredReservation struct {
	pool                  *slotPool
	branchKey             string
	finishing             bool
	token                 bool
	conditionFinalization bool
	pendingCondition      *workflowConditionJournal
}

func (d *Daemon) reserveUnparsedExecutionLocked(path string) {
	id := strings.TrimSuffix(filepath.Base(path), ".md")
	if !ticket.IsSafeID(id) || !ticket.IsCanonicalPath(path, id) || d.launchBlocksRecovery(id) {
		return
	}
	cfg := d.config()
	if rec, err := loadExecution(cfg, id); err == nil && rec.Instance == d.instanceName {
		d.reserveRecoveredExecutionLocked(&ticket.Ticket{ID: id})
		return
	}
	// The journal protects resources, but an unreadable ticket cannot authorize termination or writes.
	if j, err := loadWorkflowCondition(cfg, id); err == nil && j.Instance == d.instanceName && sameJournalTicketPath(j.Path, path) {
		d.reserveRecoveredExecutionLocked(&ticket.Ticket{ID: id})
	}
}

func (d *Daemon) reserveRecoveredExecutionLocked(t *ticket.Ticket, transferredToken ...bool) {
	if _, exists := d.running[t.ID]; exists {
		return
	}
	pool := d.ticketPool(t)
	repoPath, branch, commonDir := t.Path, ticketBranch(d.config(), t), ""
	if rec, err := loadExecution(d.config(), t.ID); err == nil {
		repoPath, branch, commonDir = rec.RepoPath, rec.Branch, rec.RepoCommonDir
		pool = d.sem
		if rec.EpicID == rec.Invocation.TicketID {
			pool = d.epicSem
		}
	} else if j, err := loadWorkflowCondition(d.config(), t.ID); err == nil {
		repoPath, branch = j.RepoPath, j.Branch
		pool = d.sem
	}
	if commonDir == "" {
		commonDir, _ = worktree.CommonDir(expandTilde(repoPath))
	}
	transferred := len(transferredToken) != 0 && transferredToken[0]
	reservation := recoveredReservation{pool: pool}
	if commonDir != "" {
		reservation.branchKey = commonDir + "\x00" + branch
		if _, exists := d.runningBranches[reservation.branchKey]; !exists {
			d.runningBranches[reservation.branchKey] = t.ID
		}
	}
	if !transferred {
		pool.used++
	}
	if d.recoveredReservations == nil {
		d.recoveredReservations = make(map[string]recoveredReservation)
	}
	id := t.ID
	d.recoveredReservations[id] = reservation
	d.running[id] = func() {
		d.background.Go(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if _, retained := d.recoveredReservations[id]; !retained {
				return
			}
			if ts, ok := d.tickets[id]; ok {
				current := ts.ticket.Clone()
				if _, err := d.reconcileRetainedExecutionLocked(current, ts.filePath); err != nil {
					return
				}
				d.setTicketState(id, current, ts.filePath)
				if current.Status == ticket.StatusTodo && *d.config().AutoPickUp {
					d.enqueueAutomatic(current)
				}
			}
		})
	}
}

func (d *Daemon) retainUncertainExecution(ctx context.Context, t *ticket.Ticket, rec *executionRecord) {
	retainOrdinaryReservation(ctx)
	if rec != nil || d.journalRunner {
		d.retainFinalizationReservation(ctx, t)
	}
}

func (d *Daemon) retainFinalizationReservation(ctx context.Context, t *ticket.Ticket) {
	// Interrupted runs save separately. Uncertain stops already hold the reservation.
	if trace := actionTraceFrom(ctx); trace != nil && !ordinaryReservationRetained(ctx) {
		trace.resolution.Decision = pluginwire.SaveFailed
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.retainFinalizationReservationLocked(ctx, t)
}

func (d *Daemon) retainFinalizationReservationLocked(ctx context.Context, t *ticket.Ticket) {
	retainOrdinaryReservation(ctx)
	hadPosition := d.workflowCardProgressLocked(d.tickets[t.ID]) != nil
	delete(d.running, t.ID)
	transferred := ctx.Value(dispatchPoolKey{}) != nil
	d.reserveRecoveredExecutionLocked(t, transferred)
	if hadPosition {
		d.publishTicketSnapshotLocked(t.ID)
	}
}

func (d *Daemon) branchHolderLocked(key string) (string, bool) {
	if holder, exists := d.runningBranches[key]; exists {
		return holder, true
	}
	for id, reservation := range d.recoveredReservations {
		if reservation.branchKey == key {
			return id, true
		}
	}
	for id, p := range d.workflowProbes {
		if p.branchKey == key {
			return id, true
		}
	}
	for id, ts := range d.tickets {
		if w := workflowReservation(ts.ticket); w != nil && w.Repository+"\x00"+w.Branch == key {
			return id, true
		}
		if w := supervisorReservation(ts.ticket); w != nil && w.Repository+"\x00"+w.Branch == key {
			return id, true
		}
		if a := ts.ticket.ActionRun; a != nil && a.Repository+"\x00"+a.Branch == key {
			return id, true
		}
	}
	return d.launchBranchHolder(key)
}

func (d *Daemon) releaseRecoveredExecutionLocked(id string) {
	reservation, exists := d.recoveredReservations[id]
	if !exists {
		return
	}
	delete(d.recoveredReservations, id)
	delete(d.executions, id)
	delete(d.running, id)
	delete(d.liveRuns, id)
	for key, holder := range d.runningBranches {
		if holder == id {
			delete(d.runningBranches, key)
		}
	}
	reservation.pool.used--
	d.queueCond.Broadcast()
}

// Recovery and shrinking can leave a pool over capacity. A negative result
// blocks new admissions until enough existing executions release their slots.
func (d *Daemon) availablePoolSlotsLocked(pool *slotPool) int {
	return pool.limit - pool.used
}

// patchFinalExecution journals and commits the final transition inside the same
// claim-checked mutation. A stale exit must not leave a replayable transition.
func (d *Daemon) patchFinalExecution(ctx context.Context, snapshot *ticket.Ticket, path string, rec *executionRecord, patch func(*ticket.Ticket) error, finish func(*ticket.Ticket)) (*ticket.Ticket, error) {
	saved, err := d.patchExecution(ctx, snapshot, path, func(current *ticket.Ticket) error {
		if rec != nil && !executionMatches(current, rec) {
			return errExecutionChanged
		}
		if err := patch(current); err != nil {
			return err
		}
		if err := persistTransition(d.config(), rec, current); err != nil {
			return err
		}
		if rec != nil {
			_ = current.SetField("invocation_id", "")
			d.rememberFinalizationLocked(rec, finish)
		}
		return nil
	})
	if err != nil && rec != nil && rec.Phase == "transition" && !errors.Is(err, errExecutionChanged) {
		d.retainFinalizationReservation(ctx, snapshot)
	}
	if trace := actionTraceFrom(ctx); trace != nil && trace.collector != nil {
		trace.recordSave(rec, err)
	}
	return saved, err
}

func (d *Daemon) rememberFinalization(rec *executionRecord, finish func(*ticket.Ticket)) {
	if rec == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rememberFinalizationLocked(rec, finish)
}

func (d *Daemon) rememberFinalizationLocked(rec *executionRecord, finish func(*ticket.Ticket)) {
	if d.pendingFinalizations == nil {
		d.pendingFinalizations = make(map[string]func(*ticket.Ticket))
	}
	d.pendingFinalizations[rec.Invocation.ID] = finish
}

func (d *Daemon) takeFinalizationLocked(rec *executionRecord) func(*ticket.Ticket) {
	finish := d.pendingFinalizations[rec.Invocation.ID]
	delete(d.pendingFinalizations, rec.Invocation.ID)
	return finish
}

func (d *Daemon) completeFinalization(rec *executionRecord, t *ticket.Ticket) {
	if rec == nil {
		return
	}
	d.mu.Lock()
	finish := d.takeFinalizationLocked(rec)
	d.mu.Unlock()
	if finish != nil {
		finish(t)
	}
	d.mu.Lock()
	retireExecution(d.config(), rec)
	d.mu.Unlock()
	d.signalWorkflowWait()
}

func (d *Daemon) recordValidatedRun(ctx context.Context, stage, agent, pipelineName string, run agentRun) {
	if run.Execution == nil {
		return
	}
	outcome := run.Outcome
	if outcome == "complete" {
		outcome = metrics.OutcomeSuccess
	}
	if outcome == "failed" {
		outcome = metrics.OutcomeFailure
	}
	if ctx.Err() != nil {
		outcome = metrics.OutcomeCancelled
	}
	var elapsed time.Duration
	if !run.Result.StartedAt.IsZero() && !run.Result.ExitedAt.IsZero() {
		elapsed = max(run.Result.ExitedAt.Sub(run.Result.StartedAt), 0)
	}
	d.metrics.StageRun(ctx, metrics.StageAttrs{Stage: stage, Agent: agent, Pipeline: pipelineName,
		Outcome: outcome, ExitCode: run.Result.ExitCode}, elapsed)
}

func (d *Daemon) recordStoppedInvocation(root, ctx context.Context, path, agent, stage string, index int, run agentRun) {
	if run.Execution == nil || root.Err() != nil || ctx.Err() == nil || ordinaryReservationRetained(ctx) {
		return
	}
	id := run.Execution.Invocation.TicketID
	err := d.withTicketMutationScope(root, notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if errors.Is(err, app.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		t := st.Ticket
		if st.FilePath != path || t.InvocationID != run.Execution.Invocation.ID || d.claimedElsewhere(t) || t.HasOwnershipMetadata() {
			return nil
		}
		if claim := executionFrom(ctx); claim != nil {
			expected := claim.expected
			// Status overrides can stop this invocation, but an identity edit
			// must not attach the obsolete invocation's history to the edit.
			expected.status, expected.runningStatus = t.Status, t.RunningStatus
			if d.executions[id] != claim || executionOf(t) != expected {
				return nil
			}
		}
		if run.Execution.GraphBefore != nil {
			run.Execution.RunnerTermination = run.Result.Termination
			if err := d.pauseGraphRecoveryLocked(t, path, run.Execution, "workflow interrupted by operator; inspect before Retry", false); err != nil {
				return err
			}
			d.setTicketState(id, t, path)
			return nil
		}
		run.Outcome, run.OutcomeReason = "failed", "execution cancelled by operator"
		appendRunHistory(t, run, agent, stage, index)
		if err := t.SetField("invocation_id", ""); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		retireExecution(d.config(), run.Execution)
		d.recordValidatedRun(ctx, stage, agent, t.Pipeline, run)
		return nil
	})
	if err != nil && root.Err() == nil {
		d.ticketLog(id).Error("record stopped invocation", "err", err)
	}
}

func evaluateAgentExit(t *ticket.Ticket, p *handleExitParams, hookErr error) (pipeline.Action, error) {
	if hookErr != nil && p.runData.ReportedFailure && !p.runData.ForcePause {
		p.runData.ForcePause = true
		p.runData.OutcomeReason += "; " + hookErr.Error()
	}
	if hookErr != nil && p.runData.Execution != nil && p.runData.Outcome == "complete" {
		p.runData.Outcome, p.runData.OutcomeReason, p.runData.ForcePause = "failed", hookErr.Error(), true
	}
	ev := outcomeEvent(p.runData)
	ev.ExitCode, ev.Timestamp = p.result.ExitCode, p.result.ExitedAt
	return pipeline.Evaluate(t, p.pipelineCfg, ev)
}

func setAgentExitError(t *ticket.Ticket, p handleExitParams, action pipeline.Action, hookPaused bool) {
	reportFailure := action.Kind == pipeline.ActionPause || action.Kind == pipeline.ActionPark || hookPaused
	switch {
	case p.runData.pauses(), reportFailure && p.runData.Outcome == "failed" && p.runData.OutcomeReason != "":
		_ = t.SetField("last_error", p.runData.OutcomeReason)
	case action.Kind == pipeline.ActionPause, action.Kind == pipeline.ActionPark && p.result.ExitCode != 0:
		_ = t.SetField("last_error", fmt.Sprintf("agent exited with code %d (stage: %s)", p.result.ExitCode, p.stageName))
	default:
		_ = t.SetField("last_error", "")
	}
}

func applySimpleExit(t *ticket.Ticket, run agentRun, hookErr, completionErr error) {
	switch {
	case run.pauses():
		_ = t.SetField("status", string(ticket.StatusPaused))
		_ = t.SetField("last_error", run.OutcomeReason)
	case run.Result.ExitCode != 0:
		_ = t.SetField("status", string(ticket.StatusPaused))
		_ = t.SetField("last_error", fmt.Sprintf("agent exited with code %d", run.Result.ExitCode))
	case hookErr != nil:
		// A paused ticket still needs the summary of the work the agent finished.
		_ = t.SetField("status", string(ticket.StatusPaused))
		_ = t.SetField("last_error", hookErr.Error())
		_ = t.SetField("summary", runSummary(t.Summary, run.FinalMessage))
		appendSystemNote(t, hookErr.Error())
	case completionErr != nil:
		_ = t.SetField("status", string(ticket.StatusPaused))
		_ = t.SetField("last_error", completionErr.Error())
		appendSystemNote(t, completionErr.Error())
	case t.IsAgentEpic():
		_ = t.SetField("status", string(ticket.StatusHumanReview))
		_ = t.SetField("stage", "")
		_ = t.SetField("last_error", "")
	default:
		_ = t.SetField("status", string(ticket.StatusDone))
		_ = t.SetField("last_error", "")
		_ = t.SetField("summary", runSummary(t.Summary, run.FinalMessage))
		ended := run.Result.ExitedAt
		if ended.IsZero() {
			ended = time.Now()
		}
		_ = t.SetField("completed_at", ended.Format(time.RFC3339))
	}
}

func (run agentRun) pauses() bool {
	return run.Outcome == "blocked" || run.Outcome == "protocol_error" || run.ForcePause
}

func outcomeEvent(run agentRun) pipeline.Event {
	ev := pipeline.Event{Kind: pipeline.EventAgentExited, ExitCode: run.Result.ExitCode, Timestamp: run.Result.ExitedAt,
		RunOutcome: run.Outcome, OutcomeReason: run.OutcomeReason, ForcePause: run.ForcePause}
	if run.Execution != nil {
		ev.InvocationID = run.Execution.Invocation.ID
	}
	return ev
}
