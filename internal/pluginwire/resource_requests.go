package pluginwire

import "encoding/json"

type GetTicketRequest struct {
	ID string `json:"id"`
}

type ListTicketsRequest struct {
	IncludeHidden bool `json:"include_hidden,omitempty"`
}

type QueryTicketsRequest struct {
	Source  string   `json:"source,omitempty"`
	Text    string   `json:"text,omitempty"`
	Column  string   `json:"column,omitempty"`
	Project string   `json:"project,omitempty"`
	Agent   string   `json:"agent,omitempty"`
	Epic    string   `json:"epic,omitempty"`
	Flags   []string `json:"flags,omitempty"`
	Limit   int      `json:"limit,omitempty"`
	Cursor  string   `json:"cursor,omitempty"`
}

type ReadRequest struct {
	ID     string `json:"id"`
	Source string `json:"source,omitempty"`
}

type ListRequest struct {
	Source string `json:"source,omitempty"`
}

type RunRequest struct {
	ID           string `json:"id"`
	Source       string `json:"source,omitempty"`
	Stage        string `json:"stage,omitempty"`
	Run          *int   `json:"run,omitempty"`
	InvocationID string `json:"invocation_id,omitempty"`
}

type CreateTicketRequest struct {
	Source         string                     `json:"source,omitempty"`
	RequestID      string                     `json:"request_id,omitempty"`
	Title          string                     `json:"title,omitempty"`
	Path           string                     `json:"path,omitempty"`
	Pipeline       string                     `json:"pipeline,omitempty"`
	Agent          string                     `json:"agent,omitempty"`
	Status         string                     `json:"status,omitempty"`
	Body           string                     `json:"body,omitempty"`
	Branch         string                     `json:"branch,omitempty"`
	BaseBranch     string                     `json:"base_branch,omitempty"`
	Template       string                     `json:"template,omitempty"`
	Inputs         map[string]json.RawMessage `json:"inputs,omitempty"`
	Kind           string                     `json:"kind,omitempty"`
	Parent         string                     `json:"parent,omitempty"`
	Notify         []string                   `json:"notify,omitzero"`
	NotifyChannels []string                   `json:"notify_channels,omitzero"`
}

type WriteRequest struct {
	ID        string `json:"id"`
	Source    string `json:"source"`
	Revision  string `json:"revision"`
	RequestID string `json:"request_id"`
}

type UpdateTicketRequest struct {
	ID             string                     `json:"id"`
	Source         string                     `json:"source"`
	Revision       string                     `json:"revision"`
	RequestID      string                     `json:"request_id"`
	Body           *string                    `json:"body,omitempty"`
	Description    *string                    `json:"description,omitempty"`
	Pipeline       *string                    `json:"pipeline,omitempty"`
	Path           *string                    `json:"path,omitempty"`
	Agent          *string                    `json:"agent,omitempty"`
	Branch         *string                    `json:"branch,omitempty"`
	BaseBranch     *string                    `json:"base_branch,omitempty"`
	Inputs         map[string]json.RawMessage `json:"inputs,omitzero"`
	Notify         []string                   `json:"notify,omitzero"`
	NotifyChannels []string                   `json:"notify_channels,omitzero"`
}

type NoteRequest struct {
	ID        string `json:"id"`
	Source    string `json:"source"`
	Revision  string `json:"revision"`
	RequestID string `json:"request_id"`
	Text      string `json:"text,omitempty"`
	Body      string `json:"body,omitempty"`
	Parent    string `json:"parent,omitempty"`
}

type RelationRequest struct {
	ID        string   `json:"id"`
	Source    string   `json:"source"`
	Revision  string   `json:"revision"`
	RequestID string   `json:"request_id"`
	Related   []string `json:"related"`
}

type ParentRequest struct {
	ID        string `json:"id"`
	Source    string `json:"source"`
	Revision  string `json:"revision"`
	RequestID string `json:"request_id"`
	Parent    string `json:"parent"`
}

type ScheduleTicketRequest struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	Revision    string `json:"revision"`
	RequestID   string `json:"request_id"`
	ScheduledAt string `json:"scheduled_at,omitempty"`
	Clear       bool   `json:"clear,omitempty"`
}

type ReleaseRequest struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	Revision    string `json:"revision"`
	RequestID   string `json:"request_id"`
	ExecutionID string `json:"execution_id"`
	WaitID      string `json:"wait_id"`
	Port        string `json:"port,omitempty"`
	Reason      string `json:"reason"`
}

type RunAutomationRequest struct {
	ID        string `json:"id"`
	Source    string `json:"source"`
	Revision  string `json:"revision"`
	RequestID string `json:"request_id"`
	Input     any    `json:"input,omitempty"`
}

type StopAutomationRequest struct {
	ID        string `json:"id"`
	Source    string `json:"source"`
	Revision  string `json:"revision"`
	RequestID string `json:"request_id"`
	N         uint64 `json:"n"`
}
