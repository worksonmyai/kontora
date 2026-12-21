package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/plugin/receipt"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) pluginReceipts() receipt.Store {
	return receipt.Store{Dir: filepath.Join(expandTilde(d.config().TicketsDir), ".plugin-requests")}
}

func (h *pluginHost) Resource(ctx context.Context, op string, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if op == "workflows.release" && ctx.Value(topicSubscriptionKey{}) == true {
		return nil, &pluginwire.ResourceError{Code: "denied", Message: "topic subscriptions cannot release waits"}
	}
	def, known := pluginwire.LookupResource(op)
	if !known {
		return nil, &pluginwire.ResourceError{Code: "invalid", Message: "unknown resource operation"}
	}
	if !def.Mutation {
		result, err := h.readResource(ctx, op, input)
		if err != nil {
			return nil, resourceFailure(err)
		}
		return result, nil
	}
	var ids struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(input, &ids); err != nil {
		return nil, &pluginwire.ResourceError{Code: "invalid", Message: "expected a request object"}
	}
	// A plugin can supply a literal request ID instead of the command ID.
	scope, err := h.d.pluginPeerScope(ctx)
	if err != nil {
		return nil, err
	}
	store := h.d.pluginReceipts()
	namespace := scope + "resource:" + h.name
	record, fresh, err := store.Begin(namespace, ids.RequestID, op, input)
	if err != nil {
		return nil, resourceFailure(err)
	}
	if !fresh {
		if record.Finished.IsZero() {
			return nil, &pluginwire.ResourceError{Code: "uncertain", Message: "request has no recorded outcome; inspect the target before retrying"}
		}
		if record.Error != nil {
			return nil, record.Error
		}
		return record.Result, nil
	}
	result, err := h.writeResource(ctx, op, input, scope)
	var failure *pluginwire.ResourceError
	if err != nil {
		failure = resourceFailure(err)
	}
	if err := store.Finish(namespace, record, result, failure); err != nil {
		return nil, &pluginwire.ResourceError{Code: "uncertain", Message: "could not save request outcome"}
	}
	if failure != nil {
		return nil, failure
	}
	return result, nil
}

func resourceFailure(err error) *pluginwire.ResourceError {
	if errors.Is(err, ticket.ErrPublished) {
		return &pluginwire.ResourceError{Code: "uncertain", Message: err.Error()}
	}
	if failure, ok := errors.AsType[*pluginwire.ResourceError](err); ok {
		return failure
	}
	code := "invalid"
	switch {
	case errors.Is(err, web.ErrTicketNotFound):
		code = "not_found"
	case errors.Is(err, web.ErrInvalidState):
		code = "conflict"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code = "uncertain"
	}
	return &pluginwire.ResourceError{Code: code, Message: err.Error()}
}
