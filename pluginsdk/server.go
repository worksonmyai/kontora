package pluginsdk

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type server struct {
	plugin Plugin
	desc   pluginwire.Descriptor
	out    *pluginwire.Encoder

	mu      sync.Mutex
	pending map[string]context.CancelFunc
}

func newServer(p Plugin, out *pluginwire.Encoder) (*server, error) {
	d, err := descriptor(p)
	if err != nil {
		return nil, err
	}
	return &server{
		plugin: p, desc: d, out: out,
		pending: make(map[string]context.CancelFunc),
	}, nil
}

func (s *server) serve(in io.Reader) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dec := pluginwire.NewDecoder(in)
	var plugin *PluginContext
	for {
		m, err := dec.Decode()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case m.Method == "":
			return errors.New("plugin received a response instead of a request")
		case m.ID == nil:
			if m.Method == pluginwire.Cancel {
				s.cancel(m.Params)
			}
		case m.Method == pluginwire.Shutdown:
			cancel()
			return s.respond(m.ID, nil, nil)
		case m.Method == pluginwire.Initialize:
			next, failure := s.initialize(m.Params, plugin != nil)
			if failure == nil {
				plugin = next
			}
			if err := s.respond(m.ID, s.desc, failure); err != nil {
				return err
			}
		case plugin == nil:
			if err := s.respond(m.ID, nil, rpcError(pluginwire.InvalidParams, "initialize the plugin before sending requests")); err != nil {
				return err
			}
		default:
			if err := s.start(ctx, m, *plugin); err != nil {
				return err
			}
		}
	}
}

func (s *server) initialize(raw json.RawMessage, initialized bool) (*PluginContext, *pluginwire.Error) {
	if initialized {
		return nil, rpcError(pluginwire.InvalidParams, "plugin is already initialized")
	}
	var p pluginwire.InitializeParams
	if err := jsonv2.Unmarshal(raw, &p); err != nil {
		return nil, invalidParams(pluginwire.Initialize, err)
	}
	r := p.Protocol
	v := s.desc.Protocol
	if r.Min < 0 || r.Max < r.Min {
		return nil, rpcError(pluginwire.InvalidParams, fmt.Sprintf("invalid Kontora protocol range %d-%d; plugin protocol is %d", r.Min, r.Max, v))
	}
	if v < r.Min || v > r.Max {
		older := "Kontora is older; upgrade Kontora or rebuild the plugin against the SDK for this Kontora version"
		if v < r.Min {
			older = "the plugin is older; rebuild it against the current SDK"
		}
		return nil, rpcError(pluginwire.InvalidParams, fmt.Sprintf("Kontora supports protocol %d-%d, plugin supports protocol %d: %s", r.Min, r.Max, v, older))
	}
	return &PluginContext{
		Name: p.PluginName, InstanceName: p.InstanceName, KontoraVersion: p.KontoraVersion,
		StateDir: p.StateDir, with: p.With,
	}, nil
}

func requestKey(id json.RawMessage) string {
	if len(id) != 0 && id[0] == '"' {
		var value string
		if json.Unmarshal(id, &value) == nil {
			return `"` + value
		}
	}
	return string(id)
}

func (s *server) cancel(raw json.RawMessage) {
	var p pluginwire.CancelParams
	if jsonv2.Unmarshal(raw, &p) != nil {
		return
	}
	s.mu.Lock()
	cancel := s.pending[requestKey(p.ID)]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *server) start(parent context.Context, m pluginwire.Message, p PluginContext) error {
	key := requestKey(m.ID)
	ctx, cancel := context.WithCancel(parent)
	s.mu.Lock()
	if _, ok := s.pending[key]; ok {
		s.mu.Unlock()
		cancel()
		return errors.New("duplicate in-flight plugin request id")
	}
	s.pending[key] = cancel
	s.mu.Unlock()
	go func() {
		defer cancel()
		result, failure := s.dispatch(ctx, m, p)
		s.mu.Lock()
		delete(s.pending, key)
		s.mu.Unlock()
		_ = s.respond(m.ID, result, failure)
	}()
	return nil
}

func (s *server) dispatch(ctx context.Context, m pluginwire.Message, p PluginContext) (any, *pluginwire.Error) {
	switch m.Method {
	case pluginwire.WaitProbe:
		return s.probe(ctx, m.Params, p)
	case pluginwire.ChannelDeliver:
		return s.deliver(ctx, m.Params, p)
	case pluginwire.Doctor:
		if s.plugin.Doctor != nil {
			rows, err := s.plugin.Doctor(ctx, p)
			if err != nil {
				return nil, handlerError(err)
			}
			result := make(pluginwire.DoctorResult, 0, len(rows))
			for _, row := range rows {
				result = append(result, pluginwire.DoctorRow(row))
			}
			return result, nil
		}
	}
	return nil, rpcError(pluginwire.MethodNotFound, fmt.Sprintf("unknown plugin method %q", m.Method))
}

func (s *server) probe(ctx context.Context, raw json.RawMessage, p PluginContext) (any, *pluginwire.Error) {
	var in pluginwire.ProbeParams
	if err := jsonv2.Unmarshal(raw, &in); err != nil {
		return nil, invalidParams(pluginwire.WaitProbe, err)
	}
	typ := s.localType(in.Mode, p)
	for _, w := range s.plugin.Waits {
		if w.Mode != typ {
			continue
		}
		result, err := w.Probe(ctx, ProbeInput{
			Plugin: p, StateDir: p.StateDir, Mode: in.Mode, with: in.With,
			WaitID: in.WaitID, TicketID: in.TicketID, NodeID: in.NodeID, ExecutionID: in.ExecutionID,
			PollCount: in.PollCount, EnteredAt: in.EnteredAt, Deadline: in.Deadline,
			Worktree: in.Worktree, RepoPath: in.RepoPath, Repository: in.Repository,
			Branch: in.Branch, BaseBranch: in.BaseBranch, Commit: in.Commit,
		})
		if err != nil {
			return nil, handlerError(err)
		}
		if result.Port != "" && !slices.Contains(w.Ports, result.Port) {
			return nil, rpcError(pluginwire.InternalError, fmt.Sprintf("wait mode %q returned undeclared port %q", w.Mode, result.Port))
		}
		return pluginwire.ProbeResult{
			Port: result.Port, Summary: result.Summary, Output: result.Output,
			RetryAfter: durationString(result.RetryAfter),
		}, nil
	}
	return nil, rpcError(pluginwire.InvalidParams, fmt.Sprintf("unknown wait mode %q", in.Mode))
}

func (s *server) deliver(ctx context.Context, raw json.RawMessage, p PluginContext) (any, *pluginwire.Error) {
	var in pluginwire.DeliverParams
	if err := jsonv2.Unmarshal(raw, &in); err != nil {
		return nil, invalidParams(pluginwire.ChannelDeliver, err)
	}
	c := in.Channel
	typ := s.localType(c.Type, p)
	for _, ch := range s.plugin.Channels {
		if ch.Type != typ {
			continue
		}
		if err := ch.Deliver(ctx, Channel{
			Plugin: p, StateDir: p.StateDir, Name: c.Name, Type: c.Type, Secret: c.Secret, with: c.With,
		}, Event(in.Event)); err != nil {
			return nil, handlerError(err)
		}
		return nil, nil
	}
	return nil, rpcError(pluginwire.InvalidParams, fmt.Sprintf("unknown channel type %q", c.Type))
}

func (s *server) localType(full string, p PluginContext) string {
	prefix, name, ok := strings.Cut(full, "/")
	if ok && prefix != "" && (prefix == p.InstanceName || prefix == p.Name || prefix == s.plugin.Name) {
		return name
	}
	return full
}

func (s *server) respond(id json.RawMessage, result any, failure *pluginwire.Error) error {
	m := pluginwire.Message{JSONRPC: pluginwire.JSONRPC, ID: id, Error: failure}
	if failure == nil {
		data, err := json.Marshal(result)
		if err != nil {
			m.Error = rpcError(pluginwire.InternalError, "cannot encode plugin result")
		} else {
			m.Result = data
		}
	}
	if err := s.out.Encode(m); !errors.Is(err, pluginwire.ErrMessageTooLarge) {
		return err
	}
	m.Result = nil
	m.Error = rpcError(pluginwire.InternalError, pluginwire.ErrMessageTooLarge.Error())
	if failure != nil {
		m.Error.Code = failure.Code
		m.Error.Data = failure.Data
	}
	return s.out.Encode(m)
}

func invalidParams(method string, err error) *pluginwire.Error {
	msg := "invalid " + method + " params"
	if e, ok := errors.AsType[*jsonv2.SemanticError](err); ok && e.GoType != nil {
		expected := e.GoType.String()
		switch {
		case e.GoType == reflect.TypeFor[time.Time]():
			expected = "an RFC 3339 timestamp string"
		case e.GoType.Kind() == reflect.Struct:
			expected = "a JSON object"
		case e.GoType.Kind() == reflect.String:
			expected = "a JSON string"
		case e.GoType.Kind() == reflect.Int:
			expected = "a JSON integer"
		}
		if e.JSONPointer != "" {
			msg += fmt.Sprintf(": %q expected %s", e.JSONPointer, expected)
		} else {
			msg += ": expected " + expected
		}
	}
	return rpcError(pluginwire.InvalidParams, msg)
}

func rpcError(code int, message string) *pluginwire.Error {
	return &pluginwire.Error{Code: code, Message: message}
}
