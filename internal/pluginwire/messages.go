package pluginwire

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"time"
)

const (
	Version = 1
	JSONRPC = "2.0"

	Initialize     = "initialize" // Returns a Descriptor.
	Shutdown       = "shutdown"   // Takes no params and returns null on success.
	WaitProbe      = "wait.probe"
	ChannelDeliver = "channel.deliver" // Returns null on success.
	Doctor         = "doctor"          // Takes no params.
	Cancel         = "$/cancel"
	Log            = "log"

	MethodNotFound = -32601
	InvalidParams  = -32602
	InternalError  = -32603
	HandlerError   = -32000
)

type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

type Error struct {
	Code    int        `json:"code"`
	Message string     `json:"message"`
	Data    *ErrorData `json:"data,omitempty"`
}

func (e *Error) UnmarshalJSON(raw []byte) error {
	var input struct {
		Code    *int       `json:"code"`
		Message *string    `json:"message"`
		Data    *ErrorData `json:"data"`
	}
	if err := jsonv2.Unmarshal(raw, &input); err != nil {
		return err
	}
	if input.Code == nil || input.Message == nil {
		return errors.New("plugin error requires a code and a message")
	}
	*e = Error{Code: *input.Code, Message: *input.Message, Data: input.Data}
	return nil
}

type ErrorData struct {
	Permanent  bool   `json:"permanent"`
	RetryAfter string `json:"retry_after,omitempty"`
}

type Descriptor struct {
	Protocol     int                     `json:"protocol"`
	SDK          string                  `json:"sdk"`
	Name         string                  `json:"name"`
	Version      string                  `json:"version"`
	Settings     []Field                 `json:"settings"`
	ChannelTypes []ChannelTypeDescriptor `json:"channel_types"`
	WaitModes    []WaitModeDescriptor    `json:"wait_modes"`
	Capabilities []string                `json:"capabilities"`
}

func (d *Descriptor) UnmarshalJSON(raw []byte) error {
	type descriptor Descriptor
	return jsonv2.Unmarshal(raw, (*descriptor)(d))
}

type Field struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Required  bool     `json:"required,omitempty"`
	Default   any      `json:"default,omitempty"` // Decoded numbers are json.Number.
	Enum      []string `json:"enum,omitempty"`
	Sensitive bool     `json:"sensitive,omitempty"`
	Doc       string   `json:"doc,omitempty"`
}

func (f *Field) UnmarshalJSON(raw []byte) error {
	type fields Field
	var input struct {
		fields
		Default json.RawMessage `json:"default"`
	}
	if err := jsonv2.Unmarshal(raw, &input); err != nil {
		return err
	}
	if len(input.Default) != 0 {
		dec := json.NewDecoder(bytes.NewReader(input.Default))
		dec.UseNumber()
		if err := dec.Decode(&input.fields.Default); err != nil {
			return err
		}
	}
	*f = Field(input.fields)
	return nil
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

type ProtocolRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

type InitializeParams struct {
	Protocol       ProtocolRange   `json:"protocol"`
	KontoraVersion string          `json:"kontora_version"`
	PluginName     string          `json:"plugin_name"`
	InstanceName   string          `json:"instance_name"`
	With           json.RawMessage `json:"with,omitempty"`
	StateDir       string          `json:"state_dir"`
}

type ProbeParams struct {
	Mode        string          `json:"mode"`
	With        json.RawMessage `json:"with,omitempty"`
	WaitID      string          `json:"wait_id"`
	TicketID    string          `json:"ticket_id"`
	NodeID      string          `json:"node_id"`
	ExecutionID string          `json:"execution_id"`
	PollCount   int             `json:"poll_count"`
	EnteredAt   time.Time       `json:"entered_at"`
	Deadline    time.Time       `json:"deadline"`
	Worktree    string          `json:"worktree,omitempty"`
	RepoPath    string          `json:"repo_path,omitempty"`
	Repository  string          `json:"repository,omitempty"`
	Branch      string          `json:"branch,omitempty"`
	BaseBranch  string          `json:"base_branch,omitempty"`
	Commit      string          `json:"commit,omitempty"`
}

type ProbeResult struct {
	Port       string `json:"port,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Output     string `json:"output,omitempty"`
	RetryAfter string `json:"retry_after,omitempty"`
}

type DeliverParams struct {
	Channel Channel `json:"channel"`
	Event   Event   `json:"event"`
}

type Channel struct {
	Name   string          `json:"name"`
	Type   string          `json:"type"`
	With   json.RawMessage `json:"with,omitempty"`
	Secret string          `json:"secret,omitempty"`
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

type DoctorResult []DoctorRow

type DoctorRow struct {
	Level  string `json:"level"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

type CancelParams struct {
	ID json.RawMessage `json:"id"`
}

type LogParams struct {
	Level string         `json:"level"`
	Msg   string         `json:"msg"`
	Attrs map[string]any `json:"attrs"`
}
