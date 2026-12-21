package daemon

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBoardCardState(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	week := now.Add(-7 * 24 * time.Hour)
	older := week.Add(-time.Millisecond)
	for _, tc := range []struct {
		name string
		info web.TicketInfo
		want string
	}{
		{"live question", web.TicketInfo{Status: "paused", Kontora: true, ExecutionActive: true, WaitingForInput: true}, "waiting"},
		{"remote question", web.TicketInfo{Source: "team", Status: "in_progress", Kontora: true, ExecutionActive: true, WaitingForInput: true}, "running"},
		{"active todo", web.TicketInfo{Status: "todo", ExecutionActive: true}, "running"},
		{"active paused", web.TicketInfo{Status: "paused", ExecutionActive: true}, "running"},
		{"draft", web.TicketInfo{Status: "open"}, "open"},
		{"scheduled", web.TicketInfo{Status: "open", ScheduledAt: now.Format(time.RFC3339)}, "scheduled"},
		{"queued", web.TicketInfo{Status: "todo"}, "queued"},
		{"paused", web.TicketInfo{Status: "paused"}, "paused"},
		{"inactive", web.TicketInfo{Status: "in_progress", WaitingForInput: true, Kontora: true}, "idle"},
		{"no review date", web.TicketInfo{Status: "human_review"}, "review"},
		{"exactly seven days", web.TicketInfo{Status: "human_review", FinishedAt: &week, UpdatedAt: &older}, "review"},
		{"older than seven days", web.TicketInfo{Status: "human_review", FinishedAt: &older, UpdatedAt: &now}, "stale"},
		{"updated fallback", web.TicketInfo{Status: "human_review", UpdatedAt: &older}, "stale"},
		{"created fallback", web.TicketInfo{Status: "human_review", CreatedAt: &older}, "stale"},
		{"done", web.TicketInfo{Status: "done", ExecutionActive: true}, "done"},
		{"missing target", web.TicketInfo{Status: "done", Branch: "topic", MergeState: "merged"}, "done"},
		{"missing branch", web.TicketInfo{Status: "done", MergeTarget: "main", MergeState: "unmerged"}, "done"},
		{"unknown merge state", web.TicketInfo{Status: "done", Branch: "topic", MergeTarget: "main", MergeState: "unknown"}, "done"},
		{"merged", web.TicketInfo{Status: "done", Branch: "topic", MergeTarget: "main", MergeState: "merged"}, "merged"},
		{"unmerged", web.TicketInfo{Status: "done", Branch: "topic", MergeTarget: "main", MergeState: "unmerged"}, "unmerged"},
		{"cancelled", web.TicketInfo{Status: "cancelled", ExecutionActive: true}, "cancelled"},
		{"custom", web.TicketInfo{Status: "custom"}, "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, boardCardState(&tc.info, boardNeedsInput(tc.info), now))
		})
	}
}

func TestBoardQueryFilteredStates(t *testing.T) {
	d := boardQueryFixture(0, 0)
	now := time.Now()
	for _, info := range []web.TicketInfo{
		{ID: "draft", Status: "open"},
		{ID: "scheduled", Status: "open", ScheduledAt: now.Format(time.RFC3339)},
		{ID: "filtered", Status: "open", Title: "unrelated"},
		{ID: "old", Status: "human_review", FinishedAt: new(now.Add(-8 * 24 * time.Hour))},
		{ID: "recent", Status: "human_review", FinishedAt: &now},
		{ID: "cancelled", Status: "cancelled"},
	} {
		info.Source = "team"
		if info.Title == "" {
			info.Title = "matching"
		}
		d.secondary["team"].board[info.ID] = info
	}
	q := web.BoardQueryRequest{View: "desktop", Text: "matching", Windows: []web.BoardWindow{{Column: "open", Limit: 1}}}
	require.NoError(t, q.Validate())
	res := d.QueryBoard(t.Context(), q)
	assert.Equal(t, 3, res.Columns["open"].Unfiltered)
	assert.Equal(t, map[string]int{"open": 1, "scheduled": 1}, res.Columns["open"].States)
	assert.Equal(t, map[string]int{"stale": 1, "review": 1}, res.Columns["human_review"].States)
	assert.Equal(t, 1, res.Columns["cancelled"].Total)
	assert.Nil(t, res.Columns["cancelled"].States)

	q.View = "phone-home"
	q.Windows = []web.BoardWindow{{Column: ":results", Limit: 1}}
	for _, tc := range []struct{ pick, want string }{{"stale", "old"}, {"scheduled", "scheduled"}} {
		q.StatePick = tc.pick
		require.NoError(t, q.Validate())
		page := d.QueryBoard(t.Context(), q).Windows[0]
		require.Equal(t, 1, page.Total)
		assert.Equal(t, tc.want, page.Tickets[0].ID)
	}
	q.StatePick = "unknown"
	assert.Error(t, q.Validate())
}

func TestBoardQueryStatePages(t *testing.T) {
	d := boardQueryFixture(0, 0)
	d.installTicketLocked("question", &ticketState{ticket: &ticket.Ticket{ID: "question", Status: ticket.StatusInProgress, Kontora: true}})
	d.waiting["question"] = waitingState{Since: time.Now()}
	primary := &ticket.Ticket{ID: "pending", Status: ticket.StatusDone, Path: "/repo", Branch: "topic"}
	d.installTicketLocked(primary.ID, &ticketState{ticket: primary})
	inputs, ok := d.mergeInputs(primary)
	require.True(t, ok)
	d.mergeStates = map[string]mergeStateEntry{primary.ID: {inputs: inputs, value: mergeStateResult{state: "unmerged", target: "main"}}}
	for _, info := range []web.TicketInfo{
		{ID: "idle", Status: "in_progress"},
		{ID: "paused", Status: "paused"},
		{ID: "queued", Status: "todo"},
		{ID: "run", Status: "in_progress", ExecutionActive: true},
		{ID: "active-todo", Status: "todo", ExecutionActive: true},
		{ID: "active-paused", Status: "paused", ExecutionActive: true},
		{ID: "a-merged", Status: "done", Branch: "feature", MergeTarget: "main", MergeState: "merged"},
		{ID: "b-no-branch", Status: "done", MergeTarget: "main", MergeState: "unmerged"},
		{ID: "c-no-target", Status: "done", Branch: "feature", MergeState: "merged"},
		{ID: "done", Status: "done"},
	} {
		info.Source = "team"
		d.secondary["team"].board[info.ID] = info
	}
	for _, tc := range []struct {
		view, column string
		states       map[string]int
		ids          []string
	}{
		{"desktop", "in_progress", map[string]int{"waiting": 1, "running": 3, "queued": 1, "paused": 1, "idle": 1},
			[]string{"question", "active-paused", "active-todo", "run", "queued", "paused", "idle"}},
		{"desktop", "done", map[string]int{"unmerged": 1, "done": 3, "merged": 1},
			[]string{"pending", "b-no-branch", "c-no-target", "done", "a-merged"}},
		{"phone-home", "in_progress", map[string]int{"waiting": 1, "running": 3, "queued": 1, "paused": 1, "idle": 1},
			[]string{"idle", "question", "run", "active-paused", "paused", "active-todo", "queued"}},
		{"phone-home", ":progress", nil, []string{"active-paused", "active-todo", "run", "paused", "queued", "idle"}},
		{"phone-column", "in_progress", nil,
			[]string{"idle", "question", "run", "active-paused", "paused", "active-todo", "queued"}},
		{"phone-column", "done", nil,
			[]string{"a-merged", "b-no-branch", "c-no-target", "done", "pending"}},
	} {
		t.Run(tc.view+"/"+tc.column, func(t *testing.T) {
			q := web.BoardQueryRequest{View: tc.view, Windows: []web.BoardWindow{{Column: tc.column, Limit: 2}}}
			if tc.view == "phone-column" {
				q.Column, q.GroupBy = tc.column, "project"
			}
			var ids []string
			for {
				require.NoError(t, q.Validate())
				res := d.QueryBoard(t.Context(), q)
				require.Len(t, res.Windows, 1)
				assert.Equal(t, tc.states, res.Columns[tc.column].States)
				page := res.Windows[0]
				for _, row := range page.Tickets {
					ids = append(ids, row.ID)
				}
				if page.Continue == "" {
					break
				}
				require.Less(t, len(ids), len(tc.ids))
				q.Windows[0].Continue = page.Continue
			}
			assert.Equal(t, tc.ids, ids)
		})
	}
}
