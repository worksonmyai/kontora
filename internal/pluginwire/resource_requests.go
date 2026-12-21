package pluginwire

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
)

type GetTicketRequest struct {
	ID             string   `json:"id"`
	Source         string   `json:"source,omitempty"`
	Fields         []string `json:"fields,omitempty"`
	SchemaRevision string   `json:"schema_revision,omitempty"`
}

type ListTicketsRequest struct {
	IncludeHidden bool `json:"include_hidden,omitempty"`
}

type QueryTicketsRequest struct {
	TicketFieldQuery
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

type PatchTicketFieldsRequest struct {
	ID             string         `json:"id"`
	Source         string         `json:"source"`
	Revision       string         `json:"revision"`
	RequestID      string         `json:"request_id"`
	FieldRevision  string         `json:"field_revision"`
	SchemaRevision string         `json:"schema_revision"`
	Set            map[string]any `json:"set,omitempty"`
	Unset          []string       `json:"unset,omitempty"`
}

func (r *PatchTicketFieldsRequest) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain PatchTicketFieldsRequest
	return jsonv2.UnmarshalDecode(dec, (*plain)(r), TicketFieldNumbers(dec.Options()))
}

// Offline fixtures have no applied catalog. Validate the patch shape here;
// the daemon also validates every value against its pinned declaration.
func (r PatchTicketFieldsRequest) validate() error {
	if strings.TrimSpace(r.FieldRevision) == "" || strings.TrimSpace(r.SchemaRevision) == "" {
		return errors.New("field_revision and schema_revision are required")
	}
	if n := len(r.Set) + len(r.Unset); n == 0 || n > MaxTicketFields {
		return fmt.Errorf("specify between 1 and %d ticket fields to set or unset", MaxTicketFields)
	}
	seen := make(map[string]bool)
	for key, value := range r.Set {
		if !validTicketFieldKey(key) {
			return errors.New("expected a qualified ticket field (instance/name)")
		}
		switch value.(type) {
		case bool, string:
		case json.Number:
			if _, err := ValidateTicketFieldValue(Field{Name: "value", Type: "int"}, value); err != nil {
				return err
			}
		default:
			return errors.New("ticket fields require string, integer or boolean values")
		}
		seen[key] = true
	}
	for _, key := range r.Unset {
		if !validTicketFieldKey(key) || seen[key] {
			return errors.New("unset requires distinct qualified ticket fields not also in set")
		}
		seen[key] = true
	}
	return nil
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
