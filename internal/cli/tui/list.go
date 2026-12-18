package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

const cardHeight = 4 // ID+dur, title, stage·agent, blank

// columnOrder defines the display order for status columns.
var columnOrder = []ticket.Status{
	ticket.StatusTodo,
	ticket.StatusInProgress,
	ticket.StatusPaused,
	ticket.StatusHumanReview,
	ticket.StatusOpen,
}

var doneStatuses = []ticket.Status{
	ticket.StatusDone,
	ticket.StatusCancelled,
}

var statusTitles = map[ticket.Status]string{
	ticket.StatusTodo:        "Todo",
	ticket.StatusInProgress:  "In Progress",
	ticket.StatusPaused:      "Paused",
	ticket.StatusHumanReview: "Human Review",
	ticket.StatusOpen:        "Open",
	ticket.StatusDone:        "Done",
	ticket.StatusCancelled:   "Cancelled",
	"review":                 "Review",
}

type column struct {
	status  ticket.Status
	tickets []web.TicketInfo
	offset  int
}

type listModel struct {
	tickets        []web.TicketInfo
	filtered       []web.TicketInfo
	columns        []column
	running        int
	customStatuses []string

	colIdx   int
	rowIdx   int
	showDone bool

	height int
	width  int

	filtering bool
	filter    string

	connected    bool
	attachable   bool
	diagnostic   string
	badges       map[string]string
	pluginStatus string
	// loaded turns true on the first ticket refresh. Bubble Tea renders once
	// before Init's fetch resolves, and an empty list before that means "not
	// fetched yet", not "no tickets".
	loaded bool
	err    error
}

func newListModel() listModel {
	return listModel{height: 20, width: 80}
}

func (m *listModel) setTickets(tickets []web.TicketInfo, running int) {
	m.loaded = true
	m.tickets = make([]web.TicketInfo, 0, len(tickets))
	for _, t := range tickets {
		// Archived tickets are hidden from the board.
		if t.Status == string(ticket.StatusArchived) {
			continue
		}
		m.tickets = append(m.tickets, t)
	}
	m.running = running
	sortTickets(m.tickets)
	m.applyFilter()
}

func (m *listModel) updateTicket(info web.TicketInfo) {
	if info.ID == "" {
		return
	}
	// An archived ticket is dropped from the board (and never added).
	if info.Status == string(ticket.StatusArchived) {
		m.tickets = slices.DeleteFunc(m.tickets, func(t web.TicketInfo) bool {
			return t.ID == info.ID
		})
		m.applyFilter()
		return
	}
	for i, t := range m.tickets {
		if t.ID == info.ID {
			m.tickets[i] = info
			sortTickets(m.tickets)
			m.applyFilter()
			return
		}
	}
	m.tickets = append(m.tickets, info)
	sortTickets(m.tickets)
	m.applyFilter()
}

func sortTickets(tasks []web.TicketInfo) {
	slices.SortFunc(tasks, func(a, b web.TicketInfo) int {
		ra := cli.StatusRank(ticket.Status(a.Status))
		rb := cli.StatusRank(ticket.Status(b.Status))
		if ra != rb {
			return ra - rb
		}
		ta := ticketSortTime(a)
		tb := ticketSortTime(b)
		if c := tb.Compare(ta); c != 0 {
			return c
		}
		if a.Title != b.Title {
			return strings.Compare(a.Title, b.Title)
		}
		return strings.Compare(a.ID, b.ID)
	})
}

func ticketSortTime(t web.TicketInfo) time.Time {
	if t.IsRunning() && t.StartedAt != nil {
		return *t.StartedAt
	}
	return derefTimePtr(t.CreatedAt)
}

func derefTimePtr(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func (m *listModel) applyFilter() {
	if m.filter == "" {
		m.filtered = m.tickets
	} else {
		q := strings.ToLower(m.filter)
		m.filtered = nil
		for _, t := range m.tickets {
			haystack := strings.ToLower(
				t.ID + " " + t.Title + " " + t.Status + " " + t.Stage + " " + t.Agent + " " + t.Path,
			)
			if strings.Contains(haystack, q) {
				m.filtered = append(m.filtered, t)
			}
		}
	}
	m.rebuildColumns()
}

func (m *listModel) rebuildColumns() {
	var id string
	var status ticket.Status
	if selected := m.selected(); selected != nil {
		id = selected.ID
		status = ticket.Status(selected.Status)
	}
	m.buildColumns()
	if id != "" {
		for ci, col := range m.columns {
			if col.status == status {
				m.colIdx = ci
			}
			if ri := slices.IndexFunc(col.tickets, func(t web.TicketInfo) bool { return t.ID == id }); ri >= 0 {
				m.colIdx, m.rowIdx = ci, ri
				break
			}
		}
	}
	m.clampCursor()
}

func (m *listModel) buildColumns() {
	oldOffsets := make(map[ticket.Status]int, len(m.columns))
	for _, col := range m.columns {
		oldOffsets[col.status] = col.offset
	}

	m.columns = nil

	order := slices.Clone(columnOrder)
	for _, cs := range m.customStatuses {
		order = append(order, ticket.Status(cs))
	}
	// Removed custom declarations remain visible for captured active runs.
	// This changes display columns only, never the configured move targets.
	var fallback []ticket.Status
	for _, t := range m.filtered {
		status := ticket.Status(t.Status)
		if t.IsRunning() && !slices.Contains(order, status) && !slices.Contains(fallback, status) {
			fallback = append(fallback, status)
		}
	}
	slices.Sort(fallback)
	order = append(order, fallback...)
	if m.showDone {
		order = append(order, doneStatuses...)
	}

	for _, status := range order {
		var tickets []web.TicketInfo
		for _, t := range m.filtered {
			if ticket.Status(t.Status) == status {
				tickets = append(tickets, t)
			}
		}
		if len(tickets) > 0 {
			off := oldOffsets[status]
			if maxOff := len(tickets) - m.visibleCardRows(); maxOff > 0 {
				off = min(off, maxOff)
			} else {
				off = 0
			}
			m.columns = append(m.columns, column{status: status, tickets: tickets, offset: off})
		}
	}
}

func (m *listModel) clampCursor() {
	if len(m.columns) == 0 {
		m.colIdx = 0
		m.rowIdx = 0
		return
	}
	if m.colIdx >= len(m.columns) {
		m.colIdx = len(m.columns) - 1
	}
	if m.colIdx < 0 {
		m.colIdx = 0
	}
	col := m.columns[m.colIdx]
	if m.rowIdx >= len(col.tickets) {
		m.rowIdx = max(0, len(col.tickets)-1)
	}
	if m.rowIdx < 0 {
		m.rowIdx = 0
	}
	m.clampColumnOffset(m.colIdx)
}

func (m *listModel) clampColumnOffset(ci int) {
	if ci < 0 || ci >= len(m.columns) {
		return
	}
	col := &m.columns[ci]
	rows := m.visibleCardRows()

	if m.rowIdx < col.offset {
		col.offset = m.rowIdx
	}
	if m.rowIdx >= col.offset+rows {
		col.offset = m.rowIdx - rows + 1
	}
	if col.offset < 0 {
		col.offset = 0
	}
}

func (m *listModel) visibleCardRows() int {
	// header(1) + separator(1) + col header(1) + col separator(1) + status bar(2) = 6
	return max(1, (m.height-6)/cardHeight)
}

func (m *listModel) columnWidth() int {
	n := len(m.columns)
	if n == 0 {
		return m.width
	}
	return max(1, (m.width-(n-1)*3)/n)
}

func (m *listModel) selected() *web.TicketInfo {
	if m.colIdx < 0 || m.colIdx >= len(m.columns) {
		return nil
	}
	col := m.columns[m.colIdx]
	if m.rowIdx < 0 || m.rowIdx >= len(col.tickets) {
		return nil
	}
	return &m.columns[m.colIdx].tickets[m.rowIdx]
}

func (m listModel) Update(msg tea.Msg) (listModel, tea.Cmd) {
	if keyMsg, ok := msg.(tea.KeyMsg); ok {
		if m.filtering {
			return m.updateFilter(keyMsg)
		}
		return m.updateNormal(keyMsg)
	}
	return m, nil
}

func (m listModel) updateFilter(msg tea.KeyMsg) (listModel, tea.Cmd) {
	switch {
	case isKey(msg, "ctrl+c"):
		return m, tea.Quit
	case isKey(msg, "esc"):
		m.filtering = false
		m.filter = ""
		m.applyFilter()
	case isKey(msg, "enter"):
		m.filtering = false
	case isKey(msg, "backspace"):
		if m.filter != "" {
			start := 0
			for rest := m.filter; rest != ""; {
				start = len(m.filter) - len(rest)
				cluster, _ := ansi.FirstGraphemeCluster(rest, ansi.GraphemeWidth)
				rest = rest[len(cluster):]
			}
			m.filter = m.filter[:start]
			m.applyFilter()
		}
	case !msg.Alt && msg.Type == tea.KeySpace:
		m.filter += " "
		m.applyFilter()
	case !msg.Alt && msg.Type == tea.KeyRunes:
		m.filter += strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, string(msg.Runes))
		m.applyFilter()
	}
	return m, nil
}

func (m listModel) updateNormal(msg tea.KeyMsg) (listModel, tea.Cmd) {
	switch {
	case isKey(msg, "h", "left"):
		if m.colIdx > 0 {
			m.colIdx--
			col := m.columns[m.colIdx]
			if m.rowIdx >= len(col.tickets) {
				m.rowIdx = max(0, len(col.tickets)-1)
			}
			m.clampColumnOffset(m.colIdx)
		}
	case isKey(msg, "l", "right"):
		if m.colIdx < len(m.columns)-1 {
			m.colIdx++
			col := m.columns[m.colIdx]
			if m.rowIdx >= len(col.tickets) {
				m.rowIdx = max(0, len(col.tickets)-1)
			}
			m.clampColumnOffset(m.colIdx)
		}
	case isKey(msg, "j", "down"):
		if len(m.columns) > 0 && m.colIdx < len(m.columns) {
			col := m.columns[m.colIdx]
			if m.rowIdx < len(col.tickets)-1 {
				m.rowIdx++
				m.clampColumnOffset(m.colIdx)
			}
		}
	case isKey(msg, "k", "up"):
		if m.rowIdx > 0 {
			m.rowIdx--
			m.clampColumnOffset(m.colIdx)
		}
	case isKey(msg, "g"):
		m.rowIdx = 0
		m.clampColumnOffset(m.colIdx)
	case isKey(msg, "G"):
		if len(m.columns) > 0 && m.colIdx < len(m.columns) {
			m.rowIdx = max(0, len(m.columns[m.colIdx].tickets)-1)
			m.clampColumnOffset(m.colIdx)
		}
	case isKey(msg, "d"):
		m.showDone = !m.showDone
		m.rebuildColumns()
	case isKey(msg, "/"):
		m.filtering = true
		m.filter = ""
	}
	return m, nil
}

func (m listModel) View() string {
	var b strings.Builder

	// Header
	header := " " + styleBrand.Render("kontora")
	if m.running > 0 {
		header += styleFaint.Render(" · ") + styleRunning.Render(fmt.Sprintf("%d running", m.running))
	}
	if m.connected {
		header += styleFaint.Render(" · ") + styleConnected.Render("connected")
	} else {
		header += styleFaint.Render(" · ") + styleDisconnected.Render("file mode")
	}
	if m.pluginStatus != "" && !m.filtering {
		header += styleFaint.Render(truncateStr(" · "+m.pluginStatus, m.width-lipgloss.Width(header)))
	}
	if m.filtering {
		filterStr := styleFilter.Render(truncateStr("/"+m.filter+"▌", max(0, m.width-lipgloss.Width(header)-1)))
		header = padRight(header, m.width-lipgloss.Width(filterStr)-1) + filterStr
	}
	b.WriteString(styleHeader.Render(header))
	b.WriteByte('\n')

	// Full-width separator
	b.WriteString(styleFaint.Render(strings.Repeat("─", m.width)))
	b.WriteByte('\n')

	if len(m.columns) == 0 {
		b.WriteString("  no tickets\n")
		lines := 1
		// A filter that matches nothing also empties every column, so the
		// guidance keys off the unfiltered list instead. It waits for the first
		// refresh: an empty list before that only means the fetch is in flight.
		if m.loaded && len(m.tickets) == 0 {
			b.WriteByte('\n')
			if m.connected {
				b.WriteString("  " + styleFaint.Render("press") + " " + styleCyan.Render("n") + " " + styleFaint.Render("to create a ticket") + "\n")
			} else {
				// Creating a ticket needs the daemon, so pointing at n here
				// would only produce an error line.
				b.WriteString("  " + styleFaint.Render("run") + " " + styleCyan.Render("kontora start") + " " + styleFaint.Render("to start the daemon") + "\n")
			}
			b.WriteString("  " + styleFaint.Render("run") + " " + styleCyan.Render("kontora setup --agent") + " " + styleFaint.Render("to print setup instructions for a coding agent") + "\n")
			lines += 3
		}
		for range m.height - 5 - lines {
			b.WriteByte('\n')
		}
	} else {
		colW := m.columnWidth()
		nCols := len(m.columns)

		// Column headers
		headers := make([]string, 0, nCols)
		for ci, col := range m.columns {
			title := statusTitles[col.status]
			if title == "" {
				title = string(col.status)
			}
			h := fmt.Sprintf("  %s (%d)", title, len(col.tickets))

			h = truncateStr(h, colW)
			h = padRight(h, colW)
			if ci == m.colIdx {
				h = styleColHeaderActive.Render(h)
			} else {
				h = styleColHeaderInactive.Render(h)
			}
			headers = append(headers, h)
		}
		b.WriteString(strings.Join(headers, " │ "))
		b.WriteByte('\n')

		// Column separator
		seps := make([]string, 0, nCols)
		for range nCols {
			seps = append(seps, strings.Repeat("─", colW))
		}
		b.WriteString(styleFaint.Render(strings.Join(seps, "─┼─")))
		b.WriteByte('\n')

		// Card area
		visRows := m.visibleCardRows()
		for row := range visRows {
			for line := range cardHeight {
				var parts []string
				for ci, col := range m.columns {
					idx := col.offset + row
					isSelected := ci == m.colIdx && idx == m.rowIdx
					if idx < len(col.tickets) {
						parts = append(parts, renderCardLine(col.tickets[idx], colW, isSelected, line, m.badges[col.tickets[idx].ID]))
					} else {
						parts = append(parts, padRight("", colW))
					}
				}
				b.WriteString(strings.Join(parts, " │ "))
				b.WriteByte('\n')
			}
		}
	}

	// Status bar
	b.WriteByte('\n')
	hints := []string{"h/l columns", "j/k navigate", "enter detail", "d done", "/ filter"}
	if m.connected {
		hints = append(hints, "x plugins", "n new", "p pause", "r retry")
		sel := m.selected()
		switch {
		case sel != nil && isGraph(*sel):
			hints = append(hints, graphStageChangeHint(*sel))
		case sel != nil && sel.IsRunning():
			hints = append(hints, "pause first to change stages")
		default:
			hints = append(hints, "s skip")
		}
	}
	if m.attachable {
		hints = append(hints, "a attach")
	}
	hints = append(hints, "q quit")
	b.WriteString(styledHints(hints))
	if m.diagnostic != "" {
		b.WriteString("\n " + styleFaint.Render(m.diagnostic))
	}

	if m.err != nil {
		b.WriteString("\n " + styleError.Render(m.err.Error()))
	}

	return b.String()
}

func renderCardLine(t web.TicketInfo, colW int, selected bool, line int, badge string) string {
	var content string
	switch line {
	case 0: // ID + duration
		dur := ticketDuration(t)
		id := t.ID
		if dur != "—" {
			id += " " + dur
		}
		content = "  " + id
	case 1: // Title
		content = "  " + t.Title
	case 2: // Stage · Agent
		stage := t.Stage
		if stage == "" {
			stage = "—"
		}
		agent := t.Agent
		if agent == "" {
			agent = "—"
		}
		content = "  " + stage + " · " + agent
	case 3: // Non-kontora marker, scheduled pickup, or blank
		// The marker comes first: a ticket that is both would otherwise lose the
		// one of the two that says it will not run at all. A schedule only means
		// anything in open, which is the status the promotion takes it out of.
		switch {
		case !t.Kontora:
			content = "  not a kontora ticket"
		case t.ScheduledAt != "" && ticket.Status(t.Status) == ticket.StatusOpen:
			content = "  starts " + cli.FormatSchedule(t.ScheduledAt)
		}
		if badge != "" && t.Source == "" {
			content += "  " + badge
		}
	}
	content = padRight(truncateStr(content, colW), colW)
	if selected {
		return styleSelected.Render(content)
	}
	st := ticket.Status(t.Status)
	if st == ticket.StatusDone || st == ticket.StatusCancelled {
		return styleFaint.Render(content)
	}
	if line == 0 {
		if s, ok := statusStyle[st]; ok {
			return s.Render(content)
		}
		return styleCustomStatus.Render(content)
	}
	if line == 1 {
		return styleCardTitle.Render(content)
	}
	return content
}

func ticketDuration(t web.TicketInfo) string {
	if t.IsRunning() && t.StartedAt != nil {
		return cli.FormatDuration(time.Since(*t.StartedAt))
	}
	return "—"
}

func truncateStr(s string, n int) string {
	if n <= 0 {
		return ""
	}
	const ellipsis = "…"
	cells, end := 0, 0
	for offset := 0; offset < len(s); {
		cluster, width := ansi.FirstGraphemeCluster(s[offset:], ansi.GraphemeWidth)
		offset += len(cluster)
		cells += width
		if cells > n {
			return s[:end] + ellipsis
		}
		if cells <= n-1 {
			end = offset
		}
	}
	return s
}

func padRight(s string, width int) string {
	w := lipgloss.Width(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}
