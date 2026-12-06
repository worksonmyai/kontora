package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginEventsOverflowStatus(t *testing.T) {
	d, _, _ := startBlockedPluginEvent(t)
	before := d.ListPlugins()
	require.Len(t, before, 1)
	require.Equal(t, []string{"status_changed"}, before[0].Events)
	require.Zero(t, before[0].EventsDropped)

	// The first callback is still running, so none of these events can leave the queue.
	const capacity, overflow = 64, 3
	for range capacity + overflow {
		d.events.Publish(event.Event{Kind: event.StatusChanged, TicketID: "queued"})
	}
	d.events.Publish(event.Event{Kind: event.TicketCreated, TicketID: "not-subscribed"})

	after := d.ListPlugins()
	require.Len(t, after, 1)
	require.Equal(t, "subscriber", after[0].Name)
	require.Equal(t, "loaded", after[0].State)
	require.EqualValues(t, overflow, after[0].EventsDropped)
}

func TestPluginEventsReloadRemovesSubscription(t *testing.T) {
	d, path, canceled := startBlockedPluginEvent(t)
	before := d.ListPlugins()
	require.Len(t, before, 1)
	require.Equal(t, []string{"status_changed"}, before[0].Events)

	d.events.Publish(event.Event{Kind: event.StatusChanged, TicketID: "pending-at-reload"})
	require.NoError(t, atomicWriteFile(path, []byte(`return require('kontora').plugin {name = 'subscriber'}`), 0o600))
	require.NoError(t, d.ReloadPlugin(t.Context(), "subscriber"))
	waitForPluginEventSignal(t, canceled, "reload to cancel the event callback")
	after := d.ListPlugins()
	require.Len(t, after, 1)
	require.Equal(t, "loaded", after[0].State)
	require.Empty(t, after[0].Events)
}

func startBlockedPluginEvent(t *testing.T) (*Daemon, string, <-chan struct{}) {
	t.Helper()
	h := newReloadHarness(t)
	started, canceled := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(canceled)
	}))
	t.Cleanup(srv.Close)
	path := writePluginEventScript(t, fmt.Sprintf(`
local k = require('kontora')
return k.plugin {name = 'subscriber', on = {status_changed = function(e)
  if e.ticket_id == 'hold' then k.http.request {url = %q} end
end}}
`, srv.URL))
	cfg := h.yaml(configOpts{extra: fmt.Sprintf("auto_pick_up: false\nplugins: {subscriber: {path: %q}}\n", path)})
	// Let the explicit reload run before the file watcher applies the edit.
	d := h.newDaemonWithConfig(t, cfg, WithDebounce(10*time.Second))
	startPluginHostTestDaemon(t, h, d)
	d.events.Publish(event.Event{Kind: event.StatusChanged, TicketID: "hold"})
	waitForPluginEventSignal(t, started, "event callback to start")
	return d, path, canceled
}

func waitForPluginEventSignal(t *testing.T, signal <-chan struct{}, want string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("waiting for %s", want)
	}
}

func TestPluginEventsHostWritesReachHooksAndAutomationsOnly(t *testing.T) {
	h := newReloadHarness(t)
	const source = "tst-source"
	h.writeTicket(source+".md", h.taskMD(source, "open", "one-stage"))
	const subscriber = `
local k = require('kontora')
local rows = {}
local function record(e)
  assert(e.id ~= '' and e.at ~= '')
  table.insert(rows, {level = 'ok', name = e.ticket_id,
    detail = table.concat({e.kind, e.from, e.to}, '|')})
end
return k.plugin {name = 'subscriber', on = {
  ticket_created = record,
  status_changed = function(e)
    record(e)
    %s
  end,
}, doctor = function() return rows end}
`
	writer := writePluginEventScript(t, fmt.Sprintf(subscriber, `
    if e.ticket_id == 'tst-source' and e.from == 'open' and e.to == 'human_review' then
      local followup = k.tickets.create {title = 'Event follow-up', path = e.repo_path, status = 'open'}
      k.tickets.move(followup.id, 'done')
    end`))
	observer := writePluginEventScript(t, fmt.Sprintf(subscriber, ""))
	hookLog := filepath.Join(t.TempDir(), "events.log")
	hook := fmt.Sprintf(`printf '%%s|%%s|%%s|%%s\n' "$KONTORA_EVENT" "$KONTORA_TICKET_ID" "$KONTORA_FROM_STATUS" "$KONTORA_TO_STATUS" >> %s`, shellQuote(hookLog))
	cfg := h.yaml(configOpts{extra: fmt.Sprintf(`auto_pick_up: false
plugins:
  writer: {path: %q}
  observer: {path: %q}
hooks:
  ticket_created: [{name: created, run: %q}]
  status_changed: [{name: changed, run: %q}]
automations:
  follow-up:
    name: Follow-up
    prompt: Check the ticket.
    path: %q
    agent: agent1
    enabled: true
    on:
      - {event: ticket_created}
      - {event: status_changed, from: [open], to: [done]}
`, writer, observer, hook, hook, h.repoDir)})
	d := h.newDaemonWithConfig(t, cfg)
	startPluginHostTestDaemon(t, h, d)
	defs, err := d.ListAutomations()
	require.NoError(t, err)
	require.Len(t, defs, 1)

	require.NoError(t, d.MoveTicket(source, "human_review"))
	var runs []automation.Run
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var err error
		runs, err = d.AutomationRuns(defs[0].ID)
		require.NoError(c, err)
		require.Len(c, runs, 2)
	}, 5*time.Second, 10*time.Millisecond)

	var changed, created event.Event
	require.NoError(t, json.Unmarshal(runs[0].Input, &changed))
	require.NoError(t, json.Unmarshal(runs[1].Input, &created))
	require.NotEmpty(t, created.TicketID)
	require.NotEqual(t, source, created.TicketID)
	for _, tc := range []struct {
		run      automation.Run
		event    event.Event
		kind     event.Kind
		from, to string
	}{
		{runs[1], created, event.TicketCreated, "", "open"},
		{runs[0], changed, event.StatusChanged, "open", "done"},
	} {
		require.Equal(t, "event", tc.run.Trigger)
		require.Equal(t, tc.kind, tc.event.Kind)
		require.Equal(t, created.TicketID, tc.event.TicketID)
		require.Equal(t, tc.from, tc.event.From)
		require.Equal(t, tc.to, tc.event.To)
		require.True(t, tc.event.ViaPlugin)
	}
	require.Equal(t, []string{
		"status_changed|" + source + "|open|human_review",
		"ticket_created|" + created.TicketID + "||open",
		"status_changed|" + created.TicketID + "|open|done",
	}, waitForLines(t, hookLog, 3))

	// The last operator move gives each plugin a later event to acknowledge.
	// Its history then shows whether the worker delivered either earlier plugin write.
	want := []pluginwire.DoctorRow{{Level: "ok", Name: source, Detail: "status_changed|open|human_review"}}
	doctor := func(name string) ([]pluginwire.DoctorRow, error) { return d.plugins().Doctor(t.Context(), name) }
	for _, name := range []string{"writer", "observer"} {
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			rows, err := doctor(name)
			require.NoError(c, err)
			require.Contains(c, rows, want[0])
		}, 5*time.Second, 10*time.Millisecond)
	}
	require.NoError(t, d.MoveTicket(created.TicketID, "human_review"))
	want = append(want, pluginwire.DoctorRow{Level: "ok", Name: created.TicketID, Detail: "status_changed|done|human_review"})
	for _, name := range []string{"writer", "observer"} {
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			rows, err := doctor(name)
			require.NoError(c, err)
			require.Equal(c, want, rows, "plugin %s", name)
		}, 5*time.Second, 10*time.Millisecond)
	}

	// Let the admitted automation finish before daemon shutdown cancels its Git commands.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		runs, err := d.AutomationRuns(defs[0].ID)
		require.NoError(c, err)
		require.Len(c, runs, 2)
		for _, run := range runs {
			require.Equal(c, "terminal", run.Phase)
		}
	}, 5*time.Second, 10*time.Millisecond)
}

func writePluginEventScript(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin.lua")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
	return path
}
