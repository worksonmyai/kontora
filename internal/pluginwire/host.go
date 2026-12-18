package pluginwire

import (
	"context"
	"encoding/json"
	"time"
)

type ResourceHost interface {
	Resource(ctx context.Context, op string, input json.RawMessage) (json.RawMessage, error)
}

type ResourceError struct {
	Code       string        `json:"code"`
	Message    string        `json:"message"`
	RetryAfter time.Duration `json:"retry_after,omitempty"`
}

func (e *ResourceError) Error() string { return e.Code + ": " + e.Message }

// Host is the daemon API available to plugin callbacks.
type Host interface {
	GetTicket(ctx context.Context, id string) (json.RawMessage, error)
	ListTickets(ctx context.Context, options json.RawMessage) (json.RawMessage, error)
	CreateTicket(ctx context.Context, request json.RawMessage) (json.RawMessage, error)
	AddNote(ctx context.Context, id, body string) error
	MoveTicket(ctx context.Context, id, status string) error
	RunTicket(ctx context.Context, id string) error
	RunAutomation(ctx context.Context, key string, options json.RawMessage) (json.RawMessage, error)
}

// Scope identifies the workflow ticket for self-move and self-run checks in
// probes and actions. Event handlers do not set it.
type Scope struct {
	Ticket string
}

type scopeKey struct{}

func WithScope(ctx context.Context, scope Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope)
}

func ScopeFrom(ctx context.Context) Scope {
	scope, _ := ctx.Value(scopeKey{}).(Scope)
	return scope
}
