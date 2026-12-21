package tui

import (
	"encoding/json"
	"net/http"
	"os"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func controlModel(t *testing.T, kind string, fields []pluginwire.Field, render func(int32) pluginwire.ViewResponse, run func(pluginwire.CommandRequest)) model {
	t.Helper()
	var reads atomic.Int32
	m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/catalog":
			_ = json.NewEncoder(w).Encode(pluginwire.PluginCatalog{Board: "board", Revision: "gen", TargetRevision: "catalog-one",
				Commands: []pluginwire.CommandDescriptor{{ID: "ci/retry", Label: "Retry", Scope: "ticket", Fields: fields}},
				Views: []pluginwire.ViewDescriptor{
					{ID: "ci/jobs", Label: "Jobs", Kind: kind, Commands: []string{"ci/retry"}, Features: []string{"view_controls"}},
					{ID: "ci/unsupported", Label: "Unsupported", Kind: "page", Features: []string{"view_controls", "future"}},
				},
			})
		case "/api/plugins/view":
			var req pluginwire.ViewRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, "ci/jobs", req.View)
			if ticketView(kind) {
				assert.Equal(t, []string{"one"}, req.Tickets)
			} else {
				assert.Empty(t, req.Tickets)
			}
			_ = json.NewEncoder(w).Encode(render(reads.Add(1)))
		case "/api/plugins/run":
			if run == nil {
				t.Error("unexpected command")
				return
			}
			var req pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.True(t, req.Confirmed)
			assert.Equal(t, "ci/retry", req.Command)
			run(req)
			_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete"})
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}, web.TicketInfo{ID: "one", Status: "todo"}, web.TicketInfo{ID: "two", Status: "todo"})
	pluginKeys(&m, "x", "G")
	require.NotContains(t, m.View(), "Unsupported")
	pluginKeys(&m, "enter")
	return m
}

func retryTable() pluginwire.Component {
	return pluginwire.Component{
		Type: "table", Columns: []string{"Job", "Status"}, Searchable: true, Sortable: true, PageSize: 1,
		Rows: [][]string{{"Zulu", "failed"}, {"alpha", "failed"}, {"Beta", "green"}},
		Actions: []pluginwire.Component{
			{Type: "form", Command: "ci/retry", Label: "Retry", Ticket: "two", Row: 1, Preset: map[string]any{"job": "z"}, Choices: map[string][]string{"region": {"east", "west"}}},
			{Type: "form", Command: "ci/retry", Label: "Retry", Ticket: "two", Row: 2, Preset: map[string]any{"job": "a"}, Choices: map[string][]string{"region": {"east", "west"}}},
			{Type: "button", Command: "ci/retry", Label: "Retry", Ticket: "one", Row: 3, DisabledReason: "Already passed"},
		},
	}
}

func retryFields() []pluginwire.Field {
	return []pluginwire.Field{{Name: "job", Type: "string", Required: true}, {Name: "region", Type: "string", Required: true}}
}

func TestTUIPluginRowNavigationAndInspection(t *testing.T) {
	m := controlModel(t, "queue", retryFields(), func(n int32) pluginwire.ViewResponse {
		table := retryTable()
		if n > 1 {
			// The chosen control can move in the actions array without changing its row.
			table.Actions[0], table.Actions[1] = table.Actions[1], table.Actions[0]
		}
		return pluginwire.ViewResponse{TargetRevisions: map[string]string{"one": "view-one", "two": "view-two"}, Components: []pluginwire.Component{
			{Type: "ticket_list", Tickets: []string{"one", "two"}},
			{Type: "chart", Label: "Results", Columns: []string{"Result", "Count"}, Rows: [][]string{{"Passed", "1"}}}, table,
		}}
	}, func(req pluginwire.CommandRequest) {
		assert.Equal(t, "two", req.Ticket)
		assert.Equal(t, "view-two", req.TargetRevision)
		assert.Equal(t, &pluginwire.ControlInspection{View: "ci/jobs", Control: retryTable().Actions[1]}, req.Inspection)
		assert.JSONEq(t, `{"job":"a","region":"west"}`, string(req.Args))
	})
	require.Contains(t, m.View(), "Result | Count")
	require.Contains(t, m.View(), "Passed | 1")
	require.Contains(t, m.View(), "Zulu | failed")
	require.NotContains(t, m.View(), "alpha | failed")
	pluginKeys(&m, "enter")
	require.NotContains(t, m.View(), "ci/retry")
	pluginKeys(&m, "esc", "G", "o")
	require.Contains(t, m.View(), "alpha | failed")
	pluginKeys(&m, "]", "G", "enter", "y")
	require.Contains(t, m.View(), "Disabled: Already passed")
	require.NotContains(t, m.View(), "y run")
	pluginKeys(&m, "[", "/", "missing", "enter", "]")
	require.Contains(t, m.View(), "No matching rows")
	require.NotContains(t, m.View(), "ci/retry")
	pluginKeys(&m, "/", "ctrl+u", "Failed", "enter")
	require.Contains(t, m.View(), "Rows 1-1 of 2")
	pluginKeys(&m, "]")
	require.Contains(t, m.View(), "Zulu | failed")
	pluginKeys(&m, "[", "G", "enter")
	require.Contains(t, m.View(), `Locked: {"job":"a"}`)
	require.Contains(t, m.View(), "east | west")
	pluginKeys(&m, "north", "enter")
	require.NotContains(t, m.View(), "y run")
	pluginKeys(&m, "right", "right")
	event := taskUpdatedMsg{Type: "plugins_updated", PluginChange: pluginwire.PluginChange{Kind: "state", Plugin: "ci-extra"}}
	runReconcileCmd(&m, applyReconcileMsg(&m, event))
	pluginKeys(&m, "enter")
	require.Contains(t, m.View(), "original row 2")
	require.Contains(t, m.View(), `region: "west"`)
	require.Contains(t, m.View(), "Ticket revision: view-two")
	runReconcileCmd(&m, applyReconcileMsg(&m, event))
	pluginKeys(&m, "y")
	require.Contains(t, m.View(), "Status: complete")
}

func TestTUIPluginQueueControlSelection(t *testing.T) {
	for _, tc := range []struct {
		name, fixed string
		remove      bool
	}{
		{"selected", "", false},
		{"fixed", "two", false},
		{"selected removed", "", true},
		{"fixed removed", "two", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control := pluginwire.Component{Type: "button", Command: "ci/retry", Ticket: tc.fixed}
			m := controlModel(t, "queue", nil, func(n int32) pluginwire.ViewResponse {
				ids := []string{"one", "two"}
				if tc.remove && n > 1 {
					ids = ids[:1]
				}
				// The row still targets two, even when it leaves the list.
				return pluginwire.ViewResponse{TargetRevisions: map[string]string{"one": "view-one", "two": "view-two"}, Components: []pluginwire.Component{
					{Type: "ticket_list", Tickets: ids},
					{Type: "table", Columns: []string{"Job"}, Rows: [][]string{{"Build"}}, Actions: []pluginwire.Component{{Type: "button", Command: "ci/retry", Row: 1, Ticket: "two"}}},
					control,
				}}
			}, func(req pluginwire.CommandRequest) {
				assert.False(t, tc.remove)
				assert.Equal(t, "two", req.Ticket)
				assert.Equal(t, "view-two", req.TargetRevision)
				assert.Equal(t, &pluginwire.ControlInspection{View: "ci/jobs", Control: control}, req.Inspection)
			})
			if tc.fixed != "" {
				pluginKeys(&m, "enter", "esc", "G", "enter")
				require.Contains(t, m.View(), "Select a matching ticket")
			}
			pluginKeys(&m, "g", "j", "enter", "esc", "G", "enter")
			require.Contains(t, m.View(), "Ticket revision: view-two")
			pluginKeys(&m, "y")
			if tc.remove {
				require.Contains(t, m.View(), "Stale plugin data")
			} else {
				require.Contains(t, m.View(), "Status: complete")
			}
		})
	}
}

func TestTUIPluginRejectsChangedControlBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*pluginwire.Component)
	}{
		{"preset", func(c *pluginwire.Component) { c.Preset["job"] = "z" }},
		{"choices", func(c *pluginwire.Component) { c.Choices["region"] = []string{"east"} }},
		{"disabled", func(c *pluginwire.Component) { c.DisabledReason = "Retry in progress" }},
		{"target", func(c *pluginwire.Component) { c.Ticket = "one" }},
		{"row", func(c *pluginwire.Component) { c.Row = 1 }},
		{"label", func(c *pluginwire.Component) { c.Label = "Deploy" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := controlModel(t, "page", retryFields(), func(n int32) pluginwire.ViewResponse {
				table := retryTable()
				if n > 1 {
					tc.change(&table.Actions[1])
				}
				return pluginwire.ViewResponse{Components: []pluginwire.Component{table}, TargetRevisions: map[string]string{"one": "same", "two": "same"}}
			}, nil)
			pluginKeys(&m, "]", "G", "enter", "east", "enter")
			require.Contains(t, m.View(), "y run")
			pluginKeys(&m, "y", "y")
			require.Contains(t, m.View(), "Stale plugin data")
			require.NotContains(t, m.View(), "y run")
		})
	}
}

func TestTUIPluginInspectedStructuredForm(t *testing.T) {
	fields := []pluginwire.Field{
		{Name: "count", Type: "int", Required: true},
		{Name: "dry", Type: "bool", Required: true},
		{Name: "region", Type: "string", Default: "east"},
		{Name: "options", Type: "object", Fields: []pluginwire.Field{{Name: "ref", Type: "string", Required: true}}},
		{Name: "tests", Type: "list", Items: &pluginwire.Field{Type: "object", Fields: []pluginwire.Field{{Name: "name", Type: "string", Required: true}}}},
		{Name: "token", Type: "credential"},
	}
	control := pluginwire.Component{Type: "form", Label: "Run tests", Command: "ci/retry", Ticket: "one", Preset: map[string]any{"count": float64(0), "dry": false}, Choices: map[string][]string{"region": {"east", "west"}}}
	m := controlModel(t, "ticket_tab", fields, func(int32) pluginwire.ViewResponse {
		return pluginwire.ViewResponse{Components: []pluginwire.Component{control}, TargetRevisions: map[string]string{"one": "view-one"}}
	}, func(req pluginwire.CommandRequest) {
		assert.Equal(t, &pluginwire.ControlInspection{View: "ci/jobs", Tickets: []string{"one"}, Control: control}, req.Inspection)
		assert.Equal(t, "view-one", req.TargetRevision)
		assert.JSONEq(t, `{"count":0,"dry":false,"options":{"ref":"main"},"tests":[{"name":"unit"}],"token":"TEST_TOKEN"}`, string(req.Args))
	})
	pluginKeys(&m, "enter", "tab", "main", "tab", "+", "+", "-")
	require.Contains(t, m.View(), "options.ref")
	require.Contains(t, m.View(), "tests[1].name")
	require.NotContains(t, m.View(), "tests[2]")
	pluginKeys(&m, "tab", "unit", "tab", "TEST_TOKEN")
	require.NotContains(t, m.View(), "TEST_TOKEN")
	pluginKeys(&m, "enter")
	require.Contains(t, m.View(), "token: [hidden]")
	require.Contains(t, m.View(), `region: "east"`)
	pluginKeys(&m, "y")
	require.Contains(t, m.View(), "Status: complete")
}

func TestTUIPluginOptionalObject(t *testing.T) {
	fields := []pluginwire.Field{{Name: "options", Type: "object", Fields: []pluginwire.Field{
		{Name: "publish", Type: "bool", Required: true},
		{Name: "region", Type: "string", Required: true, Enum: []string{"east", "west"}},
		{Name: "tags", Type: "string_list", Required: true},
	}}}
	m := controlModel(t, "ticket_tab", fields, func(int32) pluginwire.ViewResponse {
		return pluginwire.ViewResponse{Components: []pluginwire.Component{{Type: "form", Command: "ci/retry"}}, TargetRevisions: map[string]string{"one": "view-one"}}
	}, func(req pluginwire.CommandRequest) {
		assert.JSONEq(t, `{}`, string(req.Args))
	})
	pluginKeys(&m, "enter", "enter")
	require.Contains(t, m.View(), "y run")
	pluginKeys(&m, "esc", "right", "enter")
	require.Contains(t, m.View(), "choose a value for options.region")
	pluginKeys(&m, "ctrl+u", "enter")
	require.Contains(t, m.View(), "y run")
	pluginKeys(&m, "y")
	require.Contains(t, m.View(), "Status: complete")
}

func TestTUIPluginReleaseControls(t *testing.T) {
	data, err := os.ReadFile("../../pluginwire/testdata/release_controls.json")
	require.NoError(t, err)
	var fixture struct {
		Fields     []pluginwire.Field     `json:"fields"`
		Components []pluginwire.Component `json:"components"`
	}
	require.NoError(t, json.Unmarshal(data, &fixture))
	for _, kind := range []string{"page", "queue", "ticket_panel", "ticket_tab", "workflow_evidence"} {
		t.Run(kind, func(t *testing.T) {
			m := controlModel(t, kind, fixture.Fields, func(int32) pluginwire.ViewResponse {
				return pluginwire.ViewResponse{TargetRevisions: map[string]string{"one": "ticket-one"}, Components: fixture.Components}
			}, func(req pluginwire.CommandRequest) {
				want := &pluginwire.ControlInspection{View: "ci/jobs", Control: fixture.Components[0].Actions[1]}
				if ticketView(kind) {
					want.Tickets = []string{"one"}
				}
				assert.Equal(t, want, req.Inspection)
				assert.Equal(t, "ticket-one", req.TargetRevision)
				assert.JSONEq(t, `{"commit":"aaa","region":"west","note":"approved","publish":false,"attempt":0}`, string(req.Args))
			})
			require.Contains(t, m.View(), "Ready | 2")
			pluginKeys(&m, "o", "]")
			require.Contains(t, m.View(), "Waiting for approval")
			pluginKeys(&m, "[", "o")
			require.Contains(t, m.View(), "Zulu")
			pluginKeys(&m, "/", "ALP", "enter", "j", "j", "j", "enter")
			require.NotContains(t, m.View(), "unavailable")
			pluginKeys(&m, "enter")
			require.Contains(t, m.View(), "choose a value for region")
			pluginKeys(&m, "west", "tab", "approved", "enter", "y")
			require.Contains(t, m.View(), "Status: complete")
		})
	}
}

func TestTUIPluginSameRowPresetsAndRevision(t *testing.T) {
	for _, change := range []string{"other preset", "selected preset", "revision"} {
		t.Run(change, func(t *testing.T) {
			m := controlModel(t, "page", retryFields(), func(n int32) pluginwire.ViewResponse {
				table := retryTable()
				table.Actions[1].Row = 1
				rev := "view-two"
				if n > 1 {
					switch change {
					case "other preset":
						table.Actions[0].Preset["job"] = "other"
					case "selected preset":
						table.Actions[1].Preset["job"] = "other"
					case "revision":
						rev = "changed"
					}
				}
				return pluginwire.ViewResponse{Components: []pluginwire.Component{table}, TargetRevisions: map[string]string{"two": rev}}
			}, func(req pluginwire.CommandRequest) {
				assert.Equal(t, "other preset", change)
				assert.JSONEq(t, `{"region":"west","job":"a"}`, string(req.Args))
			})
			pluginKeys(&m, "G", "enter", "west", "enter", "y")
			if change == "other preset" {
				require.Contains(t, m.View(), "Status: complete")
			} else {
				require.Contains(t, m.View(), "Stale plugin data")
			}
		})
	}
}

func TestTUIPluginDiscardsPendingControlCheck(t *testing.T) {
	m := controlModel(t, "ticket_panel", retryFields()[:1], func(int32) pluginwire.ViewResponse {
		return pluginwire.ViewResponse{TargetRevisions: map[string]string{"one": "view-one"}, Components: []pluginwire.Component{
			{Type: "button", Command: "ci/retry", Preset: map[string]any{"job": "locked"}},
		}}
	}, nil)
	pluginKeys(&m, "enter")
	require.Contains(t, m.View(), `job: "locked"`)
	late := applyReconcileMsg(&m, pluginTestKey("y"))()
	pluginKeys(&m, "y")
	runReconcileCmd(&m, applyReconcileMsg(&m, taskUpdatedMsg{Type: "plugins_updated", PluginChange: pluginwire.PluginChange{Kind: "state", Plugin: "ci"}}))
	runReconcileCmd(&m, applyReconcileMsg(&m, late))
	require.Contains(t, m.View(), "Stale plugin data")
}
