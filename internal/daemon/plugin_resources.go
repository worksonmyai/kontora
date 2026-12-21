package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"

	"github.com/worksonmyai/kontora/internal/plugin/receipt"
	"github.com/worksonmyai/kontora/internal/plugin/worker"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) pluginReceipts() receipt.Store {
	return receipt.Store{Dir: filepath.Join(expandTilde(d.config().TicketsDir), ".plugin-requests")}
}

type resourceInstanceKey struct{}

// checkActiveFieldCaller runs under d.mu, which also guards runtime replacement
// during reload. Cancellation alone can arrive after the host starts a write.
func (d *Daemon) checkActiveFieldCaller(ctx context.Context) error {
	name, _ := ctx.Value(resourceInstanceKey{}).(string)
	r := d.pluginRuntime.Load()
	if name == "" || r == nil || !r.ActiveCaller(ctx, name) {
		return &pluginwire.ResourceError{Code: "denied", Message: "plugin caller is no longer active"}
	}
	return ctx.Err()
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
	var instance string
	if worker.AuthorizedResource(ctx, h.name, op) {
		instance = h.name
	}
	ctx = context.WithValue(ctx, resourceInstanceKey{}, instance)
	if op == "tickets.patch_fields" {
		// Receipt replays skip the mutation and its publication guard.
		r, err := pluginwire.DecodeResourceWrite(op, input)
		if err != nil {
			return nil, resourceFailure(err)
		}
		var patch web.TicketFieldPatch
		if err := r.DecodeOptions(&patch); err != nil {
			return nil, resourceFailure(err)
		}
		keys := slices.AppendSeq(patch.Unset, maps.Keys(patch.Set))
		if err := h.authorizeTicketFields(ctx, "write", keys); err != nil {
			return nil, err
		}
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
