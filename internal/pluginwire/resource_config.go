package pluginwire

import (
	"errors"
	"time"
)

type AutomationInfo struct {
	Source     string         `json:"source"`
	ID         string         `json:"id"`
	Key        string         `json:"key"`
	Name       string         `json:"name"`
	Revision   string         `json:"revision"`
	Project    string         `json:"project"`
	Agent      string         `json:"agent"`
	Enabled    bool           `json:"enabled"`
	Running    bool           `json:"running"`
	Schedule   string         `json:"schedule"`
	Timezone   string         `json:"timezone"`
	Next       time.Time      `json:"next,omitzero"`
	CurrentRun *AutomationRun `json:"current_run,omitempty"`
	LastRun    *AutomationRun `json:"last_run,omitempty"`
}

type AutomationRun struct {
	Source       string    `json:"source"`
	AutomationID string    `json:"automation_id"`
	N            uint64    `json:"n"`
	Revision     string    `json:"revision"`
	InvocationID string    `json:"invocation_id"`
	Phase        string    `json:"phase"`
	Outcome      string    `json:"outcome"`
	Trigger      string    `json:"trigger"`
	AcceptedAt   time.Time `json:"accepted_at"`
	StartedAt    time.Time `json:"started_at,omitzero"`
	CompletedAt  time.Time `json:"completed_at,omitzero"`
	ExitCode     *int      `json:"exit_code,omitempty"`
	Cost         *string   `json:"cost,omitempty"`
}

type AgentInfo struct {
	Name   string `json:"name"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

type ProjectInfo struct {
	ReviewEvidence    bool     `json:"review_evidence"`
	GitHubRepo        string   `json:"github_repo,omitempty"`
	Name              string   `json:"name"`
	Path              string   `json:"path"`
	ResolvedPath      string   `json:"resolved_path"`
	Pipeline          string   `json:"pipeline"`
	EpicChildPipeline string   `json:"epic_child_pipeline"`
	Agent             string   `json:"agent"`
	BranchPrefix      string   `json:"branch_prefix,omitempty"`
	NotifyChannels    []string `json:"notify_channels,omitempty"`
	Notify            []string `json:"notify,omitzero"`
}

// The host redacts pipeline inputs but preserves the inputs key for API 2.
type JSONNull struct{}

func (JSONNull) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

func (*JSONNull) UnmarshalJSON(data []byte) error {
	if string(data) != "null" {
		return errors.New("expected JSON null")
	}
	return nil
}

type PipelineInfo struct {
	GraphDefinition *GraphDefinition `json:"graph_definition,omitempty"`
	Name            string           `json:"name"`
	Stages          []string         `json:"stages"`
	StageAgents     []string         `json:"stage_agents,omitempty"`
	MaxRetries      []int            `json:"max_retries,omitempty"`
	DefaultAgent    string           `json:"default_agent,omitempty"`
	Inputs          JSONNull         `json:"inputs"`
	Pushes          bool             `json:"pushes"`
}

type GraphDefinition struct {
	Version int         `json:"version"`
	Entry   string      `json:"entry"`
	Nodes   []GraphNode `json:"nodes"`
	Edges   []GraphEdge `json:"edges"`
}

type GraphNode struct {
	ID           string     `json:"id"`
	Type         string     `json:"type"`
	Template     string     `json:"template,omitempty"`
	Agent        string     `json:"agent,omitempty"`
	Verdicts     []string   `json:"verdicts,omitempty"`
	Timeout      string     `json:"timeout,omitempty"`
	Max          int        `json:"max,omitempty"`
	Status       string     `json:"status,omitempty"`
	Wake         *GraphWake `json:"wake,omitempty"`
	Mode         string     `json:"mode,omitempty"`
	Poll         string     `json:"poll,omitempty"`
	Environment  string     `json:"environment,omitempty"`
	Handoff      string     `json:"handoff,omitempty"`
	FinalOutcome bool       `json:"final_outcome,omitempty"`
}

type GraphWake struct {
	Max          int    `json:"max"`
	CheckTimeout string `json:"check_timeout"`
}

type GraphEdge struct {
	From GraphPort `json:"from"`
	To   string    `json:"to"`
}

type GraphPort struct {
	Node string `json:"node"`
	Port string `json:"port"`
}
