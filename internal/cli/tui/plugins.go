package tui

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

type pluginRow struct {
	text     string
	command  string
	view     string
	ticket   string
	open     bool
	control  *pluginwire.Component
	table    *pluginTable
	tabGroup string
	tabIndex int
}

type pluginScreen struct {
	prev       *pluginScreen
	title      string
	ticket     string
	revisions  map[string]string
	notice     string
	catalog    pluginwire.PluginCatalog
	view       pluginwire.ViewDescriptor
	tickets    []string
	controlled map[string]bool
	search     *pluginTable
	toolbar    bool
	reopen     string // Reload only this page, never a form or confirmation.
	components []pluginwire.Component
	nav        pluginNavigation
	page       *pluginwire.ViewPage
	filter     *pluginFilter
	rows       []pluginRow
	cursor     int
	loading    bool
	reload     bool
	form       *pluginForm
	confirm    bool
	requestID  string
}

// A screen owns its pending read. Navigating away invalidates the response,
// even if the user opens the same plugin and ticket again.
type pluginScreenMsg struct {
	screen   *pluginScreen
	catalog  pluginwire.PluginCatalog
	view     pluginwire.ViewResponse
	opened   web.TicketInfo
	command  pluginwire.CommandDescriptor
	response pluginwire.CommandResponse
	err      error
}

func (m *model) openPlugins() tea.Cmd {
	return m.openPluginMenu(false, "")
}

func (m *model) openPluginMenu(toolbar bool, reopen string) tea.Cmd {
	source := m.pluginSource()
	if source == nil {
		if m.source.Connected() {
			m.setViewError(errors.New("cannot verify the daemon board for plugins"))
		} else {
			m.setViewError(errDaemonNotRunning)
		}
		return nil
	}
	t := m.list.selected()
	if m.view == viewDetail {
		t = &m.detail.ticket
	}
	var id string
	if !toolbar && reopen == "" && t != nil {
		if t.Source != "" {
			m.setViewError(errors.New("plugins require a primary ticket"))
			return nil
		}
		id = t.ID
	}
	m.plugins.started = true
	s := &pluginScreen{title: "Plugins", ticket: id, toolbar: toolbar, reopen: reopen, loading: true}
	m.plugins.screen = s
	if !m.plugins.streamLive {
		m.stalePlugin("The event stream is disconnected.")
		return nil
	}
	board := m.plugins.board
	return func() tea.Msg {
		catalog, err := discoverPlugins(source.client, id, board)
		return pluginScreenMsg{screen: s, catalog: catalog, err: err}
	}
}

func (m *model) stalePlugin(reason string) {
	s := m.plugins.screen
	if s == nil || s.requestID != "" {
		return
	}
	stale := &pluginScreen{title: "Stale plugin data", rows: []pluginRow{{text: reason + " Reload before running a command."}}, reopen: s.reopen, toolbar: s.toolbar}
	for ; s != nil; s = s.prev {
		if s.view.Query != nil {
			stale.reopen = s.view.ID
			stale.toolbar = s.prev != nil && s.prev.toolbar
			break
		}
	}
	m.plugins.screen = stale
}

func (m *model) finishPluginScreen(msg pluginScreenMsg) tea.Cmd {
	p := &m.plugins
	s := msg.screen
	if s.requestID != "" && msg.err == nil {
		// The user may have left this request and started a different one.
		m.refreshPlugins(primaryOwner, pluginwire.PluginChange{Kind: "state", Plugin: pluginInstance(msg.command.ID)})
	}
	if s != p.screen {
		return nil
	}
	s.loading = false
	if s.reload {
		return nil // syncPlugins will issue one fresh read.
	}
	if s.requestID != "" {
		msg.showOutcome()
		return nil
	}
	if s.form != nil {
		return m.finishControlCheck(msg)
	}
	if msg.err != nil {
		if s.view.Query != nil && remote.IsConflict(msg.err) {
			s.rows = []pluginRow{{text: "Stale page. Press r to reload from the first page."}}
		} else {
			s.rows = []pluginRow{{text: "Failed: " + msg.err.Error()}}
		}
		return nil
	}
	switch {
	case msg.catalog.Board != "":
		if p.board != "" && p.board != msg.catalog.Board {
			m.stalePlugin("The board or catalog changed.")
			return nil
		}
		// A first board render may still be discovering this same catalog.
		// finishProjection checks its identity before accepting any parts.
		if p.catalog.Revision != msg.catalog.Revision && (!p.inFlight || p.catalog.Revision != "") {
			m.clearProjection()
		}
		p.board, p.catalog = msg.catalog.Board, msg.catalog
		s.catalog = msg.catalog
		// Only direct commands use the catalog revision for the highlighted ticket.
		s.revisions = map[string]string{s.ticket: msg.catalog.TargetRevision}
		return m.finishPluginMenu(s)
	case s.view.ID != "":
		s.revisions = msg.view.TargetRevisions
		if s.hasControls() {
			// A filtered, disabled or off-page control still rules out an implicit action.
			s.controlled = make(map[string]bool)
			pluginwire.WalkControls(msg.view.Components, func(c pluginwire.Component) { s.controlled[c.Command] = true })
		}
		s.page, s.components = msg.view.Page, msg.view.Components
		if s.page != nil {
			s.nav.query = s.page.Query
			p.rememberView(s)
		}
		s.renderComponents()
	case msg.opened.ID == s.ticket && msg.opened.Source == "":
		p.screen = nil
		var cmd tea.Cmd
		*m, cmd = m.openDetail(msg.opened)
		return cmd
	default:
		m.stalePlugin("The ticket is unavailable.")
	}
	return nil
}

func (s *pluginScreen) menuRows() {
	if s.prev != nil {
		s.rows = append(s.rows, pluginRow{text: "Open " + s.ticket, open: true})
	}
	for _, c := range s.catalog.Commands {
		if s.prev != nil && !s.prev.implicitCommand(c.ID) {
			continue
		}
		if c.Scope == "ticket" && (s.ticket == "" || s.prev != nil && !s.prev.allowsTicketAction(c.ID, s.ticket)) {
			continue
		}
		s.rows = append(s.rows, pluginRow{text: joinPluginText(c.Label, c.ID, c.Scope+" command"), command: c.ID, ticket: s.ticket})
	}
	if s.prev != nil {
		return
	}
	for _, v := range s.catalog.Views {
		if ticketView(v.Kind) && s.ticket == "" {
			continue
		}
		s.rows = append(s.rows, pluginRow{text: joinPluginText(v.Label, v.ID, strings.ReplaceAll(v.Kind, "_", " ")), view: v.ID})
	}
	if len(s.rows) == 0 {
		s.rows = append(s.rows, pluginRow{text: "No plugin commands or views available"})
	}
}

// A ticket list can offer a declared command without a button. If the view
// supplies controls, the ticket menu must respect their targets too.
func (s *pluginScreen) allowsTicketAction(command, id string) bool {
	found := false
	for _, row := range s.rows {
		if row.command != command {
			continue
		}
		found = true
		if row.ticket == id || s.view.Kind == "queue" && row.ticket == "" {
			return true
		}
	}
	return !found
}

func (s *pluginScreen) hasControls() bool {
	return s.view.Query != nil || slices.Contains(s.view.Features, "rich_views") || slices.Contains(s.view.Features, "view_controls")
}

func (s *pluginScreen) implicitCommand(id string) bool {
	return slices.Contains(s.view.Commands, id) && (!s.hasControls() || s.view.Kind == "queue" && !s.controlled[id])
}

func (s *pluginScreen) viewActions() {
	for _, c := range s.catalog.Commands {
		if !s.implicitCommand(c.ID) || c.Scope == "ticket" && s.ticket == "" {
			continue
		}
		if !slices.ContainsFunc(s.rows, func(r pluginRow) bool { return r.command == c.ID }) {
			s.rows = append(s.rows, pluginRow{text: joinPluginText(c.Label, c.ID), command: c.ID, ticket: s.ticket})
		}
	}
}

func (m *model) openPluginView(client *remote.Client, v pluginwire.ViewDescriptor) tea.Cmd {
	prev := m.plugins.screen
	s := &pluginScreen{prev: prev, title: v.Label, view: v, catalog: prev.catalog, loading: true}
	m.plugins.screen = s
	if ticketView(v.Kind) {
		s.ticket = prev.ticket
		s.tickets = []string{s.ticket}
	}
	s.nav = m.plugins.navigation[s.viewKey()]
	if v.Query != nil {
		s.nav.reconcile(v.Query)
	}
	return m.loadPluginView(client, s, v, s.tickets)
}

func (m model) loadPluginView(client *remote.Client, s *pluginScreen, v pluginwire.ViewDescriptor, ids []string) tea.Cmd {
	snapshot := ids
	if len(ids) == 0 {
		for _, t := range m.list.tickets {
			if t.Source == "" {
				snapshot = append(snapshot, t.ID)
			}
		}
	}
	catalog := s.catalog
	var query *pluginwire.PageQuery
	if v.Query != nil {
		q := s.nav.query
		if s.form != nil {
			q = s.form.inspection.Page.Query
		}
		query = &q
	}
	return func() tea.Msg {
		view, err := fetchPluginQuery(client, catalog, v, ids, snapshot, query)
		return pluginScreenMsg{screen: s, view: view, err: err}
	}
}

func (m *model) pluginKey(key tea.KeyMsg) tea.Cmd {
	s := m.plugins.screen
	source := m.pluginSource()
	switch {
	case isKey(key, "ctrl+c"):
		return tea.Quit
	case s.filter != nil && source != nil && m.plugins.streamLive:
		cmd, _ := m.pageKey(source.client, key)
		return cmd
	case s.search != nil:
		s.tableKey(s.search, key, m.width)
		return nil
	case isKey(key, "esc"):
		if s.confirm && !s.loading && len(s.form.inputs) > 0 {
			s.confirm = false
			s.cursor = 0
		} else {
			m.plugins.screen = s.prev
		}
		return nil
	case s.loading || source == nil:
		return nil
	case s.form == nil && isKey(key, "s") && m.plugins.lastID != "":
		return m.pluginStatus(source.client)
	case !m.plugins.streamLive && isKey(key, "r", "enter", "y"):
		s.notice = "Waiting for the event stream to reconnect."
		return nil
	case s.form != nil && !s.confirm:
		return s.editArguments(key)
	case s.confirm && isKey(key, "y"):
		if inspection := s.form.inspection; inspection != nil {
			s.loading = true
			return m.loadPluginView(source.client, s, s.prev.view, inspection.Tickets)
		}
		return m.runPlugin(source)
	case s.confirm && isKey(key, "n"):
		m.plugins.screen = s.prev
		return nil
	case !s.confirm && isKey(key, "r"):
		return m.reloadPluginMenu(s)
	}
	if s.page != nil && m.plugins.streamLive {
		if cmd, handled := m.pageKey(source.client, key); handled {
			return cmd
		}
	}
	return m.navigatePlugin(source.client, key)
}

func (m *model) navigatePlugin(client *remote.Client, key tea.KeyMsg) tea.Cmd {
	s := m.plugins.screen
	lines := s.lines(m.width)
	if len(lines) == 0 {
		return nil
	}
	s.cursor = min(s.cursor, len(lines)-1)
	switch {
	case isKey(key, "j", "down"):
		s.cursor = min(s.cursor+1, len(lines)-1)
	case isKey(key, "k", "up"):
		s.cursor = max(0, s.cursor-1)
	case isKey(key, "g", "home"):
		s.cursor = 0
	case isKey(key, "G", "end"):
		s.cursor = len(lines) - 1
	case isKey(key, "enter") && !s.confirm && s.requestID == "":
		return m.pickPlugin(client, lines[s.cursor])
	case lines[s.cursor].table != nil:
		s.tableKey(lines[s.cursor].table, key, m.width)
	}
	return nil
}

func (m *model) pickPlugin(client *remote.Client, row pluginRow) tea.Cmd {
	s := m.plugins.screen
	s.notice = ""
	switch {
	case row.tabGroup != "":
		if s.nav.tabs == nil {
			s.nav.tabs = make(map[string]int)
		}
		s.nav.tabs[row.tabGroup] = row.tabIndex
		m.plugins.rememberView(s)
		s.renderComponents()
	case row.open:
		id, source := s.ticket, m.source
		next := &pluginScreen{prev: s, title: "Open ticket", ticket: id, loading: true}
		m.plugins.screen = next
		return func() tea.Msg {
			t, err := source.FetchTask(id)
			return pluginScreenMsg{screen: next, opened: t, err: err}
		}
	case row.view != "":
		for _, v := range s.catalog.Views {
			if v.ID == row.view {
				return m.openPluginView(client, v)
			}
		}
	case row.command != "":
		for _, c := range s.catalog.Commands {
			if c.ID != row.command {
				continue
			}
			m.openPluginForm(client, c, row)
			return nil
		}
		m.stalePlugin("Command unavailable.")
	case row.ticket != "":
		if s.view.Kind == "queue" {
			s.ticket = row.ticket
		}
		next := &pluginScreen{prev: s, title: "Plugins", ticket: row.ticket, catalog: s.catalog, revisions: s.revisions}
		next.menuRows()
		m.plugins.screen = next
	}
	return nil
}

func (m *model) openPluginForm(client *remote.Client, c pluginwire.CommandDescriptor, row pluginRow) {
	s := m.plugins.screen
	target := row.ticket
	var inspection *pluginwire.ControlInspection
	if s.hasControls() && !s.implicitCommand(c.ID) {
		if row.control == nil || row.control.Command != c.ID || row.control.Ticket != target {
			m.stalePlugin("The control changed.")
			return
		}
		if row.control.DisabledReason != "" {
			s.notice = "Disabled: " + row.control.DisabledReason
			return
		}
		inspection = &pluginwire.ControlInspection{View: s.view.ID, Tickets: s.tickets, Control: *row.control, Page: s.page}
	}
	if err := c.Validate(); err != nil {
		m.stalePlugin(err.Error())
		return
	}
	if err := pluginwire.ValidateFieldSchema(c.Fields, 2); err != nil {
		m.stalePlugin(err.Error())
		return
	}
	if c.Scope == "ticket" {
		if s.view.Kind == "queue" && (inspection == nil || inspection.Control.Row == 0) {
			if s.ticket == "" || target != "" && target != s.ticket {
				s.notice = "Select a matching ticket in this queue first."
				return
			}
			target = s.ticket
		}
		if target == "" {
			s.notice = "This command has no ticket target."
			return
		}
		if s.prev != nil && !m.hasPluginTicket(target) {
			m.stalePlugin("The ticket is no longer on the board.")
			return
		}
		revision := s.revisions[target]
		if revision == "" || strings.TrimSpace(revision) != revision || pluginText(revision) != revision {
			m.stalePlugin("Select a ticket with a current revision.")
			return
		}
	}
	m.plugins.screen = newPluginForm(s, c, target, pluginHost(client), m.width, inspection)
}

// A state event or navigation can discard the confirmation while the read runs.
// finishPluginScreen checks the screen identity before we dispatch the command.
func (m *model) finishControlCheck(msg pluginScreenMsg) tea.Cmd {
	s := msg.screen
	source := m.pluginSource()
	ticketChanged := s.ticket != "" && (!m.hasPluginTicket(s.ticket) || msg.view.TargetRevisions[s.ticket] != s.form.revision)
	if msg.err != nil || source == nil || !m.plugins.streamLive || ticketChanged {
		m.stalePlugin("Cannot verify the inspected view or ticket revision.")
		return nil
	}
	if page := s.form.inspection.Page; page != nil && (msg.view.Page == nil || *page != *msg.view.Page) {
		m.stalePlugin("The inspected page changed.")
		return nil
	}
	if !s.form.inspection.Matches(msg.view.Components, s.prev.view.Kind, s.ticket) {
		m.stalePlugin("The selected control changed.")
		return nil
	}
	return m.runPlugin(source)
}

func (m *model) runPlugin(source *apiSource) tea.Cmd {
	p := &m.plugins
	s := p.screen
	command := s.form.command
	req := pluginwire.CommandRequest{
		Board: s.catalog.Board, Revision: s.catalog.Revision, Source: primaryOwner, Command: command.ID,
		RequestID: rand.Text(), Confirmed: true, Args: s.form.args, Inspection: s.form.inspection,
	}
	if req.Inspection != nil {
		// The daemon re-renders the same view to verify the control.
		req.Features = pluginViewFeatures(s.catalog, s.prev.view)
	} else if command.Job != "" {
		req.Features = []string{"jobs"}
	}
	if command.Scope == "ticket" {
		req.Ticket, req.TargetRevision = s.ticket, s.form.revision
	}
	p.lastID, p.lastCommand, p.lastTarget = req.RequestID, command, req.Ticket
	next := &pluginScreen{title: "Running " + req.Command, ticket: req.Ticket, requestID: req.RequestID, loading: true}
	p.screen = next
	return func() tea.Msg {
		response, err := source.runPlugin(req)
		return pluginScreenMsg{screen: next, command: command, response: response, err: err}
	}
}

func (m *model) pluginStatus(client *remote.Client) tea.Cmd {
	p := &m.plugins
	id, command := p.lastID, p.lastCommand
	s := &pluginScreen{title: "Checking request", ticket: p.lastTarget, requestID: id, loading: true}
	p.screen = s
	return func() tea.Msg {
		response, err := client.PluginRequest(id)
		return pluginScreenMsg{screen: s, command: command, response: response, err: err}
	}
}

func (msg pluginScreenMsg) showOutcome() {
	s := msg.screen
	s.title = msg.command.ID
	s.rows = []pluginRow{{text: "Request: " + s.requestID}}
	r := msg.response
	conflict := remote.IsConflict(msg.err) || msg.err == nil && r.Status == "failed" && r.Error != nil && r.Error.Code == "conflict"
	if s.ticket != "" && conflict {
		s.notice = "If the ticket changed, reload and confirm the command again."
	}
	if msg.err != nil {
		s.rows = append(s.rows, pluginRow{text: msg.err.Error()})
		return
	}
	s.rows = append(s.rows, pluginRow{text: "Status: " + r.Status})
	if r.Error != nil {
		s.rows = append(s.rows, pluginRow{text: r.Error.Error()})
	}
	if r.Status == "uncertain" {
		s.rows = append(s.rows, pluginRow{text: "Inspect the request before running another command."})
	}
	if len(r.Result) > 0 {
		var result map[string]json.RawMessage
		if pluginwire.ValidateDisplayJSON(r.Result) != nil || json.Unmarshal(r.Result, &result) != nil {
			s.rows = append(s.rows, pluginRow{text: "Cannot display the command result safely."})
		} else {
			for _, f := range pluginwire.PublicFields(msg.command.Result) {
				if f.Sensitive {
					delete(result, f.Name)
				}
			}
			data, _ := json.Marshal(result)
			s.rows = append(s.rows, pluginRow{text: string(data)})
		}
	}
}

func (s *pluginScreen) lines(width int) []pluginRow {
	var lines []pluginRow
	for _, row := range s.rows {
		for part := range strings.SplitSeq(ansi.Hardwrap(pluginText(row.text), max(width-4, 1), true), "\n") {
			row.text = part
			lines = append(lines, row)
		}
	}
	return lines
}

func (s *pluginScreen) render(width, height int, lastID string) string {
	title := joinPluginText(s.title, s.ticket)
	body := []string{styleHeader.Render(truncateStr(" "+pluginText(title), width)), styleFaint.Render(strings.Repeat("─", max(width, 0)))}
	hints := []string{"esc back"}
	switch {
	case s.loading:
		body = append(body, "  Loading…")
		if s.requestID != "" {
			body = append(body, "  Request: "+s.requestID)
		}
	case s.form != nil && !s.confirm:
		body = append(body, s.form.render(width, height)...)
		hints = []string{"tab next", "enter review", "esc cancel"}
	default:
		lines := s.lines(width)
		cursor := min(s.cursor, len(lines)-1)
		size := max(1, height-4)
		start := max(0, cursor-size+1)
		for i := start; i < min(len(lines), start+size); i++ {
			text := "  " + lines[i].text
			if i == cursor && !s.confirm && s.requestID == "" {
				text = styleSelected.Render("> " + lines[i].text)
			}
			body = append(body, text)
		}
		if s.filter != nil {
			body = append(body, s.filter.input.View(), styledHints([]string{"enter apply", "esc cancel"}))
			return strings.Join(body, "\n")
		}
		if s.search != nil {
			body = append(body, s.search.input.View(), styledHints([]string{"enter search", "esc cancel"}))
			return strings.Join(body, "\n")
		}
		if s.confirm {
			hints = []string{"y run", "n cancel", "esc back"}
		} else {
			if cursor >= 0 && lines[cursor].table != nil {
				hints = append(lines[cursor].table.hints(), hints...)
			}
			if s.page != nil {
				hints = append(s.pageHints(), hints...)
			}
			if slices.ContainsFunc(s.rows, func(r pluginRow) bool {
				return r.open || r.ticket != "" || r.command != "" || r.view != "" || r.tabGroup != ""
			}) {
				hints = append(hints, "enter select")
			}
			if lastID != "" {
				hints = append(hints, "s request status")
			}
			hints = append(hints, "r reload")
		}
		if len(lines) > 1 {
			hints = append(hints, "j/k navigate")
		}
	}
	body = append(body, styleError.Render(truncateStr(s.notice, width)), styledHints(hints))
	return strings.Join(body, "\n")
}
