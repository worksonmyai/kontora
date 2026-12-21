package tui

import (
	"encoding/json"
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

const primaryOwner = "primary"

var pluginFeatures = []string{"view_queries", "rich_views", "jobs"}

type pluginState struct {
	started     bool
	streamLive  bool
	board       string
	catalog     pluginwire.PluginCatalog
	screen      *pluginScreen
	lastID      string
	lastCommand pluginwire.CommandDescriptor
	lastTarget  string
	navigation  map[pluginViewKey]pluginNavigation

	projection *projectionKey
	parts      map[string]projectionPart // by qualified view ID, composed in catalog order
	dirty      map[string]bool           // instances invalidated since the last fetch started
	inFlight   bool
}

type projectionKey struct {
	view      viewState
	tickets   []string
	detailSeq uint64
	instances map[string]bool // immutable fetch scope; nil for all visible views
}

type pluginStartMsg struct{}

type pluginProjectionMsg struct {
	key     *projectionKey
	catalog pluginwire.PluginCatalog
	parts   map[string]projectionPart
	err     error
}

type projectionPart struct {
	badges map[string]string
	panels []string
	err    error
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
	m.plugins.parts = nil
	m.plugins.dirty = nil
	m.list.badges = nil
	m.list.pluginStatus = ""
	m.setPluginPanel("")
}

func pluginInstance(id string) string {
	instance, _, ok := strings.Cut(id, "/")
	if !ok {
		return ""
	}
	return instance
}

// refreshPlugins accepts the owner from the connection, never from the frame.
// A state write does not change the catalog or any ticket revision.
func (m *model) refreshPlugins(owner string, change pluginwire.PluginChange) {
	if owner != primaryOwner {
		return
	}
	p := &m.plugins
	name := change.Plugin
	// Match the configured instance key rules in config/catalog.go, not the
	// more restrictive grammar for a plugin's local command and view IDs.
	if change.Kind != "state" || name == "" || name == "." || name == ".." || strings.TrimSpace(name) != name || strings.ContainsAny(name, "/\\\x00") {
		p.catalog = pluginwire.PluginCatalog{}
		m.clearProjection()
		m.stalePlugin("The connection or plugins changed.")
		return
	}
	m.invalidatePluginProjection(name)
	for s := p.screen; s != nil; s = s.prev {
		if pluginInstance(s.view.ID) != name && (s.form == nil || pluginInstance(s.form.command.ID) != name) {
			continue
		}
		if s == p.screen && s.view.ID != "" {
			// Reload a visible view, but never rebind a selection or draft.
			s.reload = true
		} else {
			m.stalePlugin("The plugin state changed.")
		}
		return
	}
}

func (m *model) invalidatePluginProjection(name string) {
	p := &m.plugins
	if p.projection == nil || p.dirty[name] {
		return
	}
	before := len(p.parts)
	for id := range p.parts {
		if pluginInstance(id) == name {
			delete(p.parts, id)
		}
	}
	if len(p.parts) != before {
		m.renderProjection(nil)
	} else if !p.inFlight {
		return // No matching view on this screen.
	}
	if p.dirty == nil {
		p.dirty = make(map[string]bool)
	}
	p.dirty[name] = true
}

func (m *model) pluginEvent(ev taskUpdatedMsg) {
	s := m.plugins.screen
	switch ev.Type {
	case remote.SSEConnected, remote.SSEDisconnected:
		// Cursors belong to the previous daemon snapshot, even for closed pages.
		for key, nav := range m.plugins.navigation {
			nav.previous, nav.query.Cursor = nil, ""
			m.plugins.navigation[key] = nav
		}
		m.plugins.streamLive = ev.Type == remote.SSEConnected
		m.refreshPlugins(primaryOwner, pluginwire.PluginChange{})
	case "config_reloaded":
		m.refreshPlugins(primaryOwner, pluginwire.PluginChange{})
	case "plugins_updated":
		m.refreshPlugins(primaryOwner, ev.PluginChange)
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
	if ev, ok := msg.(taskUpdatedMsg); ok {
		m.pluginEvent(ev)
	}
	if !p.started || !p.streamLive {
		return nil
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
	if s := p.screen; s != nil {
		if s.reload && !s.loading {
			if s.view.Query != nil {
				return m.readPluginPage(source.client, s, s.nav)
			}
			p.screen = s.prev
			return m.openPluginView(source.client, s.view)
		}
		// The underlying board isn't visible. Accumulate all changes until
		// the operator returns, including both SSE and command receipts.
		return nil
	}
	key := m.visibleProjection()
	if key == nil {
		m.clearProjection()
		return nil
	}
	if prev := p.projection; prev != nil && key.view == prev.view && key.detailSeq == prev.detailSeq && slices.Equal(key.tickets, prev.tickets) {
		if len(p.dirty) == 0 {
			return nil
		}
	} else {
		m.clearProjection()
	}
	// Keep one automatic request in flight. New invalidations land in a
	// separate set, so completion can discard just the overtaken views.
	if p.inFlight {
		return nil
	}
	p.projection = key
	catalog := p.catalog
	if catalog.Revision != "" {
		key.instances = p.dirty
	}
	p.dirty = nil
	if catalog.Revision != "" && !slices.ContainsFunc(catalog.Views, key.includes) {
		m.renderProjection(nil)
		return nil
	}
	p.inFlight = true
	if key.view == viewDetail {
		if len(p.parts) == 0 {
			m.setPluginPanel("Loading plugins…\n\n")
		}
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
	if k.instances != nil && !k.instances[pluginInstance(v.ID)] {
		return false
	}
	if k.view == viewDetail {
		return v.Kind == "ticket_panel" || v.Kind == "workflow_evidence"
	}
	return v.Kind == "card_badge" && len(k.tickets) > 0
}

func fetchProjection(client *remote.Client, key *projectionKey, catalog pluginwire.PluginCatalog, board string) pluginProjectionMsg {
	msg := pluginProjectionMsg{key: key, catalog: catalog, parts: make(map[string]projectionPart)}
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
		part := projectionPart{badges: make(map[string]string)}
		for ids := range slices.Chunk(key.tickets, 100) {
			model, err := fetchPluginView(client, msg.catalog, view, ids, ids)
			if err != nil {
				part.err = fmt.Errorf("%s: %w", view.Label, err)
				continue
			}
			if view.Kind == "card_badge" {
				for _, c := range model.Components {
					for _, row := range componentRows([]pluginwire.Component{c}) {
						part.badges[c.Ticket] = joinPluginText(part.badges[c.Ticket], row.text)
					}
				}
				continue
			}
			part.panels = append(part.panels, view.Label+" · x plugins")
			for _, row := range componentRows(model.Components) {
				part.panels = append(part.panels, row.text)
			}
			if len(model.Components) == 0 {
				part.panels = append(part.panels, "No data")
			}
		}
		msg.parts[view.ID] = part
	}
	return msg
}

func (m *model) finishProjection(msg pluginProjectionMsg) {
	p := &m.plugins
	p.inFlight = false
	if p.projection != msg.key {
		return
	}
	if p.catalog.Revision != "" && (p.catalog.Board != msg.catalog.Board || p.catalog.Revision != msg.catalog.Revision) {
		m.clearProjection()
		return
	}
	if msg.catalog.Board != "" {
		p.board, p.catalog = msg.catalog.Board, msg.catalog
	}
	if p.parts == nil {
		p.parts = make(map[string]projectionPart)
	}
	for id, part := range msg.parts {
		if !p.dirty[pluginInstance(id)] {
			p.parts[id] = part
		}
	}
	m.renderProjection(msg.err)
}

func (m *model) renderProjection(err error) {
	p := &m.plugins
	m.list.pluginStatus = ""
	m.list.badges = make(map[string]string)
	var panels []string
	for _, view := range p.catalog.Views {
		if m.view == viewList && view.Toolbar && view.Kind == "page" {
			if m.list.pluginStatus == "" {
				m.list.pluginStatus = "X " + pluginText(view.Label)
			} else {
				m.list.pluginStatus = "X plugin pages"
			}
		}
		part := p.parts[view.ID]
		for ticket, text := range part.badges {
			m.list.badges[ticket] = joinPluginText(m.list.badges[ticket], text)
		}
		panels = append(panels, part.panels...)
		if part.err != nil {
			err = part.err
		}
	}
	if err != nil && (p.catalog.Revision != "" || !remote.IsNotFound(err)) {
		failure := pluginText("Plugins: " + err.Error())
		if p.projection.view == viewDetail {
			panels = append(panels, failure)
		} else {
			m.list.pluginStatus = failure
		}
	}
	var panel strings.Builder
	for _, line := range panels {
		panel.WriteString(truncateStr(pluginText(line), m.width) + "\n")
	}
	if panel.Len() > 0 {
		panel.WriteByte('\n')
	}
	m.setPluginPanel(panel.String())
}

func discoverPlugins(client *remote.Client, id, board string) (pluginwire.PluginCatalog, error) {
	catalog, err := client.PluginCatalogWithFeatures(id, pluginFeatures)
	if err != nil {
		return pluginwire.PluginCatalog{}, err
	}
	if catalog.Board == "" || catalog.Revision == "" || board != "" && catalog.Board != board {
		return pluginwire.PluginCatalog{}, errors.New("cannot verify the plugin catalog for this board; restart the TUI")
	}
	catalog.Views = slices.DeleteFunc(catalog.Views, func(v pluginwire.ViewDescriptor) bool {
		if v.Query != nil && (v.Kind != "page" || v.Query.Validate() != nil) {
			return true
		}
		return slices.ContainsFunc(v.Features, func(feature string) bool {
			return feature != "view_controls" && feature != "rich_views" && feature != "view_queries"
		})
	})
	return catalog, nil
}

func ticketView(kind string) bool {
	switch kind {
	case "card_badge", "ticket_panel", "ticket_tab", "workflow_evidence":
		return true
	}
	return false
}

// Older daemons reject unknown JSON fields. Opt in only when the view
// needs an extension, including any job launcher required to expose it.
func pluginViewFeatures(catalog pluginwire.PluginCatalog, view pluginwire.ViewDescriptor) []string {
	var features []string
	if view.Query != nil {
		features = append(features, "view_queries")
	}
	if slices.Contains(view.Features, "rich_views") {
		features = append(features, "rich_views")
	}
	for _, command := range catalog.Commands {
		if command.Job != "" && slices.Contains(view.Commands, command.ID) {
			features = append(features, "jobs")
			break
		}
	}
	return features
}

func fetchPluginView(client *remote.Client, catalog pluginwire.PluginCatalog, view pluginwire.ViewDescriptor, ids, snapshot []string) (pluginwire.ViewResponse, error) {
	return fetchPluginQuery(client, catalog, view, ids, snapshot, nil)
}

func fetchPluginQuery(client *remote.Client, catalog pluginwire.PluginCatalog, view pluginwire.ViewDescriptor, ids, snapshot []string, query *pluginwire.PageQuery) (pluginwire.ViewResponse, error) {
	response, err := client.PluginView(pluginwire.ViewRequest{Features: pluginViewFeatures(catalog, view), Query: query, Board: catalog.Board, Revision: catalog.Revision, Source: primaryOwner, View: view.ID, Tickets: ids})
	if err != nil {
		return pluginwire.ViewResponse{}, err
	}
	page := response.Page
	if (query == nil) != (page == nil) || page != nil && (page.Snapshot == "" || page.Total < 0 || page.Query.Cursor != query.Cursor) {
		return pluginwire.ViewResponse{}, errors.New("invalid plugin page")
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
	validated.Page = page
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

func componentRow(c *pluginwire.Component) pluginRow {
	value := c.Value
	if c.Type == "progress" {
		value += "%"
	}
	text := joinPluginText(c.Label, c.Text, value, c.URL)
	if c.Tone != "" && c.Tone != "neutral" {
		text = "[" + c.Tone + "] " + text
	}
	if c.Command == "" {
		return pluginRow{text: text}
	}
	text = joinPluginText(text, c.Command, c.Ticket)
	if c.DisabledReason != "" {
		text += " · Disabled: " + c.DisabledReason
	}
	if len(c.Preset) > 0 {
		preset, _ := json.Marshal(c.Preset)
		text += " · " + string(preset)
	}
	return pluginRow{text: "[" + text + "]", command: c.Command, ticket: c.Ticket, control: c}
}

func componentRows(components []pluginwire.Component) []pluginRow {
	return pluginRows(components, nil, "")
}

func pluginRows(components []pluginwire.Component, tabs map[string]int, parent string) []pluginRow {
	var rows []pluginRow
	for i := range components {
		c := &components[i]
		path := fmt.Sprintf("%s/%d", parent, i)
		switch c.Type {
		case "table", "chart":
			table := &pluginTable{component: c}
			rows = append(rows, table.rows()...)
		case "tabs":
			if c.Label != "" {
				rows = append(rows, componentRow(c))
			}
			selected := min(tabs[path], len(c.Children)-1)
			for j, tab := range c.Children {
				marker := "[ ] "
				if j == selected {
					marker = "[x] "
				}
				rows = append(rows, pluginRow{text: marker + tab.Label, tabGroup: path, tabIndex: j})
			}
			rows = append(rows, pluginRows(c.Children[selected].Children, tabs, fmt.Sprintf("%s/%d", path, selected))...)
			continue
		case "section", "timeline", "event":
			prefix := "## "
			if c.Type == "event" {
				prefix = "  • "
			}
			if c.Label != "" {
				rows = append(rows, pluginRow{text: prefix + componentRow(c).text})
			}
		case "code", "diff":
			if c.Label != "" {
				rows = append(rows, pluginRow{text: c.Label})
			}
			if c.Type == "code" {
				for line := range strings.SplitSeq(c.Text, "\n") {
					rows = append(rows, pluginRow{text: "│ " + strings.ReplaceAll(line, "\t", "    ")})
				}
			}
			for _, line := range c.Lines {
				prefix := map[string]string{"add": "+ ", "remove": "- ", "context": "  "}[line.Kind]
				rows = append(rows, pluginRow{text: prefix + line.Text})
			}
		default:
			if row := componentRow(c); row.text != "" {
				rows = append(rows, row)
			}
		}
		if c.Type == "ticket_list" {
			for _, id := range c.Tickets {
				rows = append(rows, pluginRow{text: id + " · open or choose action", ticket: id})
			}
			if len(c.Tickets) == 0 {
				rows = append(rows, pluginRow{text: "No tickets"})
			}
		}
		rows = append(rows, pluginRows(c.Children, tabs, path)...)
	}
	return rows
}
