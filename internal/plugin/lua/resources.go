package lua

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

func (v *vm) registerResourceModules(k *glua.LTable, p *Plugin) {
	for name, methods := range map[string][]string{
		"tickets": {
			"get", "list", "query", "create", "update", "depend", "undepend", "link", "unlink",
			"parent", "schedule", "pause", "retry", "complete_review", "note", "run",
		},
		"runs":        {"list", "get", "outputs", "activity", "cost"},
		"workflows":   {"get", "waits", "history", "release"},
		"automations": {"list", "get", "history", "run", "stop"},
		"projects":    {"list"},
		"pipelines":   {"list"},
		"agents":      {"list"},
	} {
		module := v.L.NewTable()
		k.RawSetString(name, module)
		for _, method := range methods {
			op := name + "." + method
			module.RawSetString(method, v.callOnly("k."+op, func(L *glua.LState) int {
				data, err := v.callResource(L, p.opts.Host, op)
				if err != nil {
					return raiseResourceError(L, err)
				}
				value, err := v.json.decode(L.Context(), data)
				if err != nil {
					return raiseResourceError(L, &pluginwire.ResourceError{Code: "internal", Message: "decode daemon response: " + err.Error()})
				}
				L.Push(value)
				return 1
			}))
		}
	}
}

func (v *vm) callResource(state *glua.LState, host pluginwire.Host, op string) (json.RawMessage, error) {
	if host == nil {
		return nil, &pluginwire.ResourceError{Code: "unavailable", Message: "k." + op + " is unavailable without a running daemon"}
	}
	ctx := state.Context()
	if op == "tickets.get" {
		id, ok := state.Get(1).(glua.LString)
		if !ok || state.GetTop() != 1 {
			return nil, &pluginwire.ResourceError{Code: "invalid", Message: "k.tickets.get expects a ticket id string"}
		}
		return host.GetTicket(ctx, string(id))
	}
	if op == "tickets.list" && state.GetTop() <= 1 && state.Get(1) == glua.LNil {
		return host.ListTickets(ctx, json.RawMessage(`{}`))
	}
	t, ok := state.Get(1).(*glua.LTable)
	if state.GetTop() != 1 || !ok || t.Metatable == v.json.array || t.Len() != 0 {
		return nil, &pluginwire.ResourceError{Code: "invalid", Message: "k." + op + " expects exactly one object"}
	}
	input, err := v.json.encode(ctx, t)
	if err == nil {
		err = ValidateResourceRequest(op, input)
	}
	if err != nil {
		return nil, &pluginwire.ResourceError{Code: "invalid", Message: err.Error()}
	}
	if op == "tickets.list" {
		return host.ListTickets(ctx, input)
	}
	resources, ok := host.(pluginwire.ResourceHost)
	if !ok {
		return nil, &pluginwire.ResourceError{Code: "unavailable", Message: "host does not support k." + op}
	}
	return resources.Resource(ctx, op, input)
}

// ValidateResourceRequest checks the fields shared by live and scripted resource calls.
// The daemon validates the options for each operation.
func ValidateResourceRequest(op string, input json.RawMessage) error {
	// Reject integers that Lua cannot read back before the daemon saves a request.
	value, err := unmarshalLuaJSON(input)
	if err != nil {
		return err
	}
	request, ok := value.(map[string]any)
	if !ok {
		return errors.New("must be a JSON object")
	}
	for _, key := range []string{"id", "source", "revision", "request_id"} {
		if field, ok := request[key]; ok {
			if _, ok := field.(string); !ok {
				return fmt.Errorf("invalid field %q", key)
			}
		}
	}
	if _, mutation := pluginwire.ResourcePermissions(op); mutation {
		id, supplied := request["request_id"].(string)
		if (supplied || op != "tickets.create") && strings.TrimSpace(id) == "" {
			return errors.New("request_id must be a nonempty string")
		}
	}
	return checkJSONDepth(value, jsonDepth)
}

func raiseResourceError(state *glua.LState, err error) int {
	e, ok := errors.AsType[*pluginwire.ResourceError](err)
	if !ok {
		e = &pluginwire.ResourceError{Code: "internal", Message: err.Error()}
	}
	fields := state.NewTable()
	fields.RawSetString("code", glua.LString(e.Code))
	fields.RawSetString("message", glua.LString(e.Message))
	if e.RetryAfter > 0 {
		fields.RawSetString("retry_after", glua.LString(e.RetryAfter.String()))
	}
	mt := state.NewTable()
	mt.RawSetString("__index", fields)
	mt.RawSetString("__metatable", glua.LFalse)
	mt.RawSetString("__tostring", state.NewFunction(func(L *glua.LState) int {
		L.Push(glua.LString(e.Error()))
		return 1
	}))
	// Keep the retry delay if Lua lets the error escape the callback or raises it again.
	value := state.NewUserData()
	value.Value = raisedError{message: e.Error(), retryAfter: e.RetryAfter}
	state.SetMetatable(value, mt)
	state.Error(value, 1)
	return 0
}
