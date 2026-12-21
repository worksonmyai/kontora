package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func pluginModel(t *testing.T, handler http.HandlerFunc, tickets ...web.TicketInfo) model {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer test", r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/api/tickets":
			_ = json.NewEncoder(w).Encode(map[string]any{"tickets": tickets})
		case "/api/config":
			_ = json.NewEncoder(w).Encode(web.ConfigInfo{CustomStatuses: []string{"ready"}})
		case "/api/tickets/one":
			_ = json.NewEncoder(w).Encode(tickets[0])
		case "/api/tickets/one/logs":
			_, _ = w.Write([]byte(`{"content":"agent logs"}`))
		default:
			handler(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	m := newModel(&apiSource{client: remote.New(srv.URL, "test")})
	m.pluginEvent(taskUpdatedMsg{Type: remote.SSEConnected})
	applyReconcileMsg(&m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m.list.setTickets(tickets, 0)
	return m
}

func pluginKeys(m *model, keys ...string) {
	for _, key := range keys {
		cmd := applyReconcileMsg(m, pluginTestKey(key))
		runReconcileCmd(m, cmd)
	}
}

func pluginTestKey(key string) tea.KeyMsg {
	switch key {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEscape}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "backspace":
		return tea.KeyMsg{Type: tea.KeyBackspace}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
}

func TestTUIPluginTicketCommand(t *testing.T) {
	info := web.TicketInfo{ID: "one", Title: "First", Status: "todo", Kontora: true}
	command := pluginwire.CommandDescriptor{ID: "checks/refresh", Label: "Refresh checks", Scope: "ticket", Confirmation: "Contact the provider?", Effects: []string{"Update saved results"}, Fields: []pluginwire.Field{
		{Name: "limit", Type: "int", Min: new(2), Required: true, Doc: "Number of checks"},
		{Name: "filter", Type: "string", Enum: []string{"all", "failed"}, Default: "all"},
		{Name: "force", Type: "bool"},
		{Name: "names", Type: "string_list"},
		{Name: "options", Type: "object", Fields: []pluginwire.Field{{Name: "ref", Type: "string", Required: true}}},
		{Name: "api", Type: "credential"},
	}, Result: []pluginwire.Field{{Name: "secret", Type: "string", Sensitive: true}}}
	var runs atomic.Int32
	reqs := make(chan pluginwire.CommandRequest, 2)
	m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/catalog":
			assert.Equal(t, "GET", r.Method)
			assert.Equal(t, "one", r.URL.Query().Get("ticket"))
			_ = json.NewEncoder(w).Encode(pluginwire.PluginCatalog{Board: "b", Revision: "gen1", TargetRevision: "hash1", Commands: []pluginwire.CommandDescriptor{command}})
		case "/api/plugins/run":
			runs.Add(1)
			assert.Equal(t, "POST", r.Method)
			var req pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			reqs <- req
			_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete", Result: json.RawMessage(`{"summary":"green","secret":"leaked"}`)})
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}, info)
	cfg, err := m.source.FetchConfig()
	require.NoError(t, err)
	require.Equal(t, []string{"ready"}, cfg.CustomStatuses)
	require.False(t, m.source.AttachmentAvailable())
	require.Contains(t, m.View(), "x plugins")
	pluginKeys(&m, "enter")
	require.Equal(t, viewDetail, m.view)
	require.Contains(t, m.View(), "x plugins")
	load := applyReconcileMsg(&m, pluginTestKey("x"))
	require.Contains(t, m.View(), "Loading")
	runReconcileCmd(&m, load)
	require.Contains(t, m.View(), "Refresh checks")
	pluginKeys(&m, "enter", "enter")
	require.Contains(t, m.View(), "Number of checks")
	require.Contains(t, m.View(), "JSON [string]")
	require.Contains(t, m.View(), "JSON {ref: string}")
	require.Contains(t, m.View(), "limit is required")
	require.Contains(t, m.View(), `default: "all"`)
	pluginKeys(&m, "1", "enter")
	require.Contains(t, m.View(), "at least 2")
	pluginKeys(&m, "backspace", "3", "tab", "tab", "false", "tab", `["lint","test"]`, "tab", `{"ref":"HEAD"}`, "tab", "PRIVATE_KEY")
	require.NotContains(t, m.View(), "PRIVATE_KEY")
	pluginKeys(&m, "enter")
	for _, text := range []string{"checks/refresh", "one", "Contact the provider?", "Update saved results", "limit: 3", "api: [hidden]", "y run"} {
		require.Contains(t, m.View(), text)
	}
	require.NotContains(t, m.View(), "PRIVATE_KEY")
	pluginKeys(&m, "esc", "enter", "enter")
	require.Zero(t, runs.Load())
	dispatch := applyReconcileMsg(&m, pluginTestKey("y"))
	require.Contains(t, m.View(), "Running checks/refresh")
	require.Contains(t, m.View(), "Request: ")
	require.Nil(t, applyReconcileMsg(&m, pluginTestKey("y")))
	applyReconcileMsg(&m, taskUpdatedMsg{Type: "plugins_updated"})
	runReconcileCmd(&m, dispatch)
	require.EqualValues(t, 1, runs.Load())
	req := <-reqs
	require.NotEmpty(t, req.RequestID)
	require.JSONEq(t, `{"limit":3,"force":false,"names":["lint","test"],"options":{"ref":"HEAD"},"api":"PRIVATE_KEY"}`, string(req.Args))
	require.Equal(t, pluginwire.CommandRequest{Command: command.ID, Board: "b", Revision: "gen1", TargetRevision: "hash1", Source: "primary", Ticket: "one", Confirmed: true, RequestID: req.RequestID, Args: req.Args}, req)
	require.Contains(t, m.View(), "Status: complete")
	require.Contains(t, m.View(), "green")
	require.NotContains(t, m.View(), "leaked")
	require.Contains(t, m.View(), req.RequestID)
}

func TestTUIPluginInspectOutcomeWithoutReplay(t *testing.T) {
	for _, tc := range []struct {
		status string
		code   int
		want   string
		scope  string
	}{
		{"denied", 403, "access denied", "ticket"},
		{"conflict", 409, "ticket changed", "board"},
		{"failed", 200, "Status: failed", "board"},
		{"uncertain", 200, "Status: uncertain", "ticket"},
		{"lost", 502, "outcome unknown", "ticket"},
		{"bad result", 200, "Cannot display", "board"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			var runs, checks atomic.Int32
			reqs := make(chan pluginwire.CommandRequest, 2)
			m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/plugins/catalog":
					_ = json.NewEncoder(w).Encode(pluginwire.PluginCatalog{Board: "b", Revision: "gen", TargetRevision: "rev", Commands: []pluginwire.CommandDescriptor{
						{ID: "ci/load", Scope: tc.scope, Label: "Load CI"},
					}})
				case "/api/plugins/run":
					runs.Add(1)
					var req pluginwire.CommandRequest
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					reqs <- req
					w.WriteHeader(tc.code)
					switch tc.status {
					case "denied", "conflict", "lost":
						_, _ = w.Write([]byte(`{"error":"access denied or ticket changed\u001b[5m"}`))
					case "bad result":
						_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete", Result: json.RawMessage(`{"text":"\u001b[5munsafe"}`)})
					default:
						_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: tc.status, Error: &pluginwire.ResourceError{Code: "denied", Message: "not recorded"}})
					}
				default:
					assert.Equal(t, "GET", r.Method)
					assert.True(t, strings.HasPrefix(r.URL.Path, "/api/plugins/requests/"))
					checks.Add(1)
					_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: strings.TrimPrefix(r.URL.Path, "/api/plugins/requests/"), Status: "complete", Result: json.RawMessage(`{"summary":"recovered"}`)})
				}
			}, web.TicketInfo{ID: "one", Status: "todo"})
			pluginKeys(&m, "x", "enter", "n")
			require.Zero(t, runs.Load())
			pluginKeys(&m, "enter", "y", "y", "enter")
			require.EqualValues(t, 1, runs.Load())
			req := <-reqs
			if tc.scope == "ticket" {
				require.Equal(t, "one", req.Ticket)
				require.Equal(t, "rev", req.TargetRevision)
			} else {
				require.Empty(t, req.Ticket)
				require.Empty(t, req.TargetRevision)
			}
			require.Contains(t, m.View(), tc.want)
			require.NotContains(t, m.View(), "reload and confirm")
			require.NotContains(t, m.View(), "\x1b[5m")
			require.NotContains(t, m.View(), "unsafe")
			require.Contains(t, m.View(), req.RequestID)
			require.Zero(t, checks.Load())
			pluginKeys(&m, "s")
			require.EqualValues(t, 1, checks.Load())
			require.Contains(t, m.View(), "recovered")
			require.Contains(t, m.View(), req.RequestID)
			require.EqualValues(t, 1, runs.Load())
		})
	}
}

func TestTUIPluginQueueUsesItsOwnSelectionAndAllowedCommands(t *testing.T) {
	var runs atomic.Int32
	m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/catalog":
			assert.Equal(t, "one", r.URL.Query().Get("ticket"))
			_ = json.NewEncoder(w).Encode(pluginwire.PluginCatalog{Board: "b", Revision: "gen", TargetRevision: "catalog-one", Commands: []pluginwire.CommandDescriptor{
				{ID: "ci/refresh", Label: "Refresh", Scope: "ticket"}, {ID: "ci/delete", Label: "Delete results", Scope: "ticket"},
			}, Views: []pluginwire.ViewDescriptor{{ID: "ci/failures", Label: "Failed checks", Kind: "queue", Commands: []string{"ci/refresh"}}}})
		case "/api/plugins/view":
			var req pluginwire.ViewRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, pluginwire.ViewRequest{Board: "b", Revision: "gen", View: "ci/failures", Source: "primary"}, req)
			_ = json.NewEncoder(w).Encode(pluginwire.ViewResponse{TargetRevisions: map[string]string{"one": "hash-one", "two": "hash-two"}, Components: []pluginwire.Component{
				{Type: "ticket_list", Tickets: []string{"two", "one"}},
				{Type: "table", Columns: []string{"Job", "Status"}, Rows: [][]string{{"test", "failed"}}},
				{Type: "text", Text: "Recent failures", Children: []pluginwire.Component{{Type: "link", Label: "Details", URL: "https://example.com/log"}}},
				{Type: "progress", Label: "Ready", Value: "70"},
				{Type: "stat", Label: "Total", Value: "2"},
				{Type: "key_value", Label: "Branch", Value: "main"},
			}})
		case "/api/plugins/run":
			var req pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, "ci/refresh", req.Command)
			assert.Equal(t, "two", req.Ticket)
			assert.Equal(t, "hash-two", req.TargetRevision)
			runs.Add(1)
			_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete"})
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}, web.TicketInfo{ID: "one", Title: "A", Status: "todo"}, web.TicketInfo{ID: "two", Title: "B", Status: "todo"})
	pluginKeys(&m, "x", "G", "enter")
	for _, text := range []string{"Failed checks", "> two", "one", "Job | Status", "test | failed", "https://example.com/log", "70%", "Total · 2", "Branch · main"} {
		require.Contains(t, m.View(), text)
	}
	pluginKeys(&m, "j", "enter")
	require.Contains(t, m.View(), "Open one")
	pluginKeys(&m, "esc", "k", "enter")
	require.Contains(t, m.View(), "Open two")
	require.Contains(t, m.View(), "ci/refresh")
	require.NotContains(t, m.View(), "ci/delete")
	require.Zero(t, runs.Load())
	pluginKeys(&m, "j", "enter", "y")
	require.EqualValues(t, 1, runs.Load())
	require.Contains(t, m.View(), "Status: complete")
	require.Equal(t, "one", m.list.selected().ID)
}

func TestTUIPluginViewsFollowVisibleTickets(t *testing.T) {
	var calls atomic.Int32
	var refreshed atomic.Bool
	m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/catalog":
			_, _ = w.Write([]byte(`{"board":"b","revision":"gen","target_revision":"hash","commands":[{"id":"ci/refresh","label":"Refresh","scope":"ticket"}],"views":[{"id":"ci/badge","label":"Checks","kind":"card_badge"},{"id":"ci/panel","label":"Build","kind":"ticket_panel","commands":["ci/refresh"]}]}`))
		case "/api/plugins/view":
			calls.Add(1)
			var req pluginwire.ViewRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, "primary", req.Source)
			assert.Equal(t, "gen", req.Revision)
			assert.Equal(t, "b", req.Board)
			state := "failed 91a"
			if refreshed.Load() {
				state = "passed 91a"
			}
			var components []pluginwire.Component
			if req.View == "ci/badge" {
				assert.Equal(t, []string{"one", "two"}, req.Tickets)
				components = []pluginwire.Component{{Type: "badge", Ticket: "one", Text: state}, {Type: "badge", Ticket: "two", Text: "waiting"}}
			} else {
				assert.Equal(t, "ci/panel", req.View)
				assert.Equal(t, []string{"one"}, req.Tickets)
				components = []pluginwire.Component{{Type: "text", Text: state}, {Type: "button", Label: "Recheck", Command: "ci/refresh"}, {Type: "form", Command: "ci/refresh"}}
			}
			_ = json.NewEncoder(w).Encode(pluginwire.ViewResponse{Components: components, TargetRevisions: map[string]string{"one": "panel-revision"}})
		case "/api/plugins/run":
			var req pluginwire.CommandRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, "one", req.Ticket)
			assert.Equal(t, "panel-revision", req.TargetRevision)
			refreshed.Store(true)
			_ = json.NewEncoder(w).Encode(pluginwire.CommandResponse{RequestID: req.RequestID, Status: "complete", Result: json.RawMessage(`{"status":"passed 91a"}`)})
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}, web.TicketInfo{ID: "one", Status: "todo", Title: "A", Kontora: true}, web.TicketInfo{ID: "two", Status: "todo", Title: "B", Kontora: true}, web.TicketInfo{ID: "secondary", Title: "Z", Status: "todo", Source: "other"}, web.TicketInfo{ID: "done", Status: "done"})
	runReconcileCmd(&m, m.initPluginsCmd())
	require.Contains(t, m.View(), "failed 91a")
	require.Contains(t, m.View(), "waiting")
	pluginKeys(&m, "j", "k")
	require.EqualValues(t, 1, calls.Load())
	pluginKeys(&m, "enter")
	require.EqualValues(t, 2, calls.Load())
	require.Contains(t, m.View(), "failed 91a")
	require.Contains(t, m.View(), "Recheck")
	pluginKeys(&m, "x", "G", "enter", "j", "enter")
	require.Contains(t, m.View(), "Run ci/refresh")
	require.False(t, refreshed.Load())
	pluginKeys(&m, "y")
	require.Contains(t, m.View(), "passed 91a")
	pluginKeys(&m, "esc")
	require.Contains(t, m.View(), "passed 91a")
	require.NotContains(t, m.View(), "failed 91a")
	pluginKeys(&m, "esc")
	require.Contains(t, m.View(), "passed 91a")
}

func TestTUIPluginBadgesSkipPassiveEpics(t *testing.T) {
	m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/plugins/catalog":
			_, _ = w.Write([]byte(`{"board":"b","revision":"gen","views":[{"id":"ci/badge","label":"Checks","kind":"card_badge"}]}`))
		case "/api/plugins/view":
			var req pluginwire.ViewRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.ElementsMatch(t, []string{"task", "supervisor"}, req.Tickets)
			_, _ = w.Write([]byte(`{"components":[{"type":"badge","ticket":"task","text":"passing"}]}`))
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}, web.TicketInfo{ID: "task", Status: "todo"},
		web.TicketInfo{ID: "group", Status: "todo", Kind: "epic"},
		web.TicketInfo{ID: "supervisor", Status: "todo", Kind: "epic", EpicExecution: "agent"})
	runReconcileCmd(&m, m.initPluginsCmd())
	require.Contains(t, m.View(), "passing")
}

func TestTUIPluginBatchSizeAndScroll(t *testing.T) {
	var tickets []web.TicketInfo
	for i := range 106 {
		tickets = append(tickets, web.TicketInfo{ID: fmt.Sprintf("ticket-%03d", i), Title: fmt.Sprintf("Title %03d", i), Status: "todo"})
	}
	var calls atomic.Int32
	m := pluginModel(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/plugins/catalog" {
			_, _ = w.Write([]byte(`{"board":"b","revision":"gen","views":[{"id":"ci/badge","label":"Checks","kind":"card_badge"}]}`))
			return
		}
		var req pluginwire.ViewRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		switch calls.Add(1) {
		case 1:
			assert.Len(t, req.Tickets, 100)
		case 2:
			assert.Equal(t, []string{"ticket-100", "ticket-101"}, req.Tickets)
		case 3:
			assert.Equal(t, []string{"ticket-000", "ticket-001"}, req.Tickets)
		case 4:
			assert.Equal(t, []string{"ticket-104", "ticket-105"}, req.Tickets)
		default:
			t.Error("unexpected projection")
		}
		_, _ = w.Write([]byte(`{"components":[]}`))
	}, tickets...)
	applyReconcileMsg(&m, tea.WindowSizeMsg{Width: 120, Height: 6 + 102*cardHeight})
	runReconcileCmd(&m, m.initPluginsCmd())
	require.EqualValues(t, 2, calls.Load())
	pending := applyReconcileMsg(&m, tea.WindowSizeMsg{Width: 120, Height: 6 + 2*cardHeight})
	require.NotNil(t, pending)
	pluginKeys(&m, "G")
	runReconcileCmd(&m, pending)
	require.EqualValues(t, 4, calls.Load())
}
