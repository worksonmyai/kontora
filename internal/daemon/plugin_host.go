package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

type pluginHost struct {
	d    *Daemon
	name string
}

type pluginWriterKey struct{}

func (h *pluginHost) writeContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, pluginWriterKey{}, h.name)
}

func pluginWriter(ctx context.Context) string {
	name, _ := ctx.Value(pluginWriterKey{}).(string)
	return name
}

func (d *Daemon) pluginHost(name string) pluginwire.Host {
	return &pluginHost{d: d, name: name}
}

func (h *pluginHost) GetTicket(ctx context.Context, id string) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return marshalHostResult(h.d.GetTicket(id))
}

func (h *pluginHost) ListTickets(ctx context.Context, options json.RawMessage) (json.RawMessage, error) {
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
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var req web.CreateTicketRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, fmt.Errorf("create ticket request: %w", err)
	}
	if err := web.ValidateCreateTicketRequest(ctx, &req); err != nil {
		return nil, fmt.Errorf("create ticket request: %w", err)
	}
	return marshalHostResult(h.d.createTicket(h.writeContext(ctx), req))
}

func (h *pluginHost) AddNote(ctx context.Context, id, body string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.d.addNote(h.writeContext(ctx), id, web.AddNoteRequest{Text: body, Author: "plugin:" + h.name})
}

func (h *pluginHost) MoveTicket(ctx context.Context, id, status string) error {
	if err := checkPluginTicketControl(ctx, id); err != nil {
		return err
	}
	return h.d.moveTicket(h.writeContext(ctx), id, status)
}

func (h *pluginHost) RunTicket(ctx context.Context, id string) error {
	if err := checkPluginTicketControl(ctx, id); err != nil {
		return err
	}
	return h.d.runTicketRequest(h.writeContext(ctx), id)
}

func checkPluginTicketControl(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The daemon takes full ticket IDs. Compare without case so the check also
	// holds on case-insensitive filesystems.
	if scope := pluginwire.ScopeFrom(ctx); scope.Ticket != "" && strings.EqualFold(scope.Ticket, id) {
		return fmt.Errorf("%w: a plugin cannot move or run its own ticket %q", web.ErrInvalidState, scope.Ticket)
	}
	return nil
}

func (h *pluginHost) RunAutomation(ctx context.Context, key string, options json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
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
	return marshalHostResult(h.d.runPluginAutomation(ctx, key, opts.RequestID, opts.Input, h.name))
}

func marshalHostResult(value any, err error) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}
