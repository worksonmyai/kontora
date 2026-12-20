package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/watcher"
	"github.com/worksonmyai/kontora/internal/web"
)

func archiveIDs(rows []web.ArchivedTicketInfo) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

func TestDaemonArchiveQueryLegacyProjection(t *testing.T) {
	h := newHarness(t)
	h.cfg.Projects = map[string]config.Project{"Core API": {Path: h.repoDir}}
	h.cfg.Pipelines["review"] = config.PipelineDefinition{Legacy: config.Pipeline{{Stage: "check", Agent: "agent2"}}}
	d := h.newDaemon(h.cfg)
	cutoff := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	mtimeOnly := h.writeTicket("arc-legacy.md", `---
id: arc-legacy
status: archived
path: /repos/legacy///
---
# Before archive stamps
`)
	stamp := h.writeTicket("arc-stamp.md", fmt.Sprintf(`---
id: arc-stamp
status: archived
archived_from: superseded
archived_at: %s
pipeline: review
stage: check
path: %s
branch: WIP/archive
history:
  - stage: check
    started_at: 2026-05-30T00:00:00Z
    completed_at: 2026-05-30T00:05:00Z
  - stage: check
    started_at: 2026-05-30T01:00:00Z
    completed_at: 2026-05-30T01:20:00Z
---
# Old Archive Work
`, cutoff.Add(time.Nanosecond).Format(time.RFC3339Nano), h.repoDir))
	h.writeTicket("arc-live.md", h.taskMD("arc-live", "done", "one-stage"))
	require.NoError(t, os.Chtimes(mtimeOnly, cutoff, cutoff))
	require.NoError(t, os.Chtimes(stamp, cutoff.Add(-time.Hour), cutoff.Add(-time.Hour)))
	require.NoError(t, d.initialScan(h.tasksDir))
	d.secondary = map[string]*secondaryCatalog{"other": {tickets: map[string]*ticketState{
		"arc-secondary": {ticket: &ticket.Ticket{ID: "arc-secondary", Status: ticket.StatusArchived}},
	}}}

	count, err := d.ArchiveCount(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, count)
	stat, err := os.Stat(mtimeOnly)
	require.NoError(t, err)
	legacy := []web.ArchivedTicketInfo{
		{ID: "arc-legacy", Title: "Before archive stamps", Path: "/repos/legacy///", ArchivedAt: new(stat.ModTime())},
		{ID: "arc-stamp", Title: "Old Archive Work", Project: "Core API", Pipeline: "review", Agent: "agent2",
			Branch: "WIP/archive", Path: h.repoDir, Status: "superseded", WallSeconds: 4800,
			ArchivedAt: new(cutoff.Add(time.Nanosecond))},
	}
	require.ElementsMatch(t, legacy, d.ListArchivedTickets())
	legacy[0].Project = "legacy" // The old browser used the path's basename.
	page, err := d.QueryArchive(t.Context(), web.ArchiveQueryRequest{CutoffMS: new(cutoff.UnixMilli())})
	require.NoError(t, err)
	require.Equal(t, []string{"arc-legacy", "arc-stamp"}, archiveIDs(page.Tickets), "date ties use the same millisecond precision as the browser")
	require.ElementsMatch(t, legacy, page.Tickets)
	require.Equal(t, web.ArchiveFacets{Status: []string{"superseded", "unknown"}, Project: []string{"Core API", "legacy"}, Pipeline: []string{"review"}, Agent: []string{"agent2"}}, page.Facets)

	batch := web.ArchiveQueryRequest{Pages: 1}
	want, err := queryArchive(t.Context(), legacy, batch)
	require.NoError(t, err)
	got, err := d.QueryArchive(t.Context(), batch)
	require.NoError(t, err)
	require.Equal(t, want, got)

	page, err = d.QueryArchive(t.Context(), web.ArchiveQueryRequest{CutoffMS: new(cutoff.UnixMilli() + 1)})
	require.NoError(t, err)
	require.Equal(t, 2, page.Total)
	require.Zero(t, page.Shown)
	require.NotNil(t, page.Tickets)
	require.Empty(t, page.Tickets)

	cfg := *h.cfg
	cfg.Projects = map[string]config.Project{"Renamed API": {Path: h.repoDir}}
	cfg.Pipelines = map[string]config.PipelineDefinition{"review": {Legacy: config.Pipeline{{Stage: "check", Agent: "agent1"}}}}
	d.cfg.Store(&cfg)
	page, err = d.QueryArchive(t.Context(), web.ArchiveQueryRequest{Project: "Renamed API", Agent: "agent1"})
	require.NoError(t, err)
	require.Equal(t, []string{"arc-stamp"}, archiveIDs(page.Tickets))
	require.Equal(t, []string{"Renamed API", "legacy"}, page.Facets.Project)
	require.Equal(t, []string{"agent1"}, page.Facets.Agent)
}

func TestDaemonArchiveQueryTransitions(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const id = "arc-edit"
	path := h.writeTicket(id+".md", "---\nid: "+id+"\nstatus: done\n---\n# Original title\n")
	require.NoError(t, d.initialScan(h.tasksDir))
	read := func(wantCount int) web.ArchiveQueryResponse {
		t.Helper()
		count, err := d.ArchiveCount(t.Context())
		require.NoError(t, err)
		require.Equal(t, wantCount, count)
		batch, err := d.QueryArchive(t.Context(), web.ArchiveQueryRequest{Pages: 1})
		require.NoError(t, err)
		require.Equal(t, wantCount, batch.Total)
		require.Equal(t, wantCount, batch.Shown)
		require.Len(t, batch.Pages, wantCount)
		return batch
	}
	empty := read(0)
	require.NoError(t, d.ArchiveTicket(id, ""))
	first := read(1)
	row := first.Pages[0].Tickets[0]
	require.Equal(t, id, row.ID)
	require.Equal(t, "done", row.Status)
	require.Equal(t, "Original title", row.Title)
	require.NotNil(t, row.ArchivedAt)
	*row.ArchivedAt = time.Time{}

	req := web.ArchiveQueryRequest{Pages: 1, Snapshot: first.Snapshot, Revisions: []string{first.Pages[0].Revision}}
	unchanged, err := d.QueryArchive(t.Context(), req)
	require.NoError(t, err)
	require.True(t, unchanged.Pages[0].Unchanged, "the returned timestamp must not alias the cached ticket")

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	edited := strings.Replace(string(data), "# Original title", "# Edited title", 1)
	require.NoError(t, atomicWriteFile(path, []byte(edited), 0o644))
	d.handleEvent(watcher.Event{Path: path, Op: watcher.OpChanged})
	_, err = d.QueryArchive(t.Context(), req)
	require.ErrorIs(t, err, web.ErrArchiveSnapshot)
	req.Snapshot = ""
	refreshed, err := d.QueryArchive(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, 1, refreshed.Total)
	require.NotEqual(t, first.Pages[0].Revision, refreshed.Pages[0].Revision)
	require.Equal(t, "Edited title", refreshed.Pages[0].Tickets[0].Title)

	require.NoError(t, d.RestoreTicket(id))
	require.Equal(t, empty.Snapshot, read(0).Snapshot)
	require.NoError(t, d.ArchiveTicket(id, ""))
	read(1)
	require.NoError(t, d.DeleteTicket(id))
	require.Equal(t, empty.Snapshot, read(0).Snapshot)
}

func TestDaemonArchiveQueryAcceptedDate(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	path := h.writeTicket("arc-mtime.md", "")
	mtime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(path, mtime, mtime))
	cached := mtime.Add(-time.Hour)
	for _, tc := range []struct {
		name, path string
		cached     time.Time
		want       *time.Time
	}{
		{name: "uncached existing file", path: path},
		{name: "cached", path: path, cached: cached, want: &cached},
		{name: "missing", path: filepath.Join(h.tasksDir, "gone.md")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "arc-mtime"
			d.mu.Lock()
			d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Status: ticket.StatusArchived}, filePath: tc.path, modTime: tc.cached})
			d.mu.Unlock()
			page, err := d.QueryArchive(t.Context(), web.ArchiveQueryRequest{})
			require.NoError(t, err)
			require.Len(t, page.Tickets, 1)
			got := page.Tickets[0].ArchivedAt
			if tc.want == nil {
				require.Nil(t, got)
			} else {
				require.NotNil(t, got)
				require.True(t, got.Equal(*tc.want), "archived at %v, want %v", got, tc.want)
			}

			// The cutoff is earlier than both mtimes, so it only excludes unknown dates.
			filtered, err := d.QueryArchive(t.Context(), web.ArchiveQueryRequest{CutoffMS: new(cached.Add(-time.Hour).UnixMilli())})
			require.NoError(t, err)
			require.Equal(t, 1, filtered.Total)
			if tc.want == nil {
				require.Empty(t, filtered.Tickets)
			} else {
				require.Equal(t, page.Tickets, filtered.Tickets)
			}
		})
	}
}

func TestDaemonArchiveQueryAgent(t *testing.T) {
	d := &Daemon{}
	d.cfg.Store(&config.Config{
		DefaultAgent: "default", ReworkIsBuiltin: true,
		Pipelines: map[string]config.PipelineDefinition{
			"legacy": {Legacy: config.Pipeline{{Stage: "work", Agent: "planner"}}},
			"graph":  {Graph: &config.WorkflowGraph{Nodes: []config.WorkflowNode{{ID: "check", Type: "check"}}}},
		},
	})
	cases := []struct {
		name   string
		ticket ticket.Ticket
		want   string
	}{
		{"standalone", ticket.Ticket{Kontora: true}, "default"},
		{"passive-epic", ticket.Ticket{Kontora: true, Kind: ticket.KindEpic}, ""},
		{"supervisor", ticket.Ticket{Kontora: true, Kind: ticket.KindEpic, EpicExecution: ticket.EpicExecutionAgent}, "default"},
		{"graph-check", ticket.Ticket{Pipeline: "graph", Stage: "check", Agent: "worker"}, ""},
		{"rework", ticket.Ticket{Pipeline: "legacy", Stage: config.ReworkStageName,
			History: []ticket.HistoryEntry{{Agent: "planner"}, {Agent: "worker"}, {}}}, "worker"},
	}
	d.mu.Lock()
	for _, tc := range cases {
		tt := tc.ticket
		tt.ID, tt.Status = tc.name, ticket.StatusArchived
		d.installTicketLocked(tt.ID, &ticketState{ticket: &tt})
	}
	d.mu.Unlock()

	page, err := d.QueryArchive(t.Context(), web.ArchiveQueryRequest{})
	require.NoError(t, err)
	agents := make(map[string]string, len(page.Tickets))
	for _, row := range page.Tickets {
		agents[row.ID] = row.Agent
	}
	for _, tc := range cases {
		require.Contains(t, agents, tc.name)
		require.Equal(t, tc.want, agents[tc.name], tc.name)
	}
}

func TestArchiveFilteringAndSorting(t *testing.T) {
	at := time.UnixMilli(1000)
	rows := []web.ArchivedTicketInfo{
		{ID: "arc-b", Title: "Refactor HTTP", Project: "API", Pipeline: "review", Agent: "Claude", Branch: "WIP/Archive", Status: "done", ArchivedAt: &at, WallSeconds: 100},
		{ID: "arc-c", Title: "Refactor HTTP client", Project: "api", Pipeline: "review", Agent: "Claude", Status: "cancelled", ArchivedAt: &at, WallSeconds: 2},
		{ID: "arc-a", Title: "Refactor HTTP", Path: "/old/ui//", Pipeline: "build", Agent: "codex", Branch: "wip/docs", ArchivedAt: &at, WallSeconds: 100},
		{ID: "arc-d", Title: "İSTANBUL ΟΣ", Project: "Docs", Pipeline: "hidden-pipeline", Status: "superseded"},
	}
	token := func(key, value string, exact bool) web.ArchiveToken {
		return web.ArchiveToken{Key: key, Value: value, Exact: exact}
	}
	for _, tc := range []struct {
		name string
		req  web.ArchiveQueryRequest
		ids  []string
	}{
		{"default archive sort and missing date", web.ArchiveQueryRequest{}, []string{"arc-a", "arc-b", "arc-c", "arc-d"}},
		{"range excludes unknown dates", web.ArchiveQueryRequest{CutoffMS: new(int64(0))}, []string{"arc-a", "arc-b", "arc-c"}},
		{"pill filters intersect", web.ArchiveQueryRequest{Status: "unknown", Project: "ui", Pipeline: "build", Agent: "codex"}, []string{"arc-a"}},
		{"repeated token widens; other keys and text narrow", web.ArchiveQueryRequest{Text: "HTTP", Tokens: []web.ArchiveToken{token("project", "API", true), token("project", "UI", false), token("branch", "WIP/", false)}}, []string{"arc-a", "arc-b"}},
		{"exact project is case-sensitive", web.ArchiveQueryRequest{Tokens: []web.ArchiveToken{token("project", "api", true)}}, []string{"arc-c"}},
		{"exact agent is case-insensitive", web.ArchiveQueryRequest{Tokens: []web.ArchiveToken{token("agent", "CLAUDE", true)}}, []string{"arc-b", "arc-c"}},
		{"free text cannot cross fields", web.ArchiveQueryRequest{Text: "http wip"}, nil},
		{"pipeline is not free text", web.ArchiveQueryRequest{Text: "hidden-pipeline"}, nil},
		{"free text matches fallback project", web.ArchiveQueryRequest{Text: "ui"}, []string{"arc-a"}},
		{"Unicode text uses the browser's lowercase", web.ArchiveQueryRequest{Text: "i\u0307stanbul ος"}, []string{"arc-d"}},
		{"wall desc and stable tie", web.ArchiveQueryRequest{SortKey: "wall", SortDir: "desc", Offset: 1, Limit: 2}, []string{"arc-b", "arc-c"}},
		{"wall asc", web.ArchiveQueryRequest{SortKey: "wall", SortDir: "asc"}, []string{"arc-d", "arc-c", "arc-a", "arc-b"}},
		{"title asc", web.ArchiveQueryRequest{SortKey: "title", SortDir: "asc"}, []string{"arc-d", "arc-a", "arc-b", "arc-c"}},
		{"project asc case-folded with ID tie", web.ArchiveQueryRequest{SortKey: "project", SortDir: "asc"}, []string{"arc-b", "arc-c", "arc-d", "arc-a"}},
		{"status desc uses unknown label", web.ArchiveQueryRequest{SortKey: "status", SortDir: "desc"}, []string{"arc-a", "arc-d", "arc-b", "arc-c"}},
		{"id desc", web.ArchiveQueryRequest{SortKey: "id", SortDir: "desc"}, []string{"arc-d", "arc-c", "arc-b", "arc-a"}},
		{"offset beyond last page", web.ArchiveQueryRequest{Offset: 100}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, err := queryArchive(t.Context(), rows, tc.req)
			require.NoError(t, err)
			require.Equal(t, 4, page.Total)
			require.Equal(t, []string{"API", "Docs", "api", "ui"}, page.Facets.Project)
			require.Equal(t, []string{"cancelled", "done", "superseded", "unknown"}, page.Facets.Status)
			if tc.req.Offset == 0 {
				require.Equal(t, len(tc.ids), page.Shown)
			} else {
				require.Equal(t, 4, page.Shown)
			}
			require.Equal(t, append([]string{}, tc.ids...), archiveIDs(page.Tickets))
		})
	}
}

func TestArchiveQueryPageLimit(t *testing.T) {
	rows := make([]web.ArchivedTicketInfo, 123)
	for i := range rows {
		rows[i] = web.ArchivedTicketInfo{ID: fmt.Sprintf("arc-%03d", len(rows)-i), Title: "Same title"}
	}
	first, err := queryArchive(t.Context(), rows, web.ArchiveQueryRequest{})
	require.NoError(t, err)
	require.Len(t, first.Tickets, web.ArchivePageMax)
	require.Equal(t, 123, first.Shown)
	require.Equal(t, "arc-001", first.Tickets[0].ID)
	last, err := queryArchive(t.Context(), rows, web.ArchiveQueryRequest{Offset: web.ArchivePageMax})
	require.NoError(t, err)
	require.Len(t, last.Tickets, 23)
	require.Equal(t, "arc-101", last.Tickets[0].ID)
}

func TestDaemonArchiveBatchPaging(t *testing.T) {
	d := &Daemon{}
	d.cfg.Store(&config.Config{})
	d.mu.Lock()
	for i := range 250 {
		id := fmt.Sprintf("arc-%03d", i)
		d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Status: ticket.StatusArchived}})
	}
	d.mu.Unlock()
	req := web.ArchiveQueryRequest{Pages: 2}
	first, err := d.QueryArchive(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, 250, first.Total)
	require.Equal(t, 250, first.Shown)
	require.NotEmpty(t, first.Snapshot)
	require.Nil(t, first.Tickets)
	require.Len(t, first.Pages, 2)
	require.Equal(t, 200, first.NextOffset)
	for i, page := range first.Pages {
		require.Equal(t, i*100, page.Offset)
		require.NotEmpty(t, page.Revision)
		legacy, err := d.QueryArchive(t.Context(), web.ArchiveQueryRequest{Offset: page.Offset})
		require.NoError(t, err)
		require.Equal(t, legacy.Tickets, page.Tickets)
		require.Equal(t, legacy.Facets, first.Facets)
	}

	req = web.ArchiveQueryRequest{Pages: 3, Offset: 100, Limit: 100, Snapshot: first.Snapshot, Revisions: []string{first.Pages[1].Revision, "", ""}}
	tail, err := d.QueryArchive(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, first.Snapshot, tail.Snapshot)
	require.Len(t, tail.Pages, 2)
	require.Equal(t, web.ArchivePage{Offset: 100, Revision: req.Revisions[0], Unchanged: true}, tail.Pages[0])
	require.Equal(t, 200, tail.Pages[1].Offset)
	require.Len(t, tail.Pages[1].Tickets, 50)
	require.Zero(t, tail.NextOffset)

	req.Offset = 300
	empty, err := d.QueryArchive(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, first.Snapshot, empty.Snapshot)
	require.Equal(t, []web.ArchivePage{}, empty.Pages)
	require.Zero(t, empty.NextOffset)
}

func TestArchiveBatchRefreshAndConflict(t *testing.T) {
	rows := make([]web.ArchivedTicketInfo, 202)
	for i := range rows {
		rows[i] = web.ArchivedTicketInfo{ID: fmt.Sprintf("arc-%03d", i), Status: "done", Path: "/repos/api"}
	}
	rows[201].Status = "cancelled"
	req := web.ArchiveQueryRequest{Pages: 1, Status: "done"}
	first, err := queryArchive(t.Context(), rows, req)
	require.NoError(t, err)
	require.Equal(t, 201, first.Shown)
	require.Equal(t, 202, first.Total)
	require.Equal(t, []string{"cancelled", "done"}, first.Facets.Status)
	require.Equal(t, "api", first.Pages[0].Tickets[0].Project)
	require.Equal(t, 100, first.NextOffset)

	req.Pages, req.Snapshot = 3, first.Snapshot
	req.Revisions = []string{first.Pages[0].Revision, "", ""}
	all, err := queryArchive(t.Context(), rows, req)
	require.NoError(t, err)
	require.Len(t, all.Pages, 3)
	require.True(t, all.Pages[0].Unchanged)
	for i, page := range all.Pages {
		req.Revisions[i] = page.Revision
	}

	// A change beyond the first request must invalidate its continuation,
	// even when neither the counts nor the order changed.
	rows[200].ArchivedBy = "new operator"
	req.Offset = 100
	_, err = queryArchive(t.Context(), rows, req)
	require.ErrorIs(t, err, web.ErrArchiveSnapshot)
	req.Offset, req.Snapshot = 0, ""
	slices.Reverse(rows)
	refresh, err := queryArchive(t.Context(), rows, req)
	require.NoError(t, err)
	require.NotEqual(t, first.Snapshot, refresh.Snapshot)
	require.Len(t, refresh.Pages, 3)
	for i := range 2 {
		require.True(t, refresh.Pages[i].Unchanged)
		require.Nil(t, refresh.Pages[i].Tickets)
	}
	require.NotEqual(t, all.Pages[2].Revision, refresh.Pages[2].Revision)
	require.Equal(t, "new operator", refresh.Pages[2].Tickets[0].ArchivedBy)

	// A nonmatching row can change the global facets without changing a page.
	rows[0].Project = "new facet"
	req.Revisions[2] = refresh.Pages[2].Revision
	req.Snapshot = refresh.Snapshot
	_, err = queryArchive(t.Context(), rows, req)
	require.ErrorIs(t, err, web.ErrArchiveSnapshot)
	req.Snapshot = ""
	refresh, err = queryArchive(t.Context(), rows, req)
	require.NoError(t, err)
	require.Equal(t, []string{"api", "new facet"}, refresh.Facets.Project)
	for _, page := range refresh.Pages {
		require.True(t, page.Unchanged)
	}
}

func TestArchiveBatchCriteria(t *testing.T) {
	at := time.UnixMilli(1000)
	rows := []web.ArchivedTicketInfo{{ID: "arc-a", Project: "API", Status: "done", ArchivedAt: &at}}
	req := web.ArchiveQueryRequest{Pages: 1, Text: "ARC", Tokens: []web.ArchiveToken{{Key: "project", Value: "API"}, {Key: "status", Value: "done"}}}
	first, err := queryArchive(t.Context(), rows, req)
	require.NoError(t, err)
	req.Text, req.SortKey, req.SortDir, req.Agent = "arc", "archived", "desc", "all"
	req.Tokens = []web.ArchiveToken{req.Tokens[1], {Key: "project", Value: "api"}}
	req.Revisions = []string{first.Pages[0].Revision}
	same, err := queryArchive(t.Context(), rows, req)
	require.NoError(t, err)
	require.Equal(t, first.Snapshot, same.Snapshot)
	require.True(t, same.Pages[0].Unchanged)
	for name, change := range map[string]func(*web.ArchiveQueryRequest){
		"sort":      func(q *web.ArchiveQueryRequest) { q.SortKey = "id" },
		"direction": func(q *web.ArchiveQueryRequest) { q.SortDir = "asc" },
		"filter":    func(q *web.ArchiveQueryRequest) { q.Status = "done" },
		"tokens":    func(q *web.ArchiveQueryRequest) { q.Tokens = nil },
		"text":      func(q *web.ArchiveQueryRequest) { q.Text = "a" },
		"cutoff":    func(q *web.ArchiveQueryRequest) { q.CutoffMS = new(int64(0)) },
	} {
		t.Run(name, func(t *testing.T) {
			changed := req
			change(&changed)
			got, err := queryArchive(t.Context(), rows, changed)
			require.NoError(t, err)
			require.NotEqual(t, first.Snapshot, got.Snapshot)
			require.NotEqual(t, first.Pages[0].Revision, got.Pages[0].Revision)
			require.Equal(t, first.Pages[0].Tickets, got.Pages[0].Tickets)
		})
	}
}

func TestArchiveBatchByteLimit(t *testing.T) {
	rows := make([]web.ArchivedTicketInfo, 201)
	// The JSON encoder escapes each ampersand to six bytes.
	title := strings.Repeat("&", 2000)
	for i := range rows {
		rows[i] = web.ArchivedTicketInfo{ID: fmt.Sprintf("arc-%03d", i), Title: title}
	}
	req := web.ArchiveQueryRequest{Pages: 3}
	first, err := queryArchive(t.Context(), rows, req)
	require.NoError(t, err)
	require.Len(t, first.Pages, 1, "do not skip the second page to fit the smaller third page")
	require.Equal(t, 100, first.NextOffset)
	data, err := json.Marshal(first)
	require.NoError(t, err)
	require.LessOrEqual(t, len(data)+1, archiveBatchMaxBytes)

	req.Offset, req.Snapshot = first.NextOffset, first.Snapshot
	tail, err := queryArchive(t.Context(), rows, req)
	require.NoError(t, err)
	require.Len(t, tail.Pages, 2)
	require.Zero(t, tail.NextOffset)
	req = web.ArchiveQueryRequest{Pages: 3, Revisions: []string{first.Pages[0].Revision, "", ""}}
	refresh, err := queryArchive(t.Context(), rows, req)
	require.NoError(t, err)
	require.Len(t, refresh.Pages, 3, "unchanged pages do not consume the full page budget")
	require.True(t, refresh.Pages[0].Unchanged)

	rows[0].Title = strings.Repeat("a", archiveBatchMaxBytes)
	large, err := queryArchive(t.Context(), rows, req)
	require.NoError(t, err)
	require.Len(t, large.Pages, 1)
	require.Len(t, large.Pages[0].Tickets, 100)
	require.Equal(t, 100, large.NextOffset)
}

func TestArchiveStringSortUsesBrowserOrder(t *testing.T) {
	rows := []web.ArchivedTicketInfo{
		{ID: "arc-bmp", Title: "\ue000"},
		{ID: "arc-emoji", Title: "😀"},
		{ID: "arc-ascii", Title: "a"},
	}
	page, err := queryArchive(t.Context(), rows, web.ArchiveQueryRequest{SortKey: "title", SortDir: "asc"})
	require.NoError(t, err)
	require.Equal(t, []string{"arc-ascii", "arc-emoji", "arc-bmp"}, archiveIDs(page.Tickets))
}

func TestArchiveReadsReturnOnCancellation(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	for _, tc := range []struct {
		name string
		read func(context.Context) error
	}{
		{"count", func(ctx context.Context) error { _, err := d.ArchiveCount(ctx); return err }},
		{"page", func(ctx context.Context) error { _, err := d.QueryArchive(ctx, web.ArchiveQueryRequest{}); return err }},
		{"batch", func(ctx context.Context) error {
			_, err := d.QueryArchive(ctx, web.ArchiveQueryRequest{Pages: 20})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.mu.Lock()
			defer d.mu.Unlock()
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- tc.read(ctx) }()
			select {
			case err := <-done:
				require.ErrorIs(t, err, context.DeadlineExceeded)
			case <-time.After(time.Second):
				t.Fatal("Archive read waited for the lock after its context expired")
			}
		})
	}
}
