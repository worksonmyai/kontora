package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginDiagnostics(t *testing.T) {
	h := newReloadHarness(t)
	path := writePluginEventScript(t, `
local k=require('kontora')
return k.plugin{name='provider',version='1.2',api_version=2,
 permissions={'tickets.read','state.read'},
 settings={{name='key',type='string',sensitive=true,default='not-public-default'}},
 commands={{id='refresh',label='Refresh',scope='board',timeout='400ms',run=function(i)
   k.log.info('not-public-message',{key=i.plugin.settings.key})
   while true do end
 end}},
 views={
   {id='bad',kind='page',label='Bad',render=function() error('not-public-failure') end},
   {id='unsafe',kind='page',label='Unsafe',render=function() return {components={{type='text',text='<script>'}}} end}
 },
 on={status_changed=function() end},
 subscriptions={
   {id='watch',event='ticket_created',durable=true,handle=function(i)
      if i.attempt==1 then error(k.retry_after('1h','not-public-retry')) end
   end},
   {id='observe',event='note_added',handle=function() end}
 }} `)
	cfg := h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {package: %q, grants: [tickets.read, state.write]}}\n", t.TempDir(), path)})
	mp, collect := h.manualMetrics()
	d := h.newDaemonWithConfig(t, cfg, WithMeterProvider(mp))
	stop := startScheduleRegistry(t, d)
	require.NoError(t, d.openPluginJournal(h.tasksDir))
	ctx := t.Context()
	inspect := func() pluginwire.PluginDiagnostics {
		t.Helper()
		out, err := d.PluginDiagnostics(ctx)
		require.NoError(t, err)
		require.Len(t, out.Plugins, 1)
		data, err := json.Marshal(out)
		require.NoError(t, err)
		require.NotContains(t, string(data), "not-public")
		return out.Plugins[0]
	}
	initial := inspect()
	require.Equal(t, "ci", initial.Name)
	require.Equal(t, "provider", initial.DeclaredName)
	require.Equal(t, "1.2", initial.Version)
	require.Equal(t, 2, initial.APIVersion)
	require.NotEmpty(t, initial.InstallID)
	require.Len(t, initial.SourceSHA256, 64)
	require.Equal(t, []string{"tickets.read", "state.read"}, initial.Permissions)
	require.Equal(t, []string{"tickets.read"}, initial.Grants)
	require.Equal(t, []string{"status_changed"}, initial.Events)
	require.Equal(t, []pluginwire.DiagnosticSubscription{
		{ID: "ci/watch", Event: "ticket_created", Durable: true},
		{ID: "ci/observe", Event: "note_added"},
	}, initial.Subscriptions)
	require.Empty(t, initial.QueueDrops)

	catalog, err := d.PluginCatalog(ctx, "")
	require.NoError(t, err)
	cmd := pluginwire.CommandRequest{Command: "ci/refresh", RequestID: "not-public-request", Board: catalog.Board, Source: "primary", Revision: catalog.Revision}
	for range 2 {
		out, err := d.RunPlugin(ctx, cmd)
		require.NoError(t, err)
		require.Equal(t, "uncertain", out.Status)
	}
	commands, err := d.pluginHistory.History(pluginwire.HistoryQuery{})
	require.NoError(t, err)
	require.Len(t, commands.Attempts, 1)
	require.Equal(t, pluginwire.Uncertain, commands.Attempts[0].Decision)
	require.Equal(t, cmd.RequestID, commands.Attempts[0].RequestID)
	for _, id := range []string{"ci/bad", "ci/unsafe", "ci/unknown"} {
		_, err := d.PluginView(ctx, pluginwire.ViewRequest{View: id, Board: catalog.Board, Source: "primary", Revision: catalog.Revision})
		require.Error(t, err)
	}
	p := inspect()
	require.EqualValues(t, 1, p.UncertainCommands, "reading the receipt must not count again")
	require.EqualValues(t, 1, p.WorkerResets)
	require.EqualValues(t, 2, p.ViewFailures, "unknown views are not projection failures")

	routes := d.pluginSubscriptions.Load()
	e := event.Event{TicketID: "not-public-ticket", Kind: event.TicketCreated, At: time.Now().Add(-time.Minute)}
	require.NoError(t, d.pluginJournal.Record(routes.deliveries([]event.Event{e})))
	attempt := func(now time.Time) {
		t.Helper()
		item, ok, err := d.pluginJournal.Claim(now)
		require.NoError(t, err)
		require.True(t, ok)
		d.deliverPluginEvent(ctx, item)
	}
	attempt(time.Now())
	p = inspect()
	require.EqualValues(t, 1, p.Pending)
	require.GreaterOrEqual(t, p.QueueAgeSeconds, 60.0)
	require.Zero(t, p.Retries)
	attempt(time.Now().Add(2 * time.Hour))
	p = inspect()
	require.Zero(t, p.Pending)
	require.Zero(t, p.QueueAgeSeconds)
	require.EqualValues(t, 1, p.Retries)
	require.Zero(t, p.EventsDropped)
	require.Zero(t, d.ListPlugins()[0].EventsDropped)

	d.pluginRuntime.Load().ReloadFailed("ci", "not-public-path", errors.New("not-public-reload"))
	p = inspect()
	require.Equal(t, "error", p.Status)
	require.Equal(t, initial.InstallID, p.InstallID)
	require.Equal(t, initial.Grants, p.Grants)
	require.Equal(t, "reload failed; previous runtime retained", p.Logs[len(p.Logs)-1].Message)

	before, err := d.pluginHistory.History(pluginwire.HistoryQuery{})
	require.NoError(t, err)
	for _, a := range before.Attempts {
		trace, err := d.pluginHistory.Trace(a.TraceID)
		require.NoError(t, err)
		data, err := json.Marshal(trace)
		require.NoError(t, err)
		for _, secret := range []string{"not-public-message", "not-public-default", "not-public-retry", "not-public-failure", "not-public-reload", "not-public-path", `\u003cscript\u003e`} {
			require.NotContains(t, string(data), secret)
		}
	}
	overflowPluginQueues(t, d, map[string]int{"plugin:ci": 1, "subscription:ci/observe": 1})
	after, err := d.pluginHistory.History(pluginwire.HistoryQuery{})
	require.NoError(t, err)
	require.Equal(t, before, after, "queue drops never enter the callback")
	p = inspect()
	require.Equal(t, initial.Events, p.Events)
	require.Equal(t, initial.Subscriptions, p.Subscriptions)
	require.EqualValues(t, 2, p.EventsDropped)
	require.Equal(t, []pluginwire.QueueDrop{
		{Queue: "plugin:ci", Dropped: 1},
		{Queue: "subscription:ci/observe", Dropped: 1},
	}, p.QueueDrops)
	status := d.ListPlugins()[0]
	require.EqualValues(t, 2, status.EventsDropped)
	require.Equal(t, []string{"status_changed"}, status.Events)
	require.NotNil(t, status.LastEventQueueDelayMS)
	d.events.Stop()
	stop()
	got := collect()
	for metric, value := range map[string]int64{
		"worker.resets": 1, "events.dropped": 2, "delivery.retries": 1, "commands.uncertain": 1, "view.failures": 2,
	} {
		m := got["kontora.plugin."+metric]
		require.Equal(t, map[string]int64{"ci": value}, sumByAttr(t, m, "plugin"))
		require.Equal(t, 1, m.Data.(metricdata.Sum[int64]).DataPoints[0].Attributes.Len(), metric)
	}
	phases := got["kontora.plugin.phase.duration"].Data.(metricdata.Histogram[float64]).DataPoints
	require.NotEmpty(t, phases)
	for _, phase := range phases {
		require.Equal(t, 1, phase.Attributes.Len())
		require.Equal(t, "phase", string(phase.Attributes.ToSlice()[0].Key))
	}
	age := got["kontora.plugin.queue.age"].Data.(metricdata.Histogram[float64]).DataPoints
	require.Len(t, age, 1)
	require.EqualValues(t, 2, age[0].Count)
	require.GreaterOrEqual(t, age[0].Sum, 120.0)
	require.Equal(t, 1, age[0].Attributes.Len())
}

func TestPluginDiagnosticsHistoricalDrops(t *testing.T) {
	h := newReloadHarness(t)
	path := writePluginEventScript(t, `return require('kontora').plugin{name='provider',api_version=2,
 on={status_changed=function() end},
 subscriptions={
   {id='observe',event='note_added',handle=function() end},
   {id='watch',event='ticket_created',handle=function() end}
 }}`)
	cfg := h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {package: %q}}\n", t.TempDir(), path)})
	d := h.newDaemonWithConfig(t, cfg)
	startScheduleRegistry(t, d)
	require.NoError(t, d.openPluginJournal(h.tasksDir))
	overflowPluginQueues(t, d, map[string]int{
		"plugin:ci": 1, "subscription:ci/observe": 2, "subscription:ci/watch": 3,
	})

	require.NoError(t, os.WriteFile(path, []byte(`return require('kontora').plugin{name='provider',api_version=2,
 subscriptions={{id='watch',event='ticket_created',durable=true,handle=function() end}}}`), 0o600))
	require.NoError(t, d.ReloadPlugin(t.Context(), "ci"))
	require.NoError(t, d.publishPluginObservation(event.Event{Kind: event.TicketCreated, TicketID: "tst-new"}))
	out, err := d.PluginDiagnostics(t.Context())
	require.NoError(t, err)
	require.Len(t, out.Plugins, 1)
	p := out.Plugins[0]
	require.Empty(t, p.Events)
	require.Equal(t, []pluginwire.DiagnosticSubscription{{ID: "ci/watch", Event: "ticket_created", Durable: true}}, p.Subscriptions)
	require.EqualValues(t, 1, p.Pending)
	require.EqualValues(t, 6, p.EventsDropped)
	require.Equal(t, d.ListPlugins()[0].EventsDropped, p.EventsDropped)
	require.Equal(t, []pluginwire.QueueDrop{
		{Queue: "plugin:ci", Dropped: 1, Historical: true},
		{Queue: "subscription:ci/observe", Dropped: 2, Historical: true},
		{Queue: "subscription:ci/watch", Dropped: 3, Historical: true},
	}, p.QueueDrops)
}

func overflowPluginQueues(t *testing.T, d *Daemon, drops map[string]int) {
	t.Helper()
	started := make(chan struct{}, len(drops))
	var consumers []event.Consumer
	for name := range drops {
		consumers = append(consumers, event.Consumer{
			Name:   name,
			Accept: func(e event.Event) bool { return e.TicketID == name },
			Handle: func(ctx context.Context, _ event.Event) error {
				started <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			},
		})
	}
	d.events.SetConsumers(consumers)
	d.events.Start(t.Context())
	t.Cleanup(d.events.Stop)
	for name, count := range drops {
		e := event.Event{TicketID: name, Kind: event.NoteAdded}
		d.events.Publish(e)
		waitForPluginEventSignal(t, started, name)
		for range 64 + count {
			d.events.Publish(e)
		}
	}
}
