package daemon

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBoardConfigRevision(t *testing.T) {
	d := &Daemon{initialConfigRevision: 10}
	for _, revision := range []int64{0, 11} {
		d.cfg.Store(&config.Config{RuntimeRevision: revision})
		assert.Equal(t, d.GetConfig().Revision, d.ConfigRevision())
	}
}

func TestBoardQueryActivityParity(t *testing.T) {
	d := &Daemon{
		tickets: map[string]*ticketState{},
		running: map[string]context.CancelFunc{"running": nil, "building": nil},
		waiting: map[string]waitingState{
			"running": {}, "building": {}, "parked": {}, "paused": {},
			"passive": {}, "archived": {}, "hidden": {}, "external": {},
		},
		secondary: map[string]*secondaryCatalog{
			"team": {source: web.TicketSourceInfo{ID: "team", Available: true}, board: map[string]web.TicketInfo{
				"remote": {ID: "remote", Source: "team", Status: "in_progress", Agent: "remote", Kontora: true, ExecutionActive: true, WaitingForInput: true},
			}},
		},
	}
	d.cfg.Store(&config.Config{DefaultAgent: "default", Statuses: []string{"building", "parked"}})
	for _, tk := range []ticket.Ticket{
		{ID: "running", Kontora: true, Status: ticket.StatusInProgress},
		{ID: "building", Kontora: true, Status: "building", RunningStatus: "building", Agent: "worker"},
		{ID: "removed-status", Kontora: true, Status: "testing", RunningStatus: "testing"},
		{ID: "parked", Kontora: true, Status: "parked"},
		{ID: "todo", Kontora: true, Status: ticket.StatusTodo},
		{ID: "paused", Kontora: true, Status: ticket.StatusPaused},
		{ID: "done", Kontora: true, Status: ticket.StatusDone},
		{ID: "passive", Kontora: true, Status: ticket.StatusInProgress, Kind: ticket.KindEpic},
		{ID: "archived", Kontora: true, Status: ticket.StatusArchived},
		{ID: "hidden", Kontora: true, Status: "unknown"},
		{ID: "external", Status: ticket.StatusInProgress},
	} {
		d.installTicketLocked(tk.ID, &ticketState{ticket: &tk})
	}

	activity := d.BoardActivity()
	require.Equal(t, web.BoardActivity{
		StatusCounts:     map[string]int{"in_progress": 3, "todo": 1, "paused": 1, "done": 1, "needsInput": 4},
		RunningAgents:    2,
		AgentRunning:     map[string]int{"default": 2, "worker": 1},
		GlobalNeedsInput: 2,
	}, activity)
	for _, tc := range []struct {
		name  string
		query web.BoardQueryRequest
		total int
	}{
		{"all sources", web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "in_progress", Limit: 1}}}, 9},
		{"secondary only", web.BoardQueryRequest{View: "desktop", Source: "team"}, 1},
		{"waiting", web.BoardQueryRequest{View: "phone-home", NeedsInput: true}, 2},
		{"custom column", web.BoardQueryRequest{View: "phone-column", Column: "building", GroupBy: "project"}, 1},
		{"no matches", web.BoardQueryRequest{View: "desktop", Text: "no such ticket"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, tc.query.Validate())
			result := d.QueryBoard(t.Context(), tc.query)
			assert.Equal(t, tc.total, result.Total)
			assert.Equal(t, activity, result.BoardActivity)
		})
	}
}
