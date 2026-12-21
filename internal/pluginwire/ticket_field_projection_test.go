package pluginwire

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestProjectTicketFields(t *testing.T) {
	catalog := TicketFieldCatalog{}
	for _, field := range []Field{
		{Name: "count", Type: "int"}, {Name: "flag", Type: "bool"},
		{Name: "label", Type: "string"}, {Name: "missing", Type: "string"},
		{Name: "choice", Type: "string", Enum: []string{"a", "b"}},
	} {
		catalog["owner/"+field.Name] = TicketFieldSchema{Identity: "pkg", Version: 1, Field: field}
	}
	raw := map[string]ticket.PluginFieldNamespace{
		"owner":    {Identity: "pkg", Version: 1, Values: map[string]any{"count": 0, "flag": false, "label": "", "choice": "other", "old": true}},
		"disabled": {Identity: "pkg", Version: 1, Values: map[string]any{"count": 9}},
	}
	values, invalid := ProjectTicketFields(catalog, raw)
	require.Equal(t, map[string]any{"owner/count": 0, "owner/flag": false, "owner/label": ""}, values)
	require.Equal(t, []string{"owner/choice"}, invalid)
	for _, ns := range []ticket.PluginFieldNamespace{{Identity: "pkg", Version: 2}, {Identity: "other", Version: 1}} {
		raw["owner"] = ns
		values, invalid = ProjectTicketFields(catalog, raw)
		require.Empty(t, values)
		require.Len(t, invalid, len(catalog))
	}
}
