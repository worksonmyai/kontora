package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func loadBoardProvider(t testing.TB, cfg *config.Config, durable bool, opts lua.Options) configload.LoadedPlugin {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ci.lua")
	script := fmt.Sprintf(`
local k = require('kontora')
return k.plugin{
 name='ci', api_version=2, permissions={'tickets.read','exec:/pause'},
 views={{id='cards', kind='card_badge', label='Checks', render=function(i)
   local cards = {}
   for _,t in ipairs(i.tickets) do
     table.insert(cards, {type='badge', ticket=t.id, text=t.status})
   end
   return {components=cards}
 end}},
 subscriptions={{id='cleanup', event='worktree_removed', durable=%t, handle=function(i)
   assert(i.event.id and i.event.kind=='worktree_removed' and i.attempt==1)
   if i.event.ticket_id=='hold' then k.exec{cmd={'/pause'}} end
 end}},
 actions={{name='check', ports={'passed'}, run=function() return {port='passed'} end}}
}`, durable)
	require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
	entry := config.Plugin{Package: path, Grants: []string{"tickets.read", "exec:/pause"}}
	cfg.Plugins = map[string]config.Plugin{"ci": entry}
	plugin, err := configload.LoadConfigured(t.Context(), "ci", path, entry, opts)
	require.NoError(t, err)
	return plugin
}

func newPluginBenchmarkDaemon(b *testing.B, mode string) *Daemon {
	b.Helper()
	cfg := &config.Config{TicketsDir: b.TempDir(), LogsDir: b.TempDir()}
	var plugins configload.Plugins
	if mode != "disabled" {
		plugins = configload.Plugins{"ci": loadBoardProvider(b, cfg, mode == "durable", lua.Options{})}
	}
	d := New(cfg, WithLockPath(filepath.Join(b.TempDir(), "lock")))
	stop, err := d.startPlugins(b.Context(), cfg, plugins)
	require.NoError(b, err)
	b.Cleanup(stop)
	require.NoError(b, d.openPluginJournal(cfg.TicketsDir))
	return d
}

func seedProviderBoard(d *Daemon) web.BoardQueryRequest {
	for i := range 100 {
		id := fmt.Sprintf("tst-%03d", i)
		created := time.Unix(1700000000+int64(i), 0).UTC()
		d.installTicketLocked(id, &ticketState{modTime: created, ticket: &ticket.Ticket{
			ID: id, Body: "# Check " + id, Status: ticket.StatusOpen, Created: &created, Kontora: true,
		}})
	}
	return web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "open", Limit: 100}}}
}

func BenchmarkPluginAttempt(b *testing.B) {
	d := newPluginBenchmarkDaemon(b, "disabled")
	trigger := pluginwire.Trigger{Plugin: "ci", Kind: "probe", Callback: "ci/check", TicketID: "tst-001"}
	b.ReportAllocs()
	for b.Loop() {
		ctx, c := d.pluginHistory.Start(b.Context(), trigger)
		c.Runtime("install", "1.0")
		c.Phase(ctx, "registry_queue", time.Millisecond)
		c.Host(ctx, "http", time.Second, pluginwire.OK, 200)
		c.Outcome(pluginwire.OK)
		c.Finish(pluginwire.Resolution{Decision: pluginwire.Pending})
	}
}

func BenchmarkPluginBoardRead(b *testing.B) {
	for _, mode := range []string{"disabled", "enabled"} {
		b.Run(mode, func(b *testing.B) {
			d := newPluginBenchmarkDaemon(b, mode)
			q := seedProviderBoard(d)
			require.NoError(b, q.Validate())
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				board := d.QueryBoard(ctx, q)
				if len(board.Windows) != 1 || len(board.Windows[0].Tickets) != 100 {
					b.Fatal("incomplete board page")
				}
			}
			if mode == "enabled" {
				require.Zero(b, d.ListPlugins()[0].Calls, "badge rendering belongs to a separate request")
			}
		})
	}
}

func BenchmarkPluginEventDelivery(b *testing.B) {
	for _, mode := range []string{"disabled", "best-effort", "durable"} {
		b.Run(mode, func(b *testing.B) {
			d := newPluginBenchmarkDaemon(b, mode)
			ctx := b.Context()
			result := make(chan string, 1)
			if mode == "best-effort" {
				d.events = event.New(event.Options{OnResult: func(_, outcome string, _ int64) { result <- outcome }})
			}
			d.applyEventConsumers(d.config())
			d.events.Start(ctx)
			b.Cleanup(d.events.Stop)
			// Worktree removal goes through the lifecycle bus even without plugins.
			e := event.Event{Kind: event.WorktreeRemoved, TicketID: "tst-001", Worktree: "/worktrees/tst-001"}
			b.ReportAllocs()
			for b.Loop() {
				if err := d.publishPluginObservation(e); err != nil {
					b.Fatal(err)
				}
				// Finish one delivery per iteration, not just enqueue until the bus drops events.
				switch mode {
				case "best-effort":
					select {
					case outcome := <-result:
						if outcome != "ok" {
							b.Fatal(outcome)
						}
					case <-time.After(5 * time.Second):
						b.Fatal("subscription did not complete")
					}
				case "durable":
					item, ok, err := d.pluginJournal.Claim(time.Now().UTC())
					if err != nil || !ok {
						b.Fatalf("claim: ok=%t err=%v", ok, err)
					}
					d.deliverPluginEvent(ctx, item)
				}
			}
			if mode != "disabled" {
				require.EqualValues(b, b.N, d.ListPlugins()[0].Calls)
			}
			if mode == "durable" {
				rows, err := d.PluginDeliveries(ctx)
				require.NoError(b, err)
				require.NotEmpty(b, rows)
				for _, row := range rows {
					require.Equal(b, "acked", row.State)
				}
			}
		})
	}
}

// Hold the projection reply at the runtime boundary. Views cannot use a host
// operation to signal the test or wait for release from inside Lua.
type heldBoardProvider struct {
	pluginwire.Runtime
	ready, release chan struct{}
}

func (p heldBoardProvider) Invoke(ctx context.Context, kind, id string, input json.RawMessage) (json.RawMessage, error) {
	out, err := p.Runtime.Invoke(ctx, kind, id, input)
	if kind == "view" && err == nil {
		close(p.ready)
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return out, err
}

func TestSlowPluginProviderLeavesBoardAndWorkflowAvailable(t *testing.T) {
	h := newHarness(t)
	eventStarted, viewReady, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	plugin := loadBoardProvider(t, h.cfg, true, lua.Options{Exec: func(ctx context.Context, _ lua.ExecRequest) (lua.ExecResult, error) {
		close(eventStarted)
		select {
		case <-release:
			return lua.ExecResult{}, nil
		case <-ctx.Done():
			return lua.ExecResult{}, ctx.Err()
		}
	}})
	plugin.Runtime = heldBoardProvider{plugin.Runtime, viewReady, release}
	d := h.newDaemon(h.cfg)
	q := seedProviderBoard(d)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stop, err := d.startPlugins(ctx, h.cfg, configload.Plugins{"ci": plugin})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, d.openPluginJournal(h.tasksDir))
	require.NoError(t, d.publishPluginObservation(event.Event{Kind: event.WorktreeRemoved, TicketID: "hold"}))
	item, ok, err := d.pluginJournal.Claim(time.Now().UTC())
	require.NoError(t, err)
	require.True(t, ok)
	eventDone := make(chan struct{})
	go func() {
		d.deliverPluginEvent(ctx, item)
		close(eventDone)
	}()
	waitForPluginEventSignal(t, eventStarted, "subscription to reach the provider")

	catalog, err := d.PluginCatalog(ctx, "")
	require.NoError(t, err)
	req := pluginwire.ViewRequest{Board: catalog.Board, Source: "primary", Revision: catalog.Revision, View: "ci/cards", Tickets: []string{"tst-001"}}
	viewDone := make(chan error, 1)
	go func() {
		_, err := d.PluginView(ctx, req)
		viewDone <- err
	}()
	waitForPluginEventSignal(t, viewReady, "card projection while subscription is blocked")

	board := make(chan web.BoardQueryResponse, 1)
	go func() { board <- d.QueryBoard(ctx, q) }()
	select {
	case page := <-board:
		require.Len(t, page.Windows, 1)
		require.Len(t, page.Windows[0].Tickets, 100)
	case <-ctx.Done():
		t.Fatal("board read waited for the provider")
	}
	call, err := d.prepareAction(h.cfg, "ci/check")
	require.NoError(t, err)
	result, err := call(ctx, pluginwire.ActionInput{TicketID: "tst-001"}, nil)
	require.NoError(t, err)
	require.Equal(t, "passed", result.Port)
	close(release)
	require.NoError(t, <-viewDone)
	waitForPluginEventSignal(t, eventDone, "subscription acknowledgement")
	rows, err := d.PluginDeliveries(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "acked", rows[0].State)
	require.EqualValues(t, 3, d.ListPlugins()[0].Calls, "one subscription, one badge batch and one action")
}
