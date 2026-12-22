package worker

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	maxPackageFrame = 8 << 20
	maxHostReply    = 8 << 20 // A 4 MiB HTTP response grows by a third in base64.
	maxFrame        = 4 << 20
	maxHostCalls    = 512
)

// Only these options cross the process boundary. The parent keeps the grants,
// credentials, state directory and host implementations.
type setup struct {
	Files                          map[string][]byte
	Name, SourcePath               string
	CallStackSize, RegistryMaxSize int
	FixtureClock                   bool `json:",omitempty"`
}

type request struct {
	Method   string
	Log      bool
	Deadline time.Time
	Probe    *pluginwire.ProbeInput    `json:",omitempty"`
	Action   *pluginwire.ActionInput   `json:",omitempty"`
	Event    *event.Event              `json:",omitempty"`
	Plugin   *pluginwire.PluginContext `json:",omitempty"`
	Channel  *pluginwire.Channel       `json:",omitempty"`
	Delivery *pluginwire.Event         `json:",omitempty"`
	Job      *pluginwire.JobInput      `json:",omitempty"`
	Kind, ID string
	Input    json.RawMessage `json:",omitempty"`
}

type message struct {
	Type       string
	Op         string                    `json:",omitempty"`
	Refusal    string                    `json:",omitempty"`
	Data       json.RawMessage           `json:",omitempty"`
	Error      string                    `json:",omitempty"`
	Code       string                    `json:",omitempty"`
	Permanent  bool                      `json:",omitempty"`
	RetryAfter time.Duration             `json:",omitempty"`
	Reset      bool                      `json:",omitempty"`
	Resource   *pluginwire.ResourceError `json:",omitempty"`
}

func response(value any, err error) message {
	m := message{Type: "result"}
	if err == nil {
		m.Data, err = json.Marshal(value)
		if err == nil {
			return m
		}
	}
	m.Resource, _ = errors.AsType[*pluginwire.ResourceError](err)
	m.Error = err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		m.Code = "timeout"
	case errors.Is(err, context.Canceled):
		m.Code = "canceled"
	case errors.Is(err, pluginwire.ErrHookDecision):
		m.Code = "hook_decision"
	case errors.Is(err, lua.ErrInvalidDescriptor):
		m.Code = "descriptor"
	case errors.Is(err, lua.ErrStateChanged):
		m.Code = "state_changed"
	default:
		m.Code = "error"
	}
	if call, ok := errors.AsType[*pluginwire.CallError](err); ok {
		m.Permanent, m.RetryAfter = call.Permanent, call.RetryAfter
	}
	return m
}

func hostMayHaveEffect(op string) bool {
	// Only known resource reads are safe before a refusal. Provider calls can
	// take effect even if the worker never receives the response.
	def, known := pluginwire.LookupResource(op)
	return !known || def.Mutation
}

func refusalResult(id string, possibleEffect bool) message {
	if possibleEffect {
		return response(nil, errors.New("uncertain: command refused after a possible effect"))
	}
	return message{Type: "result", Refusal: id}
}

func (m message) callbackResult(req request, entered, possibleEffect bool) (message, error) {
	if m.Refusal == "" {
		if req.Method == "job" && m.Code == "" && (!entered || m.Reset || m.Error != "" || m.Resource != nil) {
			return message{}, errors.New("unexpected worker job result")
		}
		if req.Method == "invoke" && isolatedKind(req.Kind) && m.Code == "" && m.Resource == nil {
			if !entered || m.Reset || m.Error != "" {
				return message{}, fmt.Errorf("unexpected worker %s result", req.Kind)
			}
			if err := checkIsolatedResult(req.Kind, m.Data); err != nil {
				return message{}, err
			}
		}
		return m, nil
	}
	if !entered || req.Method != "invoke" || req.Kind != "command" || m.Code != "" || m.Error != "" || m.Resource != nil || m.Reset || m.Data != nil || m.Permanent || m.RetryAfter != 0 {
		return message{}, errors.New("unexpected worker refusal")
	}
	return refusalResult(m.Refusal, possibleEffect), nil
}

func (m message) result(output any) error {
	if m.Type != "result" {
		return fmt.Errorf("unexpected worker message %q", m.Type)
	}
	if m.Resource != nil {
		return m.Resource
	}
	if m.Code != "" {
		var cause error
		switch m.Code {
		case "timeout":
			cause = context.DeadlineExceeded
		case "canceled":
			cause = context.Canceled
		case "hook_decision":
			return pluginwire.ErrHookDecision
		case "descriptor":
			cause = lua.ErrInvalidDescriptor
		case "state_changed":
			cause = lua.ErrStateChanged
		}
		return &remoteError{m.Error, cause}
	}
	if output == nil {
		return nil
	}
	return json.Unmarshal(m.Data, output)
}

type remoteError struct {
	text  string
	cause error
}

func (e *remoteError) Error() string { return e.text }
func (e *remoteError) Unwrap() error { return e.cause }

func writeFrame(w io.Writer, data []byte, limit int) error {
	if len(data) == 0 || len(data) > limit {
		return fmt.Errorf("invalid worker frame size %d (limit %d)", len(data), limit)
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(data)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

func send(w io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeFrame(w, data, maxFrame)
}

func receive(r io.Reader, limit int, dst any) error {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(header[:])
	if n == 0 || uint64(n) > uint64(limit) {
		return fmt.Errorf("invalid worker frame size %d (limit %d)", n, limit)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}
