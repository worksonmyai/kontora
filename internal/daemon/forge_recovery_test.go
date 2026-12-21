package daemon

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestForgeWebhookRecovery(t *testing.T) {
	f := newForgeRelease(t, false, true, func(http.ResponseWriter, *http.Request) { t.Error("unexpected deployment") })
	f.cfg.Web.Token.Literal = "operator-studio"
	const notes = `{id='notes',event='note_added',durable=true,handle=function(i) assert(i.event.via_plugin) end}`
	for name, extra := range map[string]string{
		"observer": "",
		"starter": `commands={{id='start',label='Start',scope='ticket',run=function(i)
    k.tickets.run{id=i.ticket_id,source=i.source,revision=i.revision,request_id=i.request_id}
    return {}
  end}},`,
	} {
		path := writeHookPlugin(t, t.TempDir(), name, fmt.Sprintf(`return k.plugin{name=%q,api_version=2,permissions={'tickets.run'},%s subscriptions={%s}}`, name, extra, notes))
		f.cfg.Plugins[name] = config.Plugin{Package: path, Grants: []string{"tickets.run"}}
	}
	source := forgeFixture(t, map[string]map[string]string{"plugin.lua": {
		`"tickets.read", "workflows.read",`: `"tickets.read", "tickets.write", "workflows.read",`,
		`subscriptions = {{`:                `subscriptions = {` + notes + `,{`,
		`probe = checks.probe,`: `probe = function(i)
    local result=checks.probe(i)
    if k.state.get('last_notification') then
      local t=k.tickets.get(i.ticket_id)
      k.tickets.note{id=t.id,source=t.source,revision=t.revision,request_id=i.wait_id,text='checking again'}
    end
    return result
  end,`,
	}})
	archive := filepath.Join(t.TempDir(), "forge.tar")
	digest, err := packagefs.Pack(source, archive)
	require.NoError(t, err)
	forge := f.cfg.Plugins["forge"]
	forge.Package, err = packagefs.Install(archive, digest, f.cfg.PluginsDir)
	require.NoError(t, err)
	forge.Grants = append(forge.Grants, "tickets.write")
	f.cfg.Plugins["forge"] = forge
	f.saveConfig()
	f.writeTicket(forgeReleaseID+".md", f.taskMD(forgeReleaseID, "open", "release"))
	d, stop := f.start(false)
	start, err := d.RunPlugin(t.Context(), f.command(d, "starter/start", "begin"))
	require.NoError(t, err)
	require.Equal(t, "complete", start.Status, "%+v", start.Error)
	pending := func(count int) *ticket.Ticket {
		t.Helper()
		parked := awaitWorkflowWaitTestTicket(t, f.testHarness, forgeReleaseID, func(tkt *ticket.Ticket) bool {
			w := workflowWait(tkt)
			return w != nil && w.NodeID == "ci" && w.PollCount == count
		})
		w := parked.GraphState.Wait
		require.Equal(t, "pending", w.Phase)
		require.Contains(t, w.ProbeSummary, "compile pending")
		require.Empty(t, parked.GraphState.PluginResults)
		require.Equal(t, []string{"plugin:starter"}, parked.RunTriggerChain())
		return parked
	}
	first := pending(1)
	require.Empty(t, ticket.ParseNotes(first.Body))
	stop()
	original := first.GraphState.Wait
	require.NotZero(t, original.PollNotBefore)
	d, stop = f.start(false)
	f.clock.Advance(original.PollNotBefore.Sub(f.clock.Now()) + time.Second)
	require.True(t, f.clock.Now().Before(original.NextPoll))
	require.EqualValues(t, 1, f.checks.Load())
	eventID := f.notify(d, "test-signing-key", "passed", http.StatusAccepted)
	second := pending(2)
	w := second.GraphState.Wait
	require.Equal(t, original.ID, w.ID)
	require.True(t, w.NextPoll.After(original.NextPoll))
	require.Len(t, ticket.ParseNotes(second.Body), 1)
	require.Contains(t, second.Body, "checking again")
	var rows []pluginwire.DeliveryStatus
	require.Eventually(t, func() bool {
		rows, err = d.PluginDeliveries(t.Context())
		return err == nil && len(rows) == 2 && rows[0].State == "acked" && rows[1].State == "acked"
	}, 5*time.Second, 10*time.Millisecond)
	var subscriptions []string
	for _, row := range rows {
		subscriptions = append(subscriptions, row.Subscription)
		require.Equal(t, 1, row.Attempts)
		if row.Subscription == "forge/notify" {
			require.Equal(t, eventID, row.EventID)
		}
	}
	require.ElementsMatch(t, []string{"observer/notes", "forge/notify"}, subscriptions)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		history, err := d.pluginHistory.History(pluginwire.HistoryQuery{})
		require.NoError(c, err)
		var callbacks []string
		for _, a := range history.Attempts {
			if a.Kind == "probe" || a.Kind == "subscription" {
				callbacks = append(callbacks, a.Callback)
			}
		}
		assert.ElementsMatch(c, []string{"forge/checks", "observer/notes", "forge/notify"}, callbacks)
	}, 5*time.Second, 10*time.Millisecond)
	traces := pluginTraces(t, d, f.sha, "test-signing-key", "operator-studio", "checking again")
	var probes []pluginwire.Trace
	for _, a := range traces {
		if a.Kind == "probe" {
			probes = append(probes, a)
		}
	}
	require.Len(t, probes, 1)
	require.Equal(t, w.ID, probes[0].WaitID)
	require.Equal(t, "forge/checks", probes[0].Callback)
	require.Equal(t, pluginwire.Pending, probes[0].Decision)
	require.True(t, w.NextPoll.Equal(probes[0].NextPoll))
	stop()
	require.EqualValues(t, 2, f.checks.Load())
}

func TestForgeRemoteReleaseRecovery(t *testing.T) {
	var deployments atomic.Int32
	body := make(chan string, 1)
	f := newForgeRelease(t, false, false, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/deploy", r.RequestURI)
		data, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		if deployments.Add(1) == 1 {
			body <- string(data)
		}
		fmt.Fprint(w, `{"status":"deployed"}`)
	})
	laptop := remoteHarness(t, "laptop")
	laptop.cfg.TmuxSession += "-laptop"
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("remote refresh reached the laptop provider")
		fmt.Fprint(w, `{"name":"local","status":"passed","url":"https://example.org/build/3"}`)
	}))
	t.Cleanup(local.Close)
	installForgeCI(t, laptop, local.URL)
	laptop.cfg.Web.Enabled = new(true)
	laptop.writeTicket(forgeReleaseID+".md", laptop.taskMD(forgeReleaseID, "open", "one-stage"))
	require.Equal(t, f.cfg.Plugins["forge"].Package, laptop.cfg.Plugins["forge"].Package)
	f.cfg.InstanceName = "studio"
	f.cfg.RemoteAccess.ID = "studio"
	f.cfg.Web = config.Web{Host: "127.0.0.1", Enabled: new(true), Token: config.WebTokenSource{Literal: "operator-studio"}}
	connectRemote(t, laptop, f.testHarness, "")
	f.cfg.RemoteAccess.Clients[0].PluginAccess = "commands"
	graph := f.cfg.Pipelines["release"].Graph
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "step2", Type: "agent", Stage: "step2", Agent: "agent1", Wake: &config.WorkflowWake{Max: 1}})
	for i, e := range graph.Edges {
		if e.To == "deploy" {
			graph.Edges[i].To = "step2"
		}
	}
	graph.Edges = append(graph.Edges, conditionTestEdge("step2", "complete", "deploy"), conditionTestEdge("step2", "failed", "stop"))
	f.delay.Store(true)
	f.saveConfig()
	d, stop := f.start(false)
	wait := f.awaitApproval(d, "").GraphState.Wait
	decision, err := d.RunPlugin(t.Context(), f.approvalRequest(d, "approve", wait.ID, f.sha))
	require.NoError(t, err)
	require.Equal(t, "complete", decision.Status, "%+v", decision.Error)
	f.clock.Advance(wait.Poll)
	parked := awaitWorkflowWaitTestTicket(t, f.testHarness, forgeReleaseID, func(tkt *ticket.Ticket) bool {
		w := workflowWait(tkt)
		return w != nil && w.Kind == "timer" && w.Phase == "pending"
	})
	state := parked.GraphState
	checks, approval := state.PluginResults["ci"], state.PluginResults["approve"]
	require.Equal(t, wait.FrozenBindings["checks"], checks)
	require.Equal(t, wait.ID, approval.WaitID)
	require.JSONEq(t, string(decision.Result), approval.Data)
	require.Len(t, state.Transitions, 3)
	require.Equal(t, &checks, state.Transitions[1].PluginResult)
	require.Equal(t, &approval, state.Transitions[2].PluginResult)
	before := pluginTraces(t, d)
	released := map[string]string{}
	for _, a := range before {
		if a.Decision == pluginwire.Released {
			released[a.WaitID] = a.Port
		}
	}
	require.Equal(t, map[string]string{checks.WaitID: "pass", approval.WaitID: "approved"}, released)
	stop()
	d, stop = f.start(false)
	api := operatorPlugins(d)
	for _, a := range before {
		api.request(t, "GET", "traces/"+a.TraceID, nil, http.StatusGone, nil)
	}
	laptop.cfg.RemoteServers[0].URL = "http://" + *d.webAddr.Load()
	board := newPeerChecksDaemon(t, laptop)
	events, unsubscribe := board.Subscribe()
	defer unsubscribe()
	runDaemon(t, board)
	expectRemotePluginEvent(t, events, "server-studio", "connected", pluginwire.PluginChange{})
	require.Eventually(t, func() bool {
		cards, live := board.RemoteCards("server-studio")
		return live && len(cards) == 1 && cards[0].ID == forgeReleaseID
	}, 5*time.Second, 20*time.Millisecond)
	peer := remoteActionAPI{base: "http://" + *board.webAddr.Load() + "/api/servers/server-studio/plugins/", token: laptop.cfg.Web.Token.Literal}
	var catalog pluginwire.PeerCatalog
	peer.request(t, "GET", "catalog?ticket="+forgeReleaseID, nil, 200, &catalog)
	req := pluginwire.CommandRequest{Command: "forge/refresh", RequestID: "display", Ticket: forgeReleaseID, Source: "primary", Board: catalog.Board, Revision: catalog.Revision, TargetRevision: catalog.TargetRevision}
	var refreshed, replayed pluginwire.CommandResponse
	peer.request(t, "POST", "run", req, 200, &refreshed)
	require.Equal(t, "complete", refreshed.Status, "%+v", refreshed.Error)
	require.JSONEq(t, fmt.Sprintf(`{"summary":"rebuild failed %s"}`, f.sha), string(refreshed.Result))
	peer.request(t, "GET", "requests/display?board="+req.Board, nil, 200, &replayed)
	require.Equal(t, refreshed, replayed)
	var badge pluginwire.ViewResponse
	peer.request(t, "POST", "view", pluginwire.ViewRequest{Board: req.Board, Revision: req.Revision, Source: "primary", View: "forge/badge", Tickets: []string{req.Ticket}}, 200, &badge)
	require.Len(t, badge.Components, 1)
	require.Equal(t, "rebuild failed "+f.sha, badge.Components[0].Text)
	require.Equal(t, state, f.readTask(forgeReleaseID+".md").GraphState)
	requireForgeRefresh(t, d, forgeReleaseID, req.RequestID)
	require.Zero(t, board.ListPlugins()[0].Calls)
	require.Zero(t, deployments.Load())
	f.clock.Advance(state.Wait.Until.Sub(f.clock.Now()))
	var deployed string
	select {
	case deployed = <-body:
	case <-time.After(15 * time.Second):
		t.Fatal("deployment did not reach the provider after the timer")
	}
	finished := f.waitForStatus(forgeReleaseID+".md", ticket.StatusHumanReview, 10*time.Second)
	stop()
	require.EqualValues(t, 2, f.checks.Load())
	require.EqualValues(t, 1, deployments.Load())
	last := finished.History[len(finished.History)-1]
	require.Equal(t, "deploy", last.Stage)
	operation := state.ExecutionID + ":" + last.NodeVisitID
	require.JSONEq(t, fmt.Sprintf(`{"commit":%q,"checks":%s,"approval":%s,"operation":%q}`, f.sha, checks.Data, approval.Data, operation), deployed)
}

func TestForgeProviderRefusalTrace(t *testing.T) {
	h := remoteHarness(t, "studio")
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/check", r.RequestURI)
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(provider.Close)
	source := forgeFixture(t, map[string]map[string]string{"plugin.lua": {
		`run = checks.refresh,`: `run = function(i)
    if i.request_id=='after' then k.http.request{provider='ci',path='/check',method='GET'} end
    return k.refuse('no_report')
  end,`,
	}})
	installForgeSource(t, h, provider.URL, source)
	h.cfg.Web.Enabled = new(true)
	d := newPeerChecksDaemon(t, h)
	runDaemon(t, d)
	api := operatorPlugins(d)
	var cat pluginwire.PluginCatalog
	api.request(t, "GET", "catalog?ticket=same", nil, 200, &cat)
	for _, tc := range []struct {
		id, status, code string
		decision         pluginwire.Reason
		calls            int32
	}{
		{"clean", "failed", "refused", pluginwire.Failed, 0}, {"after", "uncertain", "uncertain", pluginwire.Uncertain, 1},
	} {
		req := pluginwire.CommandRequest{Command: "forge/refresh", RequestID: tc.id, Ticket: "same", Source: "primary", Board: cat.Board, Revision: cat.Revision, TargetRevision: cat.TargetRevision}
		var result, replay pluginwire.CommandResponse
		api.request(t, "POST", "run", req, 200, &result)
		require.Equal(t, tc.status, result.Status)
		require.NotNil(t, result.Error)
		require.Equal(t, tc.code, result.Error.Code)
		api.request(t, "GET", "requests/"+tc.id, nil, 200, &replay)
		require.Equal(t, result, replay)
		require.Equal(t, tc.calls, calls.Load())
		var matched []pluginwire.Trace
		for _, a := range pluginTraces(t, d) {
			if a.RequestID == tc.id {
				matched = append(matched, a)
			}
		}
		require.Len(t, matched, 1)
		require.Equal(t, tc.decision, matched[0].Decision)
		require.Len(t, matched[0].Host, int(tc.calls))
		if tc.calls > 0 {
			require.Equal(t, "provider.http", matched[0].Host[0].Operation)
		}
	}
}
