package fixture

import (
	"context"
	"encoding/json"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type fixtureHost struct{ f *Fixture }

var _ pluginwire.Host = fixtureHost{}

func (h fixtureHost) GetTicket(_ context.Context, id string) (json.RawMessage, error) {
	result, err := h.f.match("tickets.get", map[string]any{"id": id})
	return result.host, err
}

func (h fixtureHost) ListTickets(_ context.Context, options json.RawMessage) (json.RawMessage, error) {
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
