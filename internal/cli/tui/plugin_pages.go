package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// Only the primary connection can open these views. The qualified view ID
// includes the instance; ticket tabs also have independent selections.
type pluginViewKey struct{ board, view, ticket string }

type pluginNavigation struct {
	query    pluginwire.PageQuery
	previous []string
	tabs     map[string]int
}

type pluginFilter struct {
	field string
	input textinput.Model
}

func (s *pluginScreen) viewKey() pluginViewKey {
	return pluginViewKey{s.catalog.Board, s.view.ID, s.ticket}
}

func (p *pluginState) rememberView(s *pluginScreen) {
	if p.navigation == nil {
		p.navigation = make(map[pluginViewKey]pluginNavigation)
	}
	p.navigation[s.viewKey()] = s.nav
}

// A reloaded catalog may no longer support the filters from a previous visit.
func (nav *pluginNavigation) reconcile(decl *pluginwire.ViewQuery) {
	before := nav.query
	for _, field := range []string{"text", "project", "status"} {
		if !slices.Contains(decl.Filters, field) {
			*queryField(&nav.query, field) = ""
		}
	}
	if !slices.Contains(decl.Sort, nav.query.Sort) {
		nav.query.Sort = ""
	}
	if nav.query != before {
		nav.previous, nav.query.Cursor = nil, ""
	}
}

func (m *model) reloadPluginMenu(s *pluginScreen) tea.Cmd {
	id, toolbar := s.reopen, s.toolbar
	if s.view.Query != nil {
		id, toolbar = s.view.ID, s.prev.toolbar
	}
	if id != "" {
		key := pluginViewKey{board: m.plugins.board, view: id}
		if nav, ok := m.plugins.navigation[key]; ok {
			nav.previous, nav.query.Cursor = nil, ""
			m.plugins.navigation[key] = nav
		}
	}
	return m.openPluginMenu(toolbar, id)
}

func (m *model) finishPluginMenu(s *pluginScreen) tea.Cmd {
	if s.toolbar {
		s.title = "Plugin pages"
		for _, v := range s.catalog.Views {
			if v.Toolbar && v.Kind == "page" {
				s.rows = append(s.rows, pluginRow{text: joinPluginText(v.Label, v.ID), view: v.ID})
			}
		}
		if len(s.rows) == 0 {
			s.rows = []pluginRow{{text: "No toolbar pages available"}}
		} else if len(s.rows) == 1 && s.reopen == "" {
			s.reopen = s.rows[0].view
		}
	} else {
		s.menuRows()
	}
	if source := m.pluginSource(); s.reopen != "" && source != nil && m.plugins.streamLive {
		id := s.reopen
		s.reopen = ""
		for _, row := range s.rows {
			if row.view == id {
				return m.pickPlugin(source.client, row)
			}
		}
		s.notice = "The page is no longer available."
	}
	return nil
}

func (s *pluginScreen) renderComponents() {
	s.rows = nil
	if s.page != nil {
		q := s.page.Query
		status := fmt.Sprintf("Page %d · %d tickets", len(s.nav.previous)+1, s.page.Total)
		if s.page.Total == 0 {
			status = "No matching tickets"
		}
		for _, field := range []struct{ name, value string }{{"text", q.Text}, {"project", q.Project}, {"status", q.Status}, {"sort", q.Sort}} {
			if field.value != "" {
				status += " · " + field.name + ": " + field.value
			}
		}
		s.rows = append(s.rows, pluginRow{text: status})
	}
	s.rows = append(s.rows, pluginRows(s.components, s.nav.tabs, "")...)
	if len(s.rows) == 0 || len(s.components) == 0 && s.page != nil && s.page.Total > 0 {
		s.rows = append(s.rows, pluginRow{text: "No data"})
	}
	s.viewActions()
}

func (s *pluginScreen) pageHints() []string {
	var hints []string
	if len(s.nav.previous) > 0 {
		hints = append(hints, "P previous")
	}
	if s.page.Next != "" {
		hints = append(hints, "N next")
	}
	for _, field := range s.view.Query.Filters {
		hints = append(hints, filterKey(field)+" "+field)
	}
	if len(s.view.Query.Sort) > 0 {
		hints = append(hints, "O sort")
	}
	return hints
}

func filterKey(field string) string {
	switch field {
	case "text":
		return "F"
	case "project":
		return "J"
	default:
		return "S"
	}
}

func queryField(q *pluginwire.PageQuery, field string) *string {
	switch field {
	case "text":
		return &q.Text
	case "project":
		return &q.Project
	default:
		return &q.Status
	}
}

func (m *model) pageKey(client *remote.Client, key tea.KeyMsg) (tea.Cmd, bool) {
	s := m.plugins.screen
	nav := s.nav
	decl := s.view.Query
	switch {
	case s.filter != nil:
		f := s.filter
		switch {
		case isKey(key, "esc"):
			s.filter = nil
			return nil, true
		case isKey(key, "enter"):
			*queryField(&nav.query, f.field) = strings.TrimSpace(f.input.Value())
			nav.query.Cursor, nav.previous = "", nil
		default:
			if key.Type == tea.KeyRunes {
				key.Runes = []rune(pluginText(string(key.Runes)))
			}
			f.input, _ = f.input.Update(key)
			return nil, true
		}
	case isKey(key, "N") && s.page.Next != "":
		nav.previous = append(slices.Clip(nav.previous), nav.query.Cursor)
		nav.query.Cursor = s.page.Next
	case isKey(key, "P") && len(nav.previous) > 0:
		last := len(nav.previous) - 1
		nav.query.Cursor, nav.previous = nav.previous[last], nav.previous[:last]
	case isKey(key, "O") && len(decl.Sort) > 0:
		nav.query.Sort = decl.Sort[(slices.Index(decl.Sort, nav.query.Sort)+1)%len(decl.Sort)]
		nav.query.Cursor, nav.previous = "", nil
	default:
		for _, field := range decl.Filters {
			if !isKey(key, filterKey(field)) {
				continue
			}
			input := textinput.New()
			input.Cursor.SetMode(cursor.CursorStatic)
			input.KeyMap.Paste.SetEnabled(false)
			input.Prompt, input.Width = field+": ", max(1, m.width-len(field)-4)
			input.SetValue(pluginText(*queryField(&nav.query, field)))
			input.Focus()
			s.filter = &pluginFilter{field: field, input: input}
			return nil, true
		}
		return nil, false
	}
	return m.readPluginPage(client, s, nav), true
}

// Never reuse a screen for a new read: an abandoned response must not change
// either the displayed controls or the saved continuation for a later visit.
func (m *model) readPluginPage(client *remote.Client, current *pluginScreen, nav pluginNavigation) tea.Cmd {
	s := &pluginScreen{prev: current.prev, title: current.title, view: current.view, catalog: current.catalog, ticket: current.ticket, tickets: current.tickets, nav: nav, loading: true}
	m.plugins.screen = s
	return m.loadPluginView(client, s, s.view, s.tickets)
}
