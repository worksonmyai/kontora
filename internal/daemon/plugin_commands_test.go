package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func startPluginCommandPeer(t *testing.T, d *Daemon) string {
	t.Helper()
	return startPluginCommandOwner(t, d, "owner")
}

func startPluginCommandOwner(t *testing.T, svc web.TicketService, owner string) string {
	t.Helper()
	access := config.RemoteAccess{ID: owner}
	for _, name := range []string{"first", "second"} {
		path := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(path, []byte(name), 0o600))
		access.Clients = append(access.Clients, config.RemoteClient{Name: name, TokenFile: path, PluginAccess: "commands"})
	}
	srv, err := web.New(svc, web.NewSSEBroker(), "127.0.0.1", 0, "local", nil, "", testLogger(t), web.WithPeers(access, nil))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return "http://" + srv.Addr() + "/api/peer/v1/plugins/"
}

func runPeerPluginCommand(t *testing.T, base, client string, req pluginwire.CommandRequest) pluginwire.CommandResponse {
	t.Helper()
	api := remoteActionAPI{base: base, token: client}
	var response pluginwire.CommandResponse
	api.requestWithHeaders(t, "POST", "run", req, http.Header{"X-Kontora-Board": {"owner"}}, http.StatusOK, &response)
	return response
}

func loadPeerCommandPlugin(t *testing.T, d *Daemon, source string, grants ...string) {
	t.Helper()
	path := writeHookPlugin(t, t.TempDir(), "ci", source)
	entry := config.Plugin{Package: path, Grants: grants}
	cfg := d.config()
	cfg.Plugins = map[string]config.Plugin{"ci": entry}
	plugin, err := configload.LoadConfigured(t.Context(), "ci", path, entry, lua.Options{})
	require.NoError(t, err)
	stop, err := d.startPlugins(t.Context(), cfg, configload.Plugins{"ci": plugin})
	require.NoError(t, err)
	t.Cleanup(stop)
}

func holdPluginCommand(t *testing.T, d *Daemon, command string) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r := d.pluginRuntime.Load()
	held := make(chan struct{})
	go func() {
		_, _ = r.Invoke(ctx, "command", command, r.Interactive()[0].Generation, func(ctx context.Context, _ pluginwire.PluginContext) (json.RawMessage, error) {
			close(held)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}()
	select {
	case <-held:
	case <-time.After(4 * time.Second):
		cancel()
		t.Fatal("registry busy")
	}
	return cancel
}

func TestPluginPeerCommandOwnerIDs(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	seedPluginEventTicket(h, d, "tst-check", h.taskMD("tst-check", "open", "one-stage"))
	loadPeerCommandPlugin(t, d, `
return k.plugin{name='ci',api_version=2,commands={
 {id='check',label='Check',scope='ticket',result={{name='key',type='string',required=true}},
  run=function(i) return {key=i.request_id} end}
}}`)
	catalog, err := d.PluginCatalog(t.Context(), "tst-check")
	require.NoError(t, err)
	req := pluginwire.CommandRequest{
		Command: "ci/check", Board: catalog.Board, Source: "primary", Ticket: "tst-check",
		Revision: catalog.Revision, TargetRevision: catalog.TargetRevision, RequestID: "shared",
	}
	// Both servers share a daemon so only the authenticated owner ID differs.
	var keys []string
	for _, owner := range []string{"studio", "office"} {
		api := remoteActionAPI{base: startPluginCommandOwner(t, d, owner), token: "first"}
		headers := http.Header{"X-Kontora-Board": {owner}}
		path := "requests/shared?board=" + req.Board
		api.requestWithHeaders(t, "GET", path, nil, headers, http.StatusNotFound, nil)
		var result, receipt pluginwire.CommandResponse
		api.requestWithHeaders(t, "POST", "run", req, headers, http.StatusOK, &result)
		require.Equal(t, "complete", result.Status, "%v", result.Error)
		require.Equal(t, req.RequestID, result.RequestID)
		var value struct{ Key string }
		require.NoError(t, json.Unmarshal(result.Result, &value))
		require.NotEmpty(t, value.Key)
		keys = append(keys, value.Key)
		api.requestWithHeaders(t, "GET", path, nil, headers, http.StatusOK, &receipt)
		require.Equal(t, result, receipt)
	}
	require.NotEqual(t, keys[0], keys[1])
}

type reloadAfterCatalog struct{ *Daemon }

func (d reloadAfterCatalog) PluginCatalog(ctx context.Context, id string) (pluginwire.PluginCatalog, error) {
	catalog, err := d.Daemon.PluginCatalog(ctx, id)
	d.pluginRuntime.Load().Replace(nil)
	return catalog, err
}

func TestPluginPeerCatalogGeneration(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	loadPeerCommandPlugin(t, d, `
return k.plugin{name='ci',version='1',api_version=2,commands={
 {id='check',label='Check',scope='ticket',run=function() return {} end}
}}`)
	d.pluginRuntime.Load().ReloadFailed("ci", "", errors.New("bad update"))
	api := remoteActionAPI{base: startPluginCommandOwner(t, reloadAfterCatalog{d}, "studio"), token: "first"}
	var catalog pluginwire.PeerCatalog
	body, _ := api.requestWithHeaders(t, "GET", "catalog", nil, http.Header{"X-Kontora-Board": {"studio"}}, http.StatusOK, &catalog)
	require.NotContains(t, string(body), "bad update")
	require.Empty(t, d.ListPlugins())
	require.Len(t, catalog.Commands, 1)
	require.Equal(t, "ci/check", catalog.Commands[0].ID)
	require.Equal(t, []pluginwire.PeerPackage{{Name: "ci", Version: "1", Status: "error"}}, catalog.Packages)
}

func TestPluginPeerCommandScopeAndQueue(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	seedPluginEventTicket(h, d, "tst-check", h.taskMD("tst-check", "open", "one-stage"))
	loadPeerCommandPlugin(t, d, `
return k.plugin{name='ci',api_version=2,commands={
 {id='board',label='Board',scope='board',run=function() return {} end},
 {id='check',label='Check',scope='ticket',run=function() return {} end}
}}`)
	base := startPluginCommandPeer(t, d)
	ctx := t.Context()
	catalog, err := d.PluginCatalog(ctx, "tst-check")
	require.NoError(t, err)
	req := pluginwire.CommandRequest{Command: "ci/board", Board: catalog.Board, Source: "primary", Ticket: "tst-check", Revision: catalog.Revision, TargetRevision: catalog.TargetRevision, RequestID: "shared"}
	api := remoteActionAPI{base: base, token: "first"}
	api.requestWithHeaders(t, "POST", "run", req, http.Header{"X-Kontora-Board": {"owner"}}, http.StatusForbidden, nil)
	require.Zero(t, d.ListPlugins()[0].Calls)

	// Hold the callback slot until the owner records the request and we edit the ticket.
	req.Command = "ci/check"
	release := holdPluginCommand(t, d, req.Command)
	data, err := json.Marshal(req)
	require.NoError(t, err)
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"run", bytes.NewReader(data))
	require.NoError(t, err)
	post.Header.Set("X-Kontora-Board", "owner")
	post.Header.Set("Authorization", "Bearer first")
	post.Header.Set("Content-Type", "application/json")
	lookup, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"requests/shared?board="+req.Board, nil)
	require.NoError(t, err)
	lookup.Header = post.Header.Clone()
	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(post)
		if err == nil {
			defer resp.Body.Close()
			var reply pluginwire.CommandResponse
			if err = json.NewDecoder(resp.Body).Decode(&reply); err == nil && (reply.Error == nil || reply.Error.Code != "conflict") {
				err = fmt.Errorf("expected conflict, got %+v", reply)
			}
		}
		done <- err
	}()
	require.Eventually(t, func() bool {
		resp, err := http.DefaultClient.Do(lookup.Clone(ctx))
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 4*time.Second, 10*time.Millisecond)
	require.Equal(t, "uncertain", runPeerPluginCommand(t, base, "first", req).Status)
	h.writeTicket("tst-check.md", h.taskMD("tst-check", "paused", "one-stage"))
	release()
	require.NoError(t, <-done)
	replayed := runPeerPluginCommand(t, base, "first", req)
	require.Equal(t, "failed", replayed.Status)
	require.Equal(t, "conflict", replayed.Error.Code)
	require.EqualValues(t, 2, d.ListPlugins()[0].Calls, "slot holder and one queued dispatch")
}

func TestPluginCommandRefusal(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.lua")
	require.NoError(t, os.WriteFile(path, []byte(`
local k=require('kontora')
return k.plugin{name='ci',api_version=2,permissions={'state.write'},
 commands={{id='check',label='Check',scope='board',timeout='1s',refusals={no_report='No report'},
 run=function(i)
   local op=i.request_id
   if op=='write' then k.state.set('key',true)
   elseif op=='denied' then assert(not pcall(k.tickets.create,{title='draft'}))
   elseif op=='state' then assert(not pcall(k.state.get,'key'))
   elseif op=='log' then k.log.info('private detail')
   elseif op=='http' then assert(not pcall(k.http.request,{url='https://example.invalid/'}))
   elseif op=='exec' then assert(not pcall(k.exec,{cmd={'/not-a-command'}}))
   elseif op=='permanent' then error(k.permanent('private detail'))
   elseif op=='raised' then error(k.refuse('no_report'))
   elseif op=='unknown' then return k.refuse('not_declared')
   elseif op=='timeout' then while true do end end
   return k.refuse('no_report')
 end}}}`), 0o600))
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("auto_pick_up: false\nplugins_dir: %q\nplugins: {sample: {package: %q, grants: [state.write]}}\n", dir, path)}))
	startPluginHostTestDaemon(t, h, d)
	catalog, err := d.PluginCatalog(t.Context(), "")
	require.NoError(t, err)
	for _, id := range []string{"clean", "write", "denied", "state", "log", "http", "exec", "permanent", "raised", "unknown", "timeout"} {
		t.Run(id, func(t *testing.T) {
			req := pluginwire.CommandRequest{Command: "sample/check", Board: catalog.Board, Source: "primary", Revision: catalog.Revision, RequestID: id}
			out, err := d.RunPlugin(t.Context(), req)
			require.NoError(t, err)
			require.Empty(t, out.Result)
			if id == "clean" {
				require.Equal(t, "failed", out.Status)
				require.Equal(t, &pluginwire.ResourceError{Code: "refused", Message: "No report"}, out.Error)
			} else {
				require.Equal(t, "uncertain", out.Status)
				require.Equal(t, &pluginwire.ResourceError{Code: "uncertain", Message: "command did not return a usable response; inspect its effects"}, out.Error)
			}
		})
	}
}

func TestInteractivePluginCommands(t *testing.T) {
	h := newReloadHarness(t)
	h.writeTicket("tst-check.md", h.taskMD("tst-check", "open", "one-stage"))
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.lua")
	require.NoError(t, os.WriteFile(path, []byte(`
local k=require('kontora')
return k.plugin{name='ci',api_version=2,permissions={'state.read','state.write','tickets.read'},
 settings={{name='key',type='string',sensitive=true,default='not-public'}},
 commands={{id='refresh',label='Refresh checks',confirmation='Check this revision?',scope='ticket',
 fields={{name='label',type='string',default='build'}},
 result={{name='summary',type='string',required=true},{name='secret',type='string',sensitive=true}},
 run=function(i)
   assert(i.plugin.settings.key=='not-public' and i.source=='primary' and i.ticket_id=='tst-check')
   assert(k.tickets.get(i.ticket_id).revision==i.revision)
   local n=(k.state.get('count') or 0)+1
   k.state.set('count',n)
   return {summary=i.args.label..' '..n,secret='do-not-store'}
 end}, {id='unsafe',label='Unsafe',scope='board',result={{name='msg',type='string'}},run=function() return {msg='<script>'} end},
 {id='quick',label='Quick',scope='board',timeout='50ms',run=function() return {} end}},
 views={{id='panel',label='Checks',kind='ticket_panel',commands={'refresh'},render=function()
  assert(not pcall(k.state.set,'count',100) and not pcall(k.tickets.get,'tst-check'))
  return {components={{type='text',text=tostring(k.state.get('count') or 0)}}}
 end}}
}`), 0o600))
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("auto_pick_up: false\nplugins_dir: %q\nplugins: {sample: {package: %q, grants: [state.read, state.write, tickets.read]}}\n", dir, path)}))
	startPluginHostTestDaemon(t, h, d)
	ctx := t.Context()
	catalog, err := d.PluginCatalog(ctx, "tst-check")
	require.NoError(t, err)
	require.Len(t, catalog.Commands, 3)
	require.Equal(t, "sample/refresh", catalog.Commands[0].ID)
	require.Equal(t, []string{"sample/refresh"}, catalog.Views[0].Commands)
	require.Len(t, catalog.Forms, 1)
	data, err := json.Marshal(catalog)
	require.NoError(t, err)
	require.NotContains(t, string(data), "not-public")
	req := pluginwire.CommandRequest{Command: "sample/refresh", Board: catalog.Board, Source: "primary", Ticket: "tst-check", Revision: catalog.Revision, TargetRevision: catalog.TargetRevision, RequestID: "one", Confirmed: true}
	for _, tc := range []struct {
		name, code string
		edit       func(*pluginwire.CommandRequest)
	}{
		{"board", "conflict", func(r *pluginwire.CommandRequest) { r.Board = "other" }},
		{"generation", "conflict", func(r *pluginwire.CommandRequest) { r.Revision = "old" }},
		{"ticket", "conflict", func(r *pluginwire.CommandRequest) { r.TargetRevision = "old" }},
		{"source", "denied", func(r *pluginwire.CommandRequest) { r.Source = "secondary" }},
		{"arguments", "invalid", func(r *pluginwire.CommandRequest) { r.Args = json.RawMessage(`{"extra":true}`) }},
		{"confirm", "denied", func(r *pluginwire.CommandRequest) { r.Confirmed = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := req
			tc.edit(&bad)
			_, err := d.RunPlugin(ctx, bad)
			require.ErrorContains(t, err, tc.code)
		})
	}
	view := func(want string) string {
		t.Helper()
		resp, err := d.PluginView(ctx, pluginwire.ViewRequest{Board: req.Board, Source: req.Source, Revision: req.Revision, View: "sample/panel", Tickets: []string{req.Ticket}})
		require.NoError(t, err)
		require.Len(t, resp.Components, 1)
		require.Equal(t, want, resp.Components[0].Text)
		return resp.TargetRevisions[req.Ticket]
	}
	req.TargetRevision = view("0")
	require.Equal(t, catalog.TargetRevision, req.TargetRevision)
	events, unsubscribe := d.broker.Subscribe()
	defer unsubscribe()
	res, err := d.RunPlugin(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "complete", res.Status, "%v", res.Error)
	var changes []pluginwire.PluginChange
	for len(events) > 0 {
		if ev := <-events; ev.Type == "plugins_updated" {
			changes = append(changes, ev.PluginChange)
		}
	}
	require.Equal(t, []pluginwire.PluginChange{{Kind: "state", Plugin: "sample"}}, changes)
	require.JSONEq(t, `{"summary":"build 1"}`, string(res.Result))
	view("1")
	dup := req
	dup.Args = json.RawMessage(`{"label":"test"}`)
	_, err = d.RunPlugin(ctx, dup)
	require.ErrorContains(t, err, "conflict")
	unsafe := pluginwire.CommandRequest{Command: "sample/unsafe", Board: req.Board, Source: req.Source, Revision: req.Revision, RequestID: "unsafe"}
	out, err := d.RunPlugin(ctx, unsafe)
	require.NoError(t, err)
	require.Equal(t, "failed", out.Status)
	require.Empty(t, out.Result)

	release := holdPluginCommand(t, d, req.Command)
	quick := pluginwire.CommandRequest{Command: "sample/quick", Board: req.Board, Source: req.Source, Revision: req.Revision, RequestID: "timeout"}
	timedOut, err := d.RunPlugin(ctx, quick)
	require.NoError(t, err)
	require.Equal(t, "failed", timedOut.Status)
	require.NotNil(t, timedOut.Error)
	require.Equal(t, "timeout", timedOut.Error.Code)

	queued := req
	queued.RequestID = "queued"
	done := make(chan error, 1)
	go func() {
		response, err := d.RunPlugin(ctx, queued)
		if err == nil && (response.Error == nil || response.Error.Code != "conflict") {
			err = fmt.Errorf("expected conflict, got %+v", response)
		}
		done <- err
	}()
	require.Eventually(t, func() bool {
		status, err := d.PluginRequest(ctx, queued.RequestID)
		return err == nil && status.Status == "uncertain"
	}, 4*time.Second, 10*time.Millisecond)
	h.writeTicket("tst-check.md", h.taskMD("tst-check", "paused", "one-stage"))
	release()
	require.NoError(t, <-done)
	replayed, err := d.RunPlugin(ctx, quick)
	require.NoError(t, err)
	require.Equal(t, timedOut, replayed)
	updated, err := d.PluginCatalog(ctx, req.Ticket)
	require.NoError(t, err)
	require.NotEqual(t, req.TargetRevision, updated.TargetRevision)
	stale := req
	stale.RequestID = "after-edit"
	_, err = d.RunPlugin(ctx, stale)
	require.ErrorContains(t, err, "conflict")
	replayed, err = d.RunPlugin(ctx, req)
	require.NoError(t, err)
	require.Equal(t, res, replayed)
	changed := req
	changed.TargetRevision = updated.TargetRevision
	_, err = d.RunPlugin(ctx, changed)
	require.ErrorContains(t, err, "request_id already used with different input")
	view("1")
	d.pluginRuntime.Load().Replace(nil)
	for _, check := range []func() (pluginwire.CommandResponse, error){func() (pluginwire.CommandResponse, error) { return d.PluginRequest(ctx, "one") }, func() (pluginwire.CommandResponse, error) { return d.RunPlugin(ctx, req) }} {
		got, err := check()
		require.NoError(t, err)
		require.Equal(t, res, got)
	}
}
