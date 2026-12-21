package pluginwire

import (
	"strings"
	"time"
)

// DiagnosticID omits free-form metadata and detaches substrings from their
// source buffers so a short identifier cannot retain a whole script.
func DiagnosticID(s string) string {
	if !validDiagnosticID(s, "._+-") {
		return ""
	}
	return strings.Clone(s)
}

func DiagnosticPlugin(s string) string {
	if !validDiagnosticID(s, "._+- ") || strings.TrimSpace(s) != s {
		return ""
	}
	return strings.Clone(s)
}

func validDiagnosticID(s, extra string) bool {
	if s == "" || len(s) > 512 {
		return false
	}
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(extra, c) {
			continue
		}
		return false
	}
	return true
}

func DiagnosticCallback(s string) string {
	owner, id, qualified := strings.Cut(s, "/")
	if !qualified {
		return DiagnosticID(s)
	}
	if !validDiagnosticID(owner, "._+- ") || !validDiagnosticID(id, "._+-") {
		return ""
	}
	return strings.Clone(s)
}

// Trigger contains identifiers only. Callback inputs and outputs can contain secrets.
type Trigger struct {
	Plugin       string `json:"plugin"`
	Kind         string `json:"kind"`
	Callback     string `json:"callback,omitempty"`
	TicketID     string `json:"ticket_id,omitempty"`
	Workflow     string `json:"workflow,omitempty"`
	ExecutionID  string `json:"execution_id,omitempty"`
	NodeID       string `json:"node_id,omitempty"`
	InvocationID string `json:"invocation_id,omitempty"`
	WaitID       string `json:"wait_id,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	EventID      string `json:"event_id,omitempty"`
	Attempt      int    `json:"attempt,omitempty"`
}

type Reason string

const (
	OK           Reason = "ok"
	Error        Reason = "error"
	Timeout      Reason = "timeout"
	Canceled     Reason = "canceled"
	Denied       Reason = "denied"
	Unavailable  Reason = "unavailable"
	Refused      Reason = "refused"
	Uncertain    Reason = "uncertain"
	Complete     Reason = "complete"
	Failed       Reason = "failed"
	Accepted     Reason = "accepted"
	Discarded    Reason = "discarded"
	SaveFailed   Reason = "save_failed"
	Pending      Reason = "pending"
	Disarmed     Reason = "disarmed"
	Released     Reason = "released"
	Retry        Reason = "retry"
	Acknowledged Reason = "acked"
	Exhausted    Reason = "exhausted"
	Quarantined  Reason = "quarantined"
	Stopped      Reason = "stopped"
	Applied      Reason = "applied"
	Removed      Reason = "removed"
	Skipped      Reason = "skipped"
	Allowed      Reason = "allowed"
	Rejected     Reason = "rejected"
)

type Resolution struct {
	Decision Reason    `json:"decision"`
	Port     string    `json:"port,omitempty"`
	NextPoll time.Time `json:"next_poll,omitzero"`
	RetryAt  time.Time `json:"retry_at,omitzero"`
	Policy   string    `json:"policy,omitempty"`
}

type Attempt struct {
	Trigger
	Resolution
	TraceID        string    `json:"trace_id"`
	InstallID      string    `json:"install_id,omitempty"`
	Version        string    `json:"version,omitempty"`
	StartedAt      time.Time `json:"started_at"`
	ElapsedMS      float64   `json:"elapsed_ms"`
	HandlerEntered bool      `json:"handler_entered,omitempty"`
	Outcome        Reason    `json:"outcome,omitempty"`
	Failed         bool      `json:"failed"`
}

type HostOperation struct {
	Operation  string  `json:"operation"`
	DurationMS float64 `json:"duration_ms"`
	Status     Reason  `json:"status"`
	HTTPStatus int     `json:"http_status,omitempty"`
}

type Trace struct {
	Attempt
	PhasesMS    map[string]float64 `json:"phases_ms"`
	Host        []HostOperation    `json:"host"`
	HostOmitted int                `json:"host_omitted"`
}

type HistoryQuery struct {
	Plugin, TicketID, Cursor string
	Failures                 bool
	Limit                    int
}

type History struct {
	StartedAt  time.Time `json:"started_at"`
	Omitted    uint64    `json:"omitted"`
	Evicted    uint64    `json:"evicted"`
	Attempts   []Attempt `json:"attempts"`
	NextCursor string    `json:"next_cursor,omitempty"`
}
