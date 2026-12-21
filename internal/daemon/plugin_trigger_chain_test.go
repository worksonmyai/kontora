package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestPluginTriggerChainHostCallbacks(t *testing.T) {
	h := newReloadHarness(t)
	legacy := writePluginEventScript(t, `
local k = require('kontora')
return k.plugin{name='legacy-script', on={ticket_created=function(e)
  k.tickets.note(e.ticket_id, 'legacy note')
end}}`)
	pkg := writePluginEventScript(t, `
local k = require('kontora')
return k.plugin{name='package-script', api_version=2, permissions={'tickets.write'},
  subscriptions={{id='follow-up', event='note_added', handle=function(i)
    assert(i.event.via_plugin and i.plugin.name=='worker')
    local t=k.tickets.create{request_id='draft', title='New draft', path=i.event.repo_path}
    k.tickets.note{id=t.id, source=t.source, revision=t.revision, request_id='note', text='package note'}
  end}}
}`)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf(`auto_pick_up: false
plugins:
  old: {path: %q}
  worker: {package: %q, grants: [tickets.write]}
`, legacy, pkg)}))
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, d.openPluginJournal(h.tasksDir))
	seedPluginEventTicket(h.testHarness, d, "tst-source", h.taskMD("tst-source", "open", "one-stage"))
	out := capturePluginEvents(t, d)

	// Drive one callback at a time through the registry. The API 2 worker
	// must use the parent context, not ancestry supplied by the script.
	source := event.Event{Kind: event.TicketCreated, TicketID: "tst-source", TriggerChain: []string{"plugin:root"}}
	err = d.plugins().HandleEvent(subscriptionContext(t.Context(), "old", source), "old", source)
	require.NoError(t, err)
	check := func(kind event.Kind, writer string, chain []string) event.Event {
		t.Helper()
		e := receivePluginEvent(t, out, string(kind))
		require.Equal(t, kind, e.Kind)
		require.Equal(t, writer, e.Plugin)
		require.True(t, e.ViaPlugin)
		require.Equal(t, chain, e.TriggerChain)
		return e
	}
	legacyChain := []string{"plugin:root", "plugin:old"}
	check(event.TicketUpdated, "old", legacyChain)
	note := check(event.NoteAdded, "old", legacyChain)
	require.Equal(t, source.TicketID, note.TicketID)
	sub := d.pluginSubscriptions.Load().byID["worker/follow-up"]
	require.NoError(t, d.invokeSubscription(t.Context(), sub, note, 1))
	chain := []string{"plugin:root", "plugin:old", "plugin:worker"}
	created := check(event.TicketCreated, "worker", chain)
	check(event.TicketUpdated, "worker", chain)
	added := check(event.NoteAdded, "worker", chain)
	require.Equal(t, created.TicketID, added.TicketID)
	require.NotEqual(t, source.TicketID, added.TicketID)
	for _, name := range []string{"root", "old", "worker"} {
		require.False(t, acceptsPluginEvent(name, added))
	}
	require.True(t, acceptsPluginEvent("observer", added))
}

func TestPluginTriggerChainPluginWait(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		operator, restart, agentEntry bool
	}{
		{name: "plugin"},
		{name: "plugin after restart", restart: true},
		{name: "operator", operator: true},
		{name: "operator after restart", operator: true, restart: true},
		{name: "plugin with agent entry", agentEntry: true},
		{name: "operator before pickup", operator: true, agentEntry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.TmuxSession = "kontora-test-" + newSessionID()
			h.cfg.AutoPickUp = new(false)
			h.cfg.PluginsDir = t.TempDir()
			h.cfg.Plugins = make(map[string]config.Plugin)
			configurePluginWait(h, "checks/build", "{}", nil)
			if tc.agentEntry {
				graph := h.cfg.Pipelines["plugin"].Graph
				graph.Entry = "build"
				graph.Nodes = append(graph.Nodes, config.WorkflowNode{
					ID: "build", Type: "agent", Agent: "agent1", Stage: "step2", Completion: config.WorkflowCompletionExitCode,
				})
				graph.Edges = append(graph.Edges, conditionTestEdge("build", "complete", "checks"))
			}
			for name, extra := range map[string]string{
				"starter": `commands={{id='start',label='Start',scope='ticket',run=function(i)
  k.tickets.run{id=i.ticket_id,source=i.source,revision=i.revision,request_id=i.request_id}
  return {}
end}},`,
				"checks": `waits={{mode='build',ports={'pass','fail'},default_poll='1m',probe=function(i)
  local t=k.tickets.get(i.ticket_id)
  k.tickets.note{id=t.id,source=t.source,revision=t.revision,request_id=i.wait_id,text='checking'}
  return {summary='checked'}
end}},`,
				"observer": "",
			} {
				path := writePluginEventScript(t, fmt.Sprintf(`local k=require('kontora')
return k.plugin{name=%q,api_version=2,permissions={'tickets.read','tickets.write','tickets.run'},%s
 subscriptions={{id='notes',event='note_added',durable=true,handle=function(i) assert(i.event.via_plugin) end}}}`, name, extra))
				h.cfg.Plugins[name] = config.Plugin{Package: path, Grants: []string{"tickets.read", "tickets.write", "tickets.run"}}
			}
			start := func() *Daemon {
				d := startPluginWaitTestDaemon(t, h)
				require.NoError(t, d.openPluginJournal(h.tasksDir))
				return d
			}
			d := start()
			const id = pluginWaitTestID
			seedPluginEventTicket(h, d, id, h.taskMD(id, "open", "plugin"))
			catalog, err := d.PluginCatalog(t.Context(), id)
			require.NoError(t, err)
			res, err := d.RunPlugin(t.Context(), pluginwire.CommandRequest{
				Command: "starter/start", Board: catalog.Board, Source: "primary", Ticket: id,
				Revision: catalog.Revision, TargetRevision: catalog.TargetRevision, RequestID: "start",
			})
			require.NoError(t, err)
			require.Equal(t, "complete", res.Status, "%+v", res.Error)
			if tc.agentEntry {
				require.Nil(t, h.readTask(id+".md").GraphState)
			} else {
				d.runTicket(t.Context(), id)
			}
			require.Equal(t, []string{"plugin:starter"}, h.readTask(id+".md").RunTriggerChain())
			chain := []string{"plugin:starter", "plugin:checks"}
			want := []string{"observer/notes"}
			if tc.operator {
				require.NoError(t, d.WorkflowRestart(id))
				require.Empty(t, h.readTask(id+".md").RunTriggerChain())
				require.Empty(t, d.tickets[id].triggerChain)
				chain = []string{"plugin:checks"}
				want = append(want, "starter/notes")
			}
			if tc.agentEntry {
				require.Equal(t, ticket.StatusTodo, h.readTask(id+".md").Status)
				d.runTicket(t.Context(), id)
			}
			if tc.restart {
				d.background.Wait()
				require.NoError(t, d.pluginRuntime.Load().Close(t.Context()))
				d = start()
				require.NoError(t, d.initialScan(h.tasksDir))
			}
			d.reconcileWorkflowWaits(t.Context())
			d.background.Wait()
			require.Equal(t, "checked", h.readTask(id+".md").GraphState.Wait.Output)
			for range want {
				item, ok, err := d.pluginJournal.Claim(time.Now())
				require.NoError(t, err)
				require.True(t, ok)
				require.Equal(t, event.NoteAdded, item.Event.Kind)
				require.Equal(t, "checks", item.Event.Plugin)
				require.Equal(t, chain, item.Event.TriggerChain)
				d.deliverPluginEvent(t.Context(), item)
			}
			rows, err := d.PluginDeliveries(t.Context())
			require.NoError(t, err)
			var got []string
			for _, row := range rows {
				require.Equal(t, rows[0].EventID, row.EventID)
				require.Equal(t, "acked", row.State)
				require.Equal(t, 1, row.Attempts)
				got = append(got, row.Subscription)
			}
			require.ElementsMatch(t, want, got)
		})
	}
}

func TestPluginTriggerChainStageHook(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := writeHookPlugin(t, dir, "children", `
return k.plugin{name='children', api_version=2, permissions={'tickets.write','tickets.run'}, hooks={
  {id='queue', event='stage_start', run=function(i)
    local ok, result = pcall(k.tickets.create, {request_id='child-'..i.ticket_id,
      title='Child', path=i.repo_path, status='todo', pipeline='one-stage'})
    if i.ticket_id=='tst-root' then assert(ok)
    else assert(not ok and result.code=='conflict') end
  end}
}}`)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf(`plugins_dir: %q
plugins:
  writer: {package: %q, grants: [tickets.write, tickets.run]}
`, dir, path)}))
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	t.Cleanup(stop)
	t.Cleanup(d.background.Wait)
	seedPluginEventTicket(h.testHarness, d, "tst-root", h.taskMD("tst-root", "todo", "one-stage"))
	d.runTicket(t.Context(), "tst-root")
	require.Equal(t, ticket.StatusDone, h.readTask("tst-root.md").Status)
	rows := d.ListTickets(web.ListTicketsOptions{IncludeHidden: true})
	require.Len(t, rows, 2)
	for _, row := range rows {
		if row.ID != "tst-root" {
			d.runTicket(t.Context(), row.ID)
			require.Equal(t, ticket.StatusDone, h.readTask(row.ID+".md").Status)
		}
	}
	require.Len(t, d.ListTickets(web.ListTicketsOptions{IncludeHidden: true}), 2, "the child's hook must not queue a grandchild")
}

func TestPluginTriggerChainTicketRestartAndCleanup(t *testing.T) {
	for _, source := range []string{"create", "open", "todo", "scheduled", "interrupted"} {
		t.Run(source, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			ctx := subscriptionContext(t.Context(), "writer", event.Event{TriggerChain: []string{"plugin:root"}})
			host := d.pluginHost("writer")
			id := "tst-restart"
			switch source {
			case "create":
				data, err := host.CreateTicket(ctx, fmt.Appendf(nil, `{"title":"New","path":%q,"status":"todo","pipeline":"one-stage"}`, h.repoDir))
				require.NoError(t, err)
				var created web.TicketInfo
				require.NoError(t, json.Unmarshal(data, &created))
				id = created.ID
			case "scheduled":
				seedPluginEventTicket(h, d, id, h.taskMD(id, "open", "one-stage"))
				due := time.Now().Add(time.Hour)
				require.NoError(t, d.scheduleTicket(ctx, id, web.ScheduleTicketRequest{ScheduledAt: ticket.FormatSchedule(due)}))
				d.promoteDueSchedules(due)
			default:
				status := source
				if source == "interrupted" {
					status = "open"
				}
				seedPluginEventTicket(h, d, id, h.taskMD(id, status, "one-stage"))
				require.NoError(t, host.RunTicket(ctx, id))
			}
			require.NoError(t, d.pluginHost("editor").AddNote(t.Context(), id, "unrelated edit"))
			if source == "interrupted" {
				_, cancel, _, _, _, err := d.claimExecution(t.Context(), h.cfg, id, d.ticketLog(id))
				require.NoError(t, err)
				cancel()
			}

			d = h.newDaemon(h.cfg)
			read := watchTicketRunEvents(t, d)
			require.NoError(t, d.initialScan(h.tasksDir))
			d.runTicket(t.Context(), id)
			require.Equal(t, ticket.StatusDone, h.readTask(id+".md").Status)
			events := read()
			requireMutationKinds(t, events, event.WorktreeCreated, event.StageStarted, event.StageCompleted, event.WorktreeRemoved)
			for _, e := range events {
				require.Equal(t, []string{"plugin:root", "plugin:writer"}, e.TriggerChain, e.Kind)
				require.Empty(t, e.Plugin)
				require.False(t, acceptsPluginEvent("writer", e))
				require.True(t, acceptsPluginEvent("editor", e))
			}
			require.NoError(t, d.RetryTicket(id))
			d = h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))
			require.Empty(t, d.tickets[id].triggerChain, "an operator retry starts a new chain")
		})
	}
}

func TestPluginTriggerChainAutomationRestart(t *testing.T) {
	for _, api := range []string{"legacy", "api2"} {
		t.Run(api, func(t *testing.T) {
			h, d, def, _ := automationFixture(t)
			host := &pluginHost{d: d, name: "reviewer"}
			start := func(ctx context.Context, request string) error {
				const payload = `"input":{"trigger_chain":["spoof"]}`
				if api == "legacy" {
					_, err := host.RunAutomation(ctx, def.Key, fmt.Appendf(nil, `{"request_id":%q,%s}`, request, payload))
					return err
				}
				_, err := host.Resource(ctx, "automations.run", pluginWriteInput(def.ID, strconv.FormatUint(def.Revision, 10), request, payload))
				return err
			}
			ctx := subscriptionContext(t.Context(), "reviewer", event.Event{TriggerChain: []string{"plugin:root"}})
			require.NoError(t, start(ctx, "start"))
			chain := []string{"plugin:root", "plugin:reviewer", def.ID}
			require.Equal(t, chain, botTriggerChain(d.automationExecutions[def.ID].ctx))
			automationClose(t, d)
			t.Cleanup(d.startAutomations(h.tasksDir))
			require.NoError(t, d.automationErr)
			require.NoError(t, start(t.Context(), "start"), "replay must not change the chain")
			runs, err := d.AutomationRuns(def.ID)
			require.NoError(t, err)
			require.Len(t, runs, 1)
			require.Equal(t, chain[:2], runs[0].TriggerChain)
			require.JSONEq(t, `{"trigger_chain":["spoof"]}`, string(runs[0].Input))

			out := capturePluginEvents(t, d)
			_, err = d.createTicket(withBotTriggerChain(t.Context(), runs[0]), web.CreateTicketRequest{Title: "Follow up", Status: "open", Path: h.repoDir})
			require.NoError(t, err)
			created := receivePluginEvent(t, out, "automation ticket")
			require.Equal(t, chain, created.TriggerChain)
			require.Empty(t, created.Plugin, "an ancestor is not the writer")
			require.False(t, acceptsPluginEvent("reviewer", created))
			require.True(t, acceptsPluginEvent("next", created))
			host = &pluginHost{d: d, name: "next"}
			err = start(subscriptionContext(t.Context(), "next", created), "cycle")
			if api == "legacy" {
				require.ErrorIs(t, err, automation.ErrConflict)
			} else {
				requirePluginWriteError(t, err, "conflict")
			}
			runs, err = d.AutomationRuns(def.ID)
			require.NoError(t, err)
			require.Len(t, runs, 1)
		})
	}
}

func TestPluginTriggerChainLimit(t *testing.T) {
	h, d, def, _ := automationFixture(t)
	host := &pluginHost{d: d, name: "last"}
	chain := make([]string, maxTriggerChainDepth)
	for i := range chain {
		chain[i] = fmt.Sprintf("plugin:step-%d", i)
	}
	create := json.RawMessage(fmt.Sprintf(`{"title":"Draft","path":%q,"status":"open"}`, h.repoDir))
	ctx := context.WithValue(t.Context(), botTriggerChainKey{}, chain)
	_, err := d.runBotAutomation(ctx, def.ID, "full", nil)
	require.ErrorIs(t, err, web.ErrBotConflict)
	_, err = host.CreateTicket(ctx, create)
	require.ErrorIs(t, err, web.ErrInvalidState)
	cycle := context.WithValue(t.Context(), botTriggerChainKey{}, []string{"plugin:last", def.ID})
	_, err = host.Resource(cycle, "tickets.create", fmt.Appendf(nil, `{"request_id":"cycle","title":"Draft","path":%q}`, h.repoDir))
	requirePluginWriteError(t, err, "conflict")
	require.Empty(t, d.ListTickets(web.ListTicketsOptions{}))
	ctx = context.WithValue(t.Context(), botTriggerChainKey{}, chain[:len(chain)-1])
	_, err = host.RunAutomation(ctx, def.Key, nil)
	require.ErrorIs(t, err, automation.ErrConflict)
	runs, err := d.AutomationRuns(def.ID)
	require.NoError(t, err)
	require.Empty(t, runs)
	out := capturePluginEvents(t, d)
	_, err = host.CreateTicket(ctx, create)
	require.NoError(t, err)
	e := receivePluginEvent(t, out, "last permitted hop")
	require.Len(t, e.TriggerChain, maxTriggerChainDepth)
	require.Equal(t, "plugin:last", e.TriggerChain[len(chain)-1])
	require.NotEqual(t, "plugin:last", chain[len(chain)-1], "caller backing array must remain unchanged")
	require.False(t, acceptsPluginEvent("another", e))
}
