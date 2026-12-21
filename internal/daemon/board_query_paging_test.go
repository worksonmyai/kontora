package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBoardContinuationAfterWindowChange(t *testing.T) {
	row := func(id string) boardCandidate {
		return boardCandidate{source: "primary", info: web.TicketInfo{ID: id, Title: id, Status: "open", Kontora: true, CanControl: true}}
	}
	q := web.BoardQueryRequest{View: "phone-column", Column: "open", GroupBy: "project",
		Windows: []web.BoardWindow{{Column: ":eligible", Limit: 1}}, Excluded: []string{"a", "b", "nonmatching"}}
	query := func(rows ...boardCandidate) web.BoardQueryResponse {
		res := web.BoardQueryResponse{
			Columns: map[string]web.BoardCount{}, SourceCounts: map[string]int{}, BoardActivity: newBoardActivity(0),
			Facets: map[string]map[string]int{"project": {}, "agent": {}, "machine": {}, "epic": {}, "is": {}, "project_pick": {}},
		}
		candidates := func(yield func(*boardCandidate) bool) {
			for i := range rows {
				if !yield(&rows[i]) {
					return
				}
			}
		}
		filterBoardRows(t.Context(), q, &res, time.Now(), len(rows), candidates, map[string]bool{"open": true, "human_review": true}, nil, nil,
			func(r *boardRow) web.TicketInfo { return web.TicketInfo{ID: r.id} })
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
		rows []boardCandidate
	}{
		{"removed before offset", []boardCandidate{row("b")}},
		{"same count, different membership", []boardCandidate{row("b"), row("c")}},
		{"added before offset", []boardCandidate{row("0"), row("a"), row("b")}},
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
	runner := boardCandidate{source: "primary", info: web.TicketInfo{ID: "runner", Title: "Custom runner", Status: "custom", Kontora: true, ExecutionActive: true}}
	home := query(row("a"), runner)
	assert.Equal(t, 1, home.Columns[":progress"].Total)
	assert.Zero(t, home.Columns["in_progress"].Total)

	q = web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "open", Limit: 1}}}
	a, b = row("a"), row("b")
	a.info.Title, b.info.Title = "σ", "ς"
	unicodePage := query(a, b).Windows[0]
	assert.Equal(t, "b", unicodePage.Tickets[0].ID)
	q.Windows[0].Continue = unicodePage.Continue
	assert.Equal(t, "a", query(a, b).Windows[0].Tickets[0].ID)
}

func TestBoardQueryGraphSelection(t *testing.T) {
	h := newHarness(t)
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: cardProgressGraph()}
	d := h.newDaemon(h.cfg)
	for _, tc := range []struct {
		status ticket.Status
		want   []string
	}{
		{ticket.StatusOpen, []string{"write"}},
		{ticket.StatusHumanReview, []string{"done", "stop", "write"}},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			ids := []string{"done", "stop", "write"}
			for _, id := range ids {
				d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Kontora: true, Status: tc.status,
					Pipeline: "graph", Stage: id, GraphState: &ticket.GraphState{ExecutionID: "saved"}}})
			}
			q := web.BoardQueryRequest{View: "phone-column", Column: string(tc.status), GroupBy: "project", Excluded: ids,
				Windows: []web.BoardWindow{{Column: ":eligible", Limit: 1}}}
			var got []string
			for {
				require.NoError(t, q.Validate())
				res := d.QueryBoard(t.Context(), q)
				require.Equal(t, len(ids), res.Total)
				assert.Equal(t, len(tc.want), res.Eligible)
				assert.ElementsMatch(t, tc.want, res.EligibleExcluded)
				require.Len(t, res.Windows, 1)
				page := res.Windows[0]
				require.Len(t, page.Tickets, 1)
				got = append(got, page.Tickets[0].ID)
				if page.Continue == "" {
					break
				}
				q.Windows[0].Continue = page.Continue
			}
			assert.ElementsMatch(t, tc.want, got)
		})
	}
}

func TestBoardQueryMixedSourcePagingAndInvalidation(t *testing.T) {
	d := boardQueryFixture(40, 20)
	team := d.secondary["team"]
	cfg := d.config()
	q := web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "open", Limit: 100}}}
	all := d.QueryBoard(t.Context(), q)
	require.Len(t, all.Windows, 1)
	key := func(row web.TicketInfo) string { return row.Source + "/" + row.ID }
	var want []string
	for _, row := range all.Windows[0].Tickets {
		want = append(want, key(row))
		if row.Source == "team" {
			assert.Equal(t, team.board[row.ID], row, "a secondary card comes from the captured generation")
		} else {
			assert.Equal(t, d.buildTicketInfo(cfg, d.tickets[row.ID], false), row, "a primary card is built from the ticket")
		}
	}
	require.Len(t, want, 11)
	assert.Contains(t, want, "team/team-000000")

	page := func(cursor string) web.BoardPage {
		q := web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "open", Limit: 4, Continue: cursor}}}
		require.NoError(t, q.Validate())
		res := d.QueryBoard(t.Context(), q)
		require.False(t, res.Stale)
		return res.Windows[0]
	}
	var got []string
	var cursors []string
	for cursor := ""; ; {
		p := page(cursor)
		for _, row := range p.Tickets {
			got = append(got, key(row))
		}
		if p.Continue == "" {
			break
		}
		cursor = p.Continue
		cursors = append(cursors, cursor)
	}
	assert.Equal(t, want, got, "paged results match one large page")

	srv, err := web.New(d, web.NewSSEBroker(), "127.0.0.1", 0, "", nil, "", slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	stale := func(cursor string) bool {
		body, err := json.Marshal(web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "open", Limit: 4, Continue: cursor}}})
		require.NoError(t, err)
		resp, err := http.Post("http://"+srv.Addr()+"/api/board/query", "application/json", bytes.NewReader(body))
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Contains(t, []int{http.StatusOK, http.StatusConflict}, resp.StatusCode)
		return resp.StatusCode == http.StatusConflict
	}
	// A change that keeps every identity and position keeps the cursor valid.
	d.mu.Lock()
	ts := d.tickets["kon-000000"]
	ts.ticket.Agent = "claude"
	d.installTicketLocked("kon-000000", ts)
	d.mu.Unlock()
	assert.False(t, stale(cursors[0]))

	original := team.board
	next := maps.Clone(original)
	newest := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	next["team-new"] = web.TicketInfo{ID: "team-new", Source: "team", Title: "New", Status: "open", CreatedAt: &newest}
	d.secondaryMu.Lock()
	team.board = next
	d.secondaryMu.Unlock()
	assert.True(t, stale(cursors[0]), "a new secondary generation reorders identities")

	d.secondaryMu.Lock()
	team.board = original
	d.secondaryMu.Unlock()
	assert.False(t, stale(cursors[0]))
	d.mu.Lock()
	d.removeTicketLocked("kon-000000")
	d.mu.Unlock()
	assert.True(t, stale(cursors[0]), "a removed primary ticket reorders identities")
}

func TestBoardQueryServerPagingAndRecovery(t *testing.T) {
	d := boardQueryFixture(1, 0)
	source := web.TicketSourceInfo{ID: "server-studio", Kind: "server", Name: "Studio", InstanceColor: "mauve", Available: true}
	const id = "kon-000000"
	card := d.buildTicketInfo(d.config(), d.tickets[id], false)
	card.Source = "team"
	d.secondary["team"].board[id] = card
	card.Source = source.ID
	d.publishRemote(source, map[string]web.TicketInfo{id: card})

	q := web.BoardQueryRequest{View: "phone-column", Column: "open", GroupBy: "project",
		Windows: []web.BoardWindow{{Column: "open", Limit: 1}, {Column: ":eligible", Limit: 10}}}
	var cursor string
	for i, want := range []string{"", source.ID, "team"} {
		require.NoError(t, q.Validate())
		res := d.QueryBoard(t.Context(), q)
		require.False(t, res.Stale)
		assert.Contains(t, res.Sources, source)
		assert.Equal(t, map[string]int{"primary": 1, "team": 1, source.ID: 1}, res.SourceCounts)
		require.Len(t, res.Windows, 2)
		page := res.Windows[0]
		assert.Equal(t, 3, page.Total)
		require.Len(t, page.Tickets, 1)
		assert.Equal(t, id, page.Tickets[0].ID)
		assert.Equal(t, want, page.Tickets[0].Source)
		require.Len(t, res.Windows[1].Tickets, 1)
		assert.Empty(t, res.Windows[1].Tickets[0].Source, "bulk actions stay local")
		if i == 0 {
			cursor = page.Continue
			require.NotEmpty(t, cursor)
		}
		q.Windows[0].Continue = page.Continue
	}
	assert.Empty(t, q.Windows[0].Continue)

	source.Available, source.Error = false, "Disconnected"
	d.publishRemote(source, nil)
	q.Windows[0].Continue = cursor
	assert.True(t, d.QueryBoard(t.Context(), q).Stale)
	q.Windows[0].Continue = ""
	offline := d.QueryBoard(t.Context(), q)
	assert.Contains(t, offline.Sources, source)
	assert.Equal(t, 2, offline.Total)
	assert.Zero(t, offline.SourceCounts[source.ID])
	assert.NotContains(t, offline.Facets["machine"], "studio")

	source.Available, source.Error = true, ""
	card.Title = "After reconnect"
	d.publishRemote(source, map[string]web.TicketInfo{id: card})
	q.Source = source.ID
	recovered := d.QueryBoard(t.Context(), q)
	assert.Equal(t, 1, recovered.Columns["open"].Unfiltered)
	assert.Equal(t, []web.TicketInfo{card}, recovered.Windows[0].Tickets)
	assert.Zero(t, recovered.Eligible)
	assert.Equal(t, []web.TicketSourceInfo{d.secondary["team"].source}, d.ListTicketSources())
}

func TestBoardRowStorageIgnoresArchive(t *testing.T) {
	for _, archived := range []int{0, 400} {
		d := boardQueryFixture(100, archived)
		snapshot := d.captureBoard(t.Context(), &web.BoardQueryRequest{}, false)
		assert.Len(t, snapshot.primary, 100)
		assert.Equal(t, 110, snapshot.visible)
	}
}
