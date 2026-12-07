package lua

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/event"
)

func TestEventSubscriptionDescriptor(t *testing.T) {
	for _, tc := range []struct {
		name, on, wantError string
		wantEvents          []string
	}{
		{name: "empty", on: `{}`},
		{
			name:       "all supported events",
			on:         `{worktree_removed = fn, ticket_created = fn, status_changed = fn}`,
			wantEvents: []string{"status_changed", "ticket_created", "worktree_removed"},
		},
		{name: "not a table", on: `fn`, wantError: `on must be a table`},
		{name: "unknown event", on: `{stage_start = fn}`, wantError: `on: unknown key "stage_start"`},
		{name: "array", on: `{fn}`, wantError: `on: descriptor keys must be strings`},
		{name: "not a function", on: `{status_changed = true}`, wantError: `on: status_changed must be a function`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := fmt.Sprintf(`local k = require('kontora')
local function fn() end
return k.plugin {name = 'subscriber', on = %s}`, tc.on)
			p, desc, err := Load(t.Context(), scriptFS("events.lua", source), "events.lua", Options{})
			if tc.wantError != "" {
				require.ErrorIs(t, err, ErrInvalidDescriptor)
				require.ErrorContains(t, err, tc.wantError)
				return
			}
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, p.Close(context.Background())) })
			require.Equal(t, tc.wantEvents, desc.Events)
		})
	}
}

func TestEventHandlerResult(t *testing.T) {
	for _, tc := range []struct{ name, body, wantError string }{
		{name: "no return"},
		{name: "explicit nil", body: `return nil`},
		{name: "first result only", body: `return nil, 'ignored'`},
		{name: "non-nil result", body: `return {port = 'done'}`, wantError: `event handler must return nil`},
		{name: "Lua error", body: `error('subscriber failed')`, wantError: `subscriber failed`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := fmt.Sprintf(`local k = require('kontora')
return k.plugin {name = 'subscriber', on = {status_changed = function(e)
  assert(e.kind == 'status_changed' and e.ticket_id == 'ticket')
  assert(e.from == 'open' and e.to == 'done')
  assert(e.plugin == nil)
  %s
end}}`, tc.body)
			p, _, err := Load(t.Context(), scriptFS("events.lua", source), "events.lua", Options{})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, p.Close(context.Background())) })
			err = p.HandleEvent(t.Context(), event.Event{Kind: event.StatusChanged, TicketID: "ticket", From: "open", To: "done"}, PluginContext{})
			if tc.wantError == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorAs(t, err, new(*CallError))
			require.ErrorContains(t, err, "on.status_changed")
			require.ErrorContains(t, err, tc.wantError)
		})
	}
}
