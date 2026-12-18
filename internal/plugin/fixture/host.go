package fixture

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type fixtureHost struct{ f *Fixture }

var _ pluginwire.Host = fixtureHost{}
var _ pluginwire.ResourceHost = fixtureHost{}

// Count expectations across steps so two identical drafts still get distinct IDs.
func ticketRequestID(index int) string { return fmt.Sprintf("fixture-%d", index) }

func (h fixtureHost) NewTicketRequestID() string {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	return ticketRequestID(h.f.offset + h.f.next + 1)
}

func (h fixtureHost) Resource(_ context.Context, op string, input json.RawMessage) (json.RawMessage, error) {
	result, err := h.f.match(op, input)
	return result.host, err
}

func resourceResult(raw json.RawMessage) (outcome, error) {
	return outcome{host: raw}, lua.ValidateJSONValue(raw)
}

func parseResourceError(raw json.RawMessage) (*pluginwire.ResourceError, error) {
	var input struct {
		Code       string          `json:"code"`
		Message    string          `json:"message"`
		RetryAfter json.RawMessage `json:"retry_after"`
	}
	if err := jsonv2.Unmarshal(raw, &input, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	if input.Code == "" || input.Message == "" {
		return nil, errors.New("code and message must be nonempty strings")
	}
	result := &pluginwire.ResourceError{Code: input.Code, Message: input.Message}
	if input.RetryAfter != nil {
		var delay string
		if err := jsonv2.Unmarshal(input.RetryAfter, &delay); err != nil {
			return nil, err
		}
		after, err := time.ParseDuration(delay)
		if err != nil || after < 0 {
			return nil, errors.New("retry_after must be a nonnegative duration string")
		}
		result.RetryAfter = after
	}
	return result, nil
}

func (h fixtureHost) GetTicket(_ context.Context, id string) (json.RawMessage, error) {
	result, err := h.f.match("tickets.get", map[string]any{"id": id})
	return result.host, err
}

func (h fixtureHost) ListTickets(ctx context.Context, options json.RawMessage) (json.RawMessage, error) {
	if h.f.version == 2 {
		return h.Resource(ctx, "tickets.list", options)
	}
	result, err := h.f.match("tickets.list", map[string]any{"options": options})
	return result.host, err
}

func (h fixtureHost) CreateTicket(_ context.Context, request json.RawMessage) (json.RawMessage, error) {
	result, err := h.f.match("tickets.create", map[string]any{"request": request})
	return result.host, err
}

func (h fixtureHost) AddNote(_ context.Context, id, body string) error {
	_, err := h.f.match("tickets.note", map[string]any{"id": id, "body": body})
	return err
}

func (h fixtureHost) MoveTicket(_ context.Context, id, status string) error {
	_, err := h.f.match("tickets.move", map[string]any{"id": id, "status": status})
	return err
}

func (h fixtureHost) RunTicket(_ context.Context, id string) error {
	_, err := h.f.match("tickets.run", map[string]any{"id": id})
	return err
}

func (h fixtureHost) RunAutomation(_ context.Context, key string, options json.RawMessage) (json.RawMessage, error) {
	result, err := h.f.match("automations.run", map[string]any{"key": key, "options": options})
	return result.host, err
}
