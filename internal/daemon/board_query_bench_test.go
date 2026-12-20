package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

// boardQueryFixture splits visible tickets evenly across Open, Queued, Human
// review and Done, adds a secondary folder a tenth of that size, and keeps
// archived history out of the visible inventory.
func boardQueryFixture(visible, archived int) *Daemon {
	statuses := [...]ticket.Status{ticket.StatusOpen, ticket.StatusTodo, ticket.StatusHumanReview, ticket.StatusDone}
	team := &secondaryCatalog{source: web.TicketSourceInfo{ID: "team", Name: "Team", Path: "/team", Available: true},
		board: make(map[string]web.TicketInfo, visible/10)}
	d := &Daemon{
		tickets: make(map[string]*ticketState, visible+archived), waiting: map[string]waitingState{},
		running: map[string]context.CancelFunc{}, secondary: map[string]*secondaryCatalog{"team": team},
	}
	d.cfg.Store(&config.Config{})
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	title := func(i int) string {
		if i%100 == 0 {
			return fmt.Sprintf("Needle %d", i)
		}
		return fmt.Sprintf("Ticket %d", i)
	}
	add := func(id string, i int, status ticket.Status) {
		at := base.Add(time.Duration(i) * time.Minute)
		d.tickets[id] = &ticketState{modTime: at, ticket: &ticket.Ticket{
			ID: id, Body: "# " + title(i) + "\n\nBody text that the board never returns.", Status: status, Kontora: true,
			Created: &at, Path: fmt.Sprintf("/repos/project-%d", i%8), Agent: "pi",
		}}
	}
	for i := range visible {
		add(fmt.Sprintf("kon-%06d", i), i, statuses[i%len(statuses)])
	}
	for i := range archived {
		add(fmt.Sprintf("old-%06d", i), i, ticket.StatusArchived)
	}
	for i := range visible / 10 {
		at := base.Add(time.Duration(i) * time.Minute)
		id := fmt.Sprintf("team-%06d", i)
		team.board[id] = web.TicketInfo{ID: id, Source: "team", Title: title(i), Status: string(statuses[i%len(statuses)]),
			Path: "/repos/team", CreatedAt: &at, UpdatedAt: &at}
	}
	return d
}

func archiveQueryFixture() *Daemon {
	d := boardQueryFixture(450, 1900)
	cfg := &config.Config{Projects: make(map[string]config.Project)}
	for i := range 16 {
		name := fmt.Sprintf("project-%d", i)
		cfg.Projects[name] = config.Project{Path: "/repos/" + name}
	}
	d.cfg.Store(cfg)
	return d
}

func BenchmarkQueryArchive(b *testing.B) {
	d := archiveQueryFixture()
	b.ReportAllocs()
	for b.Loop() {
		page, err := d.QueryArchive(b.Context(), web.ArchiveQueryRequest{Limit: 50})
		if err != nil || len(page.Tickets) != 50 {
			b.Fatalf("got %d tickets, error: %v", len(page.Tickets), err)
		}
	}
}

func BenchmarkQueryArchiveBatch1900(b *testing.B) {
	d := archiveQueryFixture()
	req := web.ArchiveQueryRequest{Pages: 19}
	first, err := d.QueryArchive(b.Context(), req)
	if err != nil || len(first.Pages) != req.Pages {
		b.Fatalf("expected 19 archive pages, error: %v", err)
	}
	var revisions []string
	for _, page := range first.Pages {
		revisions = append(revisions, page.Revision)
	}
	for _, tc := range []struct {
		name      string
		revisions []string
	}{
		{"full", nil},
		{"unchanged", revisions},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req.Revisions = tc.revisions
			b.ReportAllocs()
			for b.Loop() {
				result, err := d.QueryArchive(b.Context(), req)
				if err != nil || len(result.Pages) != req.Pages || result.Pages[0].Unchanged != (tc.revisions != nil) {
					b.Fatalf("unexpected archive batch, error: %v", err)
				}
			}
		})
	}
}

func BenchmarkBoardReviewOpen(b *testing.B) {
	d := boardQueryFixture(1000, 4000)
	b.Run("card-pages", func(b *testing.B) {
		q := web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "human_review", Limit: 50}}}
		b.ReportAllocs()
		for b.Loop() {
			var ids []string
			for {
				page := d.QueryBoard(b.Context(), q).Windows[0]
				for _, row := range page.Tickets {
					if row.Source == "" {
						ids = append(ids, row.ID)
					}
				}
				q.Windows[0].Continue = page.Continue
				if page.Continue == "" {
					break
				}
			}
			if len(ids) != 250 {
				b.Fatalf("got %d reviews", len(ids))
			}
		}
	})
	b.Run("id-snapshot", func(b *testing.B) {
		q := web.BoardQueryRequest{View: "desktop"}
		b.ReportAllocs()
		for b.Loop() {
			if result := d.QueryBoardReviewIDs(b.Context(), q); len(result.IDs) != 250 {
				b.Fatalf("got %d reviews", len(result.IDs))
			}
		}
	})
}

func BenchmarkQueryBoard(b *testing.B) {
	windows := func(limit int) []web.BoardWindow {
		var out []web.BoardWindow
		for _, column := range []string{"open", "in_progress", "human_review", "done"} {
			out = append(out, web.BoardWindow{Column: column, Limit: limit})
		}
		return out
	}
	for _, size := range []int{200, 1000, 10000} {
		for _, tc := range []struct {
			name     string
			archived int
			query    web.BoardQueryRequest
		}{
			{"desktop", 0, web.BoardQueryRequest{View: "desktop", Windows: windows(50)}},
			{"sparse-search", 0, web.BoardQueryRequest{View: "desktop", Text: "needle", Windows: windows(50)}},
			{"counts-only", 0, web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{}}},
			{"archive-heavy", 4 * size, web.BoardQueryRequest{View: "desktop", Windows: windows(50)}},
		} {
			b.Run(fmt.Sprintf("tickets=%d/%s", size, tc.name), func(b *testing.B) {
				d := boardQueryFixture(size, tc.archived)
				ctx := context.Background()
				b.ReportAllocs()
				for b.Loop() {
					if res := d.QueryBoard(ctx, tc.query); res.Stale {
						b.Fatal("stale board")
					}
				}
			})
		}
	}
}
