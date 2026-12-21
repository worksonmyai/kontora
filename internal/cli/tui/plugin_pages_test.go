package tui

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func pluginPageModel(t *testing.T, render func(*pluginwire.ViewResponse) int, run func(pluginwire.CommandRequest)) model {
	t.Helper()
	features := []string{"view_queries", "rich_views"}
	view := pluginwire.ViewDescriptor{ID: "ci/releases", Kind: "page", Label: "Releases", Toolbar: true,
		Features: []string{"view_controls", "rich_views", "view_queries"}, Commands: []string{"ci/check"},
		Query: &pluginwire.ViewQuery{PageSize: 1, Filters: []string{"text", "project", "status"}, Sort: []string{"title", "created_at"}}}
	other := view
	other.ID, other.Label, other.Toolbar, other.Commands = "other/releases", "Other", false, nil
	catalog := pluginwire.PluginCatalog{Board: "board", Revision: "gen", Views: []pluginwire.ViewDescriptor{view, other},
		Commands: []pluginwire.CommandDescriptor{{ID: "ci/check", Label: "Check", Scope: "ticket"}}}
	return pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/catalog":
			assert.Equal(t, "view_queries,rich_views,jobs", r.Header.Get("X-Kontora-Plugin-Features"))
			_ = json.NewEncoder(w).Encode(catalog)
		case "/api/plugins/view":
			var req pluginwire.ViewRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, features, req.Features)
			assert.Equal(t, primaryOwner, req.Source)
			assert.Empty(t, req.Tickets)
			if !assert.NotNil(t, req.Query) {
				return
			}
			if req.View == other.ID {
				assert.Equal(t, pluginwire.PageQuery{}, *req.Query)
				_ = json.NewEncoder(w).Encode(pluginwire.ViewResponse{Page: &pluginwire.ViewPage{Snapshot: "empty"}, Components: []pluginwire.Component{}})
				return
			}
			assert.Equal(t, view.ID, req.View)
			page := &pluginwire.ViewPage{Snapshot: "snapshot", Total: 2, Query: *req.Query}
			if page.Query.Sort == "" {
				page.Query.Sort = "title"
			}
			id := "one"
			if page.Query.Cursor == "" {
				page.Next = "continue"
			} else {
				assert.Equal(t, "continue", page.Query.Cursor)
				id = "two"
			}
			table := pluginwire.Component{Type: "table", Columns: []string{"Release"}, Rows: [][]string{{id}}, Actions: []pluginwire.Component{
				{Type: "button", Label: "Check", Command: "ci/check", Ticket: id, Row: 1},
			}}
			tabs := pluginwire.Component{Type: "tabs", Children: []pluginwire.Component{
				{Type: "tab", Label: "Summary", Children: []pluginwire.Component{{Type: "code", Text: "first\n\tsecond"}}},
				{Type: "tab", Label: "Changes", Children: []pluginwire.Component{{Type: "diff", Lines: []pluginwire.DiffLine{{Kind: "remove", Text: "old"}, {Kind: "add", Text: "new"}}}, table}},
			}}
			response := pluginwire.ViewResponse{Page: page, TargetRevisions: map[string]string{id: "rev-" + id}, Components: []pluginwire.Component{
				{Type: "section", Label: "Release history", Children: []pluginwire.Component{{Type: "timeline", Children: []pluginwire.Component{
					{Type: "event", Label: "Built", Children: []pluginwire.Component{{Type: "text", Text: "Done"}}},
				}}}}, tabs,
			}}
			if render != nil {
				if status := render(&response); status != 0 {
					w.WriteHeader(status)
					return
				}
			}
			_ = json.NewEncoder(w).Encode(response)
		case "/api/plugins/run":
			var req pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, features, req.Features)
			if run == nil {
				t.Error("unexpected command")
				return
			}
			run(req)
			_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete"})
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
	}, web.TicketInfo{ID: "one", Status: "todo"}, web.TicketInfo{ID: "two", Status: "todo"})
}

func TestPluginViewFeaturesFollowDeclaredCommands(t *testing.T) {
	catalog := pluginwire.PluginCatalog{Commands: []pluginwire.CommandDescriptor{
		{ID: "ci/check"}, {ID: "ci/start", Job: "scan"},
	}}
	view := pluginwire.ViewDescriptor{Features: []string{"view_controls"}, Commands: []string{"ci/check"}}
	require.Nil(t, pluginViewFeatures(catalog, view))
	view.Commands = append(view.Commands, "ci/start")
	require.Equal(t, []string{"jobs"}, pluginViewFeatures(catalog, view))
	view.Query = &pluginwire.ViewQuery{PageSize: 1}
	require.Equal(t, []string{"view_queries", "jobs"}, pluginViewFeatures(catalog, view))
}

func TestTUIPluginPageNavigationAndInspection(t *testing.T) {
	runs := make(chan pluginwire.CommandRequest, 1)
	m := pluginPageModel(t, nil, func(req pluginwire.CommandRequest) { runs <- req })
	runReconcileCmd(&m, applyReconcileMsg(&m, pluginStartMsg{}))
	require.Contains(t, m.View(), "X Releases")
	pluginKeys(&m, "X")
	for _, text := range []string{"Page 1", "## Release history", "[x] Summary", "• Built", "│ first", "│     second"} {
		require.Contains(t, m.View(), text)
	}
	require.NotContains(t, m.View(), "ci/check")
	pluginKeys(&m, "G", "k", "k", "enter")
	require.Contains(t, m.View(), "- old")
	require.Contains(t, m.View(), "+ new")
	pluginKeys(&m, "F", "rc", "enter", "J", "app", "enter", "S", "todo", "enter", "N", "O")
	require.Contains(t, m.View(), "Page 1")
	pluginKeys(&m, "N", "P", "N")
	q := pluginwire.PageQuery{Text: "rc", Project: "app", Status: "todo", Sort: "created_at", Cursor: "continue"}
	require.Equal(t, q, m.plugins.screen.page.Query)
	runReconcileCmd(&m, applyReconcileMsg(&m, taskUpdatedMsg{Type: "plugins_updated", PluginChange: pluginwire.PluginChange{Kind: "state", Plugin: "ci"}}))
	require.Equal(t, q, m.plugins.screen.page.Query)
	pluginKeys(&m, "esc", "esc", "x", "G", "enter")
	require.Contains(t, m.View(), "No matching tickets")
	pluginKeys(&m, "esc", "k", "enter")
	require.Contains(t, m.View(), "Page 2")
	require.Contains(t, m.View(), "[x] Changes")
	pluginKeys(&m, "G", "enter")
	require.Contains(t, m.View(), "Ticket revision: rev-two")
	require.Empty(t, runs)
	pluginKeys(&m, "y")
	require.Contains(t, m.View(), "Status: complete")
	require.Len(t, runs, 1)
	req := <-runs
	require.Equal(t, "two", req.Ticket)
	require.Equal(t, "rev-two", req.TargetRevision)
	require.NotNil(t, req.Inspection)
	require.Equal(t, &pluginwire.ViewPage{Snapshot: "snapshot", Query: q, Total: 2}, req.Inspection.Page)
}

func TestTUIPluginPageReconnectResetsClosedPage(t *testing.T) {
	m := pluginPageModel(t, nil, nil)
	pluginKeys(&m, "X", "F", "release", "enter", "O", "N")
	require.Contains(t, m.View(), "Page 2")
	pluginKeys(&m, "esc", "esc")
	for _, event := range []string{remote.SSEDisconnected, remote.SSEConnected} {
		runReconcileCmd(&m, applyReconcileMsg(&m, taskUpdatedMsg{Type: event}))
	}
	pluginKeys(&m, "X")
	require.Contains(t, m.View(), "Page 1")
	require.Equal(t, pluginwire.PageQuery{Text: "release", Sort: "created_at"}, m.plugins.screen.page.Query)
	require.Empty(t, m.plugins.screen.nav.previous)
}

func TestTUIPluginPageStaleConfirmation(t *testing.T) {
	for _, change := range []string{"snapshot", "moved row", "revision", "disconnect"} {
		t.Run(change, func(t *testing.T) {
			var changed atomic.Bool
			m := pluginPageModel(t, func(response *pluginwire.ViewResponse) int {
				if changed.Load() {
					switch change {
					case "snapshot":
						response.Page.Snapshot = "new"
					case "moved row":
						table := &response.Components[1].Children[1].Children[1]
						table.Actions[0].Ticket, table.Rows[0][0] = "one", "one"
						response.TargetRevisions["one"] = "rev-one"
					case "revision":
						response.TargetRevisions["two"] = "new"
					}
				}
				return 0
			}, nil)
			pluginKeys(&m, "X", "N", "G", "k", "k", "enter", "G", "enter")
			require.Contains(t, m.View(), "y run")
			changed.Store(true)
			pending := applyReconcileMsg(&m, pluginTestKey("y"))
			require.NotNil(t, pending)
			if change == "disconnect" {
				applyReconcileMsg(&m, taskUpdatedMsg{Type: remote.SSEDisconnected})
				applyReconcileMsg(&m, taskUpdatedMsg{Type: remote.SSEConnected})
			}
			runReconcileCmd(&m, pending)
			pluginKeys(&m, "y")
			require.Contains(t, m.View(), "Stale plugin data")
			require.NotContains(t, m.View(), "y run")
			changed.Store(false)
			pluginKeys(&m, "r", "y")
			require.Contains(t, m.View(), "Page 1")
			require.NotContains(t, m.View(), "y run")
		})
	}
}

func TestTUIPluginPageRejectsUnsafeContent(t *testing.T) {
	for _, text := range []string{"\x1b[5mattack", "<script>attack</script>", "/tmp/attack"} {
		m := pluginPageModel(t, func(response *pluginwire.ViewResponse) int {
			response.Components = []pluginwire.Component{{Type: "code", Text: text}}
			return 0
		}, nil)
		pluginKeys(&m, "X")
		require.Contains(t, m.View(), "Failed: unsafe or invalid plugin view")
		require.NotContains(t, m.View(), "attack")
	}
}

func TestTUIPluginPageRecoveryAndLateReads(t *testing.T) {
	var stale atomic.Bool
	m := pluginPageModel(t, func(response *pluginwire.ViewResponse) int {
		if stale.Load() && response.Page.Query.Cursor != "" {
			return http.StatusConflict
		}
		return 0
	}, nil)
	pluginKeys(&m, "X", "F", "release", "enter")
	pending := applyReconcileMsg(&m, pluginTestKey("N"))
	require.Contains(t, m.View(), "Loading")
	pluginKeys(&m, "esc", "enter")
	runReconcileCmd(&m, pending)
	require.Contains(t, m.View(), "Page 1")
	stale.Store(true)
	pluginKeys(&m, "N")
	require.Contains(t, m.View(), "Stale page")
	pluginKeys(&m, "r")
	require.Contains(t, m.View(), "Page 1")
	require.Contains(t, m.View(), "text: release")
}
