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

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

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

	r := d.pluginRuntime.Load()
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_, _ = r.Invoke(ctx, "command", req.Command, r.Interactive()[0].Generation, func(context.Context, pluginwire.PluginContext) (json.RawMessage, error) {
			close(held)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, context.Canceled
		})
	}()
	select {
	case <-held:
	case <-time.After(4 * time.Second):
		t.Fatal("registry busy")
	}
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
	close(release)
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
	r.Replace(nil)
	for _, check := range []func() (pluginwire.CommandResponse, error){func() (pluginwire.CommandResponse, error) { return d.PluginRequest(ctx, "one") }, func() (pluginwire.CommandResponse, error) { return d.RunPlugin(ctx, req) }} {
		got, err := check()
		require.NoError(t, err)
		require.Equal(t, res, got)
	}
}
