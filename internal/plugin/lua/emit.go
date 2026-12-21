package lua

import (
	jsonv2 "encoding/json/v2"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

func (v *vm) enablePublishing(p *Plugin) {
	v.emitTopics = p.publishable
	if len(v.emitTopics) > 0 && v.credentials == nil {
		v.credentials = make(map[string]bool)
	}
}

func (v *vm) eventsModule(p *Plugin) *glua.LTable {
	module := v.L.NewTable()
	module.RawSetString("emit", v.callOnly("k.events.emit", func(L *glua.LState) int {
		req, err := v.emitRequest(L)
		if err != nil {
			return raiseResourceError(L, err)
		}
		host, ok := p.opts.Host.(pluginwire.EventPublisher)
		if !ok {
			return raiseResourceError(L, &pluginwire.ResourceError{Code: "unavailable", Message: "host does not support k.events.emit"})
		}
		markCommandEffect(L.Context())
		accepted, err := host.Emit(L.Context(), req)
		if err != nil {
			return raiseResourceError(L, err)
		}
		if accepted.EventID == "" {
			return raiseResourceError(L, &pluginwire.ResourceError{Code: "internal", Message: "missing event_id in event acceptance"})
		}
		result := L.CreateTable(0, 1)
		result.RawSetString("event_id", glua.LString(accepted.EventID))
		L.Push(result)
		return 1
	}))
	return module
}

func (v *vm) emitRequest(state *glua.LState) (pluginwire.EmitRequest, error) {
	var req pluginwire.EmitRequest
	if len(v.emitTopics) == 0 {
		return req, &pluginwire.ResourceError{Code: "denied", Message: "k.events.emit requires publish permission in an action, command or schedule"}
	}
	data, err := v.json.encode(state.Context(), state.Get(1))
	if state.GetTop() != 1 || err != nil || jsonv2.Unmarshal(data, &req, jsonv2.RejectUnknownMembers(true)) != nil {
		return req, &pluginwire.ResourceError{Code: "invalid", Message: "k.events.emit expects one object with topic, request_id and data"}
	}
	if err := req.Validate(); err != nil {
		return req, &pluginwire.ResourceError{Code: "invalid", Message: err.Error()}
	}
	contract, ok := v.emitTopics[req.Topic]
	if !ok {
		return req, &pluginwire.ResourceError{Code: "denied", Message: "k.events.emit: permission denied for topic"}
	}
	if v.containsCredential(req.RequestID) {
		return req, &pluginwire.ResourceError{Code: "invalid", Message: "request_id cannot contain credentials"}
	}
	req.Data, err = contract.ValidateData(req.Data)
	if err == nil {
		err = v.checkCredentials(req.Data)
	}
	if err != nil {
		return req, &pluginwire.ResourceError{Code: "invalid", Message: err.Error()}
	}
	return req, nil
}
