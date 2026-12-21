package daemon

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginFieldListSnapshot(t *testing.T) {
	h, d, patch := fieldEditDaemon(t)
	const key = "review/ready"
	f := h.cfg.TicketFields[key]
	f.Filterable, f.Sortable = true, true
	h.cfg.TicketFields[key] = f
	patch.SchemaRevision = h.cfg.TicketFields.Revision()
	patch.Set[key] = false
	saved, err := d.PatchTicketFields(t.Context(), "draft", patch)
	require.NoError(t, err)
	seedPluginEventTicket(h, d, "absent", "---\nid: absent\nstatus: open\n---\n# Absent\n")
	q := pluginwire.TicketFieldQuery{Fields: []string{key}, SchemaRevision: saved.SchemaRevision, FieldSort: &pluginwire.TicketFieldSort{Key: key, Desc: true}}
	rows, err := d.ListTicketsWithFields(t.Context(), true, q)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "draft", rows[0].ID)
	require.Equal(t, map[string]any{key: false}, rows[0].Fields)
	require.Equal(t, saved.FieldRevision, rows[0].FieldRevision)
	require.Empty(t, rows[1].Fields)
	q.FieldFilters = []pluginwire.TicketFieldFilter{{Key: key, Present: new(false)}}
	rows, err = d.ListTicketsWithFields(t.Context(), true, q)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "absent", rows[0].ID)
}
