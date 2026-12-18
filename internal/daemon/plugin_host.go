package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

type pluginHost struct {
	d    *Daemon
	name string
}

type activeSubscriberKey struct{}

// Only the active subscriber can reuse the last hop. A stage hook inherits
// the plugin that queued the ticket, even when that plugin also owns the hook.
func (h *pluginHost) writeContext(ctx context.Context) (context.Context, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	chain := botTriggerChain(ctx)
	actor := "plugin:" + h.name
	if i := slices.Index(chain, actor); i >= 0 {
		if i != len(chain)-1 || ctx.Value(activeSubscriberKey{}) != h.name {
			return nil, fmt.Errorf("%w: plugin %q is already in the trigger chain", web.ErrInvalidState, h.name)
		}
		if len(chain) <= maxTriggerChainDepth {
			return ctx, nil
		}
	}
	if len(chain) >= maxTriggerChainDepth {
		return nil, fmt.Errorf("%w: trigger chain exceeds %d hops", web.ErrInvalidState, maxTriggerChainDepth)
	}
	return context.WithValue(ctx, botTriggerChainKey{}, append(slices.Clone(chain), actor)), nil
}

// Only the last actor is the writer. This also survives workflow release
// replay, which restores the accepted trigger chain, not the caller context.
func pluginWriter(ctx context.Context) string {
	// The caller that queued a stage is an ancestor, not the writer of its result.
	chain, _ := ctx.Value(botTriggerChainKey{}).([]string)
	if len(chain) == 0 {
		return ""
	}
	if name, ok := strings.CutPrefix(chain[len(chain)-1], "plugin:"); ok {
		return name
	}
	return ""
}

func (d *Daemon) pluginHost(name string) pluginwire.Host {
	return &pluginHost{d: d, name: name}
}

func (h *pluginHost) GetTicket(ctx context.Context, id string) (json.RawMessage, error) {
	if h.d.config().Plugins[h.name].Package != "" {
		input, err := json.Marshal(pluginReadTarget{ID: id})
		if err != nil {
			return nil, err
		}
		return h.readResource(ctx, "tickets.get", input)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return marshalHostResult(h.d.GetTicket(id))
}

func (h *pluginHost) ListTickets(ctx context.Context, options json.RawMessage) (json.RawMessage, error) {
	if h.d.config().Plugins[h.name].Package != "" {
		if len(options) == 0 {
			options = json.RawMessage(`{}`)
		}
		return h.readResource(ctx, "tickets.list", options)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var opts struct {
		IncludeHidden bool `json:"include_hidden"`
	}
	if len(options) != 0 {
		if err := json.Unmarshal(options, &opts); err != nil {
			return nil, fmt.Errorf("list ticket options: %w", err)
		}
	}
	return json.Marshal(h.d.ListTickets(web.ListTicketsOptions(opts)))
}

func (h *pluginHost) CreateTicket(ctx context.Context, request json.RawMessage) (json.RawMessage, error) {
	ctx, err := h.writeContext(ctx)
	if err != nil {
		return nil, err
	}
	var req web.CreateTicketRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, fmt.Errorf("create ticket request: %w", err)
	}
	if err := web.ValidateCreateTicketRequest(ctx, &req); err != nil {
		return nil, fmt.Errorf("create ticket request: %w", err)
	}
	return marshalHostResult(h.d.createTicket(ctx, req))
}

func (h *pluginHost) AddNote(ctx context.Context, id, body string) error {
	ctx, err := h.writeContext(ctx)
	if err != nil {
		return err
	}
	return h.d.addNote(ctx, id, web.AddNoteRequest{Text: body, Author: "plugin:" + h.name})
}

func (h *pluginHost) MoveTicket(ctx context.Context, id, status string) error {
	ctx, err := h.ticketControlContext(ctx, id)
	if err != nil {
		return err
	}
	return h.d.moveTicket(ctx, id, status)
}

func (h *pluginHost) RunTicket(ctx context.Context, id string) error {
	ctx, err := h.ticketControlContext(ctx, id)
	if err != nil {
		return err
	}
	return h.d.runTicketRequest(ctx, id)
}

func (h *pluginHost) ticketControlContext(ctx context.Context, id string) (context.Context, error) {
	ctx, err := h.writeContext(ctx)
	if err != nil {
		return nil, err
	}
	// The daemon takes full ticket IDs. Compare without case so the check also
	// holds on case-insensitive filesystems.
	if scope := pluginwire.ScopeFrom(ctx); scope.Ticket != "" && strings.EqualFold(scope.Ticket, id) {
		return nil, fmt.Errorf("%w: a plugin cannot move or run its own ticket %q", web.ErrInvalidState, scope.Ticket)
	}
	return ctx, nil
}

func (h *pluginHost) RunAutomation(ctx context.Context, key string, options json.RawMessage) (json.RawMessage, error) {
	ctx, err := h.writeContext(ctx)
	if err != nil {
		return nil, err
	}
	var opts struct {
		RequestID string          `json:"request_id"`
		Input     json.RawMessage `json:"input"`
	}
	if len(options) != 0 {
		if err := json.Unmarshal(options, &opts); err != nil {
			return nil, fmt.Errorf("run automation options: %w", err)
		}
	}
	return marshalHostResult(h.d.runPluginAutomation(ctx, key, opts.RequestID, opts.Input))
}

func marshalHostResult(value any, err error) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}
