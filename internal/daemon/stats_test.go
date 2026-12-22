package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/stats"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestStatsCurrentFieldCache(t *testing.T) {
	d, add := boardFieldFixture(t)
	d.stats = newStatsCache()
	now := time.Date(2026, 8, 12, 12, 0, 0, 0, time.UTC)
	publish := func(id string, status ticket.Status, values map[string]any) {
		t.Helper()
		add(id, "/api", values)
		ts := d.tickets[id]
		ts.ticket.Status, ts.ticket.CompletedAt = status, &now
		d.installTicketLocked(id, ts)
	}
	publish("a", ticket.StatusDone, map[string]any{"size": "small", "ready": false})
	publish("b", ticket.StatusArchived, map[string]any{"size": "large", "ready": true})
	publish("c", ticket.StatusArchived, nil)
	publish("d", ticket.StatusDone, map[string]any{"size": "invalid", "ready": "false"})

	// All reads use the same instant, inside a single result-cache interval.
	read := func(field string) []stats.FieldCount {
		t.Helper()
		result, err := d.statsAt(web.StatsQuery{Days: 7, Field: field}, now)
		require.NoError(t, err)
		require.Equal(t, field, result.Field)
		require.Equal(t, 4, result.Totals.Shipped)
		return result.FieldCounts
	}
	require.Nil(t, read(""))
	require.Equal(t, []stats.FieldCount{{Value: false, Count: 1}, {Value: true, Count: 1}, {Count: 2}}, read("test/ready"))
	require.Equal(t, []stats.FieldCount{{Value: "small", Count: 1}, {Value: "large", Count: 1}, {Count: 2}}, read("test/size"))

	// A same-status edit changes the breakdown, not historical throughput.
	ts := d.tickets["a"]
	require.NoError(t, ts.ticket.PatchPluginFields("test", "test", 1, map[string]any{"size": "large"}, []string{"ready"}))
	d.installTicketLocked("a", ts)
	require.Equal(t, []stats.FieldCount{{Value: false}, {Value: true, Count: 1}, {Count: 3}}, read("test/ready"))
	require.Equal(t, []stats.FieldCount{{Value: "small"}, {Value: "large", Count: 2}, {Count: 2}}, read("test/size"))

	// Reload with a new enum order, without changing the ticket snapshot.
	catalog := d.config().TicketFields.Clone()
	field := catalog["test/size"]
	field.Enum = []string{"large", "small"}
	catalog["test/size"] = field
	d.cfg.Store(&config.Config{TicketFields: catalog})
	require.Equal(t, []stats.FieldCount{{Value: "large", Count: 2}, {Value: "small"}, {Count: 2}}, read("test/size"))
	for _, key := range []string{"test/rank", "test/unknown"} {
		_, err := d.GetStats(web.StatsQuery{Days: 7, Field: key})
		require.ErrorIs(t, err, web.ErrInvalidConfig)
	}
}

func TestStatsCacheResultsAreBounded(t *testing.T) {
	c := newStatsCache()
	now := time.Now()

	// project and pipeline reach the key straight from the query string, so a
	// page on another origin can ask for as many distinct ones as it likes.
	for i := range statsCacheMax + 20 {
		c.result(fmt.Sprintf("98\x00p%d\x00", i), now.Add(time.Duration(i)*time.Millisecond), func() web.StatsInfo {
			return web.StatsInfo{Live: stats.Live{Running: i}}
		})
	}
	assert.LessOrEqual(t, len(c.results), statsCacheMax)

	newest := c.result(fmt.Sprintf("98\x00p%d\x00", statsCacheMax+19), now.Add(time.Second), func() web.StatsInfo {
		return web.StatsInfo{}
	})
	assert.Equal(t, statsCacheMax+19, newest.Live.Running, "the newest entry survives; the oldest are the ones dropped")
}

func TestStatsCacheSidecar(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, in int) string {
		path := filepath.Join(dir, name)
		data, err := json.Marshal(logfmt.Tape{
			Version: logfmt.TapeVersion, Agent: "claude", Model: "sonnet-4.6",
			UsageRevision: logfmt.ClaudeUsageRevision, Totals: logfmt.Usage{Input: in},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, data, 0o644))
		return path
	}

	t.Run("a run in flight is asked again", func(t *testing.T) {
		c := newStatsCache()
		path := filepath.Join(dir, "live.0.events.json")

		_, ok := c.sidecarMetadata(path, false)
		require.False(t, ok, "nothing written yet")

		write("live.0.events.json", 42)
		metadata, ok := c.sidecarMetadata(path, false)
		require.True(t, ok)
		require.NotNil(t, metadata.Usage)
		assert.Equal(t, 42, metadata.Usage.Input, "the cache retains raw disjoint usage")
	})

	t.Run("cost and Today notice a late tape for a completed run", func(t *testing.T) {
		c := newStatsCache()
		path := filepath.Join(dir, "ended.0.events.json")

		_, ok := c.sidecarMetadata(path, true)
		require.False(t, ok)
		write("ended.0.events.json", 7)
		metadata, ok := c.sidecarMetadata(path, true)
		require.True(t, ok)
		require.NotNil(t, metadata.Usage)
		assert.Equal(t, 7, metadata.Usage.Input)
	})
}

func TestSimpleTicketRun(t *testing.T) {
	now := time.Now()
	oldStart, oldEnd := now.Add(-2*time.Hour), now.Add(-time.Hour)
	tests := []struct {
		name      string
		ticket    ticket.Ticket
		wantRun   bool
		wantIndex int
	}{
		{name: "unrecorded completed run", ticket: ticket.Ticket{ID: "kon-simple", StartedAt: &now, CompletedAt: &now}, wantRun: true},
		{name: "unrecorded paused run", ticket: ticket.Ticket{ID: "kon-paused", Status: ticket.StatusPaused, StartedAt: &now}, wantRun: true},
		{
			name:    "completed legacy ticket after annotation still needs synthetic stage run",
			wantRun: true, wantIndex: 1,
			ticket: ticket.Ticket{ID: "kon-annotated", StartedAt: &now, CompletedAt: &now, History: []ticket.HistoryEntry{
				{Stage: simpleStageName, Kind: ticket.KindAnnotation, CompletedAt: &now},
			}},
		},
		{
			name:    "paused legacy ticket after annotation still needs synthetic stage run",
			wantRun: true, wantIndex: 1,
			ticket: ticket.Ticket{ID: "kon-paused-annotated", Status: ticket.StatusPaused, StartedAt: &now, History: []ticket.HistoryEntry{
				{Stage: simpleStageName, Kind: ticket.KindAnnotation, CompletedAt: &now},
			}},
		},
		{
			name: "annotation without simple completion",
			ticket: ticket.Ticket{ID: "kon-only-annotation", StartedAt: &now, History: []ticket.HistoryEntry{
				{Stage: simpleStageName, Kind: ticket.KindAnnotation, CompletedAt: &now},
			}},
		},
		{
			name: "failed annotation does not invent a simple run",
			ticket: ticket.Ticket{ID: "kon-failed-annotation", Status: ticket.StatusPaused, StartedAt: &now, AnnotationReturnStatus: ticket.StatusOpen, History: []ticket.HistoryEntry{
				{Stage: simpleStageName, Kind: ticket.KindAnnotation, CompletedAt: &now},
			}},
		},
		{name: "active standalone retry excludes its old completed run", ticket: ticket.Ticket{ID: "kon-live", Status: ticket.StatusInProgress, StartedAt: &now, CompletedAt: &now}},
		{name: "pipeline ticket", ticket: ticket.Ticket{ID: "kon-pipe", Pipeline: "pipe", StartedAt: &now, CompletedAt: &now}},
		{
			name: "real blocked standalone run is not synthesized",
			ticket: ticket.Ticket{ID: "kon-blocked", Status: ticket.StatusPaused, StartedAt: &now, History: []ticket.HistoryEntry{
				{Stage: simpleStageName, StartedAt: &now, CompletedAt: &now, RunOutcome: ticket.RunOutcomeBlocked},
			}},
		},
		{
			name: "real legacy standalone run is not synthesized",
			ticket: ticket.Ticket{ID: "kon-legacy", Status: ticket.StatusDone, StartedAt: &now, CompletedAt: &now, History: []ticket.HistoryEntry{
				{Stage: simpleStageName, StartedAt: &now, CompletedAt: &now},
			}},
		},
		{
			name:    "removed pipeline history does not suppress a later standalone run",
			wantRun: true,
			ticket: ticket.Ticket{ID: "kon-retargeted", Status: ticket.StatusDone, StartedAt: &now, CompletedAt: &now, History: []ticket.HistoryEntry{
				{Stage: "code", StartedAt: &oldStart, CompletedAt: &oldEnd},
			}},
		},
		{
			name:    "unparented child history does not suppress a later paused run",
			wantRun: true, wantIndex: 1,
			ticket: ticket.Ticket{ID: "kon-unparented", Status: ticket.StatusPaused, StartedAt: &now, History: []ticket.HistoryEntry{
				{Stage: simpleStageName, StartedAt: &oldStart, CompletedAt: &oldEnd, RunOutcome: ticket.RunOutcomeBlocked},
			}},
		},
		{
			name: "recorded current run can start after ticket pickup",
			ticket: ticket.Ticket{ID: "kon-delayed", Status: ticket.StatusDone, StartedAt: &oldStart, CompletedAt: &now, History: []ticket.HistoryEntry{
				{Stage: simpleStageName, StartedAt: &oldEnd, CompletedAt: &now, RunOutcome: ticket.RunOutcomeComplete},
			}},
		},
		{
			name: "recorded current completion without a start is not synthesized",
			ticket: ticket.Ticket{ID: "kon-no-start", Status: ticket.StatusDone, StartedAt: &oldStart, CompletedAt: &now, History: []ticket.HistoryEntry{
				{Stage: simpleStageName, CompletedAt: &now},
			}},
		},
		{
			name: "supervisor uses recorded history only",
			ticket: ticket.Ticket{ID: "kon-epic", Kind: ticket.KindEpic, EpicExecution: ticket.EpicExecutionAgent,
				Status: ticket.StatusDone, StartedAt: &now, CompletedAt: &now,
				History: []ticket.HistoryEntry{{Stage: simpleStageName, StartedAt: &now, CompletedAt: &now}},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			run, path, ok := simpleTicketRun(&config.Config{DefaultAgent: "claude"}, "/logs", &tc.ticket)
			assert.Equal(t, tc.wantRun, ok)
			if !tc.wantRun {
				assert.Zero(t, run)
				assert.Empty(t, path)
				return
			}
			assert.Equal(t, simpleStageName, run.Stage)
			assert.Equal(t, statsSidecarPath("/logs", tc.ticket.ID, simpleStageName, tc.wantIndex), path)
			assert.Empty(t, run.RunOutcome, "synthesized legacy runs are not verified completions")
		})
	}
}

func TestStatsSnapshotStandaloneOutcomes(t *testing.T) {
	now := time.Now()
	start := now.Add(-time.Minute)
	cases := []struct {
		name      string
		outcome   ticket.RunOutcome
		exit      int
		firstPass float64
		complete  int
		blocked   int
		protocol  int
		failed    int
		unknown   int
	}{
		{name: "verified complete", outcome: ticket.RunOutcomeComplete, firstPass: 100, complete: 1},
		{name: "blocked exit zero", outcome: ticket.RunOutcomeBlocked, blocked: 1},
		{name: "protocol error exit zero", outcome: ticket.RunOutcomeProtocolError, protocol: 1},
		{name: "semantic failure exit zero", outcome: ticket.RunOutcomeFailed, failed: 1},
		{name: "legacy exit zero remains unverified", unknown: 1},
		{name: "legacy runner failure remains unverified", exit: 7, unknown: 1},
		{name: "complete with runner failure is not first pass", outcome: ticket.RunOutcomeComplete, exit: 7, complete: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tk := &ticket.Ticket{
				ID: "kon-standalone", Status: ticket.StatusDone, StartedAt: &start, CompletedAt: &now,
				History: []ticket.HistoryEntry{{
					Stage: simpleStageName, Agent: "claude", StartedAt: &start, CompletedAt: &now,
					RunOutcome: tc.outcome, ExitCode: tc.exit,
				}},
			}
			cfg := &config.Config{LogsDir: t.TempDir(), DefaultAgent: "claude"}
			d := &Daemon{}
			d.installTicketLocked(tk.ID, &ticketState{ticket: tk})
			snapshot, _ := d.statsSnapshot(cfg, stats.Options{Now: now})
			require.Len(t, snapshot, 1)
			projected := snapshot[0]
			require.Len(t, projected.ticket.History, 1, "a real standalone run must be counted exactly once")
			assert.Equal(t, string(tc.outcome), projected.ticket.History[0].RunOutcome)
			assert.Equal(t, tc.exit, projected.ticket.History[0].ExitCode)
			assert.Equal(t, []string{filepath.Join(cfg.LogsDir, tk.ID, "default.0.events.json")}, projected.paths)

			result := stats.Compute([]stats.Ticket{projected.ticket}, stats.Options{Now: now, Days: 7})
			assert.Equal(t, 1, result.Totals.Runs)
			assert.Equal(t, tc.firstPass, result.Totals.FirstPassPct)
			require.Len(t, result.Agents, 1)
			assert.Equal(t, tc.firstPass, result.Agents[0].FirstPassPct)
			require.Len(t, result.Stages, 1)
			stage := result.Stages[0]
			assert.Equal(t, tc.complete, stage.Complete)
			assert.Equal(t, tc.blocked, stage.Blocked)
			assert.Equal(t, tc.protocol, stage.ProtocolError)
			assert.Equal(t, tc.failed, stage.Failed)
			assert.Equal(t, tc.unknown, stage.Unknown)
			if tc.exit == 0 {
				assert.Zero(t, stage.RunnerFailed)
			} else {
				assert.Equal(t, 1, stage.RunnerFailed)
			}
		})
	}
}

func TestStatsSnapshotGraphVisitQuality(t *testing.T) {
	now := time.Date(2026, time.September, 1, 12, 0, 0, 0, time.UTC)
	start := now.Add(-time.Minute)
	history := []ticket.HistoryEntry{
		{WorkflowExecutionID: "exec-1", NodeVisitID: "visit-1", RunOutcome: ticket.RunOutcomeComplete},
		{WorkflowExecutionID: "exec-1", NodeVisitID: "visit-2", RunOutcome: ticket.RunOutcomeFailed},
		{WorkflowExecutionID: "exec-1", NodeVisitID: "visit-2", RunOutcome: ticket.RunOutcomeComplete},
		{WorkflowExecutionID: "exec-2", NodeVisitID: "visit-1", RunOutcome: ticket.RunOutcomeComplete},
		{WorkflowExecutionID: "exec-2", NodeVisitID: "visit-2", RunOutcome: ticket.RunOutcomeWaiting},
		{WorkflowExecutionID: "exec-2", NodeVisitID: "visit-2", RunOutcome: ticket.RunOutcomeComplete, Continuation: true},
	}
	for i := range history {
		history[i].Stage = "review"
		history[i].Agent = "claude"
		history[i].StartedAt = &start
		history[i].CompletedAt = &now
	}
	tk := &ticket.Ticket{ID: "kon-graph-stats", Pipeline: "graph", History: history}
	cfg := &config.Config{LogsDir: t.TempDir()}
	d := &Daemon{}
	d.installTicketLocked(tk.ID, &ticketState{ticket: tk})
	snapshot, _ := d.statsSnapshot(cfg, stats.Options{Now: now})
	require.Len(t, snapshot, 1)
	projected := snapshot[0].ticket
	require.Len(t, projected.History, len(history))
	for i, run := range projected.History {
		assert.Equal(t, history[i].WorkflowExecutionID, run.WorkflowExecutionID)
		assert.Equal(t, history[i].NodeVisitID, run.NodeVisitID)
		assert.Equal(t, history[i].Continuation, run.Continuation)
		assert.Equal(t, i, run.Run, "stage counters increase across visits and executions")
	}

	result := stats.Compute([]stats.Ticket{projected}, stats.Options{Now: now, Days: 7})
	assert.Equal(t, 6, result.Totals.Runs)
	assert.Equal(t, 75.0, result.Totals.FirstPassPct)
	require.Len(t, result.Stages, 1)
	assert.Equal(t, 6, result.Stages[0].Runs)
	assert.InDelta(t, 100.0/6, result.Stages[0].RetryPct, 0.001)
	require.Len(t, result.Agents, 1)
	assert.Equal(t, 75.0, result.Agents[0].FirstPassPct)
	assert.Equal(t, 1.0, result.Agents[0].RetriesPerTicket)
}

func TestStatsSnapshotRetargetedStandaloneRun(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	oldStart, oldEnd := now.Add(-2*time.Hour), now.Add(-time.Hour)
	start := now.Add(-time.Minute)
	for _, stage := range []string{"code", simpleStageName} {
		t.Run(stage, func(t *testing.T) {
			tk := &ticket.Ticket{
				ID: "kon-retargeted", Status: ticket.StatusDone, Agent: "claude", StartedAt: &start, CompletedAt: &now,
				History: []ticket.HistoryEntry{{Stage: stage, Agent: "claude", StartedAt: &oldStart, CompletedAt: &oldEnd}},
			}
			cfg := &config.Config{LogsDir: t.TempDir()}
			index := stageRunIndex(tk, simpleStageName)
			path := statsSidecarPath(cfg.LogsDir, tk.ID, simpleStageName, index)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			data, err := json.Marshal(logfmt.Tape{Version: logfmt.TapeVersion, Totals: logfmt.Usage{Input: 123, Output: 45}})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, data, 0o644))
			d := &Daemon{}
			d.installTicketLocked(tk.ID, &ticketState{ticket: tk})
			snapshot, _ := d.statsSnapshot(cfg, stats.Options{Now: now})
			require.Len(t, snapshot, 1)
			require.Len(t, snapshot[0].ticket.History, 2)
			assert.Equal(t, index, snapshot[0].ticket.History[1].Run)
			assert.Equal(t, path, snapshot[0].paths[1])
			newStatsCache().fillUsage(snapshot, stats.Options{Now: now, Days: 7})
			result := stats.Compute([]stats.Ticket{snapshot[0].ticket}, stats.Options{Now: now, Days: 7})
			assert.Equal(t, 2, result.Totals.Runs)
			assert.Equal(t, int64(123), result.Totals.TokensIn)
			assert.Equal(t, int64(45), result.Totals.TokensOut)
			for _, s := range result.Stages {
				if s.Name == simpleStageName {
					assert.Equal(t, int64(time.Minute/time.Millisecond), s.P50MS)
				}
			}
		})
	}
}

func TestStatsSnapshotImportedHistory(t *testing.T) {
	now := time.Now()
	start := now.Add(-time.Minute)
	tk := &ticket.Ticket{ID: "kon-imported-stats", Pipeline: "pipe", ImportedHistoryCount: 3, History: []ticket.HistoryEntry{
		{Stage: "code", StartedAt: &start, CompletedAt: &now},
		{Stage: "plan", StartedAt: &start, CompletedAt: &now},
		{Stage: "code", Kind: ticket.KindAnnotation, StartedAt: &start, CompletedAt: &now},
		{Stage: "code", Run: 0, StartedAt: &start, CompletedAt: &now},
	}}
	cfg := &config.Config{LogsDir: t.TempDir()}
	for _, row := range []struct {
		stage string
		run   int
		input int64
	}{{"code", 0, 1000}, {"plan", 0, 1000}, {"code", 1, 1000}, {"code", 2, 1}} {
		writeCostSidecar(t, cfg.LogsDir, tk.ID, row.stage, row.run, completeCostSidecar("claude-haiku-4-5", row.input, 0, 0, 0))
	}
	d := &Daemon{}
	d.installTicketLocked(tk.ID, &ticketState{ticket: tk})
	snapshot, _ := d.statsSnapshot(cfg, stats.Options{Now: now})
	require.Len(t, snapshot, 1)
	require.Len(t, snapshot[0].ticket.History, 1)
	assert.Equal(t, 1, snapshot[0].ticket.History[0].Run, "stage attempts exclude annotations but retain imported occurrences")
	assert.Equal(t, []string{statsSidecarPath(cfg.LogsDir, tk.ID, "code", 2)}, snapshot[0].paths)
	cache := newStatsCache()
	opts := stats.Options{Now: now, Days: 7}
	cache.fillUsage(snapshot, opts)
	result := stats.Compute([]stats.Ticket{snapshot[0].ticket}, opts)
	assert.Equal(t, 1, result.Totals.Runs)
	assert.Equal(t, int64(1), result.Totals.TokensIn)
	assert.Len(t, cache.sidecars, 1)

	tk.ImportedHistoryCount = len(tk.History)
	d.installTicketLocked(tk.ID, d.tickets[tk.ID])
	snapshot, _ = d.statsSnapshot(cfg, stats.Options{Now: now})
	require.Len(t, snapshot, 1)
	assert.Empty(t, snapshot[0].ticket.History)
	assert.Empty(t, snapshot[0].paths)
}

func TestStatsSnapshotClaimedLegacyStandalone(t *testing.T) {
	cfg := &config.Config{LogsDir: t.TempDir()}
	tk := &ticket.Ticket{ID: "kon-claimed-legacy", Status: ticket.StatusOpen}
	writeCostSidecar(t, cfg.LogsDir, tk.ID, simpleStageName, 0, completeCostSidecar("claude-haiku-4-5", 1000, 0, 0, 0))
	d := &Daemon{}
	d.installTicketLocked(tk.ID, &ticketState{ticket: tk})
	now := time.Now()
	snapshot, _ := d.statsSnapshot(cfg, stats.Options{Now: now})
	require.Len(t, snapshot, 1)
	assert.Empty(t, snapshot[0].ticket.History)
	assert.Empty(t, snapshot[0].paths)
	cache := newStatsCache()
	cache.fillUsage(snapshot, stats.Options{Now: now, Days: 7})
	assert.Empty(t, cache.sidecars)
}

func TestImportedHistoryDoesNotSuppressLaterStandalone(t *testing.T) {
	now := time.Now()
	future := now.Add(time.Hour)
	tk := &ticket.Ticket{
		ID: "kon-later-standalone", Status: ticket.StatusDone, StartedAt: &now, CompletedAt: &now,
		ImportedHistoryCount: 2,
		History: []ticket.HistoryEntry{
			{Stage: simpleStageName, StartedAt: &future, CompletedAt: &future},
			{Stage: simpleStageName, Kind: ticket.KindAnnotation, CompletedAt: &future},
		},
	}
	cfg := &config.Config{LogsDir: t.TempDir()}
	writeCostSidecar(t, cfg.LogsDir, tk.ID, simpleStageName, 2, completeCostSidecar("claude-haiku-4-5", 1, 0, 0, 0))
	d := costTestDaemon(t, cfg.LogsDir, tk)
	cost, err := d.GetTicketCost(tk.ID)
	require.NoError(t, err)
	require.Len(t, cost.Runs, 1)
	assert.Nil(t, cost.Runs[0].HistoryIndex)
	assert.Equal(t, 2, cost.Runs[0].Run)
	require.NotNil(t, cost.CostUSD)
	assert.Equal(t, "0.000001", *cost.CostUSD)

	snapshot, _ := d.statsSnapshot(cfg, stats.Options{Now: now})
	require.Len(t, snapshot, 1)
	require.Len(t, snapshot[0].ticket.History, 1)
	assert.Equal(t, 1, snapshot[0].ticket.History[0].Run)
	assert.Equal(t, []string{statsSidecarPath(cfg.LogsDir, tk.ID, simpleStageName, 2)}, snapshot[0].paths)
}

func TestStatsSidecarPathRejectsAPlantedStage(t *testing.T) {
	logs := "/var/logs"
	assert.Equal(t, filepath.Join(logs, "kon-1", "step1.2.events.json"),
		statsSidecarPath(logs, "kon-1", "step1", 2))

	// History is ticket frontmatter, which anyone can edit. filepath.Join would
	// clean these into a path outside the ticket's own log directory.
	for _, stage := range []string{"", ".", "..", "../../etc/passwd", "a/b", `a\b`} {
		assert.Empty(t, statsSidecarPath(logs, "kon-1", stage, 0), stage)
	}
}
