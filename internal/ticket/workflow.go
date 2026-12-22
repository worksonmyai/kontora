package ticket

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/runoutput"
)

// Ticket.Stage is the cursor.
type GraphState struct {
	TicketFields          map[string]WorkflowField `yaml:"ticket_fields,omitempty" json:"ticket_fields,omitempty"`
	Version               int                      `yaml:"version" json:"version"`
	ExecutionID           string                   `yaml:"execution_id" json:"execution_id"`
	Revision              uint64                   `yaml:"revision" json:"revision"`
	DefinitionFingerprint string                   `yaml:"definition_fingerprint" json:"definition_fingerprint"`
	// StartNode is set only when an operator started the execution at a
	// chosen node. Empty means entry or an older execution with unknown origin.
	StartNode     string            `yaml:"start_node,omitempty" json:"start_node,omitempty"`
	VisitID       string            `yaml:"visit_id,omitempty" json:"visit_id,omitempty"`
	Visit         uint64            `yaml:"visit" json:"visit"`
	NodeTemplates map[string]string `yaml:"node_templates,omitempty" json:"node_templates,omitempty"`
	LoopLimits    map[string]int    `yaml:"loop_limits,omitempty" json:"loop_limits,omitempty"`
	LoopCounts    map[string]int    `yaml:"loop_counts,omitempty" json:"loop_counts,omitempty"`
	Producer      *GraphResult      `yaml:"producer,omitempty" json:"producer,omitempty"`
	Inputs        *WorkflowInputs   `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	LastResult    *GraphResult      `yaml:"last_result,omitempty" json:"last_result,omitempty"`
	Handoff       *GraphHandoff     `yaml:"handoff,omitempty" json:"handoff,omitempty"`
	// WorkResult and WorkHandoff retain the accepted work visit while an
	// artifact has its own visit. Neither belongs to the artifact invocation.
	WorkResult         *GraphResult      `yaml:"work_result,omitempty" json:"work_result,omitempty"`
	WorkHandoff        *GraphHandoff     `yaml:"work_handoff,omitempty" json:"work_handoff,omitempty"`
	Transitions        []GraphTransition `yaml:"transitions,omitempty" json:"transitions,omitempty"`
	Overrides          []GraphOverride   `yaml:"overrides,omitempty" json:"overrides,omitempty"`
	PreviousExecutions []GraphEvidence   `yaml:"previous_executions,omitempty" json:"previous_executions,omitempty"`
	Wait               *WorkflowWait     `yaml:"wait,omitempty" json:"wait,omitempty"`
	Wake               *WakeContext      `yaml:"wake,omitempty" json:"wake,omitempty"`
	WakeCount          int               `yaml:"wake_count,omitempty" json:"wake_count,omitempty"`
	WaitHistory        []WorkflowWait    `yaml:"wait_history,omitempty" json:"wait_history,omitempty"`
	Continuation       bool              `yaml:"continuation,omitempty" json:"continuation,omitempty"`
	// PluginResults keeps the latest occurrence per producer node. FrozenBindings
	// keeps the occurrence selected at entry for each consumer binding.
	PluginResults  map[string]PluginResult `yaml:"plugin_results,omitempty" json:"plugin_results,omitempty"`
	FrozenBindings map[string]PluginResult `yaml:"frozen_bindings,omitempty" json:"frozen_bindings,omitempty"`
	// PendingDeployment blocks ordinary pickup even if the status or cursor changes.
	PendingDeployment *DeploymentRegistration `yaml:"pending_deployment,omitempty" json:"pending_deployment,omitempty"`
}

func (t *Ticket) HasWorkflowWaitAuthority() bool {
	s := t.GraphState
	return s != nil && (s.Wait != nil || s.Continuation && len(s.WaitHistory) > 0 ||
		s.PendingDeployment != nil && t.Status != StatusCancelled && t.Status != StatusArchived)
}

// DeploymentRegistration keeps the completed invocation's checkout and the
// inputs needed to replay its route. Only registration can supply a commit.
type DeploymentRegistration struct {
	NodeID           string         `yaml:"node_id" json:"node_id"`
	InvocationID     string         `yaml:"invocation_id" json:"invocation_id"`
	Repository       string         `yaml:"repository" json:"repository"`
	Worktree         string         `yaml:"worktree" json:"worktree"`
	Branch           string         `yaml:"branch" json:"branch"`
	ActionPort       string         `yaml:"action_port,omitempty" json:"action_port,omitempty"`
	LoopCountsBefore map[string]int `yaml:"loop_counts_before,omitempty" json:"loop_counts_before,omitempty"`
}

type GraphEvidence struct {
	TicketFields          map[string]WorkflowField `yaml:"ticket_fields,omitempty" json:"ticket_fields,omitempty"`
	ExecutionID           string                   `yaml:"execution_id" json:"execution_id"`
	DefinitionFingerprint string                   `yaml:"definition_fingerprint" json:"definition_fingerprint"`
	StartNode             string                   `yaml:"start_node,omitempty" json:"start_node,omitempty"`
	NodeTemplates         map[string]string        `yaml:"node_templates,omitempty" json:"node_templates,omitempty"`
	LoopLimits            map[string]int           `yaml:"loop_limits,omitempty" json:"loop_limits,omitempty"`
	LoopCounts            map[string]int           `yaml:"loop_counts,omitempty" json:"loop_counts,omitempty"`
	Transitions           []GraphTransition        `yaml:"transitions,omitempty" json:"transitions,omitempty"`
	Overrides             []GraphOverride          `yaml:"overrides,omitempty" json:"overrides,omitempty"`
	Wait                  *WorkflowWait            `yaml:"wait,omitempty" json:"wait,omitempty"`
	Wake                  *WakeContext             `yaml:"wake,omitempty" json:"wake,omitempty"`
	WakeCount             int                      `yaml:"wake_count,omitempty" json:"wake_count,omitempty"`
	WaitHistory           []WorkflowWait           `yaml:"wait_history,omitempty" json:"wait_history,omitempty"`
	Continuation          bool                     `yaml:"continuation,omitempty" json:"continuation,omitempty"`
}

// PluginResult identifies one action invocation or wait release. If the producer
// returned no data, Data stays empty. Storing JSON as text prevents YAML from
// changing field types or rounding numbers.
type PluginResult struct {
	ExecutionID           string `yaml:"execution_id" json:"execution_id"`
	DefinitionFingerprint string `yaml:"definition_fingerprint" json:"definition_fingerprint"`
	Mode                  string `yaml:"mode" json:"mode"`
	NodeID                string `yaml:"node_id" json:"node_id"`
	Port                  string `yaml:"port" json:"port"`
	VisitID               string `yaml:"visit_id,omitempty" json:"visit_id,omitempty"`
	InvocationID          string `yaml:"invocation_id,omitempty" json:"invocation_id,omitempty"`
	WaitID                string `yaml:"wait_id,omitempty" json:"wait_id,omitempty"`
	Data                  string `yaml:"data,omitempty" json:"data,omitempty"`
}

func (r *PluginResult) Clone() *PluginResult {
	if r == nil {
		return nil
	}
	return new(*r)
}

type WorkflowInputs struct {
	Bindings           []string           `yaml:"bindings" json:"bindings"`
	DeliveryRepository string             `yaml:"delivery_repository,omitempty" json:"delivery_repository,omitempty"`
	Commit             string             `yaml:"commit,omitempty" json:"commit,omitempty"`
	Repository         string             `yaml:"repository,omitempty" json:"repository,omitempty"`
	Worktree           string             `yaml:"worktree,omitempty" json:"worktree,omitempty"`
	Branch             string             `yaml:"branch,omitempty" json:"branch,omitempty"`
	Outputs            *runoutput.Outputs `yaml:"outputs,omitempty" json:"outputs,omitempty"`
	Producer           *GraphResult       `yaml:"producer,omitempty" json:"producer,omitempty"`
}

func (i *WorkflowInputs) Clone() *WorkflowInputs {
	if i == nil {
		return nil
	}
	out := *i
	out.Bindings = slices.Clone(i.Bindings)
	out.Outputs = i.Outputs.Clone()
	out.Producer = i.Producer.Clone()
	return &out
}

// WorkflowWait is durable authority for one suspension, including its frozen
// workspace identity and diagnostic evidence. It is not an agent invocation.
type WorkflowWait struct {
	Inputs          *WorkflowInputs  `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	ID              string           `yaml:"id,omitempty" json:"id,omitempty"`
	Kind            string           `yaml:"kind,omitempty" json:"kind,omitempty"`
	Phase           string           `yaml:"phase,omitempty" json:"phase,omitempty"`
	ExecutionID     string           `yaml:"execution_id,omitempty" json:"execution_id,omitempty"`
	NodeID          string           `yaml:"node_id,omitempty" json:"node_id,omitempty"`
	VisitID         string           `yaml:"visit_id,omitempty" json:"visit_id,omitempty"`
	InvocationID    string           `yaml:"invocation_id,omitempty" json:"invocation_id,omitempty"`
	RequestedAt     time.Time        `yaml:"requested_at,omitempty" json:"requested_at,omitzero"`
	Until           time.Time        `yaml:"until,omitempty" json:"until,omitzero"`
	Deadline        time.Time        `yaml:"deadline,omitempty" json:"deadline,omitzero"`
	NextPoll        time.Time        `yaml:"next_poll,omitempty" json:"next_poll,omitzero"`
	PollNotBefore   time.Time        `yaml:"poll_not_before,omitempty" json:"poll_not_before,omitzero"`
	Command         string           `yaml:"command,omitempty" json:"command,omitempty"`
	Poll            time.Duration    `yaml:"poll,omitempty" json:"poll,omitempty"`
	PollID          string           `yaml:"poll_id,omitempty" json:"poll_id,omitempty"`
	PollCount       int              `yaml:"poll_count,omitempty" json:"poll_count,omitempty"`
	ProbeSummary    string           `yaml:"probe_summary,omitempty" json:"probe_summary,omitempty"`
	ProbeError      string           `yaml:"probe_error,omitempty" json:"probe_error,omitempty"`
	Output          string           `yaml:"output,omitempty" json:"output,omitempty"`
	OutputTruncated bool             `yaml:"output_truncated,omitempty" json:"output_truncated,omitempty"`
	LogPath         string           `yaml:"log_path,omitempty" json:"log_path,omitempty"`
	Next            string           `yaml:"next,omitempty" json:"next,omitempty"`
	Worktree        string           `yaml:"worktree,omitempty" json:"worktree,omitempty"`
	Repository      string           `yaml:"repository,omitempty" json:"repository,omitempty"`
	Branch          string           `yaml:"branch,omitempty" json:"branch,omitempty"`
	RequiredCommit  string           `yaml:"required_commit,omitempty" json:"required_commit,omitempty"`
	Environment     string           `yaml:"environment,omitempty" json:"environment,omitempty"`
	Disarmed        bool             `yaml:"disarmed,omitempty" json:"disarmed,omitempty"`
	Receipt         *WorkflowReceipt `yaml:"receipt,omitempty" json:"receipt,omitempty"`
	// Each wait owns its bindings because consecutive waits can share a visit.
	FrozenBindings map[string]PluginResult `yaml:"frozen_bindings,omitempty" json:"frozen_bindings,omitempty"`
	// DeliveryCommitRequired keeps Retry from losing the entry requirement if the definition is edited.
	DeliveryCommitRequired bool `yaml:"delivery_commit_required,omitempty" json:"delivery_commit_required,omitempty"`
}

func IsPluginWaitKind(kind string) bool { return strings.Contains(kind, "/") }

func (w *WorkflowWait) PluginOutput() string {
	if w.ProbeSummary == "" {
		return w.Output
	}
	if w.Output == w.ProbeSummary {
		return ""
	}
	return strings.TrimPrefix(w.Output, w.ProbeSummary+"\n")
}

// PluginRetryBlockedByDeadline reports whether an expired pending plugin wait
// lacks a recorded error-free probe. Other retry checks still apply.
func (w *WorkflowWait) PluginRetryBlockedByDeadline(now time.Time) bool {
	return w.Phase == "pending" && IsPluginWaitKind(w.Kind) && !w.Deadline.IsZero() && !now.Before(w.Deadline) &&
		(w.ProbeError != "" || w.PollCount == 0)
}

func (w *WorkflowWait) PluginNextPoll() time.Time {
	if !w.Disarmed && w.Phase == "pending" && w.NextPoll.Before(w.Deadline) {
		return w.NextPoll
	}
	return time.Time{}
}

// WakeContext is frozen for a continuation and its failure retries.
type WakeContext struct {
	Reason  string           `yaml:"reason,omitempty" json:"reason,omitempty"`
	Output  string           `yaml:"output,omitempty" json:"output,omitempty"`
	Count   int              `yaml:"count,omitempty" json:"count,omitempty"`
	Next    string           `yaml:"next,omitempty" json:"next,omitempty"`
	WaitID  string           `yaml:"wait_id,omitempty" json:"wait_id,omitempty"`
	Receipt *WorkflowReceipt `yaml:"receipt,omitempty" json:"receipt,omitempty"`
}

// WorkflowReceipt records accepted release evidence, not inferred live state.
type WorkflowReceipt struct {
	ID          string    `yaml:"id,omitempty" json:"id,omitempty"`
	RequestID   string    `yaml:"request_id,omitempty" json:"request_id,omitempty"`
	Reason      string    `yaml:"reason,omitempty" json:"reason,omitempty"`
	Operator    string    `yaml:"operator,omitempty" json:"operator,omitempty"`
	Commit      string    `yaml:"commit,omitempty" json:"commit,omitempty"`
	Repository  string    `yaml:"repository,omitempty" json:"repository,omitempty"`
	Environment string    `yaml:"environment,omitempty" json:"environment,omitempty"`
	AcceptedAt  time.Time `yaml:"accepted_at,omitempty" json:"accepted_at,omitzero"`
}

func (r *WorkflowReceipt) Clone() *WorkflowReceipt {
	if r == nil {
		return nil
	}
	out := *r
	return &out
}

func (w *WorkflowWait) Clone() *WorkflowWait {
	if w == nil {
		return nil
	}
	out := *w
	out.Receipt = w.Receipt.Clone()
	out.Inputs = w.Inputs.Clone()
	out.FrozenBindings = maps.Clone(w.FrozenBindings)
	return &out
}

func (w *WakeContext) Clone() *WakeContext {
	if w == nil {
		return nil
	}
	out := *w
	out.Receipt = w.Receipt.Clone()
	return &out
}

func cloneWaitHistory(history []WorkflowWait) []WorkflowWait {
	out := slices.Clone(history)
	for i := range out {
		out[i] = *history[i].Clone()
	}
	return out
}

func (s *GraphState) RetainExecution(previous *GraphState) {
	if previous == nil {
		return
	}
	cloned := previous.Clone()
	s.PreviousExecutions = cloned.PreviousExecutions
	s.PreviousExecutions = append(s.PreviousExecutions, GraphEvidence{
		ExecutionID: cloned.ExecutionID, DefinitionFingerprint: cloned.DefinitionFingerprint, StartNode: cloned.StartNode,
		TicketFields:  cloned.TicketFields,
		NodeTemplates: cloned.NodeTemplates, LoopLimits: cloned.LoopLimits,
		LoopCounts: cloned.LoopCounts, Transitions: cloned.Transitions, Overrides: cloned.Overrides,
		Wait: cloned.Wait, Wake: cloned.Wake, WakeCount: cloned.WakeCount,
		WaitHistory: cloned.WaitHistory, Continuation: cloned.Continuation,
	})
}

type GraphResult struct {
	NodeID       string `yaml:"node_id" json:"node_id"`
	VisitID      string `yaml:"visit_id" json:"visit_id"`
	InvocationID string `yaml:"invocation_id" json:"invocation_id"`
	Verdict      string `yaml:"verdict,omitempty" json:"verdict,omitempty"`
	ExitCode     *int   `yaml:"exit_code,omitempty" json:"exit_code,omitempty"`
	Outcome      string `yaml:"outcome" json:"outcome"`
}

func (r *GraphResult) Clone() *GraphResult {
	if r == nil {
		return nil
	}
	out := *r
	if r.ExitCode != nil {
		out.ExitCode = new(*r.ExitCode)
	}
	return &out
}

// GraphHandoff holds materialized evidence from one accepted executable. It
// is pending at a control cursor until bound to a DestinationVisitID. It is
// local execution state, not part of run history or public projections.
type GraphHandoff struct {
	ExecutionID        string             `yaml:"execution_id" json:"execution_id"`
	NodeID             string             `yaml:"node_id" json:"node_id"`
	VisitID            string             `yaml:"visit_id" json:"visit_id"`
	InvocationID       string             `yaml:"invocation_id" json:"invocation_id"`
	DestinationVisitID string             `yaml:"destination_visit_id,omitempty" json:"destination_visit_id,omitempty"`
	Check              *GraphCheckHandoff `yaml:"check,omitempty" json:"check,omitempty"`
	HookWarnings       []string           `yaml:"hook_warnings,omitempty" json:"hook_warnings,omitempty"`
	Summary            string             `yaml:"summary,omitempty" json:"summary,omitempty"`
	Verdict            string             `yaml:"verdict,omitempty" json:"verdict,omitempty"`
	NextStep           string             `yaml:"next_step,omitempty" json:"next_step,omitempty"`
}

type GraphCheckHandoff struct {
	ExitCode        int    `yaml:"exit_code" json:"exit_code"`
	LogPath         string `yaml:"log_path,omitempty" json:"log_path,omitempty"`
	Output          string `yaml:"output,omitempty" json:"output,omitempty"`
	OutputAvailable bool   `yaml:"output_available,omitempty" json:"output_available,omitempty"`
	OutputTruncated bool   `yaml:"output_truncated,omitempty" json:"output_truncated,omitempty"`
}

func (h *GraphHandoff) Clone() *GraphHandoff {
	if h == nil {
		return nil
	}
	out := *h
	out.HookWarnings = slices.Clone(h.HookWarnings)
	if h.Check != nil {
		check := *h.Check
		out.Check = &check
	}
	return &out
}

type GraphTransition struct {
	PluginResult *PluginResult      `yaml:"plugin_result,omitempty" json:"plugin_result,omitempty"`
	Outputs      *runoutput.Outputs `yaml:"outputs,omitempty" json:"outputs,omitempty"`
	From         string             `yaml:"from" json:"from"`
	Port         string             `yaml:"port" json:"port"`
	To           string             `yaml:"to" json:"to"`
	LoopCount    int                `yaml:"loop_count,omitempty" json:"loop_count,omitempty"`
	Revision     uint64             `yaml:"revision" json:"revision"`
	EvaluationID string             `yaml:"evaluation_id,omitempty" json:"evaluation_id,omitempty"`
}

type GraphOverride struct {
	Kind     string `yaml:"kind" json:"kind"`
	From     string `yaml:"from" json:"from"`
	To       string `yaml:"to" json:"to"`
	Revision uint64 `yaml:"revision" json:"revision"`
}

func cloneTransitions(src []GraphTransition) []GraphTransition {
	out := slices.Clone(src)
	for i := range out {
		out[i].PluginResult = src[i].PluginResult.Clone()
		out[i].Outputs = src[i].Outputs.Clone()
	}
	return out
}

func (s *GraphState) Clone() *GraphState {
	if s == nil {
		return nil
	}
	out := *s
	out.TicketFields = maps.Clone(s.TicketFields)
	out.NodeTemplates = maps.Clone(s.NodeTemplates)
	out.LoopLimits = maps.Clone(s.LoopLimits)
	out.LoopCounts = maps.Clone(s.LoopCounts)
	out.PluginResults = maps.Clone(s.PluginResults)
	out.FrozenBindings = maps.Clone(s.FrozenBindings)
	out.Transitions = cloneTransitions(s.Transitions)
	out.Overrides = slices.Clone(s.Overrides)
	out.Handoff = s.Handoff.Clone()
	out.WorkResult = s.WorkResult.Clone()
	out.WorkHandoff = s.WorkHandoff.Clone()
	if p := s.PendingDeployment; p != nil {
		out.PendingDeployment = new(*p)
		out.PendingDeployment.LoopCountsBefore = maps.Clone(p.LoopCountsBefore)
	}
	out.Wait = s.Wait.Clone()
	out.Wake = s.Wake.Clone()
	out.WaitHistory = cloneWaitHistory(s.WaitHistory)
	out.PreviousExecutions = slices.Clone(s.PreviousExecutions)
	for i := range out.PreviousExecutions {
		out.PreviousExecutions[i].TicketFields = maps.Clone(s.PreviousExecutions[i].TicketFields)
		out.PreviousExecutions[i].NodeTemplates = maps.Clone(s.PreviousExecutions[i].NodeTemplates)
		out.PreviousExecutions[i].LoopLimits = maps.Clone(s.PreviousExecutions[i].LoopLimits)
		out.PreviousExecutions[i].LoopCounts = maps.Clone(s.PreviousExecutions[i].LoopCounts)
		out.PreviousExecutions[i].Transitions = cloneTransitions(s.PreviousExecutions[i].Transitions)
		out.PreviousExecutions[i].Overrides = slices.Clone(s.PreviousExecutions[i].Overrides)
		out.PreviousExecutions[i].Wait = s.PreviousExecutions[i].Wait.Clone()
		out.PreviousExecutions[i].Wake = s.PreviousExecutions[i].Wake.Clone()
		out.PreviousExecutions[i].WaitHistory = cloneWaitHistory(s.PreviousExecutions[i].WaitHistory)
	}
	out.LastResult = s.LastResult.Clone()
	out.Producer = s.Producer.Clone()
	out.Inputs = s.Inputs.Clone()
	return &out
}
