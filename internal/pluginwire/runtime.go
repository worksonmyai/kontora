package pluginwire

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"

	"github.com/worksonmyai/kontora/internal/event"
)

// A Runtime belongs to one immutable script or package generation.
type Runtime interface {
	ContentHash() [sha256.Size]byte
	Attach(*slog.Logger, func())
	SetHost(Host)
	Close(context.Context) error
	Probe(context.Context, ProbeInput) (ProbeResult, error)
	Action(context.Context, ActionInput) (ActionResult, error)
	HandleEvent(context.Context, event.Event, PluginContext) error
	Deliver(context.Context, Channel, Event) error
	Doctor(context.Context, PluginContext) ([]DoctorRow, error)
	Invoke(context.Context, string, string, json.RawMessage) (json.RawMessage, error)
}
