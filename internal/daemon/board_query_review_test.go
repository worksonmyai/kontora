package daemon

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBoardReviewIDs(t *testing.T) {
	d := boardQueryFixture(0, 0)
	d.instanceName = "Local machine"
	d.cfg.Store(&config.Config{Projects: map[string]config.Project{"API": {Path: "/repos/server"}}})
	edge := time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC)
	before, later := edge.Add(-time.Minute), edge.Add(time.Hour)
	add := func(id, title, repo string, at *time.Time, edit func(*ticket.Ticket)) {
		tk := &ticket.Ticket{ID: id, Body: "# " + title, Path: repo, Status: ticket.StatusHumanReview,
			CompletedAt: at, Agent: "Pi", Kontora: true}
		if edit != nil {
			edit(tk)
		}
		d.installTicketLocked(id, &ticketState{ticket: tk})
	}
	add("newest", "Newest", "/repos/tools", &later, func(t *ticket.Ticket) { t.Agent = "other" })
	add("match", "Ready for review", "/repos/server", &edge, func(t *ticket.Ticket) { t.Parent, t.Attempt = "epic", 1 })
	add("read-only", "A read-only ticket", "/repos/server", &edge, func(t *ticket.Ticket) { t.Kontora = false })
	add("first", "Same title", "/repos/tools", &before, nil)
	add("second", "Same title", "/repos/tools", &before, func(t *ticket.Ticket) { t.Managed = &ticket.ManagedOwnership{} })
	add("no-date", "Undated", "", nil, nil)
	add("passive", "Hidden epic", "", &later, func(t *ticket.Ticket) { t.Kind = ticket.KindEpic })
	add("done", "Done", "", &later, func(t *ticket.Ticket) { t.Status = ticket.StatusDone })
	add("archived", "Old review", "", &later, func(t *ticket.Ticket) { t.Status = ticket.StatusArchived })
	for _, id := range []string{"match", "foreign"} {
		d.secondary["team"].board[id] = web.TicketInfo{ID: id, Source: "team", Status: "human_review", FinishedAt: &later}
	}

	desktop := web.BoardQueryRequest{View: "desktop"}
	phone := web.BoardQueryRequest{View: "phone-column", Column: "human_review", GroupBy: "project"}
	day := phone
	day.GroupBy, day.Day, day.TimeZone = "day", "2026-03-08", "America/New_York"
	token := func(value string) []web.BoardToken { return []web.BoardToken{{Value: value, Exact: true}} }
	filtered := phone
	filtered.Text, filtered.Source, filtered.ProjectPick, filtered.AgentPick = "ready", "primary", "API", "PI"
	filtered.Agent, filtered.Epic, filtered.Machine, filtered.Project = token("pi"), token("EPIC"), token("local machine"), token("API")
	filtered.Flags = []string{"scheduled", "retry"}
	filtered.Activity = []web.MillisRange{{From: new(edge.UnixMilli()), To: new(edge.UnixMilli())}}
	ordered := []string{"newest", "read-only", "match", "first", "second", "no-date"}
	for _, tc := range []struct {
		name   string
		query  web.BoardQueryRequest
		ids    []string
		groups []web.BoardGroup
	}{
		{"desktop", desktop, ordered, nil},
		{"project", phone, []string{"read-only", "match", "no-date", "newest", "first", "second"}, []web.BoardGroup{
			{Key: "project:API", Count: 2}, {Key: "project:", Count: 1}, {Key: "project:tools", Count: 3},
		}},
		{"local day", day, ordered, []web.BoardGroup{
			{Key: "today", Count: 3, Order: edge.UnixMilli()}, {Key: "yesterday", Count: 2, Order: edge.AddDate(0, 0, -1).UnixMilli()},
			{Key: "undated", Count: 1, Order: -1},
		}},
		{"combined filters", filtered, []string{"match"}, []web.BoardGroup{{Key: "project:API", Count: 1}}},
		{"secondary selected", web.BoardQueryRequest{View: "desktop", Source: "team"}, []string{}, nil},
		{"machine", web.BoardQueryRequest{View: "desktop", Machine: token("team")}, []string{}, nil},
		{"needs input", web.BoardQueryRequest{View: "desktop", NeedsInput: true}, []string{}, nil},
		{"waiting", web.BoardQueryRequest{View: "desktop", Flags: []string{"waiting"}}, ordered, nil},
		{"case sensitive project", web.BoardQueryRequest{View: "desktop", Project: token("api")}, []string{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, tc.query.Validate())
			got := d.QueryBoardReviewIDs(t.Context(), tc.query)
			assert.Equal(t, web.BoardReviewIDs{IDs: tc.ids, Groups: tc.groups}, got)
		})
	}
}

func TestBoardReviewOutcome(t *testing.T) {
	const final = "final_summary: Verified on disk\n"
	for _, tc := range []struct {
		name, status, fields string
		block                func(*Daemon)
		canComplete          bool
	}{
		{name: "fresh outcome", status: "human_review", fields: final, canComplete: true},
		{name: "stage summary only", status: "human_review", fields: "summary: Not an outcome\n"},
		{name: "moved", status: "done", fields: final},
		{name: "managed", status: "human_review", fields: final + "managed: {}\n"},
		{name: "running", status: "human_review", fields: final, block: func(d *Daemon) { d.running[reviewTestID] = func() {} }},
		{name: "transfer", status: "human_review", fields: final, block: func(d *Daemon) { d.transferBlocked = map[string]bool{reviewTestID: true} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			seedPluginEventTicket(h, d, reviewTestID, reviewTestTicket(h, "human_review", "final_summary: Stale\n"))
			h.writeTicket(reviewTestID+".md", reviewTestTicket(h, tc.status, tc.fields+"custom_key: edited\n"))
			if tc.block != nil {
				tc.block(d)
			}
			full, err := d.GetTicketDetail(reviewTestID)
			require.NoError(t, err)
			got, err := d.GetBoardReviewOutcome(t.Context(), reviewTestID)
			require.NoError(t, err)
			want := web.BoardReviewOutcome{ID: full.ID, Title: full.Title, Status: full.Status, CanControl: full.CanControl, ReviewRevision: full.ReviewRevision}
			if tc.status == "human_review" {
				want.FinalSummary = full.FinalSummary
			}
			require.Equal(t, want, got)
			require.Equal(t, tc.canComplete, got.ReviewRevision != "")
		})
	}
}

func TestBoardReviewOutcomeRequiresTrackedPrimaryFile(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	content := reviewTestTicket(h, "human_review", "final_summary: Outcome\n")
	path := h.writeTicket(reviewTestID+".md", content)
	_, err := d.GetBoardReviewOutcome(t.Context(), reviewTestID)
	require.ErrorIs(t, err, web.ErrTicketNotFound)
	seedPluginEventTicket(h, d, reviewTestID, content)
	_, err = d.GetBoardReviewOutcome(t.Context(), "other/"+reviewTestID)
	require.ErrorIs(t, err, web.ErrTicketNotFound)
	require.NoError(t, os.Remove(path))
	_, err = d.GetBoardReviewOutcome(t.Context(), reviewTestID)
	require.ErrorIs(t, err, web.ErrTicketNotFound)
	other := h.writeTicket("other.md", content)
	require.NoError(t, os.Symlink(other, path))
	got, err := d.GetBoardReviewOutcome(t.Context(), reviewTestID)
	require.Error(t, err)
	require.Empty(t, got)
}

func TestBoardReviewIDLimits(t *testing.T) {
	t.Run("matching IDs", func(t *testing.T) {
		d := boardQueryFixture(0, 0)
		q := web.BoardQueryRequest{View: "desktop"}
		for i := range boardReviewMaxIDs + 1 {
			id := fmt.Sprintf("review-%05d", i)
			d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Body: "# Review", Status: ticket.StatusHumanReview}})
		}
		assert.Equal(t, web.BoardReviewIDs{Paged: true}, d.QueryBoardReviewIDs(t.Context(), q))
		captured := d.captureBoard(t.Context(), &q, true)
		assert.True(t, captured.reviewsPaged)
		assert.Empty(t, captured.primary)

		filtered := q
		filtered.Text = "review-00001"
		assert.Equal(t, []string{"review-00001"}, d.QueryBoardReviewIDs(t.Context(), filtered).IDs)
		assert.Equal(t, web.BoardReviewIDs{Paged: true}, d.QueryBoardReviewIDs(t.Context(), q))

		show := d.tickets["review-00000"]
		show.ticket.Status = ticket.StatusDone
		d.installTicketLocked("review-00000", show)
		got := d.QueryBoardReviewIDs(t.Context(), q)
		require.Len(t, got.IDs, boardReviewMaxIDs)
		assert.Equal(t, "review-00001", got.IDs[0])
		assert.Equal(t, fmt.Sprintf("review-%05d", boardReviewMaxIDs), got.IDs[len(got.IDs)-1])
	})
	t.Run("distinct group bytes", func(t *testing.T) {
		d := boardQueryFixture(0, 0)
		q := web.BoardQueryRequest{View: "phone-column", Column: "human_review", GroupBy: "project"}
		path := "/" + strings.Repeat("a", boardReviewMaxBytes-len("project:")-2)
		for _, id := range []string{"a", "b", "c"} {
			d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Body: "# Review", Path: path, Status: ticket.StatusHumanReview}})
		}
		assert.Equal(t, web.BoardReviewIDs{Paged: true}, d.QueryBoardReviewIDs(t.Context(), q))
		d.removeTicketLocked("c")
		assert.Equal(t, []string{"a", "b"}, d.QueryBoardReviewIDs(t.Context(), q).IDs)
	})
}
