package worker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
)

type bridge func(string, any, any) error

type stateRequest struct {
	Op, Key        string
	Data, Previous []byte
}

type httpRequest struct {
	Method, URL, Host string
	Headers           http.Header
	Body              []byte
	Deadline          time.Time
}

func childOptions(opts *lua.Options, call func(op string, input, output any) error) {
	op := bridge(call)
	opts.Host = op
	opts.Env = []string{}
	opts.HTTPRequest = op.httpRequest
	opts.ProviderHTTP = op.providerHTTP
	opts.JobHTTP = op.providerHTTP
	opts.ProviderExec = op.providerExec
	opts.LookupEnv = func(key string) string {
		var value string
		if err := call("env", key, &value); err != nil {
			return ""
		}
		return value
	}
	opts.Credential = func(key string) (string, error) {
		var value string
		err := call("credential", key, &value)
		return value, err
	}
	opts.Exec = func(_ context.Context, req lua.ExecRequest) (lua.ExecResult, error) {
		var result lua.ExecResult
		err := call("exec", req, &result)
		return result, err
	}
	opts.State = func(_ context.Context, op, key string, data, prev json.RawMessage) (json.RawMessage, error) {
		var result []byte
		err := call("state", stateRequest{op, key, data, prev}, &result)
		return result, err
	}
}

func (b bridge) httpRequest(req *http.Request) (lua.HTTPResult, error) {
	input := httpRequest{Method: req.Method, URL: req.URL.String(), Host: req.Host, Headers: req.Header}
	input.Deadline, _ = req.Context().Deadline()
	if req.Body != nil {
		defer req.Body.Close()
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return lua.HTTPResult{}, err
		}
		input.Body = body
	}
	var response lua.HTTPResult
	err := b("http", input, &response)
	return response, err
}

func roundTrip(ctx context.Context, opts lua.Options, allowed map[string]bool, r httpRequest) (lua.HTTPResult, error) {
	if !r.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, r.Deadline)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, bytes.NewReader(r.Body))
	if err != nil || req.URL.User != nil || req.URL.Host == "" || req.URL.Host != r.Host || (req.URL.Scheme != "http" && req.URL.Scheme != "https") || !allowed["http:"+req.URL.Scheme+"://"+req.URL.Host] {
		return lua.HTTPResult{}, errDenied
	}
	req.Header = r.Headers
	transport := http.DefaultTransport
	if opts.HTTPClient != nil && opts.HTTPClient.Transport != nil {
		transport = opts.HTTPClient.Transport
	}
	// Never follow a redirect with the original destination's grant.
	result, err := lua.HTTPRoundTrip(transport, req)
	if result.Status == http.StatusSwitchingProtocols {
		return lua.HTTPResult{Status: result.Status}, errDenied
	}
	return result, err
}

var errDenied = errors.New("plugin permission denied")

func observeHost(ctx context.Context, op string, started time.Time, value any, err error) {
	collector := observe.From(ctx)
	if collector == nil {
		return
	}
	result, _ := value.(lua.HTTPResult)
	collector.Host(ctx, op, time.Since(started), hostStatus(ctx, result, err), result.Status)
}

func hostStatus(ctx context.Context, result lua.HTTPResult, err error) pluginwire.Reason {
	if err == nil {
		// The HTTP bridge preserves the status when reading the body fails.
		switch result.BodyError {
		case "":
			return pluginwire.OK
		case "context deadline exceeded", "network timeout":
			return pluginwire.Timeout
		case "context canceled":
			return pluginwire.Canceled
		default:
			return pluginwire.Error
		}
	}
	switch {
	case errors.Is(err, errDenied):
		return pluginwire.Denied
	case errors.Is(err, context.DeadlineExceeded):
		return pluginwire.Timeout
	case errors.Is(err, context.Canceled):
		return pluginwire.Canceled
	case errors.Is(err, process.ErrTerminationUncertain):
		return pluginwire.Uncertain
	}
	if network, ok := errors.AsType[net.Error](err); ok && network.Timeout() {
		return pluginwire.Timeout
	}
	if resource, ok := errors.AsType[*pluginwire.ResourceError](err); ok {
		switch resource.Code {
		case "denied":
			return pluginwire.Denied
		case "timeout":
			return pluginwire.Timeout
		case "cancelled", "canceled":
			// The resource API uses the same code for both context errors.
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return pluginwire.Timeout
			}
			return pluginwire.Canceled
		case "uncertain":
			return pluginwire.Uncertain
		case "unavailable":
			return pluginwire.Unavailable
		}
	}
	return pluginwire.Error
}

func parentCall(ctx context.Context, opts lua.Options, allowed map[string]bool, op string, input json.RawMessage) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch op {
	case "env", "credential":
		var name string
		if json.Unmarshal(input, &name) != nil || name == "" || strings.ContainsAny(name, "=\x00") || !allowed[op+":"+name] {
			return nil, errDenied
		}
		if op == "credential" && opts.Credential != nil {
			return opts.Credential(name)
		}
		lookup := opts.LookupEnv
		if lookup == nil {
			lookup = os.Getenv
		}
		return lookup(name), nil
	case "provider.http":
		return providerHTTP(ctx, opts, allowed, input, false)
	case "provider.exec":
		return providerExec(ctx, opts, allowed, input)
	case "http":
		var req httpRequest
		if err := json.Unmarshal(input, &req); err != nil {
			return nil, err
		}
		return roundTrip(ctx, opts, allowed, req)
	case "exec":
		var req lua.ExecRequest
		if json.Unmarshal(input, &req) != nil || len(req.Args) == 0 || req.StdoutTail < 0 || req.StdoutTail > 1<<20 {
			return nil, errDenied
		}
		if !allowed["exec:*"] && (!filepath.IsAbs(req.Args[0]) || !allowed["exec:"+req.Args[0]] || len(req.Env) > 0) {
			return nil, errDenied
		}
		if req.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, req.Timeout)
			defer cancel()
		}
		return opts.Execute(ctx, req)
	case "state":
		return stateCall(ctx, opts, allowed, input)
	default:
		return resourceCall(ctx, opts, allowed, op, input)
	}
}

func stateCall(ctx context.Context, opts lua.Options, allowed map[string]bool, input json.RawMessage) (any, error) {
	var req stateRequest
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, err
	}
	if (req.Op == "batch" || req.Op == "scan") && opts.StateVersion <= 0 {
		return nil, errDenied
	}
	switch req.Op {
	case "get", "scan":
		if !allowed["state.read"] {
			return nil, errDenied
		}
	case "set", "update", "delete", "batch":
		if !allowed["state.write"] || (req.Op == "update" && !allowed["state.read"]) || (req.Op != "delete" && !json.Valid(req.Data)) {
			return nil, errDenied
		}
	default:
		return nil, errDenied
	}
	data, err := opts.AccessState(ctx, req.Op, req.Key, req.Data, req.Previous)
	return []byte(data), err
}

type resourceCallKey struct{}
type resourceCaller struct{ instance, op string }

// AuthorizedResource binds a host call to the instance and operation approved
// by the parent. Neither the child nor its request data supplies this identity.
func AuthorizedResource(ctx context.Context, instance, op string) bool {
	caller, ok := ctx.Value(resourceCallKey{}).(resourceCaller)
	return ok && caller.instance == instance && caller.op == op
}

func resourceCall(ctx context.Context, opts lua.Options, allowed map[string]bool, op string, input json.RawMessage) (any, error) {
	host := opts.Host
	def, known := pluginwire.LookupResource(op)
	if !known || !def.Granted(allowed) {
		return nil, &pluginwire.ResourceError{Code: "denied", Message: op + ": permission denied"}
	}
	// The daemon records invalid writes under their request ID. The original
	// tickets.get bridge sends the ID as a string instead of an options table.
	// Record writes need the exact collection's grant before they reach the daemon.
	getByID := op == "tickets.get" && input.Kind() == '"'
	if (!def.Mutation || def.Records()) && !getByID {
		if err := def.ValidateReadOptions(input, allowed); err != nil {
			if denied, ok := errors.AsType[*pluginwire.ResourceError](err); ok {
				return nil, denied
			}
			return nil, &pluginwire.ResourceError{Code: "invalid", Message: err.Error()}
		}
	}
	if op == "tickets.create" {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(input, &fields); err != nil || fields == nil {
			return nil, &pluginwire.ResourceError{Code: "invalid", Message: "expected a ticket object"}
		}
		if raw, ok := fields["status"]; ok && !allowed["tickets.run"] {
			var status string
			if json.Unmarshal(raw, &status) != nil || (status != "" && status != "open") {
				return nil, &pluginwire.ResourceError{Code: "denied", Message: "creating a scheduled ticket requires tickets.run"}
			}
		}
		if _, ok := fields["request_id"]; !ok {
			// Authors that need to retry a creation supply their own stable ID.
			newID := rand.Text
			if generator, ok := host.(interface{ NewTicketRequestID() string }); ok {
				newID = generator.NewTicketRequestID
			}
			fields["request_id"], _ = json.Marshal(newID())
			var err error
			input, err = json.Marshal(fields)
			if err != nil {
				return nil, err
			}
		}
	}
	if host == nil {
		return nil, errors.New("daemon unavailable")
	}
	switch {
	case getByID:
		var id string
		if err := json.Unmarshal(input, &id); err != nil {
			return nil, err
		}
		return host.GetTicket(ctx, id)
	case op == "tickets.list":
		return host.ListTickets(ctx, input)
	default:
		if resources, ok := host.(pluginwire.ResourceHost); ok {
			ctx = context.WithValue(ctx, resourceCallKey{}, resourceCaller{instance: opts.Name, op: op})
			return resources.Resource(ctx, op, input)
		}
		return nil, fmt.Errorf("%s: %w", op, errDenied)
	}
}

func (b bridge) Resource(_ context.Context, op string, input json.RawMessage) (json.RawMessage, error) {
	if _, ok := pluginwire.LookupResource(op); !ok {
		return nil, errDenied
	}
	var out json.RawMessage
	err := b(op, input, &out)
	return out, err
}

func (b bridge) GetTicket(_ context.Context, id string) (json.RawMessage, error) {
	var out json.RawMessage
	err := b("tickets.get", id, &out)
	return out, err
}
func (b bridge) ListTickets(_ context.Context, options json.RawMessage) (json.RawMessage, error) {
	var out json.RawMessage
	err := b("tickets.list", options, &out)
	return out, err
}

// API 1 writes lack revision and request identity checks.
func (bridge) CreateTicket(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errDenied
}
func (bridge) AddNote(context.Context, string, string) error    { return errDenied }
func (bridge) MoveTicket(context.Context, string, string) error { return errDenied }
func (bridge) RunTicket(context.Context, string) error          { return errDenied }
func (bridge) RunAutomation(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return nil, errDenied
}
