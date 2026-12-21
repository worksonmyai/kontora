package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func newViewDaemon(t *testing.T, grants string) (*Daemon, pluginwire.ViewRequest) {
	t.Helper()
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "provider.lua")
	require.NoError(t, os.WriteFile(path, []byte(`
local k=require('kontora')
local function one(c) return {components={c}} end
return k.plugin{
 name='provider',api_version=2,required_features={'rich_views'},permissions={'tickets.read','runs.read','workflows.read','state.read','state.write'},
 settings={{name='key',type='string',sensitive=true,default='not-public'}},
 commands={{id='refresh',label='Refresh',scope='ticket',run=function() end}},
 views={
  {id='cards',kind='card_badge',label='Cards',commands={'refresh'},render=function(i)
    assert(i.plugin==nil and i.settings==nil)
    assert(not pcall(k.tickets.get,'a') and not pcall(k.state.set,'view','changed'))
    assert(not pcall(k.state.get,'view'))
    local cards={}
    for _,t in ipairs(i.tickets) do
      assert(t.source=='primary' and t.body==nil and t.history==nil and t.graph_execution==nil and t.revision==nil)
      table.insert(cards,{type='badge',ticket=t.id,text=t.status})
    end
    return {components=cards}
  end},
  {id='panel',kind='ticket_panel',label='Checks',commands={'refresh'},render=function(i)
    local t=i.tickets[1]
    assert(#i.tickets==1 and t.body==nil and #t.revision==64)
    local sha,execution='none','none'
    if t.history then
      assert(t.history[1].wait==nil and t.history[1].captures==nil)
      sha=t.history[1].outputs.commit.sha
    end
    if t.graph_execution then
      local w=t.graph_execution.wait
      assert(w.command==nil and w.output==nil and w.log_path==nil and w.probe_error==nil)
      execution=t.graph_execution.execution_id
    end
    return one{type='button',command='refresh',label=sha..' '..execution}
  end},
  {id='queue',kind='queue',label='Failed',commands={'refresh'},render=function(i)
    local ids=k.json.array({})
    for _,t in ipairs(i.tickets) do assert(t.revision==nil) table.insert(ids,1,t.id) end
    return one{type='ticket_list',tickets=ids}
  end},
  {id='page',kind='page',label='Page',render=function(i)
    return one{type='text',text=tostring(#i.tickets)}
  end},
  {id='rich',kind='ticket_tab',label='Details',features={'rich_views'},render=function()
    return one{type='code',text='details'}
  end},
  {id='outside',kind='ticket_tab',label='Other ticket',render=function() return one{type='text',ticket='b',text='wrong'} end},
  {id='control',kind='page',label='Undeclared',render=function() return one{type='button',command='refresh'} end},
  {id='markup',kind='page',label='Markup',render=function() return one{type='text',text='<script>'} end},
  {id='failure',kind='page',label='Failure',render=function() error('not-public') end}
 }
}`), 0o600))
	extra := fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {package: %q, grants: [%s]}}\n", dir, path, grants)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: extra}))
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	d.startupPlugins = nil
	t.Cleanup(stop)
	for _, id := range []string{"a", "b", "c", "hidden"} {
		path := h.writeTicket(id+".md", h.taskMD(id, "open", "one-stage"))
		d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
	}
	d.tickets["hidden"].ticket.Status = ticket.StatusArchived
	a := d.tickets["a"].ticket
	wait := &ticket.WorkflowWait{Command: "secret", Output: "private", LogPath: "private.log", ProbeError: "private"}
	a.GraphState = &ticket.GraphState{ExecutionID: "execution", Wait: wait}
	a.History = []ticket.HistoryEntry{{Stage: "build", Wait: wait, Captures: []runoutput.Capture{{Path: "private"}},
		Outputs: &runoutput.Outputs{Commit: runoutput.Commit{SHA: "abc"}}}}
	d.installTicketLocked("hidden", d.tickets["hidden"])
	d.installTicketLocked("a", d.tickets["a"])
	catalog, err := d.PluginCatalog(t.Context(), "")
	require.NoError(t, err)
	return d, pluginwire.ViewRequest{Board: catalog.Board, Source: "primary", Revision: catalog.Revision}
}

func newPeerViewClient(t *testing.T, d *Daemon, board string) func(string, pluginwire.ViewRequest, int) pluginwire.ViewResponse {
	t.Helper()
	access := config.RemoteAccess{ID: board}
	for _, level := range []string{"views", "commands"} {
		path := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(path, []byte(level), 0o600))
		access.Clients = append(access.Clients, config.RemoteClient{Name: level, TokenFile: path, PluginAccess: level})
	}
	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "local", nil, d.tmuxSession, testLogger(t), web.WithPeers(access, nil))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return func(level string, view pluginwire.ViewRequest, status int) pluginwire.ViewResponse {
		t.Helper()
		data, err := json.Marshal(view)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+srv.Addr()+"/api/peer/v1/plugins/view", bytes.NewReader(data))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Kontora-Board", board)
		req.Header.Set("Authorization", "Bearer "+level)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, status, resp.StatusCode)
		var result pluginwire.ViewResponse
		if status == http.StatusOK {
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
		}
		return result
	}
}

func TestPluginViewApplicationAccess(t *testing.T) {
	d, req := newViewDaemon(t, "tickets.read")
	req.View, req.Tickets = "ci/rich", []string{"a"}
	_, err := d.PluginView(t.Context(), req)
	require.ErrorContains(t, err, "unknown plugin view")
	req.Features = []string{"rich_views"}
	model, err := d.PluginView(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, "details", model.Components[0].Text)
	peer := newPeerViewClient(t, d, "owner")
	peer("commands", req, http.StatusForbidden)
}

func TestPluginViewPeerOwnersAndLocalCache(t *testing.T) {
	first, a := newViewDaemon(t, "tickets.read, runs.read")
	second, b := newViewDaemon(t, "tickets.read, runs.read")
	second.tickets["a"].ticket.History[0].Outputs.Commit.SHA = "def"
	second.installTicketLocked("a", second.tickets["a"])
	one := newPeerViewClient(t, first, "one")
	two := newPeerViewClient(t, second, "two")
	a.View, a.Tickets = "ci/panel", []string{"a"}
	b.View, b.Tickets = a.View, a.Tickets

	invalid := a
	invalid.View = "ci/queue"
	one("commands", invalid, http.StatusForbidden)
	invalid.Tickets = nil
	one("views", invalid, http.StatusForbidden)
	invalid = a
	invalid.Tickets = []string{"a", "b"}
	one("commands", invalid, http.StatusBadRequest)
	two("commands", a, http.StatusConflict)
	require.Zero(t, first.ListPlugins()[0].Calls)
	require.Zero(t, second.ListPlugins()[0].Calls)

	// A read-only miss must still populate the cache with the local controls.
	readOnly := one("views", a, http.StatusOK)
	require.Equal(t, pluginwire.ViewResponse{Components: []pluginwire.Component{}}, readOnly)
	other := two("commands", b, http.StatusOK)
	got := one("commands", a, http.StatusOK)
	for _, tc := range []struct {
		d     *Daemon
		req   pluginwire.ViewRequest
		model pluginwire.ViewResponse
		label string
	}{
		{first, a, got, "abc none"},
		{second, b, other, "def none"},
	} {
		require.Equal(t, []pluginwire.Component{{Type: "button", Label: tc.label, Command: "ci/refresh", Ticket: "a"}}, tc.model.Components)
		require.Equal(t, map[string]string{"a": pluginTicketRevision(tc.d.tickets["a"].ticket)}, tc.model.TargetRevisions)
		local, err := tc.d.PluginView(t.Context(), tc.req)
		require.NoError(t, err)
		require.Equal(t, tc.model, local)
		require.EqualValues(t, 1, tc.d.ListPlugins()[0].Calls)
	}
	require.NotEqual(t, got.TargetRevisions["a"], other.TargetRevisions["a"])
}

func TestPluginViewBatchesCardsAndInvalidatesCache(t *testing.T) {
	d, req := newViewDaemon(t, "tickets.read, runs.read, workflows.read, state.write")
	req.View, req.Tickets = "ci/cards", []string{"b", "a"}
	cards := func() []pluginwire.Component {
		t.Helper()
		model, err := d.PluginView(t.Context(), req)
		require.NoError(t, err)
		require.Len(t, model.Components, 2)
		return model.Components
	}
	first := cards()
	require.Equal(t, "b", first[0].Ticket)
	require.Equal(t, "a", first[1].Ticket)
	first[0].Text = "changed by caller"
	require.Equal(t, "open", cards()[0].Text)
	require.EqualValues(t, 1, d.ListPlugins()[0].Calls)
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Plugin: "ci"})
	require.NoError(t, err)
	require.Len(t, history.Attempts, 1, "cache hit must not create another projection attempt")
	a := history.Attempts[0]
	require.Equal(t, pluginwire.Trigger{Plugin: "ci", Kind: "view", Callback: "ci/cards"}, a.Trigger)
	require.Equal(t, pluginwire.OK, a.Outcome)
	require.Equal(t, pluginwire.Accepted, a.Decision)
	req.Tickets = []string{"a", "b"}
	require.Equal(t, "a", cards()[0].Ticket)
	d.mu.Lock()
	d.tickets["a"].ticket.Status = ticket.StatusPaused
	d.installTicketLocked("a", d.tickets["a"])
	d.publishTicketSnapshotLocked("a")
	d.mu.Unlock()
	require.Equal(t, "paused", cards()[0].Text)
	require.EqualValues(t, 3, d.ListPlugins()[0].Calls)

	req.View, req.Tickets = "ci/queue", nil
	queue, err := d.PluginView(t.Context(), req)
	require.NoError(t, err)
	require.Len(t, queue.Components, 1)
	require.Equal(t, []string{"c", "b", "a"}, queue.Components[0].Tickets)
	require.NoError(t, d.ReloadPlugin(t.Context(), "ci"))
	again, err := d.PluginView(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, queue, again)
	require.EqualValues(t, 5, d.ListPlugins()[0].Calls)
	d.pluginRuntime.Load().Replace(nil)
	_, err = d.PluginView(t.Context(), req)
	require.ErrorContains(t, err, "conflict")
}

func TestPluginViewTicketEventsKeepUnrelatedResults(t *testing.T) {
	d, req := newViewDaemon(t, "tickets.read")
	load := func(view string, ids ...string) pluginwire.ViewResponse {
		t.Helper()
		req.View, req.Tickets = "ci/"+view, ids
		model, err := d.PluginView(t.Context(), req)
		require.NoError(t, err)
		return model
	}
	panel := load("panel", "a")
	cards := load("cards", "b", "a")
	require.Equal(t, map[string]string{
		"a": pluginTicketRevision(d.tickets["a"].ticket),
		"b": pluginTicketRevision(d.tickets["b"].ticket),
	}, cards.TargetRevisions)
	queue := load("queue")
	require.Equal(t, pluginTicketRevision(d.tickets["c"].ticket), queue.TargetRevisions["c"])
	require.NotContains(t, queue.TargetRevisions, "hidden")
	delete(queue.TargetRevisions, "c")
	require.Contains(t, load("queue").TargetRevisions, "c")
	d.mu.Lock()
	d.tickets["c"].ticket.Status = ticket.StatusPaused
	d.installTicketLocked("c", d.tickets["c"])
	d.publishTicketSnapshotLocked("c")
	d.mu.Unlock()
	require.Equal(t, panel, load("panel", "a"))
	require.Equal(t, cards, load("cards", "b", "a"))
	require.EqualValues(t, 3, d.ListPlugins()[0].Calls)
	d.mu.Lock()
	deleted := d.tickets["b"]
	d.removeTicketLocked("b")
	d.broadcastTicketDeleted(deleted)
	d.mu.Unlock()
	require.Equal(t, panel, load("panel", "a"))
	request := req
	request.View, request.Tickets = "ci/cards", []string{"b", "a"}
	_, err := d.PluginView(t.Context(), request)
	require.ErrorContains(t, err, "not_found")
	require.Equal(t, []string{"c", "a"}, load("queue").Components[0].Tickets)
	require.EqualValues(t, 4, d.ListPlugins()[0].Calls)
}

func TestPluginViewCardBatchLimit(t *testing.T) {
	d, req := newViewDaemon(t, "tickets.read")
	req.View = "ci/cards"
	for i := range 100 {
		id := fmt.Sprintf("visible-%d", i)
		d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Status: ticket.StatusOpen}})
		req.Tickets = append(req.Tickets, id)
	}
	model, err := d.PluginView(t.Context(), req)
	require.NoError(t, err)
	require.Len(t, model.Components, 100)
	req.Tickets = append(req.Tickets, "a")
	_, err = d.PluginView(t.Context(), req)
	require.ErrorContains(t, err, "invalid")
	require.EqualValues(t, 1, d.ListPlugins()[0].Calls)
}

func TestPluginViewReadGrants(t *testing.T) {
	for _, tc := range []struct{ grants, want string }{
		{"tickets.read", "none none"},
		{"tickets.read, runs.read", "abc none"},
		{"tickets.read, workflows.read", "none execution"},
	} {
		t.Run(tc.grants, func(t *testing.T) {
			d, req := newViewDaemon(t, tc.grants)
			req.View, req.Tickets = "ci/panel", []string{"a"}
			model, err := d.PluginView(t.Context(), req)
			require.NoError(t, err)
			require.Equal(t, []pluginwire.Component{{Type: "button", Label: tc.want, Command: "ci/refresh", Ticket: "a"}}, model.Components)
		})
	}
	d, req := newViewDaemon(t, "runs.read, workflows.read")
	req.View, req.Tickets = "ci/panel", []string{"a"}
	_, err := d.PluginView(t.Context(), req)
	require.ErrorContains(t, err, "denied")
	req.View, req.Tickets = "ci/queue", nil
	_, err = d.PluginView(t.Context(), req)
	require.ErrorContains(t, err, "denied")
	req.View = "ci/page"
	model, err := d.PluginView(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, []pluginwire.Component{{Type: "text", Text: "0"}}, model.Components)
	d.mu.Lock()
	d.publishTicketSnapshotLocked("a")
	d.mu.Unlock()
	_, err = d.PluginView(t.Context(), req)
	require.NoError(t, err)
	require.EqualValues(t, 1, d.ListPlugins()[0].Calls, "a page without tickets.read does not depend on the board")
}

func TestPluginViewRejectsInvalidRequestsAndUnsafeResults(t *testing.T) {
	d, base := newViewDaemon(t, "tickets.read")
	for _, tc := range []struct {
		name, code string
		edit       func(*pluginwire.ViewRequest)
	}{
		{"wrong board", "conflict", func(r *pluginwire.ViewRequest) { r.Board = "other" }},
		{"old catalog", "conflict", func(r *pluginwire.ViewRequest) { r.Revision = "old" }},
		{"secondary", "denied", func(r *pluginwire.ViewRequest) { r.Source = "remote" }},
		{"missing", "not_found", func(r *pluginwire.ViewRequest) { r.View = "ci/missing" }},
		{"hidden", "not_found", func(r *pluginwire.ViewRequest) { r.Tickets = []string{"hidden"} }},
		{"unknown ID", "not_found", func(r *pluginwire.ViewRequest) { r.Tickets = []string{"missing"} }},
		{"empty", "invalid", func(r *pluginwire.ViewRequest) { r.Tickets = nil }},
		{"duplicate", "invalid", func(r *pluginwire.ViewRequest) { r.Tickets = []string{"a", "a"} }},
		{"unsafe ID", "invalid", func(r *pluginwire.ViewRequest) { r.Tickets = []string{"../a"} }},
		{"board target", "invalid", func(r *pluginwire.ViewRequest) { r.View = "ci/queue" }},
		{"panel targets", "invalid", func(r *pluginwire.ViewRequest) { r.View, r.Tickets = "ci/panel", []string{"a", "b"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := base
			req.View, req.Tickets = "ci/cards", []string{"a"}
			tc.edit(&req)
			_, err := d.PluginView(t.Context(), req)
			require.ErrorContains(t, err, tc.code)
		})
	}
	require.Zero(t, d.ListPlugins()[0].Calls)
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{})
	require.NoError(t, err)
	require.Empty(t, history.Attempts)
	for _, tc := range []struct {
		view, code        string
		ids               []string
		outcome, decision pluginwire.Reason
	}{
		{"outside", "invalid", []string{"a"}, pluginwire.OK, pluginwire.Rejected},
		{"control", "invalid", nil, pluginwire.OK, pluginwire.Rejected},
		{"markup", "invalid", nil, pluginwire.OK, pluginwire.Rejected},
		{"failure", "unavailable", nil, pluginwire.Error, pluginwire.Failed},
	} {
		t.Run(tc.view, func(t *testing.T) {
			req := base
			req.View, req.Tickets = "ci/"+tc.view, tc.ids
			calls := d.ListPlugins()[0].Calls
			for range 2 {
				model, err := d.PluginView(t.Context(), req)
				require.ErrorContains(t, err, tc.code)
				require.NotContains(t, err.Error(), "not-public")
				require.Empty(t, model.Components)
			}
			require.Equal(t, calls+2, d.ListPlugins()[0].Calls)
			history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Failures: true})
			require.NoError(t, err)
			require.Len(t, history.Attempts, int(calls)+2)
			for _, a := range history.Attempts[:2] {
				require.Equal(t, req.View, a.Callback)
				require.Equal(t, tc.outcome, a.Outcome)
				require.Equal(t, tc.decision, a.Decision)
				trace, err := d.pluginHistory.Trace(a.TraceID)
				require.NoError(t, err)
				require.NotContains(t, fmt.Sprintf("%+v", trace), "not-public")
			}
		})
	}
}

type invalidatingViewProvider struct {
	pluginwire.Runtime
	invalidate func()
}

func (p invalidatingViewProvider) Invoke(ctx context.Context, kind, id string, input json.RawMessage) (json.RawMessage, error) {
	data, err := p.Runtime.Invoke(ctx, kind, id, input)
	p.invalidate()
	return data, err
}

func TestPluginViewDiscardsSuccessfulProjection(t *testing.T) {
	for _, reason := range []string{"retired runtime", "edited ticket"} {
		t.Run(reason, func(t *testing.T) {
			h := newHarness(t)
			plugin := loadBoardProvider(t, h.cfg, false, lua.Options{})
			d := h.newDaemon(h.cfg)
			seedProviderBoard(d)
			const id = "tst-001"
			plugin.Runtime = invalidatingViewProvider{plugin.Runtime, func() {
				if reason == "retired runtime" {
					d.pluginRuntime.Load().Replace(nil)
				} else {
					d.pluginViews.invalidateTicket(id)
				}
			}}
			stop, err := d.startPlugins(t.Context(), h.cfg, configload.Plugins{"ci": plugin})
			require.NoError(t, err)
			t.Cleanup(stop)
			old := d.pluginRuntime.Load().Interactive()[0].Generation
			catalog, err := d.PluginCatalog(t.Context(), "")
			require.NoError(t, err)
			_, err = d.PluginView(t.Context(), pluginwire.ViewRequest{Board: catalog.Board, Source: "primary",
				Revision: catalog.Revision, View: "ci/cards", Tickets: []string{id}})
			require.ErrorContains(t, err, "conflict")
			history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Plugin: "ci", TicketID: id, Failures: true})
			require.NoError(t, err)
			require.Len(t, history.Attempts, 1)
			a := history.Attempts[0]
			require.Equal(t, old, a.InstallID)
			require.Equal(t, pluginwire.OK, a.Outcome)
			require.Equal(t, pluginwire.Discarded, a.Decision)
		})
	}
}

func TestPluginViewCacheTicketInvalidation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		key      pluginViewKey
		affected bool
	}{
		{"other panel", pluginViewKey{tickets: "ab"}, false},
		{"same panel", pluginViewKey{tickets: "a"}, true},
		{"other batch", pluginViewKey{tickets: "b\x00aa\x00c"}, false},
		{"same batch", pluginViewKey{tickets: "b\x00a\x00c"}, true},
		{"board", pluginViewKey{readsBoard: true}, true},
		{"no ticket access", pluginViewKey{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cache pluginViewCache
			key := tc.key
			calls := 0
			render := func() (pluginwire.ViewResponse, error) {
				calls++
				return pluginwire.ViewResponse{}, nil
			}
			_, err := cache.load(t.Context(), key, func() (pluginwire.ViewResponse, error) {
				cache.invalidateTicket("a")
				return render()
			})
			if tc.affected {
				require.ErrorContains(t, err, "conflict")
			} else {
				require.NoError(t, err)
			}
			_, err = cache.load(t.Context(), key, render)
			require.NoError(t, err)
			cache.invalidateTicket("a")
			_, err = cache.load(t.Context(), key, render)
			require.NoError(t, err)
			if tc.affected {
				require.Equal(t, 3, calls)
			} else {
				require.Equal(t, 1, calls)
			}
		})
	}
}

func TestPluginViewCacheCoalescesTicketRefreshes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache pluginViewCache
		key := pluginViewKey{view: "ci/panel", tickets: "a"}
		release := make(chan struct{})
		first := make(chan error, 1)
		go func() {
			_, err := cache.load(t.Context(), key, func() (pluginwire.ViewResponse, error) {
				<-release
				return pluginwire.ViewResponse{}, nil
			})
			first <- err
		}()
		synctest.Wait()
		refreshes := make(chan error, 3)
		renders := make(chan struct{}, cap(refreshes))
		for range cap(refreshes) {
			cache.invalidateTicket("a")
			go func() {
				_, err := cache.load(t.Context(), key, func() (pluginwire.ViewResponse, error) {
					renders <- struct{}{}
					return pluginwire.ViewResponse{}, nil
				})
				refreshes <- err
			}()
			synctest.Wait()
		}
		require.Empty(t, refreshes)
		close(release)
		require.ErrorContains(t, <-first, "conflict")
		for range cap(refreshes) {
			require.NoError(t, <-refreshes)
		}
		require.Len(t, renders, 1)
	})
}

func TestPluginViewCacheStateDuringRenders(t *testing.T) {
	d := &Daemon{}
	host := &pluginHost{d: d, name: "ci"}
	ci := pluginViewKey{view: "ci/panel", tickets: "a"}
	extra := pluginViewKey{view: "ci-extra/panel", tickets: "a"}
	load := d.pluginViews.load
	old := pluginwire.ViewResponse{Components: []pluginwire.Component{{Type: "text", Text: "old"}}}
	fresh := pluginwire.ViewResponse{Components: []pluginwire.Component{{Type: "text", Text: "fresh"}}}
	_, err := load(t.Context(), ci, func() (pluginwire.ViewResponse, error) {
		_, err := load(t.Context(), extra, func() (pluginwire.ViewResponse, error) {
			host.PluginStateChanged()
			return old, nil
		})
		require.NoError(t, err)
		return old, nil
	})
	require.ErrorContains(t, err, "conflict")
	for range 2 {
		for key, want := range map[pluginViewKey]pluginwire.ViewResponse{ci: fresh, extra: old} {
			got, err := load(t.Context(), key, func() (pluginwire.ViewResponse, error) {
				require.Equal(t, ci, key)
				return fresh, nil
			})
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
		host.PluginStateChanged()
	}
}

func TestPluginViewCacheDropsLateResults(t *testing.T) {
	var c pluginViewCache
	key := pluginViewKey{view: "ci/queue"}
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := c.load(t.Context(), key, func() (pluginwire.ViewResponse, error) {
			close(started)
			select {
			case <-release:
			case <-t.Context().Done():
			}
			return pluginwire.ViewResponse{}, nil
		})
		done <- err
	}()
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer cancel()
	unused := func() (pluginwire.ViewResponse, error) {
		t.Fatal("unexpected duplicate render")
		return pluginwire.ViewResponse{}, nil
	}
	_, err := c.load(ctx, key, unused)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	c.invalidate()
	newer := pluginwire.ViewResponse{Components: []pluginwire.Component{{Type: "text", Text: "fresh"}}}
	_, err = c.load(t.Context(), key, func() (pluginwire.ViewResponse, error) { return newer, nil })
	require.NoError(t, err)
	close(release)
	require.ErrorContains(t, <-done, "conflict")
	got, err := c.load(t.Context(), key, unused)
	require.NoError(t, err)
	require.Equal(t, newer, got)
}

func TestPluginViewRefreshAfterDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache pluginViewCache
		key := pluginViewKey{view: "ci/panel"}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := make(chan error, 1)
		go func() {
			_, err := cache.load(ctx, key, func() (pluginwire.ViewResponse, error) {
				<-ctx.Done()
				return pluginwire.ViewResponse{}, ctx.Err()
			})
			first <- err
		}()
		synctest.Wait()
		refresh := make(chan error, 1)
		go func() {
			_, err := cache.load(t.Context(), key, func() (pluginwire.ViewResponse, error) {
				return pluginwire.ViewResponse{}, nil
			})
			refresh <- err
		}()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-first, context.Canceled)
		require.NoError(t, <-refresh)
	})
}

func TestPluginViewCacheEviction(t *testing.T) {
	var c pluginViewCache
	calls := 0
	load := func(id int) {
		t.Helper()
		_, err := c.load(t.Context(), pluginViewKey{tickets: strconv.Itoa(id)}, func() (pluginwire.ViewResponse, error) {
			calls++
			return pluginwire.ViewResponse{}, nil
		})
		require.NoError(t, err)
	}
	for i := range pluginViewCacheSize + 1 {
		load(i)
	}
	load(pluginViewCacheSize)
	require.Equal(t, pluginViewCacheSize+1, calls)
	load(0)
	require.Equal(t, pluginViewCacheSize+2, calls)
}
