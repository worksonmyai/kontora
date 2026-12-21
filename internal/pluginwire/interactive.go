package pluginwire

import "encoding/json"

// The zero value requests a catalog refresh. Only the connection identifies the owner.
type PluginChange struct {
	Kind   string `json:"kind,omitempty"`
	Plugin string `json:"plugin,omitempty"`
}

type PluginCatalog struct {
	Board          string              `json:"board"`
	Revision       string              `json:"revision"`
	TargetRevision string              `json:"target_revision,omitempty"`
	Commands       []CommandDescriptor `json:"commands"`
	Views          []ViewDescriptor    `json:"views"`
	Forms          []SettingsForm      `json:"forms"`
	ReportCommands []string            `json:"-"`
	Packages       []PeerPackage       `json:"-"` // Only peer catalogs expose package versions.
}

type SettingsForm struct {
	ID     string  `json:"id"`
	Kind   string  `json:"kind"`
	Fields []Field `json:"fields"`
}

type CommandRequest struct {
	Features       []string           `json:"features,omitempty"`
	Board          string             `json:"board"`
	Revision       string             `json:"revision"`
	Source         string             `json:"source"`
	Ticket         string             `json:"ticket,omitempty"`
	TargetRevision string             `json:"target_revision,omitempty"`
	Command        string             `json:"command"`
	RequestID      string             `json:"request_id"`
	Confirmed      bool               `json:"confirmed,omitempty"`
	Args           json.RawMessage    `json:"args,omitempty"`
	Inspection     *ControlInspection `json:"inspection,omitempty"`
}

// ControlInspection keeps the tickets from the original view request separate from the control's bound target.
type ControlInspection struct {
	Page     *ViewPage `json:"page,omitempty"`
	ReportID string    `json:"report_id,omitempty"`
	View     string    `json:"view"`
	Tickets  []string  `json:"tickets,omitempty"`
	Control  Component `json:"control"`
}

type CommandRefusal struct{ ID string }

func (r *CommandRefusal) Error() string { return "command refused: " + r.ID }

func (r *CommandRefusal) Public(c CommandDescriptor) *ResourceError {
	if message := c.Refusals[r.ID]; message != "" {
		return &ResourceError{Code: "refused", Message: message}
	}
	return &ResourceError{Code: "uncertain", Message: "command returned an undeclared refusal"}
}

type CommandResponse struct {
	RequestID string          `json:"request_id"`
	Status    string          `json:"status"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *ResourceError  `json:"error,omitempty"`
}

type PageQuery struct {
	Text    string `json:"text,omitempty"`
	Project string `json:"project,omitempty"`
	Status  string `json:"status,omitempty"`
	Sort    string `json:"sort,omitempty"`
	Cursor  string `json:"cursor,omitempty"`
}

type ViewPage struct {
	Query    PageQuery `json:"query"`
	Next     string    `json:"next,omitempty"`
	Snapshot string    `json:"snapshot"`
	Total    int       `json:"total"`
}

type ViewRequest struct {
	Features []string   `json:"features,omitempty"`
	Query    *PageQuery `json:"query,omitempty"`
	ReportID string     `json:"report_id,omitempty"`
	Board    string     `json:"board"`
	Revision string     `json:"revision"`
	Source   string     `json:"source"`
	View     string     `json:"view"`
	Tickets  []string   `json:"tickets,omitempty"`
}

type ViewModel struct {
	ExpiresAt  int64       `json:"expires_at,omitempty"` // Absolute Unix seconds, not a TTL from render time.
	Components []Component `json:"components"`
}

// ViewResponse keeps host revisions out of the model Lua can return.
type ViewResponse struct {
	Page            *ViewPage         `json:"page,omitempty"`
	ExpiresAt       int64             `json:"expires_at,omitempty"`
	Components      []Component       `json:"components"`
	TargetRevisions map[string]string `json:"target_revisions,omitempty"`
}

type DiffLine struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type Component struct {
	ReportBinding  string              `json:"report_binding,omitempty"`
	Type           string              `json:"type"`
	Label          string              `json:"label,omitempty"`
	Text           string              `json:"text,omitempty"`
	Value          string              `json:"value,omitempty"`
	Tone           string              `json:"tone,omitempty"`
	Ticket         string              `json:"ticket,omitempty"`
	Command        string              `json:"command,omitempty"`
	URL            string              `json:"url,omitempty"`
	Columns        []string            `json:"columns,omitempty"`
	Lines          []DiffLine          `json:"lines,omitempty"`
	Rows           [][]string          `json:"rows,omitempty"`
	Actions        []Component         `json:"actions,omitempty"`
	Searchable     bool                `json:"searchable,omitempty"`
	Sortable       bool                `json:"sortable,omitempty"`
	PageSize       int                 `json:"page_size,omitempty"`
	Row            int                 `json:"row,omitempty"` // One-based index before filtering or sorting.
	Preset         map[string]any      `json:"preset,omitempty"`
	Choices        map[string][]string `json:"choices,omitempty"`
	DisabledReason string              `json:"disabled_reason,omitempty"`
	Tickets        []string            `json:"tickets,omitempty"`
	Children       []Component         `json:"children,omitempty"`
}
