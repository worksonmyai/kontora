package pluginwire

import "time"

type Descriptor struct {
	Name         string                  `json:"name"`
	Version      string                  `json:"version"`
	APIVersion   int                     `json:"api_version,omitempty"`
	Settings     []Field                 `json:"settings"`
	ChannelTypes []ChannelTypeDescriptor `json:"channel_types"`
	WaitModes    []WaitModeDescriptor    `json:"wait_modes"`
	Actions      []ActionDescriptor      `json:"actions"`
	WebViews     []WebViewDescriptor     `json:"web_views,omitempty"`
	Events       []string                `json:"events,omitempty"`
	Capabilities []string                `json:"capabilities"`
}

type Field struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Required  bool     `json:"required,omitempty"`
	Default   any      `json:"default,omitempty"`
	Enum      []string `json:"enum,omitempty"`
	Sensitive bool     `json:"sensitive,omitempty"`
	Doc       string   `json:"doc,omitempty"`
}

type ChannelTypeDescriptor struct {
	Type   string  `json:"type"`
	Doc    string  `json:"doc,omitempty"`
	Secret bool    `json:"secret,omitempty"`
	Fields []Field `json:"fields"`
}

type WaitModeDescriptor struct {
	Mode        string   `json:"mode"`
	Doc         string   `json:"doc,omitempty"`
	Ports       []string `json:"ports"`
	Needs       []string `json:"needs"`
	DefaultPoll string   `json:"default_poll"`
	MinPoll     string   `json:"min_poll"`
	Fields      []Field  `json:"fields"`
}

type ActionDescriptor struct {
	Name   string   `json:"name"`
	Doc    string   `json:"doc,omitempty"`
	Ports  []string `json:"ports"`
	Fields []Field  `json:"fields"`
}

type WebViewDescriptor struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

type Event struct {
	Kind      string    `json:"kind"`
	Ticket    string    `json:"ticket"`
	From      string    `json:"from,omitempty"`
	To        string    `json:"to"`
	At        time.Time `json:"at"`
	Title     string    `json:"title,omitempty"`
	Stage     string    `json:"stage,omitempty"`
	Branch    string    `json:"branch,omitempty"`
	RepoPath  string    `json:"repo_path,omitempty"`
	Project   string    `json:"project,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	LastError string    `json:"last_error,omitempty"`
	Question  string    `json:"question,omitempty"`
	Text      string    `json:"text"`
}

type DoctorRow struct {
	Level  string `json:"level"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
}
