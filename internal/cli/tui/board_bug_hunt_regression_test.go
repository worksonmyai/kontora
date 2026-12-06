package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/web"
)

func bugHuntKey(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

func TestBugHuntV1AgentConfigIsBoundToDetailSelection(t *testing.T) {
	a := web.TicketInfo{ID: "a", Status: "todo"}
	b := web.TicketInfo{ID: "b", Status: "todo"}
	for _, next := range []web.TicketInfo{a, b} {
		t.Run(next.ID, func(t *testing.T) {
			src := &mockSource{connected: true, config: web.ConfigInfo{Agents: []string{"fast"}}, detail: a}
			m, _ := newModel(src).openDetail(a)
			model1, fetch := m.Update(bugHuntKey("g"))
			require.NotNil(t, fetch)
			m = model1.(model)
			model2, _ := m.Update(tea.KeyMsg{Type: tea.KeyEscape})
			m, _ = model2.(model).openDetail(next)
			result, mutation := m.Update(fetch())
			require.NotNil(t, mutation)
			result, _ = result.Update(mutation())
			assert.Equal(t, []string{"update:a"}, src.actions)
			assert.Equal(t, next.ID, result.(model).detail.ticket.ID)
			assert.Empty(t, result.(model).detail.agents)
		})
	}
}

func TestBugHuntV2AgentUpdateIsBoundToOriginalTicket(t *testing.T) {
	for _, failure := range []error{nil, assert.AnError} {
		name := "success"
		if failure != nil {
			name = "error"
		}
		t.Run(name, func(t *testing.T) {
			a := web.TicketInfo{ID: "a", Status: "todo", Agent: "fast", AgentOverride: true}
			b := web.TicketInfo{ID: "b", Status: "open"}
			src := &mockSource{connected: true, detail: a, updateErr: failure}
			m, _ := newModel(src).openDetail(a)
			m.detail.agents = []string{"", "fast", "slow"}
			state, update := m.Update(bugHuntKey("g"))
			require.NotNil(t, update)
			m, _ = state.(model).openDetail(b)
			state, _ = m.Update(update())
			m = state.(model)
			require.Equal(t, b.ID, m.detail.ticket.ID)
			assert.NoError(t, m.detail.err)
			_, pause := m.Update(bugHuntKey("p"))
			require.NotNil(t, pause)
			pause()
			assert.Equal(t, []string{"update:a", "pause:b"}, src.actions)
		})
	}
}

func TestBugHuntV3BoardSelectionSurvivesReorder(t *testing.T) {
	src := &mockSource{connected: true}
	m := newModel(src)
	a := web.TicketInfo{ID: "a", Status: "todo"}
	b := web.TicketInfo{ID: "b", Status: "todo"}
	c := web.TicketInfo{ID: "c", Status: "todo"}
	m.list.setTickets([]web.TicketInfo{a, b, c}, 0)
	m.list.rowIdx = 1
	state, pause := m.Update(bugHuntKey("p"))
	a.Status = "open"
	state, _ = state.Update(taskUpdatedMsg{Type: "ticket_updated", Ticket: a})
	m = state.(model)
	require.NotNil(t, m.list.selected())
	assert.Equal(t, "b", m.list.selected().ID)
	// Selected ticket itself moves, leaving an earlier status column behind.
	b.Status = "paused"
	state, _ = m.Update(ticketsRefreshedMsg{tickets: []web.TicketInfo{a, b, c}})
	m = state.(model)
	require.NotNil(t, m.list.selected())
	assert.Equal(t, "b", m.list.selected().ID)
	pause()
	assert.Equal(t, []string{"pause:b"}, src.actions)
}

func TestBugHuntV4CreateAllowsOnlyOnePendingSubmit(t *testing.T) {
	src := &mockSource{connected: true, createErr: assert.AnError}
	m := newModel(src)
	state, open := m.Update(bugHuntKey("n"))
	state, _ = state.Update(open())
	m = state.(model)
	m.create.fields[fieldTitle].SetValue("New ticket")
	m.create.fields[fieldPath].SetValue("/repo")
	enter := tea.KeyMsg{Type: tea.KeyEnter}
	state, submit := m.Update(enter)
	require.NotNil(t, submit)
	state, duplicate := state.Update(enter)
	assert.Nil(t, duplicate)
	state, _ = state.Update(submit())
	assert.ErrorIs(t, state.(model).create.err, assert.AnError)
	require.Equal(t, viewCreate, state.(model).view)
	assert.Equal(t, []string{"create:New ticket"}, src.actions)
	src.createErr = nil
	state, retry := state.Update(enter)
	require.NotNil(t, retry)
	state, _ = state.Update(retry())
	assert.Equal(t, viewList, state.(model).view)
	assert.Equal(t, []string{"create:New ticket", "create:New ticket"}, src.actions)
}

func TestBugHuntV5BoardLayoutUsesTerminalCellWidths(t *testing.T) {
	m := newListModel()
	m.width = 59
	wideStatus := strings.Repeat("進捗", 10)
	m.customStatuses = []string{wideStatus}
	m.setTickets([]web.TicketInfo{
		{ID: "wide", Title: strings.Repeat("編輯", 10), Status: "todo"},
		{ID: "emoji", Title: strings.Repeat("👩🏽‍💻", 10), Status: "open"},
		{ID: "cluster", Title: strings.Repeat("e\u0301", 30), Status: wideStatus},
	}, 0)
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	for _, line := range []string{lines[2], lines[4], lines[5], lines[6], lines[7]} {
		parts := strings.Split(line, " │ ")
		require.Len(t, parts, len(m.columns), line)
		for _, part := range parts {
			assert.Equal(t, m.columnWidth(), lipgloss.Width(part), part)
		}
		assert.LessOrEqual(t, lipgloss.Width(line), m.width)
	}
	assert.Equal(t, "👩🏽‍💻…", truncateStr("👩🏽‍💻👩🏽‍💻", 3))
	assert.Equal(t, "e\u0301…", truncateStr("e\u0301界", 2))
}

func TestBugHuntV6FilterAcceptsUnicodeAndDeletesGraphemes(t *testing.T) {
	m := newListModel()
	m.setTickets([]web.TicketInfo{{ID: "found", Title: "Café 👩🏽‍💻", Status: "open"}}, 0)
	m, _ = m.Update(bugHuntKey("/"))
	m, _ = m.Update(bugHuntKey("café"))
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace})
	m, _ = m.Update(bugHuntKey("👩🏽‍💻"))
	assert.Equal(t, "café 👩🏽‍💻", m.filter)
	require.NotNil(t, m.selected())
	assert.Equal(t, "found", m.selected().ID)
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	assert.Equal(t, "café ", m.filter)
	m, _ = m.Update(bugHuntKey("e\u0301"))
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	assert.Equal(t, "café ", m.filter)
}
