// Package pluginsdk defines Kontora plugins that run in a separate process.
// Settings use tagged fields on a flat struct. For example,
// kontora:"mode,enum=fast|slow,default=fast" declares the mode setting.
// Separate tag options with commas. Use | between items in a string_list default
// and between enum choices. Option values cannot contain commas. List items and
// enum choices cannot contain |. Use the doc tag for field help.
// Kontora validates settings and applies defaults before it sends them to the SDK.
package pluginsdk

import (
	"context"
	"encoding/json"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type Plugin struct {
	Name     string
	Version  string
	Settings any
	Waits    []WaitMode
	Channels []ChannelType
	Doctor   func(context.Context, PluginContext) ([]DoctorRow, error)
}

type WaitMode struct {
	Mode        string
	Doc         string
	Ports       []string
	Needs       Needs
	DefaultPoll time.Duration
	MinPoll     time.Duration
	Settings    any
	Probe       func(context.Context, ProbeInput) (ProbeResult, error)
}

type Needs uint8

const (
	NeedWorktree Needs = 1 << iota
	NeedCommit
)

type ChannelType struct {
	Type     string
	Doc      string
	Secret   bool
	Settings any
	Deliver  func(context.Context, Channel, Event) error
}

type PluginContext struct {
	Name           string
	InstanceName   string
	KontoraVersion string
	StateDir       string
	with           json.RawMessage
}

func (p PluginContext) Settings(dst any) error { return decodeSettings(p.with, dst) }

type ProbeInput struct {
	Plugin      PluginContext
	StateDir    string
	Mode        string
	WaitID      string
	TicketID    string
	NodeID      string
	ExecutionID string
	PollCount   int
	EnteredAt   time.Time
	Deadline    time.Time
	Worktree    string
	RepoPath    string
	Repository  string
	Branch      string
	BaseBranch  string
	Commit      string
	with        json.RawMessage
}

func (p ProbeInput) Settings(dst any) error { return decodeSettings(p.with, dst) }

type ProbeResult struct {
	Port       string
	Summary    string
	Output     string
	RetryAfter time.Duration
}

type Channel struct {
	Plugin   PluginContext
	StateDir string
	Name     string
	Type     string
	Secret   string
	with     json.RawMessage
}

func (c Channel) Settings(dst any) error { return decodeSettings(c.with, dst) }

type Event pluginwire.Event

type DoctorRow pluginwire.DoctorRow
