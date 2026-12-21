package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginSlotInspection(t *testing.T) {
	h := newReloadHarness(t)
	const id = "tst-slot"
	h.writeTicket(id+".md", h.taskMD(id, "open", "one-stage"))
	dir := t.TempDir()
	archive := filepath.Join(t.TempDir(), "slots.tar")
	digest, err := packagefs.Pack("../../docs/examples/plugins/release-slots", archive)
	require.NoError(t, err)
	path, err := packagefs.Install(archive, digest, dir)
	require.NoError(t, err)
	extra := fmt.Sprintf(`auto_pick_up: false
plugins_dir: %q
plugins:
  slots: {package: %q, grants: [tickets.read, state.read, state.write]}
  other: {package: %q, grants: [tickets.read, state.read, state.write]}
`, dir, path, path)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: extra}), WithDebounce(time.Hour))
	startPluginHostTestDaemon(t, h, d)
	ctx := t.Context()
	catalog, err := d.PluginCatalog(ctx, id)
	require.NoError(t, err)
	inspect := func(name string) []pluginwire.Component {
		t.Helper()
		view, err := d.PluginView(ctx, pluginwire.ViewRequest{Board: catalog.Board, Source: "primary", Revision: catalog.Revision, View: name + "/slots"})
		require.NoError(t, err)
		require.Equal(t, catalog.TargetRevision, view.TargetRevisions[id])
		require.Len(t, view.Components, 1)
		require.Len(t, view.Components[0].Actions, 2)
		return view.Components[0].Actions
	}
	reserve := func(control pluginwire.Component, region, window, request string) pluginwire.CommandRequest {
		return pluginwire.CommandRequest{
			Source: "primary", Board: catalog.Board, Revision: catalog.Revision,
			Ticket: id, TargetRevision: catalog.TargetRevision, Confirmed: true,
			Command: control.Command, RequestID: request,
			Args:       json.RawMessage(fmt.Sprintf(`{"region":%q,"window":%q}`, region, window)),
			Inspection: &pluginwire.ControlInspection{View: "slots/slots", Control: control},
		}
	}
	deny := func(req pluginwire.CommandRequest) {
		t.Helper()
		_, err := d.RunPlugin(ctx, req)
		require.ErrorContains(t, err, "conflict")
	}
	other := inspect("other")
	initial := inspect("slots")
	east, west := initial[0], initial[1]
	require.Equal(t, east.Command, west.Command)
	require.Equal(t, east.Ticket, west.Ticket)
	require.NotEqual(t, east.Preset, west.Preset)
	deny(reserve(east, "west", "morning", "different-preset"))
	changed := east
	changed.Preset = west.Preset
	deny(reserve(changed, "west", "morning", "unseen-preset"))
	events, unsubscribe := d.broker.Subscribe()
	defer unsubscribe()
	first := reserve(east, "east", "morning", "first")
	out, err := d.RunPlugin(ctx, first)
	require.NoError(t, err)
	require.Equal(t, "complete", out.Status, "%v", out.Error)
	require.JSONEq(t, `{"slot":"east:morning","reserved":true}`, string(out.Result))
	var changes []pluginwire.PluginChange
	for len(events) > 0 {
		if ev := <-events; ev.Type == "plugins_updated" {
			changes = append(changes, ev.PluginChange)
		}
	}
	require.Equal(t, []pluginwire.PluginChange{{Kind: "state", Plugin: "slots"}}, changes)
	require.Equal(t, other, inspect("other"))
	for _, plugin := range d.ListPlugins() {
		if plugin.Name == "other" {
			require.EqualValues(t, 1, plugin.Calls)
		}
	}
	replay, err := d.RunPlugin(ctx, first)
	require.NoError(t, err)
	require.Equal(t, out, replay)
	deny(reserve(east, "east", "evening", "stale-choices"))
	updated := inspect("slots")
	require.Equal(t, []string{"evening"}, updated[0].Choices["window"])
	deny(reserve(updated[0], "east", "morning", "not-offered"))
	out, err = d.RunPlugin(ctx, reserve(updated[0], "east", "evening", "second"))
	require.NoError(t, err)
	require.Equal(t, "complete", out.Status, "%v", out.Error)
	disabled := inspect("slots")[0]
	require.NotEmpty(t, disabled.DisabledReason)
	deny(reserve(disabled, "east", "morning", "disabled"))
	disabled.DisabledReason = ""
	deny(reserve(disabled, "east", "morning", "fake-enabled"))
}

func TestPluginQueueInspection(t *testing.T) {
	h := newReloadHarness(t)
	const id = "tst-pick"
	h.writeTicket(id+".md", h.taskMD(id, "open", "one-stage"))
	dir := t.TempDir()
	path := filepath.Join(dir, "builds.lua")
	require.NoError(t, os.WriteFile(path, []byte(`local k=require('kontora')
return k.plugin{name='builds',api_version=2,required_features={'view_controls'},
 permissions={'tickets.read','state.read','state.write'},
 commands={{id='pick',scope='ticket',label='Pick',run=function(i)
   assert(i.ticket_id=='tst-pick') k.state.set('picked',true) return {}
 end}},
 views={{id='pending',kind='queue',label='Pending',features={'view_controls'},commands={'pick'},render=function()
   local ids=k.state.get('picked') and k.json.array({}) or {'tst-pick'}
   return {components={
     {type='ticket_list',tickets=ids},
     {type='button',command='pick'},
     {type='button',command='pick',ticket='tst-pick'},
     {type='table',columns={'Job'},rows={{'one'}},actions={{type='button',command='pick',row=1,ticket='tst-pick'}}}}}
 end}}}`), 0o600))
	extra := fmt.Sprintf("auto_pick_up: false\nplugins_dir: %q\nplugins: {ci: {package: %q, grants: [tickets.read, state.read, state.write]}}\n", dir, path)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: extra}), WithDebounce(time.Hour))
	startPluginHostTestDaemon(t, h, d)
	ctx := t.Context()
	catalog, err := d.PluginCatalog(ctx, id)
	require.NoError(t, err)
	view := pluginwire.ViewRequest{Source: "primary", Board: catalog.Board, Revision: catalog.Revision, View: "ci/pending"}
	initial, err := d.PluginView(ctx, view)
	require.NoError(t, err)
	require.Equal(t, []string{id}, initial.Components[0].Tickets)
	run := func(request string, control pluginwire.Component) (pluginwire.CommandResponse, error) {
		return d.RunPlugin(ctx, pluginwire.CommandRequest{
			Source: "primary", Board: catalog.Board, Revision: catalog.Revision, RequestID: request,
			Command: control.Command, Ticket: id, TargetRevision: catalog.TargetRevision,
			Inspection: &pluginwire.ControlInspection{View: view.View, Control: control},
		})
	}
	out, err := run("pick", initial.Components[1])
	require.NoError(t, err)
	require.Equal(t, "complete", out.Status, "%v", out.Error)
	fresh, err := d.PluginView(ctx, view)
	require.NoError(t, err)
	require.Empty(t, fresh.Components[0].Tickets)
	require.Equal(t, catalog.TargetRevision, fresh.TargetRevisions[id])
	_, err = run("removed", initial.Components[1])
	require.ErrorContains(t, err, "conflict")
	_, err = run("fixed-removed", initial.Components[2])
	require.ErrorContains(t, err, "conflict")
	out, err = run("row", initial.Components[3].Actions[0])
	require.NoError(t, err)
	require.Equal(t, "complete", out.Status, "%v", out.Error)
}

func TestPluginStateReloadDoesNotMigrate(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "demo.lua")
	write := func(version int) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, `local k = require('kontora')
return k.plugin{name='demo',api_version=2,state_version=%d,required_features={'state_store'},permissions={'state.write'},
 commands={{id='save',label='Save',scope='board',run=function() k.state.set('saved', true) return {} end}}}`, version), 0o600))
	}
	write(1)
	extra := fmt.Sprintf("auto_pick_up: false\nplugins_dir: %q\nplugins: {demo: {package: %q, grants: [state.write]}}\n", dir, path)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: extra}), WithDebounce(time.Hour))
	startPluginHostTestDaemon(t, h, d)
	ctx := t.Context()
	catalog, err := d.PluginCatalog(ctx, "")
	require.NoError(t, err)
	result, err := d.RunPlugin(ctx, pluginwire.CommandRequest{Source: "primary", Board: catalog.Board, Revision: catalog.Revision, Command: "demo/save", RequestID: "save"})
	require.NoError(t, err)
	require.Equal(t, "complete", result.Status, "%v", result.Error)
	state := filepath.Join(dir, "demo", "state.json")
	original, err := os.ReadFile(state)
	require.NoError(t, err)
	write(2)
	require.ErrorContains(t, d.reloadConfig(), "state version")
	after, err := os.ReadFile(state)
	require.NoError(t, err)
	require.Equal(t, original, after)
	current, err := d.PluginCatalog(ctx, "")
	require.NoError(t, err)
	require.Equal(t, catalog.Revision, current.Revision)
}
