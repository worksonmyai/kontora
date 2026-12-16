package daemon

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBoardContinuationAfterWindowChange(t *testing.T) {
	row := func(id string) boardRow {
		return boardRow{source: "primary", info: web.TicketInfo{ID: id, Title: id, Status: "open", Kontora: true, CanControl: true}}
	}
	q := web.BoardQueryRequest{View: "phone-column", Column: "open", GroupBy: "project",
		Windows: []web.BoardWindow{{Column: ":eligible", Limit: 1}}, Excluded: []string{"a", "b", "nonmatching"}}
	query := func(rows ...boardRow) web.BoardQueryResponse {
		res := web.BoardQueryResponse{
			Columns: map[string]web.BoardCount{}, SourceCounts: map[string]int{}, BoardActivity: newBoardActivity(0),
			Facets: map[string]map[string]int{"project": {}, "agent": {}, "machine": {}, "epic": {}, "is": {}, "project_pick": {}},
		}
		filterBoardRows(q, &res, rows, map[string]bool{"open": true, "human_review": true}, nil, func(r *boardRow) web.TicketInfo { return r.info })
		return res
	}

	first := query(row("a"), row("b"))
	require.NotEmpty(t, first.Windows[0].Continue)
	assert.Equal(t, 2, first.Eligible)
	assert.ElementsMatch(t, []string{"a", "b"}, first.EligibleExcluded)
	q.Windows[0].Continue = first.Windows[0].Continue
	q.Excluded = []string{"b"}
	require.NoError(t, q.Validate())
	same := query(row("a"), row("b"))
	require.Len(t, same.Windows, 1)
	assert.Equal(t, "b", same.Windows[0].Tickets[0].ID)
	assert.Equal(t, []string{"b"}, same.EligibleExcluded)

	for _, tc := range []struct {
		name string
		rows []boardRow
	}{
		{"removed before offset", []boardRow{row("b")}},
		{"same count, different membership", []boardRow{row("b"), row("c")}},
		{"added before offset", []boardRow{row("0"), row("a"), row("b")}},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.True(t, query(tc.rows...).Stale) })
	}

	q = web.BoardQueryRequest{View: "phone-column", Column: "human_review", GroupBy: "project",
		Windows: []web.BoardWindow{{Column: "human_review", Limit: 1}}}
	a, b := row("a"), row("b")
	a.info.Status, b.info.Status = q.Column, q.Column
	a.info.Path, b.info.Path = "/repos/zeta", "/repos/alpha"
	review := query(a, b)
	require.Len(t, review.Windows, 1)
	require.Equal(t, []string{"project:zeta"}, review.Windows[0].TicketGroups)
	require.NotEmpty(t, review.Windows[0].Continue)
	q.Windows[0].Continue = review.Windows[0].Continue
	next := query(a, b)
	require.Len(t, next.Windows, 1)
	require.Equal(t, []string{"project:alpha"}, next.Windows[0].TicketGroups)

	// Group counts and column order do not change when the two tickets swap groups.
	a.info.Path, b.info.Path = b.info.Path, a.info.Path
	assert.True(t, query(a, b).Stale)

	q = web.BoardQueryRequest{View: "phone-home", Text: "custom runner", Windows: []web.BoardWindow{{Column: ":results", Limit: 1}}}
	runner := boardRow{source: "primary", info: web.TicketInfo{ID: "runner", Title: "Custom runner", Status: "custom", Kontora: true, ExecutionActive: true}}
	home := query(row("a"), runner)
	assert.Equal(t, 1, home.Columns[":progress"].Total)
	assert.Zero(t, home.Columns["in_progress"].Total)
}
