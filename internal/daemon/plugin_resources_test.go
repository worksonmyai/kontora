package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestPackageResourceReceipts(t *testing.T) {
	h := newReloadHarness(t)
	h.writeTicket("tst-source.md", h.taskMD("tst-source", "open", "one-stage"))
	path := filepath.Join(t.TempDir(), "board.lua")
	require.NoError(t, os.WriteFile(path, []byte(`
local k=require('kontora')
return k.plugin{
 name='board',api_version=2,permissions={'tickets.read','tickets.write','tickets.run'},
 waits={{mode='create',ports={'pass'},default_poll='1m',probe=function(i)
   local src=k.tickets.get(i.ticket_id)
   if i.poll_count==0 then
     local extra=k.tickets.create{title='Draft',path=src.path}
     assert(extra.status=='open')
   end
   local request={title='Follow-up',path=src.path,request_id='one'}
   local draft=k.tickets.create(request)
   request.title='Other'
   local ok,err=pcall(k.tickets.create,request)
   assert(not ok and err.code=='conflict',tostring(err))
   request.request_id='two'
   request.status='todo'
   ok,err=pcall(k.tickets.create,request)
   assert(not ok and err.code=='denied',tostring(err))
   return {port='pass',output=draft.id}
 end}}
}`), 0o600))
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("auto_pick_up: false\nplugins: {sample: {package: %q, grants: [tickets.read, tickets.write]}}\n", path)}))
	startPluginHostTestDaemon(t, h, d)
	var id string
	for n := range 2 {
		res, err := d.plugins().Probe(t.Context(), pluginwire.ProbeInput{Mode: "sample/create", TicketID: "tst-source", PollCount: n})
		require.NoError(t, err)
		require.NotEmpty(t, res.Output)
		if id != "" {
			require.Equal(t, id, res.Output)
		}
		id = res.Output
	}
	require.Len(t, d.ListTickets(web.ListTicketsOptions{}), 3)
	draft, err := d.GetTicket(id)
	require.NoError(t, err)
	require.Equal(t, "open", draft.Status)
	require.Empty(t, draft.History)
}
