package daemon

import (
	"context"
	"fmt"
	"runtime"
	"slices"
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
		d.installTicketLocked(id, &ticketState{modTime: at, ticket: &ticket.Ticket{
			ID: id, Body: "# " + title(i) + "\n\nBody text that the board never returns.", Status: status, Kontora: true,
			Created: &at, Path: fmt.Sprintf("/repos/project-%d", i%8), Agent: "pi",
		}})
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

func BenchmarkBoardSelectiveCapture(b *testing.B) {
	for _, name := range []string{"failed-today", "plugin-waits", "oversized-reviews"} {
		b.Run(name, func(b *testing.B) {
			d := boardQueryFixture(0, 0)
			now := time.Now()
			cfg := &config.Config{Pipelines: map[string]config.PipelineDefinition{
				"wait": {Graph: &config.WorkflowGraph{Version: 2, Entry: "wait", Nodes: []config.WorkflowNode{{ID: "wait", Type: "wait", Mode: "example/check"}}}},
			}}
			d.cfg.Store(cfg)
			history := make([]ticket.HistoryEntry, 256)
			for i := range history {
				history[i].CompletedAt = &now
			}
			wait := &ticket.Ticket{Pipeline: "wait", Status: ticket.StatusPaused}
			fingerprint, err := workflowFingerprint(cfg, wait, cfg.Pipelines["wait"].Graph)
			if err != nil {
				b.Fatal(err)
			}
			for i := range boardReviewMaxIDs + 1 {
				tk := &ticket.Ticket{ID: fmt.Sprintf("ticket-%05d", i), Status: ticket.StatusHumanReview}
				switch name {
				case "failed-today":
					tk.History = history
				case "plugin-waits":
					tk.Status, tk.Pipeline, tk.Stage = ticket.StatusPaused, "wait", "wait"
					tk.GraphState = &ticket.GraphState{DefinitionFingerprint: fingerprint, Wait: &ticket.WorkflowWait{
						Kind: "example/check", Phase: "pending", Deadline: now.Add(time.Hour),
					}}
				}
				d.installTicketLocked(tk.ID, &ticketState{ticket: tk, modTime: now})
			}
			q := web.BoardQueryRequest{View: "desktop", Text: "no such ticket", Windows: []web.BoardWindow{{Column: ":results", Limit: 1}}}
			if name == "failed-today" {
				q.Flags = []string{"failed-today"}
			}
			var holds []time.Duration
			b.ReportAllocs()
			for b.Loop() {
				if name == "oversized-reviews" {
					if !d.QueryBoardReviewIDs(b.Context(), web.BoardQueryRequest{View: "desktop"}).Paged {
						b.Fatal("oversized reviews must use pages")
					}
					continue
				}
				res := d.queryBoard(b.Context(), q, func(lockedAt time.Time) {
					holds = append(holds, time.Since(lockedAt))
				})
				if res.Total != 0 {
					b.Fatalf("got %d matches", res.Total)
				}
			}
			reportBoardBenchPercentiles(b, "lock", holds)
		})
	}
}

func BenchmarkBoardConcurrentWriter(b *testing.B) {
	for _, size := range []int{2332, 10000, 100000} {
		b.Run(fmt.Sprintf("tickets=%d", size), func(b *testing.B) {
			before := boardBenchHeap()
			archived := size / 5
			d := boardQueryFixture(size-archived, archived)
			retained := float64(boardBenchHeap()) - float64(before)
			q := web.BoardQueryRequest{View: "desktop", Windows: []web.BoardWindow{{Column: "open", Limit: 50},
				{Column: "in_progress", Limit: 50}, {Column: "human_review", Limit: 50}, {Column: "done", Limit: 50}}}
			var holds, queries []time.Duration
			stop := make(chan struct{})
			writerSamples := make(chan []time.Duration, 1)
			go func() {
				ticker := time.NewTicker(time.Millisecond)
				defer ticker.Stop()
				const id = "kon-000000"
				var waits []time.Duration
				for {
					select {
					case <-stop:
						writerSamples <- waits
						return
					case <-ticker.C:
						start := time.Now()
						d.mu.Lock()
						waits = append(waits, time.Since(start))
						state := *d.tickets[id]
						changed := *state.ticket
						changed.Attempt ^= 1
						state.ticket = &changed
						d.installTicketLocked(id, &state)
						d.mu.Unlock()
					}
				}
			}()
			b.ReportAllocs()
			for b.Loop() {
				start := time.Now()
				result := d.queryBoard(b.Context(), q, func(lockedAt time.Time) {
					holds = append(holds, time.Since(lockedAt))
				})
				queries = append(queries, time.Since(start))
				if result.Stale || len(result.Windows) != len(q.Windows) {
					b.Error("incomplete board query")
					break
				}
			}
			close(stop)
			b.ReportMetric(retained, "retained-B")
			reportBoardBenchPercentiles(b, "lock", holds)
			reportBoardBenchPercentiles(b, "query", queries)
			reportBoardBenchPercentiles(b, "writer-wait", <-writerSamples)
		})
	}
}

func boardBenchHeap() uint64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

func reportBoardBenchPercentiles(b *testing.B, label string, samples []time.Duration) {
	if len(samples) == 0 {
		return
	}
	slices.Sort(samples)
	for _, p := range []int{95, 99} {
		index := (len(samples)*p+99)/100 - 1
		b.ReportMetric(float64(samples[index].Nanoseconds()), fmt.Sprintf("%s-p%d-ns", label, p))
	}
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
