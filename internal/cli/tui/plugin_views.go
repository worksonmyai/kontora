package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type pluginState struct {
	started     bool
	board       string
	catalog     pluginwire.PluginCatalog
	screen      *pluginScreen
	lastID      string
	lastCommand pluginwire.CommandDescriptor
	lastTarget  string

	projection *projectionKey
	inFlight   bool
}

type projectionKey struct {
	view      viewState
	tickets   []string
	detailSeq uint64
}

type pluginStartMsg struct{}

type pluginProjectionMsg struct {
	key     *projectionKey
	catalog pluginwire.PluginCatalog
	badges  map[string]string
	panels  []string
	err     error
}

func (m model) pluginSource() *apiSource {
	s, ok := m.source.(*apiSource)
	if !ok || s.client == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.localConfig != nil && (!s.boardVerified || s.boardChanged) {
		return nil
	}
	return s
}

func (m model) initPluginsCmd() tea.Cmd {
	if m.pluginSource() == nil {
		return nil
	}
	return func() tea.Msg { return pluginStartMsg{} }
}

func (m *model) setPluginPanel(content string) {
	if m.detail.pluginPanel == content {
		return
	}
	m.detail.pluginPanel = content
	if m.view == viewDetail && m.detail.tab == tabTicket {
		m.detail.viewport.SetContent(m.detail.ticketContent())
	}
}

func (m *model) clearProjection() {
	m.plugins.projection = nil
	m.list.badges = nil
	m.list.pluginStatus = ""
	m.setPluginPanel("")
}

func (m *model) pluginEvent(ev taskUpdatedMsg) {
	s := m.plugins.screen
	switch ev.Type {
	case remote.SSEConnected, "config_reloaded", "plugins_updated":
		m.plugins.catalog = pluginwire.PluginCatalog{}
		m.clearProjection()
		if s != nil {
			m.stalePlugin("The connection or plugins changed.")
		}
	case "ticket_updated", "ticket_deleted":
		if ev.Ticket.ID == "" || ev.Ticket.Source != "" {
			return
		}
		if key := m.plugins.projection; key != nil && slices.Contains(key.tickets, ev.Ticket.ID) {
			m.clearProjection()
		}
		for ; s != nil; s = s.prev {
			if s.ticket == ev.Ticket.ID || s.view.ID != "" && !ticketView(s.view.Kind) {
				m.stalePlugin("The ticket data changed.")
				break
			}
		}
	}
}

func (m *model) syncPlugins(msg tea.Msg) tea.Cmd {
	p := &m.plugins
	if !p.started {
		return nil
	}
	if ev, ok := msg.(taskUpdatedMsg); ok {
		m.pluginEvent(ev)
	}
	source := m.pluginSource()
	if source == nil {
		m.clearProjection()
		m.stalePlugin("Cannot verify the daemon board.")
		return nil
	}
	if refreshed, ok := msg.(ticketsRefreshedMsg); ok && refreshed.err == nil && !m.listFlight {
		if m.view == viewList {
			m.clearProjection()
		}
		if s := p.screen; s != nil && s.ticket != "" && !m.hasPluginTicket(s.ticket) {
			m.stalePlugin("The ticket is no longer on the board.")
		}
	}
	if p.screen != nil {
		return nil
	}
	key := m.visibleProjection()
	if key == nil {
		m.clearProjection()
		return nil
	}
	if prev := p.projection; prev != nil && key.view == prev.view && key.detailSeq == prev.detailSeq && slices.Equal(key.tickets, prev.tickets) {
		return nil
	}
	m.clearProjection()
	// Keep at most one automatic request in flight while the user scrolls.
	// Once it finishes, Update asks for the latest visible set.
	if p.inFlight {
		return nil
	}
	p.projection = key
	catalog := p.catalog
	if catalog.Revision != "" && !slices.ContainsFunc(catalog.Views, key.includes) {
		return nil
	}
	p.inFlight = true
	if key.view == viewDetail {
		m.setPluginPanel("Loading plugins…\n\n")
	} else {
		m.list.pluginStatus = "loading plugins…"
	}
	board := p.board
	return func() tea.Msg {
		return fetchProjection(source.client, key, catalog, board)
	}
}

func (m model) hasPluginTicket(id string) bool {
	for _, t := range m.list.tickets {
		if t.Source == "" && t.ID == id {
			return true
		}
	}
	return false
}

func (m model) visibleProjection() *projectionKey {
	key := &projectionKey{view: m.view}
	switch m.view {
	case viewCreate:
		return nil
	case viewDetail:
		if m.detail.ticket.Source != "" || m.detail.tab != tabTicket {
			return nil
		}
		key.tickets = []string{m.detail.ticket.ID}
		key.detailSeq = m.detailViewSeq
	case viewList:
		if !m.list.loaded || m.list.filtering {
			return nil
		}
		for _, col := range m.list.columns {
			for _, t := range col.tickets[col.offset:min(len(col.tickets), col.offset+m.list.visibleCardRows())] {
				if t.Source != "" || t.Kind == string(ticket.KindEpic) && t.EpicExecution == "" {
					continue
				}
				key.tickets = append(key.tickets, t.ID)
			}
		}
	}
	return key
}

func (k *projectionKey) includes(v pluginwire.ViewDescriptor) bool {
	if k.view == viewDetail {
		return v.Kind == "ticket_panel" || v.Kind == "workflow_evidence"
	}
	return v.Kind == "card_badge" && len(k.tickets) > 0
}

func fetchProjection(client *remote.Client, key *projectionKey, catalog pluginwire.PluginCatalog, board string) pluginProjectionMsg {
	msg := pluginProjectionMsg{key: key, catalog: catalog, badges: make(map[string]string)}
	if catalog.Revision == "" {
		msg.catalog, msg.err = discoverPlugins(client, "", board)
		if msg.err != nil {
			return msg
		}
	}
	for _, view := range msg.catalog.Views {
		if !key.includes(view) {
			continue
		}
		for ids := range slices.Chunk(key.tickets, 100) {
			model, err := fetchPluginView(client, msg.catalog, view, ids, ids)
			if err != nil {
				msg.err = fmt.Errorf("%s: %w", view.Label, err)
				continue
			}
			if view.Kind == "card_badge" {
				for _, c := range model.Components {
					for _, row := range componentRows([]pluginwire.Component{c}) {
						msg.badges[c.Ticket] = joinPluginText(msg.badges[c.Ticket], row.text)
					}
				}
				continue
			}
			msg.panels = append(msg.panels, view.Label+" · x plugins")
			for _, row := range componentRows(model.Components) {
				msg.panels = append(msg.panels, row.text)
			}
			if len(model.Components) == 0 {
				msg.panels = append(msg.panels, "No data")
			}
		}
	}
	return msg
}

func (m *model) finishProjection(msg pluginProjectionMsg) {
	p := &m.plugins
	p.inFlight = false
	if p.projection != msg.key {
		return
	}
	if msg.catalog.Board != "" {
		p.board, p.catalog = msg.catalog.Board, msg.catalog
	}
	m.list.pluginStatus = ""
	if msg.err != nil && (msg.catalog.Revision != "" || !remote.IsNotFound(msg.err)) {
		failure := pluginText("Plugins: " + msg.err.Error())
		if msg.key.view == viewDetail {
			msg.panels = append(msg.panels, failure)
		} else {
			m.list.pluginStatus = failure
		}
	}
	m.list.badges = msg.badges
	var panel strings.Builder
	for _, line := range msg.panels {
		panel.WriteString(truncateStr(pluginText(line), m.width) + "\n")
	}
	if panel.Len() > 0 {
		panel.WriteByte('\n')
	}
	m.setPluginPanel(panel.String())
}

func discoverPlugins(client *remote.Client, id, board string) (pluginwire.PluginCatalog, error) {
	catalog, err := client.PluginCatalog(id)
	if err != nil {
		return pluginwire.PluginCatalog{}, err
	}
	if catalog.Board == "" || catalog.Revision == "" || board != "" && catalog.Board != board {
		return pluginwire.PluginCatalog{}, errors.New("cannot verify the plugin catalog for this board; restart the TUI")
	}
	return catalog, nil
}

func ticketView(kind string) bool {
	switch kind {
	case "card_badge", "ticket_panel", "ticket_tab", "workflow_evidence":
		return true
	}
	return false
}

func fetchPluginView(client *remote.Client, catalog pluginwire.PluginCatalog, view pluginwire.ViewDescriptor, ids, snapshot []string) (pluginwire.ViewResponse, error) {
	response, err := client.PluginView(pluginwire.ViewRequest{Board: catalog.Board, Revision: catalog.Revision, Source: "primary", View: view.ID, Tickets: ids})
	if err != nil {
		return pluginwire.ViewResponse{}, err
	}
	allowed := make(map[string]bool, len(snapshot))
	for _, id := range snapshot {
		if ticket.IsSafeID(id) {
			allowed[id] = true
		}
	}
	var detail string
	if len(ids) == 1 && view.Kind != "card_badge" {
		detail = ids[0]
	}
	validated, err := pluginwire.RevalidateView(response, view, catalog.Commands, detail, allowed)
	if err != nil {
		return pluginwire.ViewResponse{}, errors.New("unsafe or invalid plugin view")
	}
	return validated, nil
}

func pluginText(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsGraphic(r) {
			return ' '
		}
		return r
	}, s)
}

func joinPluginText(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
}

func componentRows(components []pluginwire.Component) []pluginRow {
	var rows []pluginRow
	for _, c := range components {
		value := c.Value
		if c.Type == "progress" {
			value += "%"
		}
		text := joinPluginText(c.Label, c.Text, value, c.URL)
		if c.Tone != "" && c.Tone != "neutral" {
			text = "[" + c.Tone + "] " + text
		}
		if c.Command != "" {
			text = "[" + joinPluginText(text, c.Command, c.Ticket) + "]"
			rows = append(rows, pluginRow{text: text, command: c.Command, ticket: c.Ticket})
		} else if text != "" {
			rows = append(rows, pluginRow{text: text})
		}
		switch c.Type {
		case "table":
			rows = append(rows, pluginRow{text: strings.Join(c.Columns, " | ")})
			for _, cells := range c.Rows {
				rows = append(rows, pluginRow{text: strings.Join(cells, " | ")})
			}
		case "ticket_list":
			for _, id := range c.Tickets {
				rows = append(rows, pluginRow{text: id + " · open or choose action", ticket: id})
			}
			if len(c.Tickets) == 0 {
				rows = append(rows, pluginRow{text: "No tickets"})
			}
		}
		rows = append(rows, componentRows(c.Children)...)
	}
	return rows
}
