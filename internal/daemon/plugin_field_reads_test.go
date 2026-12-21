package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func pluginFieldBoard(t *testing.T) (*testHarness, *Daemon) {
	t.Helper()
	h := newHarness(t)
	h.cfg.TicketFields = pluginwire.TicketFieldCatalog{
		"triage/rank":  {Identity: "provider", Version: 1, TicketField: pluginwire.TicketField{Field: pluginwire.Field{Name: "rank", Type: "int"}, Filterable: true, Sortable: true}},
		"triage/ready": {Identity: "provider", Version: 1, TicketField: pluginwire.TicketField{Field: pluginwire.Field{Name: "ready", Type: "bool"}, Filterable: true, Sortable: true}},
	}
	d := h.newDaemon(h.cfg)
	for id, rank := range map[string]int{"task-a": 10, "task-b": 0, "task-c": 1} {
		tk, err := ticket.ParseBytes([]byte(h.taskMD(id, "open", "one-stage")))
		require.NoError(t, err)
		require.NoError(t, tk.SetField("inputs", ticket.InputValues{"description": "detail only"}))
		require.NoError(t, tk.PatchPluginFields("triage", "provider", 1, map[string]any{"rank": rank, "ready": false}, nil))
		data, err := tk.Marshal()
		require.NoError(t, err)
		seedPluginEventTicket(h, d, id, string(data))
	}
	return h, d
}

func TestPluginFieldReadAccessAndPaging(t *testing.T) {
	h, d := pluginFieldBoard(t)
	loadPeerCommandPlugin(t, d, `
return k.plugin{name='consumer',api_version=2,required_features={'ticket_fields'},
 permissions={'tickets.read','tickets.fields.read:triage/rank','tickets.fields.read:triage/ready'},
 commands={{id='read',label='Read',scope='board',run=function(input)
   local ok, response = pcall(k.tickets[input.op], input.options)
   if not ok then return {code=response.code} end
   return response
 end}}}`, "tickets.read", "tickets.fields.read:triage/rank", "tickets.fields.read:triage/undeclared")
	r := d.pluginRuntime.Load()
	run := func(op, options string) string {
		t.Helper()
		out, err := r.Invoke(t.Context(), "command", "ci/read", r.Interactive()[0].Generation, func(context.Context, pluginwire.PluginContext) (json.RawMessage, error) {
			return fmt.Appendf(nil, `{"op":%q,"options":%s}`, op, options), nil
		})
		require.NoError(t, err)
		return string(out)
	}
	for _, key := range []string{"triage/ready", "triage/undeclared"} {
		for _, q := range []string{`"fields":[%q]`, `"field_filters":[{"key":%q,"present":true}]`, `"field_sort":{"key":%q}`} {
			require.JSONEq(t, `{"code":"denied"}`, run("query", fmt.Sprintf(`{`+q+`}`, key)))
		}
		require.JSONEq(t, `{"code":"denied"}`, run("get", fmt.Sprintf(`{"id":"task-a","fields":["triage/rank",%q]}`, key)))
	}
	require.JSONEq(t, `{"code":"invalid"}`, run("get", `{"id":"task-b","source":"secondary","fields":["triage/rank"]}`))
	require.JSONEq(t, `{"code":"invalid"}`, run("query", `{"field_filters":[{"key":"triage/rank","equals":"0"}]}`))
	require.JSONEq(t, `{"code":"conflict"}`, run("query", `{"fields":["triage/rank"],"schema_revision":"old"}`))
	for _, raw := range []string{run("get", `"task-b"`), run("query", `{"column":"open"}`)} {
		require.NotContains(t, raw, `"fields"`)
		require.NotContains(t, raw, `"field_revision"`)
		require.NotContains(t, raw, `"schema_revision"`)
	}
	before := h.readTask("task-b.md")
	check := func(row pluginwire.TicketInfo) {
		t.Helper()
		require.Equal(t, "task-b", row.ID)
		require.Equal(t, map[string]any{"triage/rank": float64(0)}, row.Fields)
		require.Equal(t, before.PluginFieldRevision(), row.FieldRevision)
		require.Equal(t, pluginTicketRevision(before), row.Revision)
		require.Equal(t, h.cfg.TicketFields.Revision(), row.SchemaRevision)
	}
	var detail pluginwire.TicketInfo
	require.NoError(t, json.Unmarshal([]byte(run("get", `{"id":"task-b","fields":["triage/rank"]}`)), &detail))
	check(detail)
	require.Equal(t, "detail only", detail.Inputs["description"])
	const opts = `"limit":1,"fields":["triage/rank"],"field_filters":[{"key":"triage/rank","in":[10,0]}],"field_sort":{"key":"triage/rank"}`
	var first, second pluginwire.TicketPage
	require.NoError(t, json.Unmarshal([]byte(run("query", `{`+opts+`}`)), &first))
	require.Equal(t, 2, first.Total)
	require.Len(t, first.Tickets, 1)
	check(first.Tickets[0])
	require.Empty(t, first.Tickets[0].Inputs)
	require.NotEmpty(t, first.Cursor)
	require.Equal(t, detail.SchemaRevision, first.SchemaRevision)
	require.JSONEq(t, `{"code":"invalid"}`, run("query", fmt.Sprintf(`{%s,"cursor":%q}`, opts, first.Cursor)))
	require.NoError(t, json.Unmarshal([]byte(run("query", fmt.Sprintf(`{%s,"cursor":%q,"schema_revision":%q}`, opts, first.Cursor, first.SchemaRevision))), &second))
	require.Len(t, second.Tickets, 1)
	require.Equal(t, "task-a", second.Tickets[0].ID)
	require.Empty(t, second.Cursor)
	filtered := run("query", `{"field_filters":[{"key":"triage/rank","equals":0}]}`)
	require.Contains(t, filtered, `"task-b"`)
	require.NotContains(t, filtered, `"fields"`)
	require.NotContains(t, filtered, `"field_revision"`)

	// A get can observe disk before the watcher accepts the edit. The absent
	// value must still carry both fresh revisions for a subsequent patch.
	require.NoError(t, before.PatchPluginFields("triage", "provider", 1, nil, []string{"rank"}))
	data, err := before.Marshal()
	require.NoError(t, err)
	h.writeTicket("task-b.md", string(data))
	var cleared pluginwire.TicketInfo
	require.NoError(t, json.Unmarshal([]byte(run("get", `{"id":"task-b","fields":["triage/rank"]}`)), &cleared))
	require.Empty(t, cleared.Fields)
	require.Equal(t, before.PluginFieldRevision(), cleared.FieldRevision)
	require.Equal(t, pluginTicketRevision(before), cleared.Revision)
	require.Equal(t, detail.SchemaRevision, cleared.SchemaRevision)

	// A host constructed with the right name is not an active callback.
	host := d.pluginHost("ci").(pluginwire.ResourceHost)
	_, err = host.Resource(t.Context(), "tickets.query", json.RawMessage(`{"fields":["triage/rank"]}`))
	requirePluginWriteError(t, err, "denied")
}

func TestPluginFieldSameStatusSnapshot(t *testing.T) {
	h, d := pluginFieldBoard(t)
	old := h.readTask("task-b.md")
	q := web.BoardQueryRequest{View: "desktop", Source: "primary", PluginSnapshot: true,
		Fields: []string{"triage/rank"}, FieldFilters: []pluginwire.TicketFieldFilter{{Key: "triage/rank", Equals: 0}},
		Windows: []web.BoardWindow{{Column: ":results", Limit: 10}}}
	res := d.queryBoard(t.Context(), q, func(time.Time) {
		edited := h.readTask("task-b.md")
		require.NoError(t, edited.PatchPluginFields("triage", "provider", 1, map[string]any{"rank": 9}, nil))
		d.mu.Lock()
		defer d.mu.Unlock()
		d.installTicketLocked(edited.ID, newTicketState(edited, d.tickets[edited.ID].filePath))
	})
	require.Len(t, res.Windows, 1)
	rows, err := pluginTicketRows(t.Context(), res.Windows[0].Tickets, true)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, pluginTicketRevision(old), rows[0].Revision)
	require.Equal(t, old.PluginFieldRevision(), rows[0].FieldRevision)
	require.Equal(t, map[string]any{"triage/rank": 0}, rows[0].Fields)
	require.Zero(t, d.QueryBoard(t.Context(), q).Total)
}
