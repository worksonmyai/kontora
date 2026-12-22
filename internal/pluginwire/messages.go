package pluginwire

import (
	"errors"
	"slices"
	"time"
)

type Descriptor struct {
	PackageIdentity  string                      `json:"-"`
	Name             string                      `json:"name"`
	Version          string                      `json:"version"`
	APIVersion       int                         `json:"api_version,omitempty"`
	StateVersion     int                         `json:"state_version,omitempty"`
	MinHostVersion   string                      `json:"min_host_version,omitempty"`
	RequiredFeatures []string                    `json:"required_features,omitempty"`
	Permissions      []string                    `json:"permissions,omitempty"`
	Settings         []Field                     `json:"settings"`
	TicketFields     []TicketField               `json:"ticket_fields,omitempty"`
	Collections      []CollectionDescriptor      `json:"collections,omitempty"`
	CollectionReads  map[string]Contract         `json:"collection_reads,omitempty"`
	ChannelTypes     []ChannelTypeDescriptor     `json:"channel_types"`
	WaitModes        []WaitModeDescriptor        `json:"wait_modes"`
	Actions          []ActionDescriptor          `json:"actions"`
	WebViews         []WebViewDescriptor         `json:"web_views,omitempty"`
	Events           []string                    `json:"events,omitempty"`
	Topics           map[string]Contract         `json:"topics,omitempty"`
	Commands         []CommandDescriptor         `json:"commands,omitempty"`
	Jobs             []JobDescriptor             `json:"jobs,omitempty"`
	Tools            []ToolDescriptor            `json:"tools,omitempty"`
	TelegramHandlers []TelegramHandlerDescriptor `json:"telegram_handlers,omitempty"`
	Views            []ViewDescriptor            `json:"views,omitempty"`
	Hooks            []HookDescriptor            `json:"hooks,omitempty"`
	Schedules        []ScheduleDescriptor        `json:"schedules,omitempty"`
	Subscriptions    []SubscriptionDescriptor    `json:"subscriptions,omitempty"`
	Capabilities     []string                    `json:"capabilities"`
}

func (d Descriptor) ValidateStateVersion() error {
	switch {
	case d.StateVersion < 0:
		return errors.New("state_version must be nonnegative")
	case d.StateVersion == 0:
		return nil
	case d.APIVersion != 2:
		return errors.New("state_version requires API 2")
	case !slices.Contains(d.RequiredFeatures, "state_store"):
		return errors.New("state_version requires state_store in required_features")
	}
	return nil
}

type Field struct {
	Name      string   `json:"name,omitempty"`
	Type      string   `json:"type"`
	Required  bool     `json:"required,omitempty"`
	Default   any      `json:"default,omitempty"`
	Enum      []string `json:"enum,omitempty"`
	Sensitive bool     `json:"sensitive,omitempty"`
	Doc       string   `json:"doc,omitempty"`
	Fields    []Field  `json:"fields,omitempty"`
	Items     *Field   `json:"items,omitempty"`
	Min       *int     `json:"min,omitempty"`
	Max       *int     `json:"max,omitempty"`
	MinLength *int     `json:"min_length,omitempty"`
	MaxLength *int     `json:"max_length,omitempty"`
	MinItems  *int     `json:"min_items,omitempty"`
	MaxItems  *int     `json:"max_items,omitempty"`
	Pattern   string   `json:"pattern,omitempty"`

	privateEnum [][32]byte
}

type ChannelTypeDescriptor struct {
	Type   string  `json:"type"`
	Doc    string  `json:"doc,omitempty"`
	Secret bool    `json:"secret,omitempty"`
	Fields []Field `json:"fields"`
}

type WaitModeDescriptor struct {
	Mode        string              `json:"mode"`
	Doc         string              `json:"doc,omitempty"`
	Ports       []string            `json:"ports"`
	Needs       []string            `json:"needs"`
	Inputs      []string            `json:"inputs,omitempty"`
	Produces    map[string]Contract `json:"produces,omitempty"`
	Accepts     map[string]Contract `json:"accepts,omitempty"`
	DefaultPoll string              `json:"default_poll"`
	MinPoll     string              `json:"min_poll"`
	Fields      []Field             `json:"fields"`
}

type ActionDescriptor struct {
	Name     string              `json:"name"`
	Doc      string              `json:"doc,omitempty"`
	Ports    []string            `json:"ports"`
	Inputs   []string            `json:"inputs,omitempty"`
	Produces map[string]Contract `json:"produces,omitempty"`
	Accepts  map[string]Contract `json:"accepts,omitempty"`
	Fields   []Field             `json:"fields"`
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
