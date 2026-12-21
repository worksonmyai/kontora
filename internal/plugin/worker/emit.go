package worker

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func (b bridge) Emit(_ context.Context, req pluginwire.EmitRequest) (pluginwire.EventAcceptance, error) {
	var accepted pluginwire.EventAcceptance
	err := b("events.emit", req, &accepted)
	return accepted, err
}

func (p *Plugin) emit(ctx context.Context, callback request, input json.RawMessage) (pluginwire.EventAcceptance, error) {
	var empty pluginwire.EventAcceptance
	invokedPublisher := callback.Method == "invoke" && (callback.Kind == "command" || callback.Kind == "schedule")
	if callback.Method != "action" && !invokedPublisher {
		return empty, &pluginwire.ResourceError{Code: "denied", Message: "events.emit: permission denied for callback"}
	}
	var req pluginwire.EmitRequest
	if jsonv2.Unmarshal(input, &req, jsonv2.RejectUnknownMembers(true)) != nil {
		return empty, &pluginwire.ResourceError{Code: "invalid", Message: "invalid events.emit request"}
	}
	if err := req.Validate(); err != nil {
		return empty, &pluginwire.ResourceError{Code: "invalid", Message: err.Error()}
	}
	contract, ok := p.topics[req.Topic]
	if !ok || !p.allowed["events.publish:"+req.Topic] {
		return empty, &pluginwire.ResourceError{Code: "denied", Message: "events.emit: permission denied for topic"}
	}
	data, err := contract.ValidateData(req.Data)
	if err != nil {
		return empty, &pluginwire.ResourceError{Code: "invalid", Message: err.Error()}
	}
	req.Data = data
	host, ok := p.opts.Host.(pluginwire.EventPublisher)
	if !ok {
		return empty, &pluginwire.ResourceError{Code: "unavailable", Message: "host does not support k.events.emit"}
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	// The parent context carries the runtime generation and trigger chain. Neither comes from Lua.
	return host.Emit(ctx, req)
}
