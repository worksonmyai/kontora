package pluginwire

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPeerViewFeatures(t *testing.T) {
	supported := ViewFeatures{"chart": false, "action": true}
	for _, tc := range []struct {
		header   string
		commands bool
		want     []string
	}{
		{"", true, []string{}}, {"chart,unknown, action,chart", false, []string{"chart"}}, {"chart, action", true, []string{"chart", "action"}},
	} {
		require.Equal(t, tc.want, supported.Negotiate(tc.header, tc.commands))
	}
}

func TestPeerCatalogTicketScope(t *testing.T) {
	local := PluginCatalog{
		Board: "owner", Revision: "catalog", TargetRevision: "ticket",
		Commands: []CommandDescriptor{{ID: "ci/check", Scope: "ticket"}, {ID: "ci/reset", Scope: "board"}},
	}
	kinds := []string{"card_badge", "ticket_panel", "ticket_tab", "workflow_evidence"}
	for _, kind := range append(kinds, "queue", "page", "board_filter", "today_widget", "settings", "command_menu", "unknown") {
		local.Views = append(local.Views, ViewDescriptor{ID: "ci/" + kind, Kind: kind, Commands: []string{"ci/reset", "ci/check"}})
	}
	for _, commands := range []bool{false, true} {
		catalog := NewPeerCatalog(local, commands, nil)
		require.Equal(t, local.Board, catalog.Board)
		require.Equal(t, local.Revision, catalog.Revision)
		require.Len(t, catalog.Views, len(kinds))
		if commands {
			require.Equal(t, local.Commands[:1], catalog.Commands)
			require.Equal(t, local.TargetRevision, catalog.TargetRevision)
		} else {
			require.Empty(t, catalog.Commands)
			require.Empty(t, catalog.TargetRevision)
			require.NotContains(t, catalog.Operations, "run")
		}
		for _, kind := range kinds {
			view, ok := catalog.View("ci/" + kind)
			require.True(t, ok, kind)
			if commands {
				require.Equal(t, []string{"ci/check"}, view.Commands)
			} else {
				require.Empty(t, view.Commands)
			}
		}
	}
	for _, view := range local.Views {
		require.Equal(t, []string{"ci/reset", "ci/check"}, view.Commands)
	}
}

func TestPeerFilterViewFeaturesAndBindings(t *testing.T) {
	supported := PeerViewFeatures()
	view := ViewDescriptor{ID: "ci/cards", Kind: "ticket_panel", Features: []string{"view_controls"}, Commands: []string{"ci/check", "ci/reset"}}
	local := PluginCatalog{Views: []ViewDescriptor{view}, TargetRevision: "newer",
		Commands: []CommandDescriptor{{ID: "ci/check", Scope: "ticket"}, {ID: "ci/reset", Scope: "board"}, {ID: "ci/other", Scope: "ticket"}}}
	button := Component{Type: "button", Command: "ci/check", Ticket: "one"}
	form := Component{Type: "form", Command: "ci/check", Ticket: "two"}
	action := Component{Type: "button", Preset: map[string]any{"branch": "main"}, Command: "ci/check", Ticket: "three", Children: []Component{button}}
	label := Component{Type: "text", Text: "Checks"}
	row := Component{Type: "button", Row: 1, Command: "ci/check", Ticket: "four"}
	table := Component{Type: "table", Columns: []string{"Job"}, Rows: [][]string{{"test"}}, Actions: []Component{row, {Type: "button", Row: 1, Command: "ci/reset"}}}
	model := ViewResponse{
		Components: []Component{{Type: "badge", Ticket: "parent", Text: "CI", Children: []Component{
			label, button, action, form, table,
			// Removing a board control on the same card must not remove the button's revision.
			{Type: "button", Command: "ci/reset", Ticket: "one", Children: []Component{button}},
			{Type: "form", Command: "ci/other", Ticket: "parent"},
		}}},
		TargetRevisions: map[string]string{"parent": "placement", "one": "r1", "two": "r2", "three": "r3", "four": "r4"},
	}
	before, err := json.Marshal(model)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, header string
		commands     bool
		children     []Component
		revisions    map[string]string
	}{
		{"read only", "view_controls", false, []Component{label}, nil},
		{"unsupported control", "", true, []Component{label, button, form}, map[string]string{"one": "r1", "two": "r2"}},
		{"negotiated control", "view_controls", true, []Component{label, button, action, form}, map[string]string{"one": "r1", "two": "r2", "three": "r3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := NewPeerCatalog(local, tc.commands, supported.Negotiate(tc.header, tc.commands))
			// Even the unfiltered local descriptor must not grant more than the peer catalog.
			got, err := catalog.FilterView(view, model)
			require.NoError(t, err)
			wantTable := table
			wantTable.Actions = []Component{}
			if tc.header == "" {
				require.Empty(t, catalog.Views[0].Features)
				wantTable.Actions = nil
			} else if tc.commands {
				wantTable.Actions = []Component{row}
				tc.revisions["four"] = "r4"
			}
			require.Equal(t, ViewResponse{
				Components:      []Component{{Type: "badge", Ticket: "parent", Text: "CI", Children: append(tc.children, wantTable)}},
				TargetRevisions: tc.revisions,
			}, got)
			got.Components[0].Children[0].Text = "changed"
			delete(got.TargetRevisions, "one")
			after, err := json.Marshal(model)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

func TestPeerFilterViewCopiesDisplayData(t *testing.T) {
	view := ViewDescriptor{ID: "ci/panel", Kind: "ticket_panel"}
	catalog := NewPeerCatalog(PluginCatalog{Views: []ViewDescriptor{view}}, false, nil)
	model := ViewResponse{Components: []Component{
		{Type: "table", Columns: []string{"Check"}, Rows: [][]string{{"passed"}}},
		{Type: "ticket_list", Tickets: []string{"one"}},
	}}
	got, err := catalog.FilterView(view, model)
	require.NoError(t, err)
	require.Equal(t, model, got)
	got.Components[0].Columns[0] = "updated"
	got.Components[0].Rows[0][0] = "failed"
	got.Components[1].Tickets[0] = "two"
	require.Equal(t, "Check", model.Components[0].Columns[0])
	require.Equal(t, "passed", model.Components[0].Rows[0][0])
	require.Equal(t, "one", model.Components[1].Tickets[0])
}

func TestPeerFilterViewFailsClosed(t *testing.T) {
	view := ViewDescriptor{ID: "ci/panel", Kind: "ticket_panel", Commands: []string{"ci/check"}}
	catalog := NewPeerCatalog(PluginCatalog{Views: []ViewDescriptor{view}, TargetRevision: "newer",
		Commands: []CommandDescriptor{{ID: "ci/check", Scope: "ticket"}}}, true, nil)
	for _, tc := range []struct {
		name string
		bad  Component
	}{
		{"unknown content", Component{Type: "chart", Text: "Review before running"}},
		{"unbound child", Component{Type: "button", Command: "ci/check"}},
		{"missing inspected revision", Component{Type: "form", Ticket: "two", Command: "ci/check"}},
		{"missing command", Component{Type: "button", Ticket: "one"}},
		{"command on text", Component{Type: "text", Ticket: "one", Command: "ci/check"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := ViewResponse{
				Components:      []Component{{Type: "button", Command: "ci/check", Ticket: "one", Children: []Component{tc.bad}}},
				TargetRevisions: map[string]string{"one": "inspected"},
			}
			got, err := catalog.FilterView(view, model)
			require.Error(t, err)
			require.Zero(t, got)
		})
	}
	view.Kind = "page"
	_, err := catalog.FilterView(view, ViewResponse{Components: []Component{}})
	require.Error(t, err)
}
