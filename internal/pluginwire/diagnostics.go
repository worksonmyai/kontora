package pluginwire

import "time"

// Diagnostics describes applied runtimes, not candidates from a failed reload.
type Diagnostics struct {
	Plugins []PluginDiagnostics `json:"plugins"`
}

type ProviderDiagnostic struct {
	Methods       []string `json:"methods,omitempty"`
	Authenticated bool     `json:"authenticated,omitempty"`
	ArgumentForms int      `json:"argument_forms,omitempty"`
}

type PluginDiagnostics struct {
	Name             string   `json:"name"`
	Status           string   `json:"status"`
	ReloadErrorScope string   `json:"reload_error_scope,omitempty"`
	DeclaredName     string   `json:"declared_name,omitempty"`
	Version          string   `json:"version,omitempty"`
	APIVersion       int      `json:"api_version"`
	InstallID        string   `json:"install_id,omitempty"`
	SourceSHA256     string   `json:"source_sha256,omitempty"`
	Permissions      []string `json:"permissions"`
	Grants           []string `json:"grants"`

	Events        []string                      `json:"events,omitempty"`
	Subscriptions []DiagnosticSubscription      `json:"subscriptions,omitempty"`
	QueueDrops    []QueueDrop                   `json:"queue_drops,omitempty"`
	Providers     map[string]ProviderDiagnostic `json:"providers,omitempty"`

	Calls             int64 `json:"calls"`
	Errors            int64 `json:"errors"`
	Timeouts          int64 `json:"timeouts"`
	WorkerResets      int64 `json:"worker_resets"`
	EventsDropped     int64 `json:"events_dropped"`
	Retries           int64 `json:"retries"`
	UncertainCommands int64 `json:"uncertain_commands"`
	ViewFailures      int64 `json:"view_failures"`

	// Queue age includes in-flight deliveries and those waiting for backoff.
	QueueAgeSeconds float64         `json:"queue_age_seconds"`
	Pending         int64           `json:"pending"`
	Failed          int64           `json:"failed"`
	Quarantined     int64           `json:"quarantined"`
	Logs            []DiagnosticLog `json:"logs"`
}

type DiagnosticSubscription struct {
	ID      string `json:"id"`
	Event   string `json:"event,omitempty"`
	Topic   string `json:"topic,omitempty"`
	Durable bool   `json:"durable"`
}

// A historical count belongs to a queue no longer used for best-effort delivery.
type QueueDrop struct {
	Queue      string `json:"queue"`
	Dropped    int64  `json:"dropped"`
	Historical bool   `json:"historical"`
}

// DiagnosticLog contains host-generated summaries only. Lua output, request
// data and raw errors can contain credentials and never enter this log.
type DiagnosticLog struct {
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}
