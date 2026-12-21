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
	text    string
	command string
	view    string
	ticket  string
	open    bool
}

type pluginScreen struct {
	prev      *pluginScreen
	title     string
	ticket    string
	revisions map[string]string
	notice    string
	catalog   pluginwire.PluginCatalog
	view      pluginwire.ViewDescriptor
	rows      []pluginRow
	cursor    int
	loading   bool
	reload    bool
	form      *pluginForm
	confirm   bool
	requestID string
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
	if t != nil {
		if t.Source != "" {
			m.setViewError(errors.New("plugins require a primary ticket"))
			return nil
		}
		id = t.ID
	}
	m.plugins.started = true
	s := &pluginScreen{title: "Plugins", ticket: id, loading: true}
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
	m.plugins.screen = &pluginScreen{title: "Stale plugin data", rows: []pluginRow{{text: reason + " Reload before running a command."}}}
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
	if msg.err != nil {
		s.rows = []pluginRow{{text: "Failed: " + msg.err.Error()}}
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
		s.menuRows()
	case s.view.ID != "":
		s.revisions = msg.view.TargetRevisions
		s.rows = componentRows(msg.view.Components)
		if len(s.rows) == 0 {
			s.rows = append(s.rows, pluginRow{text: "No data"})
		}
		s.viewActions()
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
		if s.prev != nil && !slices.Contains(s.prev.view.Commands, c.ID) {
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

func (s *pluginScreen) viewActions() {
	for _, c := range s.catalog.Commands {
		if !slices.Contains(s.view.Commands, c.ID) || c.Scope == "ticket" && s.ticket == "" {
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
	var ids, snapshot []string
	if ticketView(v.Kind) {
		s.ticket = prev.ticket
		ids = []string{s.ticket}
		snapshot = ids
	} else {
		for _, t := range m.list.tickets {
			if t.Source == "" {
				snapshot = append(snapshot, t.ID)
			}
		}
	}
	catalog := s.catalog
	return func() tea.Msg {
		view, err := fetchPluginView(client, catalog, v, ids, snapshot)
		return pluginScreenMsg{screen: s, view: view, err: err}
	}
}

func (m *model) pluginKey(key tea.KeyMsg) tea.Cmd {
	s := m.plugins.screen
	source := m.pluginSource()
	switch {
	case isKey(key, "ctrl+c"):
		return tea.Quit
	case isKey(key, "esc"):
		if s.confirm && len(s.form.inputs) > 0 {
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
		return m.runPlugin(source)
	case s.confirm && isKey(key, "n"):
		m.plugins.screen = s.prev
		return nil
	case !s.confirm && isKey(key, "r"):
		return m.openPlugins()
	}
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
		return m.pickPlugin(source.client, lines[s.cursor])
	}
	return nil
}

func (m *model) pickPlugin(client *remote.Client, row pluginRow) tea.Cmd {
	s := m.plugins.screen
	s.notice = ""
	switch {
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
			m.openPluginForm(client, c, row.ticket)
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

func (m *model) openPluginForm(client *remote.Client, c pluginwire.CommandDescriptor, target string) {
	s := m.plugins.screen
	if err := c.Validate(); err != nil {
		m.stalePlugin(err.Error())
		return
	}
	if c.Scope == "ticket" {
		if s.view.Kind == "queue" {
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
	m.plugins.screen = newPluginForm(s, c, target, pluginHost(client), m.width)
}

func (m *model) runPlugin(source *apiSource) tea.Cmd {
	p := &m.plugins
	s := p.screen
	command := s.form.command
	req := pluginwire.CommandRequest{
		Board: s.catalog.Board, Revision: s.catalog.Revision, Source: primaryOwner, Command: command.ID,
		RequestID: rand.Text(), Confirmed: true, Args: s.form.args,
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
		if s.confirm {
			hints = []string{"y run", "n cancel", "esc back"}
		} else {
			if slices.ContainsFunc(s.rows, func(r pluginRow) bool { return r.open || r.ticket != "" || r.command != "" || r.view != "" }) {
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
