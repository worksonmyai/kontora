package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func pluginChanges(t *testing.T) map[string]taskUpdatedMsg {
	t.Helper()
	data, err := os.ReadFile("../../pluginwire/testdata/plugin_changes.json")
	require.NoError(t, err)
	var changes map[string]pluginwire.PluginChange
	require.NoError(t, json.Unmarshal(data, &changes))
	events := make(map[string]taskUpdatedMsg)
	for name, change := range changes {
		events[name] = taskUpdatedMsg{Type: "plugins_updated", PluginChange: change}
	}
	return events
}

// Number each projection independently so a broad refresh, a dropped change
// or a late result is visible in the rendered board.
func pluginChangeModel(t *testing.T, commands http.HandlerFunc) (model, *atomic.Int32) {
	t.Helper()
	catalog := pluginwire.PluginCatalog{Board: "board", Revision: "gen", TargetRevision: "catalog-one",
		Commands: []pluginwire.CommandDescriptor{
			{ID: "ci/check", Label: "Check", Scope: "ticket"},
			{ID: "docs/build", Label: "Build", Scope: "ticket"},
			{ID: "ci-extra/edit", Label: "Edit", Scope: "ticket", Fields: []pluginwire.Field{{Name: "note", Type: "string", Required: true}}},
		},
	}
	for _, name := range []string{"ci", "ci-extra", "docs"} {
		catalog.Views = append(catalog.Views,
			pluginwire.ViewDescriptor{ID: name + "/card", Label: name, Kind: "card_badge"},
			pluginwire.ViewDescriptor{ID: name + "/panel", Label: name, Kind: "ticket_panel"})
	}
	catalog.Views = append(catalog.Views, pluginwire.ViewDescriptor{ID: "ci-extra/edit", Label: "Editor", Kind: "ticket_tab", Commands: []string{"ci-extra/edit"}})
	var catalogs atomic.Int32
	reads := make(map[string]*atomic.Int32)
	for _, v := range catalog.Views {
		reads[v.ID] = new(atomic.Int32)
	}
	m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/catalog":
			catalogs.Add(1)
			_ = json.NewEncoder(w).Encode(catalog)
		case "/api/plugins/view":
			var req pluginwire.ViewRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, "primary", req.Source)
			assert.Equal(t, []string{"one"}, req.Tickets)
			if !assert.Contains(t, reads, req.View) {
				return
			}
			label := fmt.Sprintf("%s:%d", req.View, reads[req.View].Add(1))
			c := pluginwire.Component{Type: "text", Text: label, Ticket: "one"}
			if req.View == "ci-extra/edit" {
				c.Type, c.Command = "form", "ci-extra/edit"
			}
			_ = json.NewEncoder(w).Encode(pluginwire.ViewResponse{Components: []pluginwire.Component{c}, TargetRevisions: map[string]string{"one": label}})
		default:
			if commands == nil {
				t.Errorf("unexpected %s %s", r.Method, r.URL)
				return
			}
			commands(w, r)
		}
	}, web.TicketInfo{ID: "one", Title: "One", Status: "todo", Kontora: true})
	return m, &catalogs
}

func TestTUIPluginChangeCoalescesInFlightProjections(t *testing.T) {
	events := pluginChanges(t)
	m, catalogs := pluginChangeModel(t, nil)
	late := applyReconcileMsg(&m, pluginStartMsg{})()
	for _, name := range []string{"state", "second", "state"} {
		require.Nil(t, applyReconcileMsg(&m, events[name]))
	}
	reload := applyReconcileMsg(&m, late)
	require.Equal(t, "ci-extra/card:1", m.list.badges["one"])
	runReconcileCmd(&m, reload)
	require.Equal(t, "ci/card:2 · ci-extra/card:1 · docs/card:2", m.list.badges["one"])

	pluginKeys(&m, "enter")
	late = applyReconcileMsg(&m, events["spoofed"])()
	require.Contains(t, m.View(), "ci-extra/panel:1")
	require.NotContains(t, m.View(), "ci/panel:1")
	require.Nil(t, applyReconcileMsg(&m, events["state"]))
	reload = applyReconcileMsg(&m, late)
	require.NotContains(t, m.View(), "ci/panel:2")
	runReconcileCmd(&m, reload)
	for _, text := range []string{"ci/panel:3", "ci-extra/panel:1", "docs/panel:1"} {
		require.Contains(t, m.View(), text)
	}
	require.EqualValues(t, 1, catalogs.Load())
}

func TestTUIPluginChangeDuringFirstRenderAndDraft(t *testing.T) {
	events := pluginChanges(t)
	m, catalogs := pluginChangeModel(t, nil)
	late := applyReconcileMsg(&m, pluginStartMsg{})()
	pluginKeys(&m, "x", "G", "enter", "enter", "draft")
	runReconcileCmd(&m, applyReconcileMsg(&m, events["state"]))
	runReconcileCmd(&m, applyReconcileMsg(&m, late))
	pluginKeys(&m, "enter")
	require.Contains(t, m.View(), `note: "draft"`)
	require.Contains(t, m.View(), "Ticket revision: ci-extra/edit:1")
	pluginKeys(&m, "n", "esc", "esc")
	require.Equal(t, "ci/card:2 · ci-extra/card:1 · docs/card:1", m.list.badges["one"])
	require.EqualValues(t, 2, catalogs.Load())
}

func TestTUIPluginChangeStalesOnlyAffectedConfirmations(t *testing.T) {
	events := pluginChanges(t)
	events["missing kind"] = taskUpdatedMsg{Type: "plugins_updated", PluginChange: pluginwire.PluginChange{Plugin: "ci"}}
	for _, key := range []string{".", "..", " ci", "ci ", `ci\build`, "ci\x00build"} {
		events[key] = taskUpdatedMsg{Type: "plugins_updated", PluginChange: pluginwire.PluginChange{Kind: "state", Plugin: key}}
	}
	for name, event := range events {
		t.Run(name, func(t *testing.T) {
			m, catalogs := pluginChangeModel(t, nil)
			runReconcileCmd(&m, m.initPluginsCmd())
			pluginKeys(&m, "x", "G", "enter", "enter", "draft", "enter")
			require.Contains(t, m.View(), "y run")
			runReconcileCmd(&m, applyReconcileMsg(&m, event))
			switch name {
			case "state", "second", "spoofed":
				require.Contains(t, m.View(), "y run")
				require.Contains(t, m.View(), `note: "draft"`)
				require.Contains(t, m.View(), "Ticket revision: ci-extra/edit:1")
				return
			}
			require.Contains(t, m.View(), "Stale plugin data")
			pluginKeys(&m, "y", "esc")
			if name == "other" {
				require.EqualValues(t, 2, catalogs.Load())
				require.Equal(t, "ci/card:1 · ci-extra/card:2 · docs/card:1", m.list.badges["one"])
			} else {
				require.EqualValues(t, 3, catalogs.Load())
				require.Equal(t, "ci/card:2 · ci-extra/card:2 · docs/card:2", m.list.badges["one"])
			}
		})
	}
}

func TestTUIPluginChangeReinspectsVisibleViewAndPreservesUnrelatedDraft(t *testing.T) {
	events := pluginChanges(t)
	var runs atomic.Int32
	m, catalogs := pluginChangeModel(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/plugins/run", r.URL.Path)
		var req pluginwire.CommandRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		assert.Equal(t, "ci-extra/edit", req.Command)
		assert.Equal(t, "ci-extra/edit:2", req.TargetRevision)
		assert.JSONEq(t, `{"note":"draft intact"}`, string(req.Args))
		runs.Add(1)
		_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete"})
	})
	pluginKeys(&m, "x", "G")
	late := applyReconcileMsg(&m, pluginTestKey("enter"))()
	for range 2 {
		require.Nil(t, applyReconcileMsg(&m, events["other"]))
	}
	reload := applyReconcileMsg(&m, late)
	require.NotContains(t, m.View(), "ci-extra/edit:1")
	runReconcileCmd(&m, reload)
	require.Contains(t, m.View(), "ci-extra/edit:2")
	pluginKeys(&m, "enter", "draft")
	m.refreshPlugins("peer", events["other"].PluginChange)
	runReconcileCmd(&m, applyReconcileMsg(&m, events["spoofed"]))
	pluginKeys(&m, " intact", "enter")
	runReconcileCmd(&m, applyReconcileMsg(&m, events["second"]))
	pluginKeys(&m, "y")
	require.EqualValues(t, 1, runs.Load())
	require.EqualValues(t, 1, catalogs.Load())
}

func TestTUIPluginCommandCoalescesWithStateEventWithoutTicketRefetch(t *testing.T) {
	events := pluginChanges(t)
	m, catalogs := pluginChangeModel(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/plugins/run", r.URL.Path)
		var req pluginwire.CommandRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		assert.Equal(t, "ci/check", req.Command)
		_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete"})
	})
	runReconcileCmd(&m, m.initPluginsCmd())
	pluginKeys(&m, "x", "enter")
	outcome := applyReconcileMsg(&m, pluginTestKey("y"))()
	applyReconcileMsg(&m, events["state"])
	require.Nil(t, applyReconcileMsg(&m, outcome), "a command receipt must not trigger a ticket snapshot")
	pluginKeys(&m, "esc")
	require.Equal(t, "ci/card:2 · ci-extra/card:1 · docs/card:1", m.list.badges["one"])
	require.EqualValues(t, 2, catalogs.Load())
}

func TestTUIPluginChangeUsesOriginalCommandForLateOutcome(t *testing.T) {
	for _, recovery := range []bool{false, true} {
		t.Run(fmt.Sprintf("receipt=%t", recovery), func(t *testing.T) {
			var runs, checks atomic.Int32
			var firstID atomic.Value
			m, catalogs := pluginChangeModel(t, func(w http.ResponseWriter, r *http.Request) {
				var req pluginwire.CommandRequest
				if r.URL.Path == "/api/plugins/run" {
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					if runs.Add(1) == 1 {
						assert.Equal(t, "ci/check", req.Command)
						firstID.Store(req.RequestID)
						if recovery {
							w.WriteHeader(http.StatusBadGateway)
							return
						}
					} else {
						assert.Equal(t, "docs/build", req.Command)
					}
				} else {
					checks.Add(1)
					assert.Equal(t, http.MethodGet, r.Method)
					req.RequestID = strings.TrimPrefix(r.URL.Path, "/api/plugins/requests/")
					assert.Equal(t, firstID.Load(), req.RequestID)
				}
				_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete"})
			})
			runReconcileCmd(&m, m.initPluginsCmd())
			pluginKeys(&m, "x", "enter")
			late := applyReconcileMsg(&m, pluginTestKey("y"))()
			if recovery {
				runReconcileCmd(&m, applyReconcileMsg(&m, late))
				require.Contains(t, m.View(), "outcome unknown")
				late = applyReconcileMsg(&m, pluginTestKey("s"))()
			}
			pluginKeys(&m, "esc", "x", "j", "enter")
			second := applyReconcileMsg(&m, pluginTestKey("y"))
			pluginKeys(&m, "esc", "x", "G", "enter", "enter", "draft")
			runReconcileCmd(&m, applyReconcileMsg(&m, late))
			require.Contains(t, m.View(), "draft")
			pluginKeys(&m, "esc", "esc", "esc")
			require.Equal(t, "ci/card:2 · ci-extra/card:1 · docs/card:1", m.list.badges["one"])
			runReconcileCmd(&m, second)
			require.Equal(t, "ci/card:2 · ci-extra/card:1 · docs/card:2", m.list.badges["one"])
			require.EqualValues(t, 4, catalogs.Load())
			require.EqualValues(t, 2, runs.Load())
			if recovery {
				require.EqualValues(t, 1, checks.Load())
			} else {
				require.Zero(t, checks.Load())
			}
		})
	}
}

func TestTUIPluginStreamDisconnectBlocksConfirmationNotReceipt(t *testing.T) {
	disconnect, retry, reconnect := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var streams, runs, checks atomic.Int32
	var changed atomic.Bool
	m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/events":
			first := streams.Add(1) == 1
			if !first {
				close(retry)
				select {
				case <-reconnect:
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			if first {
				select {
				case <-disconnect:
				case <-r.Context().Done():
				}
				return
			}
			<-r.Context().Done()
		case "/api/plugins/catalog":
			rev := "before"
			if changed.Load() {
				rev = "after"
			}
			_ = json.NewEncoder(w).Encode(pluginwire.PluginCatalog{Board: "b", Revision: "gen", TargetRevision: rev, Commands: []pluginwire.CommandDescriptor{{ID: "ci/check", Label: "Check", Scope: "ticket"}}})
		case "/api/plugins/run":
			var req pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			if runs.Add(1) > 1 {
				assert.Equal(t, "after", req.TargetRevision)
			}
			_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete"})
		default:
			checks.Add(1)
			assert.Equal(t, http.MethodGet, r.Method)
			id := strings.TrimPrefix(r.URL.Path, "/api/plugins/requests/")
			_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: id, Status: "complete"})
		}
	}, web.TicketInfo{ID: "one", Status: "todo"})
	events := m.source.Subscribe(t.Context())
	next := func(want string) {
		t.Helper()
		ev := receiveReconcileEvent(t, events)
		require.Equal(t, want, ev.Type)
		runReconcileCmd(&m, applyReconcileMsg(&m, taskUpdatedMsg(ev)))
	}
	next(remote.SSEConnected)
	pluginKeys(&m, "x", "enter", "y", "r", "enter")
	require.Contains(t, m.View(), "Ticket revision: before")
	require.Contains(t, m.View(), "y run")
	close(disconnect)
	next(remote.SSEDisconnected)
	changed.Store(true)
	require.NotContains(t, m.View(), "y run")
	pluginKeys(&m, "y")
	select {
	case <-retry: // The new stream is blocked; normal HTTP still works.
	case <-time.After(5 * time.Second):
		t.Fatal("missing reconnect attempt")
	}
	pluginKeys(&m, "r", "enter", "y", "esc", "x", "enter", "y")
	require.EqualValues(t, 1, runs.Load())
	pluginKeys(&m, "s")
	require.Contains(t, m.View(), "Status: complete")
	require.EqualValues(t, 1, checks.Load())
	close(reconnect)
	next(remote.SSEConnected)
	pluginKeys(&m, "y", "enter", "y")
	require.EqualValues(t, 1, runs.Load())
	pluginKeys(&m, "r", "enter")
	require.Contains(t, m.View(), "Ticket revision: after")
	pluginKeys(&m, "y")
	require.EqualValues(t, 2, runs.Load())
}
