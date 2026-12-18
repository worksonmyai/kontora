package daemon

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestDurablePluginDeliveries(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := writePluginEventScript(t, `
local k=require('kontora')
return k.plugin{name='ci',api_version=2,permissions={'tickets.write','state.read','state.write'},subscriptions={
 {id='create',event='ticket_created',durable=true,handle=function(i)
    local e=i.event
    assert(i.plugin.name=='builds' and e.revision and e.kind=='ticket_created')
    k.tickets.note{id=e.ticket_id,source='primary',revision=e.revision,request_id=e.id,text='record '..e.id}
    if i.attempt==1 then error(k.retry_after('2s','retry')) end
 end},
 {id='notes',event='note_added',durable=true,handle=function(i)
    assert(i.event.note_id and not i.event.via_plugin)
    if not k.state.get(i.event.id) then
      k.state.set(i.event.id,true)
      error(k.permanent('sensitive provider failure'))
    end
 end},
 {id='best-effort',event='status_changed',handle=function(i)
   k.tickets.note{id=i.event.ticket_id,source='primary',revision=i.event.revision,request_id=i.event.id,text='best effort'}
 end}
}}`)
	cfg := h.yaml(configOpts{extra: fmt.Sprintf("auto_pick_up: false\nplugins_dir: %q\nplugins: {builds: {package: %q, grants: [tickets.write, state.read, state.write]}}\n", dir, path)})
	d := h.newDaemonWithConfig(t, cfg)
	stop := runDaemon(t, d)
	created, err := d.CreateTicket(web.CreateTicketRequest{Title: "First", Path: h.repoDir, Status: "open"})
	require.NoError(t, err)
	wait := func(n int, state string) pluginwire.DeliveryStatus {
		t.Helper()
		var rows []pluginwire.DeliveryStatus
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			var err error
			rows, err = d.PluginDeliveries(t.Context())
			require.NoError(c, err)
			require.Len(c, rows, n)
			require.Equal(c, state, rows[n-1].State)
			if state == "pending" {
				require.False(c, rows[n-1].Next.IsZero())
			}
		}, 12*time.Second, 20*time.Millisecond)
		return rows[n-1]
	}
	first := wait(1, "pending")
	require.Equal(t, "builds/create", first.Subscription)
	require.GreaterOrEqual(t, first.Next.Sub(first.Created), 2*time.Second)
	stop()
	d = h.newDaemonWithConfig(t, cfg)
	stop = runDaemon(t, d)
	acked := wait(1, "acked")
	require.Equal(t, first.EventID, acked.EventID)
	require.Equal(t, 2, acked.Attempts)
	info, err := d.GetTicket(created.ID)
	require.NoError(t, err)
	require.Len(t, info.Notes, 1, "the replay must use the original write receipt and suppress the writer")
	require.Equal(t, "record "+first.EventID, info.Notes[0].Text)
	require.NoError(t, d.MoveTicket(created.ID, "human_review"))
	waitForPluginHostNote(t, d, created.ID, func(n web.NoteInfo) bool { return n.Text == "best effort" })
	require.NoError(t, d.AddNote(created.ID, web.AddNoteRequest{Text: "external"}))
	failed := wait(2, "failed")
	require.Equal(t, "builds/notes", failed.Subscription)
	require.NotContains(t, failed.Reason, "sensitive")
	require.ErrorContains(t, d.RedeliverPlugin(t.Context(), first.Subscription, first.EventID), "conflict")
	require.NoError(t, d.RedeliverPlugin(t.Context(), failed.Subscription, failed.EventID))
	require.Equal(t, failed.EventID, wait(2, "acked").EventID)
	require.NoError(t, d.AddNote(created.ID, web.AddNoteRequest{Text: "another"}))
	last := wait(3, "failed")
	stop()
	source, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(source), "name='ci'", "name='replacement'", 1)), 0600))
	d = h.newDaemonWithConfig(t, cfg)
	runDaemon(t, d)
	require.Equal(t, last.EventID, wait(3, "quarantined").EventID)
	require.ErrorContains(t, d.RedeliverPlugin(t.Context(), last.Subscription, last.EventID), "conflict")
}
