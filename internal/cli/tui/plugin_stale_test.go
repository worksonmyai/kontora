package tui

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestTUIPluginCommandsRequireConnectedPrimary(t *testing.T) {
	for _, detail := range []bool{false, true} {
		m := newModel(&fileSource{})
		info := web.TicketInfo{ID: "one", Status: "todo", Kontora: true}
		m.list.setTickets([]web.TicketInfo{info}, 0)
		if detail {
			m, _ = m.openDetail(info)
		}
		require.Nil(t, m.initPluginsCmd())
		require.NotContains(t, m.View(), "x plugins")
		require.Nil(t, applyReconcileMsg(&m, pluginTestKey("x")))
		require.Nil(t, m.plugins.screen)
		require.Contains(t, m.View(), "file mode")
	}
	m := pluginModel(t, func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s", r.URL)
	}, web.TicketInfo{ID: "one", Status: "todo", Source: "another"})
	require.Nil(t, applyReconcileMsg(&m, pluginTestKey("x")))
	require.Contains(t, m.View(), "primary ticket")
}

func TestTUIPluginRechecksLocalBoardBeforeDispatch(t *testing.T) {
	board, other := t.TempDir(), t.TempDir()
	var switched atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/config":
			dir := board
			if switched.Load() {
				dir = other
			}
			_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: dir})
		case "/api/plugins/catalog":
			_, _ = w.Write([]byte(`{"board":"b","revision":"gen","commands":[{"id":"ci/refresh","scope":"board","label":"Refresh"}]}`))
		default:
			t.Errorf("unexpected request after board switch: %s", r.URL)
		}
	}))
	defer srv.Close()
	cfg := loadTUIConfig(t, board)
	cfg.Web.Host, cfg.Web.Port = "127.0.0.1", srv.Listener.Addr().(*net.TCPAddr).Port
	m := newModel(newSource(cfg))
	m.pluginEvent(taskUpdatedMsg{Type: remote.SSEConnected})
	pluginKeys(&m, "x", "enter")
	require.Contains(t, m.View(), "y run")
	dispatch := applyReconcileMsg(&m, pluginTestKey("y"))
	switched.Store(true)
	runReconcileCmd(&m, dispatch)
	require.Contains(t, m.View(), "cannot verify the board")
	pluginKeys(&m, "esc", "x")
	require.Contains(t, m.View(), "cannot verify the daemon board")
}

func TestTUIPluginDiscardsStaleConfirmations(t *testing.T) {
	info := web.TicketInfo{ID: "one", Status: "todo"}
	for _, kind := range []string{"ticket_updated", "ticket_deleted", "config_reloaded", "plugins_updated", remote.SSEConnected, "removed from snapshot"} {
		t.Run(kind, func(t *testing.T) {
			m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/plugins/catalog" {
					t.Errorf("unexpected %s", r.URL)
				}
				_, _ = w.Write([]byte(`{"board":"b","revision":"gen","target_revision":"rev","commands":[{"id":"ci/refresh","scope":"ticket","label":"Refresh"}]}`))
			}, info)
			pluginKeys(&m, "x", "enter")
			require.Contains(t, m.View(), "y run")
			if kind == "removed from snapshot" {
				applyReconcileMsg(&m, ticketsRefreshedMsg{})
			} else {
				applyReconcileMsg(&m, taskUpdatedMsg{Type: kind, Ticket: info})
			}
			require.Contains(t, m.View(), "Stale plugin data")
			require.NotContains(t, m.View(), "y run")
			require.Nil(t, applyReconcileMsg(&m, pluginTestKey("y")))
		})
	}
}

func TestTUIPluginRejectsMissingRevisionAndBoardSwitch(t *testing.T) {
	var n atomic.Int32
	m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/plugins/catalog" {
			t.Errorf("unexpected %s", r.URL)
		}
		board := "one"
		if n.Add(1) > 1 {
			board = "two"
		}
		_ = json.NewEncoder(w).Encode(pluginwire.PluginCatalog{Board: board, Revision: "gen", Commands: []pluginwire.CommandDescriptor{{ID: "ci/refresh", Scope: "ticket", Label: "Refresh"}}})
	}, web.TicketInfo{ID: "one", Status: "todo"})
	pluginKeys(&m, "x", "enter", "y")
	require.Contains(t, m.View(), "current revision")
	pluginKeys(&m, "r", "enter", "y")
	require.Contains(t, m.View(), "cannot verify")
	require.EqualValues(t, 2, n.Load())
}

func TestTUIPluginDiscardLateViews(t *testing.T) {
	var removed atomic.Bool
	m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/catalog":
			if removed.Load() {
				_, _ = w.Write([]byte(`{"board":"b","revision":"gen2"}`))
			} else {
				_, _ = w.Write([]byte(`{"board":"b","revision":"gen1","views":[{"id":"ci/queue","label":"Checks","kind":"queue"},{"id":"ci/card","label":"Badge","kind":"card_badge"}]}`))
			}
		case "/api/plugins/view":
			_, _ = w.Write([]byte(`{"components":[{"type":"badge","text":"obsolete","ticket":"one"}]}`))
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}, web.TicketInfo{ID: "one", Status: "todo", Kontora: true})
	pending := applyReconcileMsg(&m, pluginStartMsg{})
	require.NotNil(t, pending)
	oldBadge := pending()
	pluginKeys(&m, "x")
	oldQueue := applyReconcileMsg(&m, pluginTestKey("enter"))()
	pluginKeys(&m, "esc", "enter")
	require.Contains(t, m.View(), "obsolete")
	pluginKeys(&m, "esc")
	applyReconcileMsg(&m, oldQueue)
	require.NotContains(t, m.View(), "obsolete")
	oldQueue = applyReconcileMsg(&m, pluginTestKey("enter"))()
	removed.Store(true)
	applyReconcileMsg(&m, taskUpdatedMsg{Type: "plugins_updated"})
	applyReconcileMsg(&m, oldQueue)
	applyReconcileMsg(&m, oldBadge)
	require.Contains(t, m.View(), "Stale plugin data")
	pluginKeys(&m, "r")
	require.Contains(t, m.View(), "No plugin commands or views")
	pluginKeys(&m, "esc")
	require.NotContains(t, m.View(), "obsolete")
}

func TestTUIPluginRejectsUnsafeViews(t *testing.T) {
	for _, tc := range []struct{ name, component string }{
		{"escape", `{"type":"text","text":"\u001b[5mattack"}`},
		{"markup", `{"type":"text","text":"<script>attack</script>"}`},
		{"unsafe URL", `{"type":"link","url":"javascript:attack"}`},
		{"undeclared command", `{"type":"button","command":"ci/attack"}`},
		{"foreign ticket", `{"type":"ticket_list","tickets":["attack"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/plugins/catalog":
					_, _ = w.Write([]byte(`{"board":"b","revision":"gen","views":[{"id":"ci/job","label":"Job","kind":"ticket_tab"}]}`))
				case "/api/plugins/view":
					_, _ = w.Write([]byte(`{"components":[` + tc.component + `]}`))
				default:
					t.Errorf("unexpected %s", r.URL)
				}
			}, web.TicketInfo{ID: "one", Status: "todo"})
			pluginKeys(&m, "x", "enter", "enter", "y")
			require.Contains(t, m.View(), "Failed:")
			require.NotContains(t, m.View(), "attack")
			require.NotContains(t, m.View(), "\x1b[5m")
		})
	}
}
