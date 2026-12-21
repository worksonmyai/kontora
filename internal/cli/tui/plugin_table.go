package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type pluginTable struct {
	component *pluginwire.Component
	input     *textinput.Model
	query     string
	order     int // Signed, one-based column. Zero keeps the plugin's order.
	offset    int
}

func (t *pluginTable) rows() []pluginRow {
	c := t.component
	var rows []pluginRow
	if label := componentRow(c); label.text != "" {
		rows = append(rows, label)
	}
	// Sort the original indices. The action's row number refers to the snapshot,
	// even when the operator filters the table or moves to another page.
	var indices []int
	query := strings.ToLower(strings.TrimSpace(t.query))
	for i, cells := range c.Rows {
		if query == "" || slices.ContainsFunc(cells, func(s string) bool { return strings.Contains(strings.ToLower(s), query) }) {
			indices = append(indices, i)
		}
	}
	var status []string
	if query != "" {
		status = append(status, "Search: "+t.query)
	}
	if t.order != 0 {
		column, direction := t.order-1, "ascending"
		if t.order < 0 {
			column, direction = -t.order-1, "descending"
		}
		status = append(status, "Sort: "+c.Columns[column]+" "+direction)
		slices.SortStableFunc(indices, func(i, j int) int {
			if t.order < 0 {
				i, j = j, i
			}
			return strings.Compare(strings.ToLower(c.Rows[i][column]), strings.ToLower(c.Rows[j][column]))
		})
	}
	end := len(indices)
	if c.PageSize > 0 && end > 0 {
		t.offset = min(t.offset, (end-1)/c.PageSize*c.PageSize)
		end = min(end, t.offset+c.PageSize)
		status = append(status, fmt.Sprintf("Rows %d-%d of %d", t.offset+1, end, len(indices)))
	}
	if len(status) > 0 {
		rows = append(rows, pluginRow{text: joinPluginText(status...)})
	}
	rows = append(rows, pluginRow{text: strings.Join(c.Columns, " | ")})
	if end == 0 {
		t.offset = 0
		rows = append(rows, pluginRow{text: "No matching rows"})
	}
	for _, i := range indices[t.offset:end] {
		rows = append(rows, pluginRow{text: strings.Join(c.Rows[i], " | ")})
		for j := range c.Actions {
			if c.Actions[j].Row == i+1 {
				rows = append(rows, componentRow(&c.Actions[j]))
			}
		}
	}
	for i := range rows {
		rows[i].table = t
	}
	return rows
}

func (t *pluginTable) hints() []string {
	var hints []string
	if t.component.Searchable {
		hints = append(hints, "/ search")
	}
	if t.component.Sortable {
		hints = append(hints, "o sort")
	}
	if t.component.PageSize > 0 {
		hints = append(hints, "[ / ] page")
	}
	return hints
}

func (s *pluginScreen) tableKey(t *pluginTable, key tea.KeyMsg, width int) {
	c := t.component
	switch {
	case s.search != nil:
		switch {
		case isKey(key, "esc"):
			s.search = nil
			return
		case isKey(key, "enter"):
			t.query, t.offset = t.input.Value(), 0
			s.search = nil
		default:
			if key.Type == tea.KeyRunes {
				key.Runes = []rune(pluginText(string(key.Runes)))
			}
			*t.input, _ = t.input.Update(key)
			return
		}
	case c.Searchable && isKey(key, "/"):
		input := textinput.New()
		input.Cursor.SetMode(cursor.CursorStatic)
		input.KeyMap.Paste.SetEnabled(false)
		input.Prompt, input.Width = "Search: ", max(1, width-10)
		input.SetValue(t.query)
		input.Focus()
		s.search, t.input = t, &input
		return
	case c.Sortable && isKey(key, "o"):
		t.offset = 0
		if t.order > 0 {
			t.order = -t.order
		} else {
			t.order = (1 - t.order) % (len(c.Columns) + 1)
		}
	case c.PageSize > 0 && isKey(key, "]", "pgdown"):
		t.offset += c.PageSize
	case c.PageSize > 0 && isKey(key, "[", "pgup"):
		t.offset = max(0, t.offset-c.PageSize)
	default:
		return
	}
	first := slices.IndexFunc(s.rows, func(r pluginRow) bool { return r.table == t })
	last := first
	for last < len(s.rows) && s.rows[last].table == t {
		last++
	}
	s.rows = slices.Replace(s.rows, first, last, t.rows()...)
	s.cursor = slices.IndexFunc(s.lines(width), func(r pluginRow) bool { return r.table == t })
	s.notice = ""
}
