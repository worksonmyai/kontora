package daemon

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

// Compare the primary indexes with an independent full scan, including targets
// that have no primary row of their own.
func assertTicketIndexesMatchScan(t *testing.T, d *Daemon) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()

	archived, active := map[string]struct{}{}, map[string]struct{}{}
	deps, children := map[string]map[string]struct{}{}, map[string]map[string]struct{}{}
	add := func(edges map[string]map[string]struct{}, target, id string) {
		if edges[target] == nil {
			edges[target] = map[string]struct{}{}
		}
		edges[target][id] = struct{}{}
	}
	reviews := 0
	for id, ts := range d.tickets {
		tk := ts.ticket
		if tk.Status == ticket.StatusHumanReview && tk.ID != "" && !tk.IsPassiveEpic() {
			reviews++
		}
		if tk.Status != ticket.StatusArchived {
			active[id] = struct{}{}
		} else if tk.ID != "" {
			archived[id] = struct{}{}
		}
		for _, dep := range tk.Deps {
			add(deps, dep, id)
		}
		if tk.Parent != "" {
			add(children, tk.Parent, id)
		}
	}
	x := d.ticketIndexes
	require.Equal(t, reviews, x.reviewCount)
	require.Equal(t, len(archived), d.archiveCountLocked())
	require.Equal(t, len(archived), len(x.archived))
	for id := range archived {
		require.Contains(t, x.archived, id)
	}
	require.Equal(t, len(active), len(x.nonarchived))
	for id := range active {
		require.Contains(t, x.nonarchived, id)
	}
	require.Equal(t, len(deps), len(x.dependents))
	for target, ids := range deps {
		got := d.dependentsLocked(target)
		require.Len(t, got, len(ids))
		for id := range ids {
			require.Contains(t, got, id)
		}
	}
	require.Equal(t, len(children), len(x.children))
	for target, ids := range children {
		require.Equal(t, ids, x.children[target], "parent %q", target)
	}
}

func TestTicketIndexesMatchScan(t *testing.T) {
	d := &Daemon{}
	ids := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	targets := append(slices.Clone(ids), "missing", "")
	statuses := []ticket.Status{ticket.StatusOpen, ticket.StatusDone, ticket.StatusArchived, ticket.StatusPaused, ticket.StatusHumanReview}
	rng := rand.New(rand.NewPCG(45, 99))
	for range 250 {
		id := ids[rng.IntN(len(ids))]
		d.mu.Lock()
		if rng.IntN(5) == 0 {
			d.removeTicketLocked(id)
		} else {
			ts := d.tickets[id]
			if ts == nil || rng.IntN(3) == 0 {
				ts = &ticketState{ticket: &ticket.Ticket{ID: id}}
			}
			// Reuse the backing array when possible. A previous edge snapshot
			// must not alias it, even when the ticketState itself is reused.
			tk := ts.ticket
			tk.Deps = tk.Deps[:0]
			for range rng.IntN(5) {
				tk.Deps = append(tk.Deps, targets[rng.IntN(len(targets))])
			}
			tk.Parent = targets[rng.IntN(len(targets))]
			tk.Status = statuses[rng.IntN(len(statuses))]
			if rng.IntN(3) == 0 {
				tk.Kind = ticket.KindEpic
			} else {
				tk.Kind = ""
			}
			d.installTicketLocked(id, ts)
		}
		d.mu.Unlock()
		assertTicketIndexesMatchScan(t, d)
	}
}

func TestTicketIndexesWatcherArchiveAndReparent(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const date = "2026-01-02T00:00:00Z"
	const a, b, child = "epic-a", "epic-b", "child"
	h.writeTicket(a+".md", h.epicMD(a, "open", child))
	h.writeTicket(b+".md", h.epicMD(b, "open"))
	childMD := strings.Replace(h.epicChildMD(child, "done", a, date), "parent:", "deps: [missing, child, missing]\nparent:", 1)
	h.writeTicket(child+".md", childMD)
	require.NoError(t, d.initialScan(h.tasksDir))
	assertTicketIndexesMatchScan(t, d)

	detail := func(id string) web.TicketInfo {
		info, err := d.GetTicket(id)
		require.NoError(t, err)
		return info
	}
	require.Equal(t, string(ticket.StatusDone), detail(a).Status)
	require.Empty(t, detail(child).Blocks, "a self-dependency is not a reverse detail ref")
	d.mu.Lock()
	self, missing := d.dependentsLocked(child), d.dependentsLocked("missing")
	d.mu.Unlock()
	require.Equal(t, []string{child}, self, "the scheduler still sees a self-dependency")
	require.Equal(t, []string{child}, missing, "duplicate deps produce one referring ID")

	path := h.writeTicket(child+".md", strings.Replace(childMD, "parent: "+a, "parent: "+b, 1))
	d.handleFileChanged(path)
	assertTicketIndexesMatchScan(t, d)
	require.Equal(t, string(ticket.StatusOpen), detail(a).Status)
	require.Empty(t, detail(a).Children)
	parent := detail(b)
	require.Equal(t, string(ticket.StatusDone), parent.Status)
	require.Len(t, parent.Children, 1)
	require.Equal(t, child, parent.Children[0].ID)

	require.NoError(t, d.ArchiveTicket(child, ""))
	assertTicketIndexesMatchScan(t, d)
	require.Equal(t, string(ticket.StatusOpen), detail(b).Status)
	archived := detail(b).Children
	require.Len(t, archived, 1)
	require.Equal(t, string(ticket.StatusArchived), archived[0].Status)
	count, err := d.ArchiveCount(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, count)
	lookup := func() []web.TicketEpicChild {
		out, err := d.LookupTickets(t.Context(), web.TicketLookupRequest{Mode: web.TicketLookupEpic, EpicID: b})
		require.NoError(t, err)
		return out.Epic.Children
	}
	require.Empty(t, lookup(), "epic lookup omits archived children")

	require.NoError(t, d.RestoreTicket(child))
	assertTicketIndexesMatchScan(t, d)
	require.Equal(t, string(ticket.StatusDone), detail(b).Status)
	require.Len(t, lookup(), 1)
	count, err = d.ArchiveCount(t.Context())
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestTicketIndexesMissingPrerequisiteDeleteAndRecreate(t *testing.T) {
	const date = "2026-01-02T00:00:00Z"
	for _, viaWatcher := range []bool{false, true} {
		t.Run(fmt.Sprintf("watcher=%t", viaWatcher), func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			dep := h.depTaskMD("dep", "done", date, "old-edge")
			path := h.writeTicket("dep.md", dep)
			h.writeTicket("task.md", h.depTaskMD("task", "todo", date, "dep"))
			require.NoError(t, d.initialScan(h.tasksDir))
			assertTicketIndexesMatchScan(t, d)
			require.Equal(t, []string{"task"}, d.queuedIDs())

			if viaWatcher {
				require.NoError(t, os.Remove(path))
				d.reconcileRegisteredRemovals()
				retry, ok := d.watchRetries[path]
				require.True(t, ok)
				d.recheckWatchedTickets(retry.confirmAfter)
			} else {
				require.NoError(t, d.DeleteTicket("dep"))
			}
			assertTicketIndexesMatchScan(t, d)
			require.Empty(t, d.queuedIDs())
			info, err := d.GetTicket("task")
			require.NoError(t, err)
			require.Equal(t, []string{"dep"}, info.Blockers)

			recreated := strings.Replace(dep, "old-edge", "new-edge", 1)
			if viaWatcher {
				d.handleFileChanged(h.writeTicket("dep.md", recreated))
			} else {
				tk, err := ticket.ParseBytes([]byte(recreated))
				require.NoError(t, err)
				_, err = d.createTicketFile(tk, path)
				require.NoError(t, err)
			}
			assertTicketIndexesMatchScan(t, d)
			require.Equal(t, []string{"task"}, d.queuedIDs())
		})
	}
}

func TestTicketIndexesRepublishRecovery(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const id = "recover"
	original := h.depTaskMD(id, "in_progress", "2026-01-02T00:00:00Z", "old-dep")
	path := h.writeTicket(id+".md", original)
	d.handleFileChanged(path)
	assertTicketIndexesMatchScan(t, d)

	// A dependency was edited on disk after registration but before recovery
	// re-read the cached execution. The recovery path overwrites that pointer.
	h.writeTicket(id+".md", strings.Replace(original, "old-dep", "new-dep", 1))
	d.mu.Lock()
	cached := d.tickets[id].ticket
	d.recoverInitialTicketLocked(d.config(), cached)
	recovered := d.tickets[id].ticket
	current, old := d.dependentsLocked("new-dep"), d.dependentsLocked("old-dep")
	d.mu.Unlock()
	require.Same(t, cached, recovered)
	require.Equal(t, []string{id}, current)
	require.Empty(t, old)
	assertTicketIndexesMatchScan(t, d)
}

func BenchmarkTicketIndexedRelations(b *testing.B) {
	for _, unrelated := range []int{2332, 10000, 100000} {
		b.Run(fmt.Sprintf("unrelated-archive=%d", unrelated), func(b *testing.B) {
			d := &Daemon{}
			cfg := &config.Config{}
			d.cfg.Store(cfg)
			d.mu.Lock()
			for i := range unrelated {
				id := fmt.Sprintf("arch-%06d", i)
				d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Status: ticket.StatusArchived}})
			}
			for i := range 8 {
				id := fmt.Sprintf("child-%d", i)
				d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Status: ticket.StatusOpen, Parent: "epic", Deps: []string{"epic"}}})
			}
			d.mu.Unlock()
			snapshot := d.captureBoard(b.Context(), &web.BoardQueryRequest{}, false)
			if len(snapshot.primary) != 8 {
				b.Fatalf("got %d board candidates; want eight", len(snapshot.primary))
			}
			b.ReportAllocs()
			for b.Loop() {
				d.mu.Lock()
				blocks, children := d.relatedLocked(cfg, "epic")
				d.mu.Unlock()
				if len(blocks) != 8 || len(children) != 8 {
					b.Fatalf("got %d blockers, %d children; want eight each", len(blocks), len(children))
				}
			}
			b.ReportMetric(float64(len(snapshot.primary)), "board-candidates")
		})
	}
}
