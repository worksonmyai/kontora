package daemon

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestStatsReusesCompletedSidecarsAcrossPollsAndFilters(t *testing.T) {
	cfg := todayTestConfig(t)
	d := New(cfg)
	const id = "history"
	const completed = 64
	tk := &ticket.Ticket{ID: id, Path: cfg.Projects["Alpha"].Path, Pipeline: "pipe"}
	d.installTicketLocked(id, &ticketState{ticket: tk})
	write := func(run int, input int64) {
		writeCostSidecar(t, cfg.LogsDir, id, "code", run, completeCostSidecar("claude-haiku-4-5", input, 0, 0, 0))
	}
	start := time.Now().Add(-time.Hour)
	for i := range completed + 1 {
		row := ticket.HistoryEntry{Stage: "code", StartedAt: &start}
		if i < completed {
			row.CompletedAt = new(start.Add(time.Minute))
		}
		tk.History = append(tk.History, row)
		if i != 0 { // One completed run has no tape.
			write(i, 1)
		}
	}
	dir := filepath.Join(cfg.LogsDir, id)
	info, err := os.Stat(dir)
	require.NoError(t, err)
	if _, ok := identityOf(info); !ok {
		t.Skip("directory identity unavailable")
	}
	var checked []string
	d.stats.stat = func(path string) (os.FileInfo, error) {
		checked = append(checked, path)
		return os.Stat(path)
	}
	// The first poll sees settled files even on a coarse filesystem.
	now := time.Now().Add(time.Minute)
	query := web.StatsQuery{Days: 7}
	first, err := d.statsAt(query, now)
	require.NoError(t, err)
	require.Equal(t, int64(completed), first.Totals.TokensIn)
	require.Len(t, checked, completed+2)

	checked = nil
	write(completed, 11)
	d.running[id] = nil
	for _, q := range []web.StatsQuery{query, {Days: 35, Project: "Alpha"}} {
		second, err := d.statsAt(q, now.Add(30*time.Second))
		require.NoError(t, err)
		assert.Equal(t, []string{dir, statsSidecarPath(cfg.LogsDir, id, "code", completed)}, checked)
		assert.Equal(t, int64(completed+10), second.Totals.TokensIn)
		assert.Equal(t, 1, second.Live.Running)
		checked = nil
	}

	write(1, 100)
	next, err := d.statsAt(query, now.Add(statsSidecarTTL))
	require.NoError(t, err)
	assert.Equal(t, int64(completed+10+99), next.Totals.TokensIn, "an in-place edit does not touch the ticket directory")
}

func TestStatsRevalidatesDirectoryChanges(t *testing.T) {
	cfg := todayTestConfig(t)
	d := New(cfg)
	const id = "completed"
	start := time.Now().Add(-time.Hour)
	row := ticket.HistoryEntry{Stage: "code", StartedAt: &start, CompletedAt: new(start.Add(time.Minute))}
	d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Pipeline: "pipe", History: []ticket.HistoryEntry{row, row}}})
	path := statsSidecarPath(cfg.LogsDir, id, "code", 0)
	write := func(run int, input int64) {
		writeCostSidecar(t, cfg.LogsDir, id, "code", run, completeCostSidecar("claude-haiku-4-5", input, 0, 0, 0))
	}
	now := time.Now().Add(time.Minute)
	poll := func(want int64) {
		t.Helper()
		// Make successive directory stamps distinct even on coarse filesystems.
		if _, err := os.Stat(filepath.Dir(path)); err == nil {
			stamp := now.Add(-time.Hour)
			require.NoError(t, os.Chtimes(filepath.Dir(path), stamp, stamp))
		}
		result, err := d.statsAt(web.StatsQuery{Days: 7}, now)
		require.NoError(t, err)
		assert.Equal(t, want, result.Totals.TokensIn)
		now = now.Add(30 * time.Second)
	}
	poll(0)
	write(0, 5)
	poll(5)
	info, err := os.Stat(path)
	require.NoError(t, err)
	replacement := path + ".tmp"
	require.NoError(t, os.WriteFile(replacement, []byte(completeCostSidecar("claude-haiku-4-5", 9, 0, 0, 0)), 0o600))
	require.NoError(t, os.Chtimes(replacement, info.ModTime(), info.ModTime()))
	require.NoError(t, os.Rename(replacement, path))
	poll(9)
	write(1, 4)
	poll(13)
	require.NoError(t, os.Remove(path))
	poll(4)
}

func TestStatsHistoryDoesNotDelayTicketCostOrToday(t *testing.T) {
	cfg := todayTestConfig(t)
	d := New(cfg)
	const id = "priced"
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(36 * time.Hour)
	row := ticket.HistoryEntry{Stage: "code", StartedAt: new(now.Add(-time.Hour)), CompletedAt: new(now.Add(-time.Minute))}
	d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Pipeline: "pipe", History: []ticket.HistoryEntry{row}}})
	write := func(input int64) {
		writeCostSidecar(t, cfg.LogsDir, id, "code", 0, completeCostSidecar("claude-haiku-4-5", input, 0, 0, 0))
	}
	write(1)
	initial, err := d.statsAt(web.StatsQuery{Days: 7}, now)
	require.NoError(t, err)
	require.Equal(t, int64(1), initial.Totals.TokensIn)
	write(10)
	cost, err := d.GetTicketCost(id)
	require.NoError(t, err)
	require.NotNil(t, cost.CostUSD)
	assert.Equal(t, "0.000010", *cost.CostUSD)
	refreshed, err := d.statsAt(web.StatsQuery{Days: 7}, now.Add(30*time.Second))
	require.NoError(t, err)
	assert.Equal(t, int64(10), refreshed.Totals.TokensIn)
	write(100)
	today, err := d.todayData("", now.Add(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, web.TodaySpendPart{Tokens: 100, MicroUSD: 100, Priced: 1}, today.Spend.Other)
}

func TestStatsConcurrentQueriesShareWalk(t *testing.T) {
	cfg := todayTestConfig(t)
	d := New(cfg)
	const id = "concurrent"
	start := time.Now().Add(-time.Hour)
	row := ticket.HistoryEntry{Stage: "code", StartedAt: &start, CompletedAt: new(start.Add(time.Minute))}
	d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Pipeline: "pipe", History: []ticket.HistoryEntry{row}}})
	writeCostSidecar(t, cfg.LogsDir, id, "code", 0, completeCostSidecar("claude-haiku-4-5", 42, 0, 0, 0))
	dir := filepath.Join(cfg.LogsDir, id)
	bothFilters, release := make(chan struct{}), make(chan struct{})
	var directories, tapes atomic.Int32
	d.stats.stat = func(path string) (os.FileInfo, error) {
		if path == dir {
			if directories.Add(1) == 2 {
				close(bothFilters)
			}
		} else {
			tapes.Add(1)
			<-release
		}
		return os.Stat(path)
	}
	now := time.Now().Add(time.Minute)
	var wg sync.WaitGroup
	for i, pipeline := range []string{"", "pipe"} {
		at := now.Add(time.Duration(i) * time.Millisecond)
		for range 6 {
			wg.Go(func() {
				result, err := d.statsAt(web.StatsQuery{Days: 7, Pipeline: pipeline}, at)
				assert.NoError(t, err)
				assert.Equal(t, int64(42), result.Totals.TokensIn)
			})
		}
	}
	select {
	case <-bothFilters:
	case <-time.After(5 * time.Second):
		t.Error("one filter blocked the other during tape I/O")
	}
	close(release)
	wg.Wait()
	assert.Equal(t, int32(2), directories.Load(), "one history walk per filter")
	assert.Equal(t, int32(1), tapes.Load(), "both filters share the completed tape")
}
