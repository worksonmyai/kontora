package cli

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginSchemaTicketFields(t *testing.T) {
	path := writePackageScript(t, `return k.plugin{
 name='triage',api_version=2,required_features={'ticket_fields'},ticket_fields={
   {name='priority',label='Priority',type='string',enum={'low','normal','high','urgent'},filterable=true,sortable=true},
   {name='points',label='Points',type='int',min=0},
   {name='review',label='Review',type='bool'},
 }}`)
	var out bytes.Buffer
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, false))
	var s pluginSchema
	require.NoError(t, json.Unmarshal(out.Bytes(), &s))
	require.Contains(t, s.Features, "ticket_fields")
	root := s.Defs["Descriptor"]
	require.Equal(t, schemaRef("TicketField"), root.Properties["ticket_fields"].Items)
	require.Equal(t, new(pluginwire.MaxTicketFields), root.Properties["ticket_fields"].MaxItems)
	require.Contains(t, root.AllOf, requireSchemaFeature(schemaProperty("ticket_fields", &pluginType{MinItems: new(1)}), "ticket_fields"))
	field := s.Defs["TicketField"]
	require.Subset(t, field.Required, []string{"name", "type"})
	require.Equal(t, []string{"string", "int", "bool"}, field.Properties["type"].Enum)
	for _, key := range []string{"default", "fields", "items", "min_items", "max_items"} {
		require.NotContains(t, field.Properties, key)
	}
	for _, key := range []string{"sensitive", "required"} {
		require.Equal(t, "false", field.Properties[key].Lua)
	}
	require.NotContains(t, s.Defs["Field"].Properties, "filterable")
	require.NotContains(t, s.Defs["ToolField"].Properties, "sortable")
	values := s.Defs["TicketFieldValues"]
	require.Empty(t, values.Required)
	require.Equal(t, []string{"low", "normal", "high", "urgent"}, values.Properties["priority"].Enum)
	require.Equal(t, new(0), values.Properties["points"].Min)
	require.Equal(t, "boolean", values.Properties["review"].Type)
	require.Equal(t, "Priority", s.Descriptor.TicketFields[0].Label)
	require.True(t, s.Descriptor.TicketFields[0].Sortable)

	out.Reset()
	require.NoError(t, PluginSchema(t.Context(), &out, "", path, true))
	for _, annotation := range []string{
		`ticket_fields? Kontora.TicketField[]`, `filterable? boolean`, `sortable? boolean`,
		`priority? "low"|"normal"|"high"|"urgent"`, `points? integer`, `review? boolean`,
	} {
		require.Contains(t, out.String(), "---@field "+annotation)
	}
}
