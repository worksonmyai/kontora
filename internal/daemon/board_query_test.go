package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBoardQueryAndTicketLookupUnicodeParity(t *testing.T) {
	d := &Daemon{instanceName: "İzmir", tickets: map[string]*ticketState{
		"travel": {ticket: &ticket.Ticket{
			ID: "travel", Body: "# İstanbul", Status: ticket.StatusDone,
			Agent: "ΟΣ", Path: "/repos/travel", Parent: "ΟΔΟΣ",
		}},
	}}
	d.cfg.Store(&config.Config{Projects: map[string]config.Project{"İzmir UI": {Path: "/repos/travel"}}})

	for _, tc := range []struct {
		name, text, key, value string
		exact                  bool
		want                   int
	}{
		{name: "browser-folded text", text: "i\u0307stanbul", want: 1},
		{name: "raw text", text: "İstanbul", want: 1},
		{name: "undotted text is different", text: "istanbul"},
		{name: "significant text space", text: "İstanbul "},
		{name: "exact agent with final sigma", key: "agent", value: "ος", exact: true, want: 1},
		{name: "exact agent with nonfinal sigma", key: "agent", value: "οσ", exact: true},
		{name: "partial agent with final sigma", key: "agent", value: "ος", want: 1},
		{name: "exact epic", key: "epic", value: "ΟΔΟΣ", exact: true, want: 1},
		{name: "partial epic", key: "epic", value: "δος", want: 1},
		{name: "exact machine", key: "machine", value: "i\u0307zmir", exact: true, want: 1},
		{name: "exact project preserves case", key: "project", value: "İzmir UI", exact: true, want: 1},
		{name: "exact project rejects folded case", key: "project", value: "i\u0307zmir ui", exact: true},
		{name: "partial project folds", key: "project", value: "i\u0307zmir", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			board := web.BoardQueryRequest{View: "desktop", Text: tc.text, Windows: []web.BoardWindow{{Column: "done", Limit: 5}}}
			lookup := web.TicketLookupRequest{Mode: "search", Scope: "primary", Query: tc.text, Limit: 5}
			boardTerm := []web.BoardToken{{Value: tc.value, Exact: tc.exact}}
			lookupTerm := []web.TicketLookupTerm{{Value: tc.value, Exact: tc.exact}}
			switch tc.key {
			case "agent":
				board.Agent, lookup.Filters.Agent = boardTerm, lookupTerm
			case "epic":
				board.Epic, lookup.Filters.Epic = boardTerm, lookupTerm
			case "machine":
				board.Machine, lookup.Filters.Machine = boardTerm, lookupTerm
			case "project":
				board.Project, lookup.Filters.Project = boardTerm, lookupTerm
			}
			gotBoard := d.QueryBoard(t.Context(), board)
			require.Len(t, gotBoard.Windows, 1)
			assert.Len(t, gotBoard.Windows[0].Tickets, tc.want)
			gotLookup, err := d.LookupTickets(t.Context(), lookup)
			require.NoError(t, err)
			assert.Len(t, gotLookup.Tickets, tc.want)
		})
	}

	// Agent facets and the phone picker use the browser's lowercase form too.
	board := web.BoardQueryRequest{View: "desktop", AgentPick: "ος", Windows: []web.BoardWindow{{Column: "done", Limit: 1}}}
	got := d.QueryBoard(t.Context(), board)
	assert.Equal(t, 1, got.Total)
	assert.Equal(t, map[string]int{"ος": 1}, got.Facets["agent"])
	assert.Equal(t, map[string]int{"οδος": 1}, got.Facets["epic"])
	assert.Equal(t, map[string]int{"i\u0307zmir": 1}, got.Facets["machine"])
	board.AgentPick = "οσ"
	assert.Zero(t, d.QueryBoard(t.Context(), board).Total)
}

func TestBoardQueryAcrossSources(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	cfg := h.cfg
	cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir, Name: "Remote machine"}}
	tz, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	start := time.Date(2026, 3, 8, 0, 0, 0, 0, tz)
	end := start.AddDate(0, 0, 1).Add(-time.Millisecond)
	require.Equal(t, 23*time.Hour-time.Millisecond, end.Sub(start))
	for _, tc := range []struct {
		id, title, repo, status string
		created, mtime          time.Time
	}{
		{"match", "The match", "/repo/api", "done", start, end},
		{"other-project", "Another match", "/repo/api-sdk", "done", start, start},
		{"before", "Early match", "/repo/api", "done", start.Add(-time.Millisecond), start.Add(-time.Millisecond)},
		{"after", "Late match", "/repo/api", "done", end.Add(time.Millisecond), end},
		{"irrelevant", "Different title", "/repo/api", "done", end, end},
		{"draft", "Open draft", "/repo/api", "open", end, end},
		{"foreign", "Foreign status", "/repo/api", "outside", end, end},
	} {
		text := fmt.Sprintf("---\nid: %s\nstatus: %s\npath: %s\ncreated: %s\n---\n# %s\n", tc.id, tc.status, tc.repo, tc.created.Format(time.RFC3339Nano), tc.title)
		for _, folder := range []string{h.tasksDir, dir} {
			path := filepath.Join(folder, tc.id+".md")
			require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
			require.NoError(t, os.Chtimes(path, tc.mtime, tc.mtime))
		}
	}
	d := h.newDaemon(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	require.Eventually(t, func() bool {
		sources := d.ListTicketSources()
		return len(sources) == 1 && sources[0].Available && len(d.ListTickets(web.ListTicketsOptions{})) == 6
	}, 5*time.Second, 10*time.Millisecond)
	source := d.ListTicketSources()[0].ID
	q := web.BoardQueryRequest{View: "desktop", Text: "match", Project: []web.BoardToken{{Value: "api", Exact: true}},
		Activity: []web.MillisRange{{From: new(start.UnixMilli()), To: new(end.UnixMilli())}},
		Windows:  []web.BoardWindow{{Column: "done", Limit: 1}}}
	first := d.QueryBoard(ctx, q)
	require.Len(t, first.Windows, 1)
	require.Len(t, first.Windows[0].Tickets, 1)
	assert.Equal(t, 2, first.Windows[0].Total)
	assert.Equal(t, "match", first.Windows[0].Tickets[0].ID)
	assert.Contains(t, first.Statuses, "outside")
	assert.Equal(t, 10, first.Columns["done"].Unfiltered)
	assert.Equal(t, map[string]int{"api": 2, "api-sdk": 2}, first.Facets["project"])
	for _, tc := range []struct {
		name, text, machine string
		exact               bool
		open, done          int
	}{
		{name: "exact machine", machine: "remote machine", exact: true, open: 2, done: 5},
		{name: "partial machine", machine: "remote", open: 2, done: 5},
		{name: "unknown machine", machine: "unknown", exact: true, open: 2},
		{name: "text still applies", machine: "remote", text: "match", done: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filtered := d.QueryBoard(ctx, web.BoardQueryRequest{View: "desktop", Text: tc.text,
				Machine: []web.BoardToken{{Value: tc.machine, Exact: tc.exact}}})
			assert.Equal(t, tc.open, filtered.Columns["open"].Total)
			assert.Equal(t, tc.done, filtered.Columns["done"].Total)
			lookup, err := d.LookupTickets(ctx, web.TicketLookupRequest{Mode: "search", Scope: "all", Query: tc.text, Limit: 20,
				Filters: web.TicketLookupFilters{Machine: []web.TicketLookupTerm{{Value: tc.machine, Exact: tc.exact}}}})
			require.NoError(t, err)
			counts := map[string]int{}
			for _, row := range lookup.Tickets {
				counts[row.Status]++
			}
			assert.Equal(t, tc.open, counts[string(ticket.StatusOpen)])
			assert.Equal(t, tc.done, counts[string(ticket.StatusDone)])
		})
	}
	q.Windows[0].Continue = first.Windows[0].Continue
	require.NoError(t, q.Validate())
	second := d.QueryBoard(ctx, q)
	require.Len(t, second.Windows[0].Tickets, 1)
	assert.Equal(t, "match", second.Windows[0].Tickets[0].ID)
	assert.ElementsMatch(t, []string{"", source}, []string{first.Windows[0].Tickets[0].Source, second.Windows[0].Tickets[0].Source})
	assert.Empty(t, second.Windows[0].Continue)
	q.Text = "changed"
	require.ErrorContains(t, q.Validate(), "continuation")
	q.Text, q.Windows[0].Continue = "match", ""
	q.Activity = append(q.Activity, web.MillisRange{To: new(start.UnixMilli() - 1)})
	repeated := d.QueryBoard(ctx, q)
	assert.Equal(t, 4, repeated.Windows[0].Total)
	assert.False(t, q.MatchesActivity(web.TicketInfo{}))

	d.setSecondaryUnavailable(source, fmt.Errorf("folder unavailable"))
	partial := d.QueryBoard(ctx, q)
	assert.Equal(t, 2, partial.Windows[0].Total)
	require.Len(t, partial.Sources, 2)
	assert.False(t, partial.Sources[1].Available)
	q.Retry = true
	recovered := d.QueryBoard(ctx, q)
	assert.Equal(t, 4, recovered.Windows[0].Total)
	assert.True(t, recovered.Sources[1].Available)

	cancel()
	require.NoError(t, <-errCh)
}
