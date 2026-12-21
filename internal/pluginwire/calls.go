package pluginwire

import (
	"encoding/json"
	"time"

	"github.com/worksonmyai/kontora/internal/runoutput"
)

type PluginContext struct {
	Name           string          `json:"name"`
	Instance       string          `json:"instance"`
	KontoraVersion string          `json:"kontora_version"`
	APIVersion     int             `json:"api_version,omitempty"`
	Settings       json.RawMessage `json:"settings"`
}

type ProbeInput struct {
	Plugin             PluginContext              `json:"plugin"`
	Mode               string                     `json:"mode"`
	Settings           json.RawMessage            `json:"settings"`
	WaitID             string                     `json:"wait_id"`
	TicketID           string                     `json:"ticket_id"`
	NodeID             string                     `json:"node_id"`
	ExecutionID        string                     `json:"execution_id"`
	PollCount          int                        `json:"poll_count"`
	EnteredAt          time.Time                  `json:"entered_at"`
	Deadline           time.Time                  `json:"deadline"`
	Worktree           string                     `json:"worktree,omitempty"`
	RepoPath           string                     `json:"repo_path,omitempty"`
	Repository         string                     `json:"repository,omitempty"`
	Branch             string                     `json:"branch,omitempty"`
	BaseBranch         string                     `json:"base_branch,omitempty"`
	Commit             string                     `json:"commit,omitempty"`
	DeliveryRepository string                     `json:"delivery_repository,omitempty"`
	PreviousOutputs    *runoutput.Outputs         `json:"previous_outputs,omitempty"`
	Bindings           map[string]json.RawMessage `json:"bindings,omitempty"`
}

type ProbeResult struct {
	Port       string
	Summary    string
	Output     string
	Outputs    *runoutput.Outputs `json:"outputs,omitempty"`
	Data       json.RawMessage    `json:"data,omitempty"`
	RetryAfter time.Duration
}

type ActionInput struct {
	Plugin          PluginContext              `json:"plugin"`
	Mode            string                     `json:"mode"`
	Settings        json.RawMessage            `json:"settings"`
	TicketID        string                     `json:"ticket_id"`
	NodeID          string                     `json:"node_id"`
	ExecutionID     string                     `json:"execution_id"`
	VisitID         string                     `json:"visit_id"`
	InvocationID    string                     `json:"invocation_id"`
	Worktree        string                     `json:"worktree,omitempty"`
	RepoPath        string                     `json:"repo_path,omitempty"`
	Branch          string                     `json:"branch,omitempty"`
	BaseBranch      string                     `json:"base_branch,omitempty"`
	Commit          string                     `json:"commit,omitempty"`
	Repository      string                     `json:"repository,omitempty"`
	PreviousOutputs *runoutput.Outputs         `json:"previous_outputs,omitempty"`
	Bindings        map[string]json.RawMessage `json:"bindings,omitempty"`
}

type ActionResult struct {
	Port    string             `json:"port"`
	Summary string             `json:"summary,omitempty"`
	Output  string             `json:"output,omitempty"`
	Outputs *runoutput.Outputs `json:"outputs,omitempty"`
	Data    json.RawMessage    `json:"data,omitempty"`
}

type Channel struct {
	Plugin   PluginContext   `json:"plugin"`
	Name     string          `json:"name"`
	Type     string          `json:"type"`
	Settings json.RawMessage `json:"settings"`
	Secret   string          `json:"secret,omitempty"`
}

type CallError struct {
	Permanent  bool
	RetryAfter time.Duration
	Err        error
}

func (e *CallError) Error() string { return e.Err.Error() }
func (e *CallError) Unwrap() error { return e.Err }
