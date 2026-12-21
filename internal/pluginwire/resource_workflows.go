package pluginwire

import (
	"encoding/json"
	"time"

	"github.com/worksonmyai/kontora/internal/runoutput"
)

type WorkflowInfo struct {
	ID             string             `json:"id"`
	Source         string             `json:"source"`
	Revision       string             `json:"revision"`
	PluginRelease  *PluginReleaseInfo `json:"plugin_release,omitempty"`
	ExecutionID    string             `json:"execution_id,omitempty"`
	GraphExecution *GraphExecution    `json:"graph_execution,omitempty"`
}

type WorkflowWaits struct {
	ID            string             `json:"id"`
	Source        string             `json:"source"`
	Revision      string             `json:"revision"`
	PluginRelease *PluginReleaseInfo `json:"plugin_release,omitempty"`
	ExecutionID   string             `json:"execution_id,omitempty"`
	Wait          *WorkflowWait      `json:"wait,omitempty" nullable:"true"`
	WaitHistory   []WorkflowWait     `json:"wait_history,omitzero"`
}

type WorkflowHistory struct {
	ID                 string             `json:"id"`
	Source             string             `json:"source"`
	Revision           string             `json:"revision"`
	PluginRelease      *PluginReleaseInfo `json:"plugin_release,omitempty"`
	ExecutionID        string             `json:"execution_id,omitempty"`
	Transitions        []GraphTransition  `json:"transitions,omitzero" nullable:"true"`
	Overrides          []GraphOverride    `json:"overrides,omitzero" nullable:"true"`
	PreviousExecutions []GraphEvidence    `json:"previous_executions,omitzero" nullable:"true"`
}

// Without an execution, Lua sees absent fields as nil. For an existing
// execution the host returns JSON null for a missing wait or history.
func (w WorkflowWaits) MarshalJSON() ([]byte, error) {
	type fields WorkflowWaits
	if w.ExecutionID == "" {
		return json.Marshal(fields(w))
	}
	return json.Marshal(struct {
		fields
		Wait *WorkflowWait `json:"wait"`
	}{fields(w), w.Wait})
}

func (h WorkflowHistory) MarshalJSON() ([]byte, error) {
	type fields WorkflowHistory
	if h.ExecutionID == "" {
		return json.Marshal(fields(h))
	}
	return json.Marshal(struct {
		fields
		Transitions        []GraphTransition `json:"transitions"`
		Overrides          []GraphOverride   `json:"overrides"`
		PreviousExecutions []GraphEvidence   `json:"previous_executions"`
	}{fields(h), h.Transitions, h.Overrides, h.PreviousExecutions})
}

type PluginReleaseInfo struct {
	ConfigRevision int64 `json:"config_revision"`
	RemainingMS    int64 `json:"remaining_ms"`
}

type GraphExecution struct {
	Version               int               `json:"version"`
	ExecutionID           string            `json:"execution_id"`
	Revision              uint64            `json:"revision"`
	DefinitionFingerprint string            `json:"definition_fingerprint"`
	StartNode             string            `json:"start_node,omitempty"`
	CurrentNode           string            `json:"current_node"`
	CurrentTemplate       string            `json:"current_template,omitempty"`
	VisitID               string            `json:"visit_id,omitempty"`
	Visit                 uint64            `json:"visit"`
	Attempt               *int              `json:"attempt,omitempty"`
	LastResult            *GraphResult      `json:"last_result,omitempty"`
	SelectedEdges         []GraphTransition `json:"selected_edges,omitempty"`
	Loops                 []GraphLoop       `json:"loops,omitempty"`
	Wait                  *WorkflowWait     `json:"wait,omitempty"`
	WakeCount             int               `json:"wake_count,omitempty"`
	Continuation          bool              `json:"continuation,omitempty"`
	WaitAuthority         bool              `json:"wait_authority"`
	AtEnd                 bool              `json:"at_end"`
}

type GraphLoop struct {
	NodeID    string `json:"node_id"`
	Used      int    `json:"used"`
	Max       int    `json:"max,omitempty"`
	Exhausted bool   `json:"exhausted"`
}

type GraphEvidence struct {
	ExecutionID           string            `json:"execution_id"`
	DefinitionFingerprint string            `json:"definition_fingerprint"`
	StartNode             string            `json:"start_node,omitempty"`
	NodeTemplates         map[string]string `json:"node_templates,omitempty"`
	LoopLimits            map[string]int    `json:"loop_limits,omitempty"`
	LoopCounts            map[string]int    `json:"loop_counts,omitempty"`
	Transitions           []GraphTransition `json:"transitions,omitempty"`
	Overrides             []GraphOverride   `json:"overrides,omitempty"`
	Wait                  *WorkflowWait     `json:"wait,omitempty"`
	WakeCount             int               `json:"wake_count,omitempty"`
	WaitHistory           []WorkflowWait    `json:"wait_history,omitempty"`
	Continuation          bool              `json:"continuation,omitempty"`
}

type GraphTransition struct {
	Outputs      *runoutput.Outputs `json:"outputs,omitempty"`
	From         string             `json:"from"`
	Port         string             `json:"port"`
	To           string             `json:"to"`
	LoopCount    int                `json:"loop_count,omitempty"`
	Revision     uint64             `json:"revision"`
	EvaluationID string             `json:"evaluation_id,omitempty"`
}

type GraphOverride struct {
	Kind     string `json:"kind"`
	From     string `json:"from"`
	To       string `json:"to"`
	Revision uint64 `json:"revision"`
}

type GraphResult struct {
	NodeID       string `json:"node_id"`
	VisitID      string `json:"visit_id"`
	InvocationID string `json:"invocation_id"`
	Verdict      string `json:"verdict,omitempty"`
	ExitCode     *int   `json:"exit_code,omitempty"`
	Outcome      string `json:"outcome"`
}

type WorkflowInputs struct {
	Bindings           []string     `json:"bindings"`
	DeliveryRepository string       `json:"delivery_repository,omitempty"`
	Commit             string       `json:"commit,omitempty"`
	Repository         string       `json:"repository,omitempty"`
	Worktree           string       `json:"worktree,omitempty"`
	Branch             string       `json:"branch,omitempty"`
	Producer           *GraphResult `json:"producer,omitempty"`
}

type WorkflowWait struct {
	Inputs                 *WorkflowInputs  `json:"inputs,omitempty"`
	ID                     string           `json:"id,omitempty"`
	Kind                   string           `json:"kind,omitempty"`
	Phase                  string           `json:"phase,omitempty"`
	ExecutionID            string           `json:"execution_id,omitempty"`
	NodeID                 string           `json:"node_id,omitempty"`
	VisitID                string           `json:"visit_id,omitempty"`
	InvocationID           string           `json:"invocation_id,omitempty"`
	RequestedAt            time.Time        `json:"requested_at,omitzero"`
	Until                  time.Time        `json:"until,omitzero"`
	Deadline               time.Time        `json:"deadline,omitzero"`
	NextPoll               time.Time        `json:"next_poll,omitzero"`
	Poll                   int64            `json:"poll,omitempty"`
	PollID                 string           `json:"poll_id,omitempty"`
	PollCount              int              `json:"poll_count,omitempty"`
	ProbeSummary           string           `json:"probe_summary,omitempty"`
	OutputTruncated        bool             `json:"output_truncated,omitempty"`
	Next                   string           `json:"next,omitempty"`
	Worktree               string           `json:"worktree,omitempty"`
	Repository             string           `json:"repository,omitempty"`
	Branch                 string           `json:"branch,omitempty"`
	RequiredCommit         string           `json:"required_commit,omitempty"`
	Environment            string           `json:"environment,omitempty"`
	Disarmed               bool             `json:"disarmed,omitempty"`
	Receipt                *WorkflowReceipt `json:"receipt,omitempty"`
	DeliveryCommitRequired bool             `json:"delivery_commit_required,omitempty"`
}

type WorkflowReceipt struct {
	ID          string    `json:"id,omitempty"`
	RequestID   string    `json:"request_id,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	Operator    string    `json:"operator,omitempty"`
	Commit      string    `json:"commit,omitempty"`
	Repository  string    `json:"repository,omitempty"`
	Environment string    `json:"environment,omitempty"`
	AcceptedAt  time.Time `json:"accepted_at,omitzero"`
}
