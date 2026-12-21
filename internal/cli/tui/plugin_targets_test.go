package tui

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestTUIPluginViewTargets(t *testing.T) {
	data, err := os.ReadFile("../../pluginwire/testdata/view_targets.json")
	require.NoError(t, err)
	var cases []struct {
		Name, Kind, Detail, Selection, Target string
		Missing                               bool
		Components                            []pluginwire.Component
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			var catalogs, runs atomic.Int32
			revisions := map[string]string{"one": "hash-one", "two": "hash-two"}
			if tc.Missing {
				revisions = nil
			}
			m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/plugins/catalog":
					catalogs.Add(1)
					assert.Equal(t, "one", r.URL.Query().Get("ticket"))
					_ = json.NewEncoder(w).Encode(pluginwire.PluginCatalog{Board: "b", Revision: "gen", TargetRevision: "catalog-one",
						Commands: []pluginwire.CommandDescriptor{{ID: "ci/refresh", Scope: "ticket", Label: "Refresh"}, {ID: "ci/board", Scope: "board", Label: "Board"}},
						Views:    []pluginwire.ViewDescriptor{{ID: "ci/view", Kind: tc.Kind, Label: "Checks", Commands: []string{"ci/refresh", "ci/board"}}},
					})
				case "/api/plugins/view":
					var req pluginwire.ViewRequest
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					if tc.Detail != "" {
						assert.Equal(t, []string{tc.Detail}, req.Tickets)
					} else {
						assert.Empty(t, req.Tickets)
					}
					_ = json.NewEncoder(w).Encode(pluginwire.ViewResponse{Components: tc.Components, TargetRevisions: revisions})
				case "/api/plugins/run":
					runs.Add(1)
					var req pluginwire.CommandRequest
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					assert.True(t, req.Confirmed)
					assert.Equal(t, tc.Target, req.Ticket)
					assert.Equal(t, revisions[tc.Target], req.TargetRevision)
					if tc.Target == "" {
						assert.Equal(t, "ci/board", req.Command)
					} else {
						assert.Equal(t, "ci/refresh", req.Command)
					}
					_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete"})
				default:
					t.Errorf("unexpected %s", r.URL)
				}
			}, web.TicketInfo{ID: "one", Status: "todo"}, web.TicketInfo{ID: "two", Status: "todo"})
			pluginKeys(&m, "x", "G", "enter")
			for _, row := range m.plugins.screen.rows {
				if row.command != "" {
					break
				}
				if tc.Selection != "" && row.ticket == tc.Selection {
					pluginKeys(&m, "enter", "esc")
				}
				pluginKeys(&m, "j")
			}
			require.Contains(t, m.View(), "> [ci/")
			board := tc.Components[0].Command == "ci/board"
			pluginKeys(&m, "enter")
			require.EqualValues(t, 1, catalogs.Load())
			require.Zero(t, runs.Load())
			if tc.Target == "" && !board {
				require.NotContains(t, m.View(), "y run")
				pluginKeys(&m, "y")
				require.Zero(t, runs.Load())
				return
			}
			if board {
				require.Contains(t, m.View(), "Run ci/board on board")
				require.NotContains(t, m.View(), "Ticket revision:")
			} else {
				require.Contains(t, m.View(), "Run ci/refresh on ticket · "+tc.Target)
				require.Contains(t, m.View(), "Ticket revision: "+revisions[tc.Target])
			}
			pluginKeys(&m, "y")
			require.EqualValues(t, 1, runs.Load())
		})
	}
}

func TestTUIPluginCardActions(t *testing.T) {
	for _, command := range []string{"ci/board", "ci/refresh"} {
		t.Run(command, func(t *testing.T) {
			var runs atomic.Int32
			m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/plugins/catalog":
					_ = json.NewEncoder(w).Encode(pluginwire.PluginCatalog{Board: "b", Revision: "gen", TargetRevision: "catalog-one",
						Commands: []pluginwire.CommandDescriptor{{ID: "ci/board", Scope: "board", Label: "Board"}, {ID: "ci/refresh", Scope: "ticket", Label: "Refresh"}},
						Views:    []pluginwire.ViewDescriptor{{ID: "ci/cards", Kind: "card_badge", Label: "Cards", Commands: []string{"ci/board", "ci/refresh"}}},
					})
				case "/api/plugins/view":
					_, _ = w.Write([]byte(`{"components":[{"type":"button","command":"ci/board","ticket":"one"}],"target_revisions":{"one":"card-one"}}`))
				case "/api/plugins/run":
					runs.Add(1)
					var body map[string]any
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					assert.Equal(t, command, body["command"])
					if command == "ci/board" {
						assert.NotContains(t, body, "ticket")
						assert.NotContains(t, body, "target_revision")
					} else {
						assert.Equal(t, "one", body["ticket"])
						assert.Equal(t, "card-one", body["target_revision"])
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"request_id": body["request_id"], "status": "complete"})
				default:
					t.Errorf("unexpected %s", r.URL)
				}
			}, web.TicketInfo{ID: "one", Status: "todo"})
			runReconcileCmd(&m, m.initPluginsCmd())
			require.Contains(t, m.list.badges["one"], "ci/board")
			pluginKeys(&m, "x", "G", "enter")
			if command == "ci/refresh" {
				pluginKeys(&m, "j") // implicit ticket action after the board button
			}
			pluginKeys(&m, "enter", "y")
			require.EqualValues(t, 1, runs.Load())
		})
	}
}

func TestTUIPluginViewBindingBudget(t *testing.T) {
	view := pluginwire.ViewDescriptor{ID: "ci/panel", Kind: "ticket_panel", Commands: []string{"ci/refresh"}}
	catalog := pluginwire.PluginCatalog{Board: "b", Revision: "gen", Commands: []pluginwire.CommandDescriptor{{ID: "ci/refresh", Scope: "ticket"}}}
	ids := []string{"one"}
	panel := pluginwire.ViewModel{Components: []pluginwire.Component{{Type: "text", Text: "Checks"}}}
	for range 64 {
		panel.Components = append(panel.Components, pluginwire.Component{Type: "button", Label: strings.Repeat("x", 4000), Command: "refresh"})
	}
	// Fill the Lua budget before the daemon qualifies commands and adds the detail ID.
	raw, err := json.Marshal(panel)
	require.NoError(t, err)
	panel.Components[0].Text += strings.Repeat("x", (256<<10)-len(raw))
	raw, err = json.Marshal(panel)
	require.NoError(t, err)
	model, err := pluginwire.DecodeView(raw, view, map[string]bool{"one": true})
	require.NoError(t, err)
	response := pluginwire.BindView(model, view, catalog.Commands, "one", map[string]string{"one": "hash-one"})
	bound, err := json.Marshal(pluginwire.ViewModel{Components: response.Components})
	require.NoError(t, err)
	require.Greater(t, len(bound), 256<<10)
	_, err = pluginwire.DecodeView(bound, view, map[string]bool{"one": true})
	require.ErrorContains(t, err, "bytes")
	fetch := func() (pluginwire.ViewResponse, error) {
		body, err := json.Marshal(response)
		require.NoError(t, err)
		m := pluginModel(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(body)
		})
		return fetchPluginView(m.pluginSource().client, catalog, view, ids, ids)
	}
	got, err := fetch()
	require.NoError(t, err)
	require.Equal(t, response, got)

	response.Components[1].Label += "x"
	_, err = fetch()
	require.ErrorContains(t, err, "unsafe or invalid")
}

func pluginRefreshModel(t *testing.T, kind string, handler http.HandlerFunc) model {
	t.Helper()
	return pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/plugins/catalog" {
			handler(w, r)
			return
		}
		assert.Equal(t, "one", r.URL.Query().Get("ticket"))
		_ = json.NewEncoder(w).Encode(pluginwire.PluginCatalog{Board: "b", Revision: "gen", TargetRevision: "catalog-one",
			Commands: []pluginwire.CommandDescriptor{{ID: "ci/refresh", Scope: "ticket", Label: "Refresh"}},
			Views:    []pluginwire.ViewDescriptor{{ID: "ci/jobs", Kind: kind, Label: "Jobs", Commands: []string{"ci/refresh"}}},
		})
	}, web.TicketInfo{ID: "one", Status: "todo"}, web.TicketInfo{ID: "two", Status: "todo"})
}

func TestTUIPluginQueueRequiresMatchingListEntry(t *testing.T) {
	var runs atomic.Int32
	m := pluginRefreshModel(t, "queue", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/view":
			_, _ = w.Write([]byte(`{"components":[{"type":"ticket_list","tickets":["one","two"]},{"type":"text","ticket":"two","text":"Failed","children":[{"type":"button","command":"ci/refresh"}]}],"target_revisions":{"one":"hash-one","two":"hash-two"}}`))
		case "/api/plugins/run":
			runs.Add(1)
			var req pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, "two", req.Ticket)
			assert.Equal(t, "hash-two", req.TargetRevision)
			_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete"})
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	})
	pluginKeys(&m, "x", "G", "enter", "enter")
	require.Contains(t, m.View(), "Open one")
	require.NotContains(t, m.View(), "ci/refresh")
	pluginKeys(&m, "esc", "G", "enter", "y")
	require.Contains(t, m.View(), "Select a matching ticket")
	require.Zero(t, runs.Load())
	require.NotContains(t, m.View(), "y run")
	pluginKeys(&m, "g", "j", "enter")
	require.Contains(t, m.View(), "Open two")
	require.Contains(t, m.View(), "ci/refresh")
	pluginKeys(&m, "esc", "G", "enter")
	require.Contains(t, m.View(), "Ticket revision: hash-two")
	pluginKeys(&m, "y")
	require.EqualValues(t, 1, runs.Load())
}

func TestTUIPluginQueueRequiresViewRevisionEvenForHighlightedTicket(t *testing.T) {
	for _, rev := range []string{"", " ", "rev\nision"} {
		m := pluginRefreshModel(t, "queue", func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/plugins/view", r.URL.Path)
			_ = json.NewEncoder(w).Encode(pluginwire.ViewResponse{
				Components:      []pluginwire.Component{{Type: "ticket_list", Tickets: []string{"one", "two"}}},
				TargetRevisions: map[string]string{"one": rev, "two": "hash-two"},
			})
		})
		pluginKeys(&m, "x", "G", "enter", "enter", "j", "enter", "y")
		require.Contains(t, m.View(), "current revision", "revision %q", rev)
		require.NotContains(t, m.View(), "y run")
	}
}

func TestTUIPluginViewConflictRequiresReloadAndConfirmation(t *testing.T) {
	for _, stage := range []string{"admission", "execution"} {
		t.Run(stage, func(t *testing.T) {
			var views, runs atomic.Int32
			m := pluginRefreshModel(t, "command_menu", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/plugins/view":
					rev := "inspected"
					if views.Add(1) > 1 {
						rev = "refreshed"
					}
					_ = json.NewEncoder(w).Encode(pluginwire.ViewResponse{Components: []pluginwire.Component{{Type: "form", Command: "ci/refresh", Ticket: "two"}}, TargetRevisions: map[string]string{"two": rev}})
				case "/api/plugins/run":
					var req pluginwire.CommandRequest
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					assert.Equal(t, "two", req.Ticket)
					if runs.Add(1) == 1 {
						assert.Equal(t, "inspected", req.TargetRevision)
						if stage == "admission" {
							w.WriteHeader(http.StatusConflict)
							_, _ = w.Write([]byte(`{"error":"ticket changed"}`))
						} else {
							_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "failed", Error: &pluginwire.ResourceError{Code: "conflict", Message: "ticket changed"}})
						}
						return
					}
					assert.Equal(t, "refreshed", req.TargetRevision)
					_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete"})
				default:
					t.Errorf("unexpected %s", r.URL)
				}
			})
			pluginKeys(&m, "x", "G", "enter", "enter")
			require.Contains(t, m.View(), "Ticket revision: inspected")
			pluginKeys(&m, "y", "y", "enter")
			require.Contains(t, m.View(), "ticket changed")
			require.Contains(t, m.View(), "reload and confirm")
			require.NotContains(t, m.View(), "y run")
			require.EqualValues(t, 1, views.Load())
			pluginKeys(&m, "r", "G", "enter", "enter")
			require.Contains(t, m.View(), "Ticket revision: refreshed")
			require.EqualValues(t, 1, runs.Load())
			pluginKeys(&m, "y")
			require.EqualValues(t, 2, runs.Load())
		})
	}
}
