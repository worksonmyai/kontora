package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginFieldResourcePatch(t *testing.T) {
	h := newHarness(t)
	h.cfg.TicketFields = pluginwire.TicketFieldCatalog{
		"ci/rank": {Identity: "provider", Version: 1, TicketField: pluginwire.TicketField{Field: pluginwire.Field{Name: "rank", Type: "int"}}},
	}
	d := h.newDaemon(h.cfg)
	const id = "tst-fields"
	seedPluginEventTicket(h, d, id, h.taskMD(id, "open", "one-stage"))
	loadPeerCommandPlugin(t, d, `
return k.plugin{name='provider',api_version=2,required_features={'ticket_fields'},
 permissions={'tickets.write','tickets.fields.write:ci/rank','tickets.fields.write:other/rank',
              'tickets.fields.write:ci/ungranted','tickets.read','tickets.fields.read:other/rank',
              'tickets.fields.read:other/ungranted'},
 ticket_fields={{name='rank',type='int'},{name='ungranted',type='int'}},
 commands={{id='patch',label='Patch',scope='board',run=function(input)
   local ok, response = pcall(k.tickets.patch_fields, input)
   if not ok then return {code=response.code} end
   return response
 end}}}`, "tickets.write", "tickets.fields.write:ci/rank", "tickets.fields.write:other/rank",
		"tickets.fields.write:ci/undeclared", "tickets.read", "tickets.fields.read:other/rank", "tickets.fields.read:other/undeclared")
	r := d.pluginRuntime.Load()
	generation := r.Interactive()[0].Generation
	before := h.readTask(id + ".md")
	revision := pluginTicketRevision(before)
	guards := fmt.Sprintf(`"field_revision":%q,"schema_revision":%q,`, before.PluginFieldRevision(), h.cfg.TicketFields.Revision())
	run := func(ctx context.Context, req, rev, fields string) string {
		t.Helper()
		out, err := r.Invoke(ctx, "command", "ci/patch", generation, func(context.Context, pluginwire.PluginContext) (json.RawMessage, error) {
			return pluginWriteInput(id, rev, req, guards+fields), nil
		})
		require.NoError(t, err)
		return string(out)
	}
	const set = `"set":{"ci/rank":0}`
	for _, tc := range []struct{ name, fields string }{
		{"foreign", `"set":{"other/rank":1}`},
		{"ungranted", set + `,"unset":["ci/ungranted"]`},
		{"undeclared", `"set":{"ci/undeclared":1}`},
	} {
		require.JSONEq(t, `{"code":"denied"}`, run(t.Context(), tc.name, revision, tc.fields))
	}
	self := pluginwire.WithScope(t.Context(), pluginwire.Scope{Ticket: id})
	require.JSONEq(t, `{"code":"denied"}`, run(self, "self", revision, set))
	require.JSONEq(t, `{"code":"conflict"}`, run(t.Context(), "stale", "old", set))
	require.Equal(t, revision, pluginTicketRevision(h.readTask(id+".md")))
	result := run(t.Context(), "once", revision, set)
	after := h.readTask(id + ".md")
	require.NotEqual(t, revision, pluginTicketRevision(after), result)
	require.JSONEq(t, fmt.Sprintf(`{"id":%q,"source":"primary","revision":%q}`, id, pluginTicketRevision(after)), result)
	require.JSONEq(t, result, run(t.Context(), "once", revision, set))
	require.JSONEq(t, `{"code":"conflict"}`, run(t.Context(), "once", revision, `"set":{"ci/rank":1}`))
	state, err := d.GetTicketFields(id)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"ci/rank": 0}, state.Fields)

	// Exercise the read gate under a live registry callback. Neither owner
	// status nor a write permission substitutes for an explicit read grant.
	host := &pluginHost{d: d, name: "ci"}
	_, err = r.Invoke(t.Context(), "command", "ci/patch", generation, func(ctx context.Context, _ pluginwire.PluginContext) (json.RawMessage, error) {
		ctx = context.WithValue(ctx, resourceInstanceKey{}, host.name)
		require.NoError(t, host.authorizeTicketFieldReads(ctx, []string{"other/rank"}))
		for _, key := range []string{"ci/rank", "other/undeclared", "other/ungranted"} {
			requirePluginWriteError(t, host.authorizeTicketFieldReads(ctx, []string{"other/rank", key}), "denied")
		}
		return pluginWriteInput(id, revision, "once", guards+set), nil
	})
	require.NoError(t, err)

	guards = fmt.Sprintf(`"field_revision":%q,"schema_revision":%q,`, state.FieldRevision, state.SchemaRevision)
	cleared := run(t.Context(), "clear", pluginTicketRevision(after), `"unset":["ci/rank"]`)
	require.JSONEq(t, fmt.Sprintf(`{"id":%q,"source":"primary","revision":%q}`, id, pluginTicketRevision(h.readTask(id+".md"))), cleared)
	state, err = d.GetTicketFields(id)
	require.NoError(t, err)
	require.Empty(t, state.Fields)
}
