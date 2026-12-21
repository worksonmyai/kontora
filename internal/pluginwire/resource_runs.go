package pluginwire

import (
	"time"

	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type RunInfo struct {
	Verdict               string                `json:"verdict,omitempty"`
	NextStep              string                `json:"next_step,omitempty"`
	Outputs               *runoutput.Outputs    `json:"outputs,omitempty"`
	Continuation          bool                  `json:"continuation,omitempty"`
	WorkflowExecutionID   string                `json:"workflow_execution_id,omitempty"`
	NodeVisitID           string                `json:"node_visit_id,omitempty"`
	DefinitionFingerprint string                `json:"definition_fingerprint,omitempty"`
	Template              string                `json:"template,omitempty"`
	VisitAttempt          int                   `json:"visit_attempt,omitempty"`
	Imported              bool                  `json:"imported,omitempty"`
	RunOutcome            string                `json:"run_outcome,omitempty"`
	OutcomeReason         string                `json:"outcome_reason,omitempty"`
	InvocationID          string                `json:"invocation_id,omitempty"`
	Stage                 string                `json:"stage"`
	Agent                 string                `json:"agent,omitempty"`
	Model                 string                `json:"model,omitempty"`
	Effort                string                `json:"effort,omitempty"`
	ExitCode              int                   `json:"exit_code"`
	Run                   int                   `json:"run"`
	StartedAt             *time.Time            `json:"started_at,omitempty"`
	CompletedAt           *time.Time            `json:"completed_at,omitempty"`
	Summary               string                `json:"summary,omitempty"`
	Kind                  string                `json:"kind,omitempty"`
	SessionReused         bool                  `json:"session_reused,omitempty"`
	Action                *ticket.ActionHistory `json:"action,omitempty"`
}

type ActivityInfo struct {
	Source           string        `json:"source"`
	Stage            string        `json:"stage"`
	Run              int           `json:"run"`
	Stale            bool          `json:"stale,omitempty"`
	Live             bool          `json:"live,omitempty"`
	Offset           int           `json:"offset,omitempty"`
	PriorReads       int           `json:"prior_reads,omitempty"`
	DeferredResults  []int         `json:"deferred_results,omitempty"`
	StepStart        int           `json:"step_start,omitempty"`
	ContentStart     int64         `json:"content_start,omitempty"`
	ContentSize      int64         `json:"content_size,omitempty"`
	ContentTruncated bool          `json:"content_truncated,omitempty"`
	Tape             *ActivityTape `json:"tape,omitempty"`
}

type ActivityTape struct {
	Version       int                   `json:"version"`
	Agent         string                `json:"agent"`
	Model         string                `json:"model,omitempty"`
	Totals        TokenUsage            `json:"totals"`
	ModelUsage    map[string]TokenUsage `json:"model_usage,omitempty"`
	UsageRevision int                   `json:"usage_revision,omitempty"`
	Partial       []string              `json:"partial,omitempty"`
	Truncated     bool                  `json:"truncated,omitempty"`
	Events        []ActivityEvent       `json:"events"`
}

type ActivityEvent struct {
	Time        *time.Time  `json:"time,omitempty"`
	Kind        string      `json:"kind"`
	Tool        string      `json:"tool,omitempty"`
	Model       string      `json:"model,omitempty"`
	ResultState string      `json:"result_state,omitempty"`
	IsError     bool        `json:"is_error,omitempty"`
	Usage       *TokenUsage `json:"usage,omitempty"`
}

type TokenUsage struct {
	Input       int `json:"input"`
	Output      int `json:"output"`
	CacheCreate int `json:"cache_create"`
	CacheRead   int `json:"cache_read"`
}

type TicketCostInfo struct {
	ID          string      `json:"id"`
	CostUSD     *string     `json:"cost_usd" nullable:"true"`
	PricedRuns  int         `json:"priced_runs"`
	TrackedRuns int         `json:"tracked_runs"`
	Stages      []StageCost `json:"stages"`
	Runs        []RunCost   `json:"runs"`
}

type StageCost struct {
	Name        string  `json:"name"`
	CostUSD     *string `json:"cost_usd" nullable:"true"`
	PricedRuns  int     `json:"priced_runs"`
	TrackedRuns int     `json:"tracked_runs"`
}

type RunCost struct {
	HistoryIndex  *int    `json:"history_index" nullable:"true"`
	Stage         string  `json:"stage"`
	Run           int     `json:"run"`
	Model         string  `json:"model,omitempty"`
	ModelSource   string  `json:"model_source,omitempty"`
	ResolvedModel string  `json:"resolved_model,omitempty"`
	SidecarModel  string  `json:"sidecar_model,omitempty"`
	HistoryModel  string  `json:"history_model,omitempty"`
	CostUSD       *string `json:"cost_usd" nullable:"true"`
}
