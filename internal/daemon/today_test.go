package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestTodayLocalDay(t *testing.T) {
	for _, tc := range []struct {
		zone, date, start string
		elapsed           time.Duration
		buckets           int
	}{
		{"America/Los_Angeles", "2026-03-08", "2026-03-08T00:00:00-08:00", 23 * time.Hour, 23},
		{"America/Los_Angeles", "2026-11-01", "2026-11-01T00:00:00-07:00", 25 * time.Hour, 25},
		{"America/Santiago", "2026-09-06", "2026-09-06T01:00:00-03:00", 23 * time.Hour, 23},
		{"America/Havana", "2025-11-02", "2025-11-02T00:00:00-04:00", 25 * time.Hour, 25},
		{"Australia/Lord_Howe", "2026-10-04", "2026-10-04T00:00:00+10:30", 23*time.Hour + 30*time.Minute, 24},
		{"America/Los_Angeles", "2400-12-31", "2400-12-31T00:00:00-08:00", 24 * time.Hour, 24},
	} {
		t.Run(tc.zone+"/"+tc.date, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			require.NoError(t, err)
			now, err := time.ParseInLocation(time.DateTime, tc.date+" 18:00:00", loc)
			require.NoError(t, err)
			start, end := todayDayBounds(now)
			assert.Equal(t, tc.start, start.Format(time.RFC3339))
			boardStart, _, err := (web.BoardQueryRequest{Day: tc.date, TimeZone: tc.zone}).LocalDay()
			require.NoError(t, err)
			assert.True(t, boardStart.Equal(start), "board starts at %s, Today at %s", boardStart, start)
			assert.Equal(t, tc.elapsed, end.Sub(start))
			assert.Equal(t, "00:00", end.Format("15:04"))
			hours := todayHours(start, end)
			require.Len(t, hours, tc.buckets)
			for i := 1; i < len(hours); i++ {
				assert.True(t, hours[i].Start.After(hours[i-1].Start))
			}
		})
	}

	loc, err := time.LoadLocation("America/Los_Angeles")
	require.NoError(t, err)
	now := time.Date(2026, 11, 1, 4, 0, 0, 0, loc)
	start, end := todayDayBounds(now)
	day := web.TodayInfo{Start: start, End: end, UpdatedAt: now, Hours: todayHours(start, end)}
	first, second := day.Hours[1].Start, day.Hours[2].Start
	assert.Equal(t, day.Hours[1].Label, day.Hours[2].Label)
	assert.NotEqual(t, first.Format(time.RFC3339), second.Format(time.RFC3339))
	todayAddTime(&day, first.Add(30*time.Minute), second.Add(15*time.Minute), false)
	todayMarkScheduled(&day, second.Add(30*time.Minute))
	assert.Equal(t, 0.5, day.Hours[1].Working)
	assert.Equal(t, 0.25, day.Hours[2].Working)
	assert.False(t, day.Hours[1].Scheduled)
	assert.True(t, day.Hours[2].Scheduled)
}

func TestTodayTicketData(t *testing.T) {
	cfg := todayTestConfig(t)
	d := New(cfg)
	loc := time.FixedZone("test server time", -8*60*60)
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, loc)
	at := func(m int) *time.Time { return new(day.Add(time.Duration(m) * time.Minute)) }
	alpha, beta := cfg.Projects["Alpha"].Path, cfg.Projects["Beta"].Path
	add := func(tk ticket.Ticket) {
		d.installTicketLocked(tk.ID, &ticketState{ticket: &tk})
	}
	add(ticket.Ticket{ID: "done", Kontora: true, Path: alpha, Status: ticket.StatusDone,
		CompletedAt: at(950), Branch: "topic", Pipeline: "pipe", ImportedHistoryCount: 1,
		History: []ticket.HistoryEntry{
			{Stage: "code", StartedAt: at(60), CompletedAt: at(120), ExitCode: 1}, // imported: reserves tape 0
			{Stage: "code", StartedAt: at(870), CompletedAt: at(930)},
			{Stage: "code", Kind: ticket.KindAnnotation, StartedAt: at(930), CompletedAt: at(945), ExitCode: 1},
		}})
	inputs, ok := d.mergeInputs(d.tickets["done"].ticket)
	require.True(t, ok)
	d.mergeStates["done"] = mergeStateEntry{inputs: inputs, value: mergeStateResult{state: "unmerged"}}
	todayTestTape(t, statsSidecarPath(cfg.LogsDir, "done", "code", 1), logfmt.Tape{
		Agent: "claude", Model: "claude-haiku-4-5",
		Totals: logfmt.Usage{Input: 100, CacheRead: 20, CacheCreate: 4, Output: 30},
		ModelUsage: map[string]logfmt.Usage{
			"claude-haiku-4-5": {Input: 100, CacheRead: 20, CacheCreate: 4, Output: 10},
			"claude-opus-4-6":  {Output: 20},
		},
	})
	todayTestTape(t, statsSidecarPath(cfg.LogsDir, "done", "code", 2), logfmt.Tape{
		Agent: "claude", Model: "not-in-catalog", Totals: logfmt.Usage{Output: 7},
	})
	add(ticket.Ticket{ID: "archived", Path: alpha, Status: ticket.StatusArchived, ArchivedFrom: ticket.StatusDone,
		StartedAt: at(-30), CompletedAt: at(30)})
	add(ticket.Ticket{ID: "archived-cancel", Path: alpha, Status: ticket.StatusArchived,
		ArchivedFrom: ticket.StatusCancelled, CompletedAt: at(40)})
	add(ticket.Ticket{ID: "prior-completion", Path: alpha, Status: ticket.StatusDone, CompletedAt: at(-1)})
	add(ticket.Ticket{ID: "future-completion", Path: alpha, Status: ticket.StatusDone, CompletedAt: at(1440)})
	add(ticket.Ticket{ID: "failed", Path: alpha, Status: ticket.StatusOpen, Pipeline: "pipe", History: []ticket.HistoryEntry{
		{Stage: "verify", StartedAt: at(-15), CompletedAt: at(15), RunOutcome: ticket.RunOutcomeProtocolError},
	}})
	add(ticket.Ticket{ID: "blocked", Path: alpha, Status: ticket.StatusPaused, Pipeline: "pipe", History: []ticket.HistoryEntry{
		{Stage: "code", StartedAt: at(240), CompletedAt: at(270), RunOutcome: ticket.RunOutcomeBlocked},
	}})
	add(ticket.Ticket{ID: "question", Kontora: true, Path: alpha, Status: ticket.StatusInProgress})
	d.waiting["question"] = waitingState{Tool: "ask_user", Since: *at(950)}
	d.running["question"] = nil
	d.liveRuns["question"] = liveRun{startedAt: *at(920)}
	add(ticket.Ticket{ID: "review", Path: beta, Status: ticket.StatusHumanReview})
	add(ticket.Ticket{ID: "working", Path: beta, Status: ticket.StatusInProgress})
	d.running["working"] = nil
	d.liveRuns["working"] = liveRun{startedAt: *at(900)}
	add(ticket.Ticket{ID: "queued", Path: beta, Status: ticket.StatusTodo})
	d.queue = priorityQueue{{ticketID: "queued"}}
	add(ticket.Ticket{ID: "scheduled", Kontora: true, Path: alpha, Status: ticket.StatusOpen, ScheduledAt: at(1170).Format(time.RFC3339)})
	add(ticket.Ticket{ID: "overdue", Kontora: true, Path: alpha, Status: ticket.StatusOpen, ScheduledAt: at(900).Format(time.RFC3339)})
	add(ticket.Ticket{ID: "tomorrow", Kontora: true, Path: alpha, Status: ticket.StatusOpen, ScheduledAt: at(1440).Format(time.RFC3339)})
	add(ticket.Ticket{ID: "bad-schedule", Kontora: true, Path: alpha, Status: ticket.StatusOpen, ScheduledAt: "not a date"})

	now := *at(960)
	info, err := d.todayData("", now)
	require.NoError(t, err)
	assert.Equal(t, day, info.Start)
	assert.Equal(t, *at(1440), info.End)
	assert.Equal(t, now, info.UpdatedAt)
	assert.Equal(t, 2, info.Shipped)
	assert.Equal(t, 1, info.Unmerged)
	assert.Equal(t, 1, info.Questions)
	assert.Equal(t, 1, info.Review)
	assert.Equal(t, 1, info.Blocked)
	require.NotNil(t, info.OldestWaiting)
	assert.True(t, info.OldestWaiting.Equal(*at(270)))
	assert.Equal(t, 2, info.StageRuns)
	assert.Equal(t, 1, info.FailedRuns, "counts today's semantic failure, not annotations, imported rows, or a zero-exit blocker")
	assert.Equal(t, 2, info.Running)
	assert.Equal(t, 4, info.Slots)
	assert.Equal(t, 1, info.Queued)
	assert.Equal(t, 1, info.ScheduledTickets)
	assert.False(t, info.AutomationsAvailable)
	assert.Equal(t, []web.TodayProject{{Name: "Alpha", Shipped: 2, Waiting: 2, Running: 1}, {Name: "Beta", Waiting: 1, Running: 1}, {Name: "Empty"}}, info.Projects)
	assert.Equal(t, web.TodaySpendPart{MicroUSD: 657, Tokens: 161, Priced: 1, Unpriced: 1}, info.Spend.Shipped)
	assert.Equal(t, web.TodaySpendPart{Unpriced: 3}, info.Spend.Other)
	require.Len(t, info.Hours, 24)
	assert.Equal(t, 0.75, info.Hours[0].Working, "midnight-spanning runs are clipped, not discarded or carried in whole")
	assert.Equal(t, 2.25, info.Hours[15].Working)
	assert.InDelta(t, 1.0/6, info.Hours[15].Waiting, 1e-10)
	assert.Zero(t, info.Hours[16].Working)
	assert.Zero(t, info.Hours[16].Waiting)
	assert.True(t, info.Hours[19].Scheduled)

	filtered, err := d.todayData("Beta", now.Add(time.Second))
	require.NoError(t, err)
	assert.Equal(t, info.UpdatedAt, filtered.UpdatedAt, "filters share the snapshot")
	assert.Equal(t, []web.TodayProject{{Name: "Beta", Waiting: 1, Running: 1}}, filtered.Projects)
	assert.Equal(t, 1, filtered.Queued)
	assert.Equal(t, 1, filtered.Running)
	assert.Equal(t, 4, filtered.Slots, "slot capacity is board-wide")
	assert.Equal(t, 1, filtered.Review)
	assert.Nil(t, filtered.OldestWaiting, "a review case with no entry timestamp doesn't invent an age")
	assert.Zero(t, filtered.Shipped)
	assert.Zero(t, filtered.FailedRuns)
	assert.Zero(t, filtered.ScheduledTickets)
	assert.Zero(t, filtered.Hours[15].Waiting)
	assert.Equal(t, 1.0, filtered.Hours[15].Working)
	assert.Equal(t, web.TodaySpendPart{Unpriced: 1}, filtered.Spend.Other)

	_, err = d.GetToday("no such project")
	require.ErrorIs(t, err, web.ErrTodayProject)
	empty, err := d.GetToday("Empty")
	require.NoError(t, err)
	assert.Len(t, empty.Projects, 1)
	assert.Zero(t, empty.Shipped)
	assert.False(t, empty.BriefingEnabled)
}

func TestTodayAutomations(t *testing.T) {
	cfg := todayTestConfig(t)
	d := New(cfg)
	store, err := automation.Open(t.TempDir(), "today-tests")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	d.automationStore = store

	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }
	alpha, beta := cfg.Projects["Alpha"].Path, cfg.Projects["Beta"].Path
	spec := func(path, schedule, zone string, enabled bool) automation.Spec {
		return automation.Spec{Name: "test", Prompt: "test fixture", Path: path, Agent: "claude", Model: "claude-haiku-4-5",
			Schedule: schedule, Timezone: zone, Enabled: enabled}
	}
	require.NoError(t, store.Reconcile(map[string]automation.Spec{
		"alpha":    spec(alpha, "1h", "UTC", true),
		"beta":     spec(beta, "0 15 * * *", "America/Los_Angeles", true),
		"disabled": spec(beta, "1h", "UTC", false),
	}, at(9, 30)))
	alphaID, err := store.IDForKey("alpha")
	require.NoError(t, err)
	betaID, err := store.IDForKey("beta")
	require.NoError(t, err)
	finish := func(id, key, outcome string, accepted, start, end time.Time, cost *string) automation.Run {
		run, _, err := store.Allocate(id, "manual", key, time.Time{}, time.Time{}, accepted)
		require.NoError(t, err)
		run, err = store.UpdateRun(id, run.N, func(r *automation.Run) error {
			r.Phase, r.Outcome, r.StartedAt, r.CompletedAt, r.Cost = "terminal", outcome, start, end, cost
			return nil
		})
		require.NoError(t, err)
		return run
	}
	// Use persisted estimates even when the underlying tape is missing.
	finish(alphaID, "failed", "failed", at(12, 15), at(12, 15), at(12, 45), new("0.250000"))
	finish(alphaID, "pre-launch failed", "failed", at(14, 0), time.Time{}, at(14, 10), nil)
	finish(alphaID, "skipped", "skipped", at(14, 15), time.Time{}, at(14, 15), nil)
	betaRun := finish(betaID, "success", "complete", at(11, 10), at(11, 10), at(11, 40), nil)
	todayTestTape(t, filepath.Join(automationRunDir(cfg, betaRun), "events.json"), logfmt.Tape{
		Agent: "claude", Totals: logfmt.Usage{Output: 100}, // price with the frozen model
	})
	// Move an automation to another project after the run. The schedule now
	// belongs to Beta, but the run stays attributed to its original path.
	require.NoError(t, store.Reconcile(map[string]automation.Spec{
		"alpha":    spec(beta, "1h", "UTC", true),
		"beta":     spec(beta, "0 15 * * *", "America/Los_Angeles", true),
		"disabled": spec(beta, "1h", "UTC", false),
	}, at(14, 0)))

	now := at(15, 15)
	info, err := d.todayData("", now)
	require.NoError(t, err)
	assert.True(t, info.AutomationsAvailable)
	assert.Equal(t, 2, info.AutomationRuns)
	assert.Equal(t, 2, info.FailedAutomations)
	assert.Equal(t, alphaID, info.FailedAutomationID)
	assert.Equal(t, 10, info.ScheduledAutomations, "nine anchored interval occurrences plus the cron occurrence at 23:00, not the four-item preview")
	assert.Equal(t, 0.5, info.Hours[12].Working)
	assert.False(t, info.Hours[14].Scheduled)
	assert.True(t, info.Hours[15].Scheduled)
	assert.True(t, info.Hours[23].Scheduled)
	assert.Equal(t, web.TodaySpendPart{MicroUSD: 250500, Tokens: 100, Priced: 2}, info.Spend.Automations)

	filtered, err := d.todayData("Alpha", now)
	require.NoError(t, err)
	assert.Equal(t, 1, filtered.AutomationRuns)
	assert.Equal(t, 2, filtered.FailedAutomations)
	assert.Zero(t, filtered.ScheduledAutomations)
	assert.Equal(t, web.TodaySpendPart{MicroUSD: 250000, Priced: 1}, filtered.Spend.Automations)
}

func TestTodayCacheRefresh(t *testing.T) {
	cfg := todayTestConfig(t)
	d := New(cfg)
	now := time.Date(2026, 12, 9, 23, 59, 57, 0, time.UTC)
	d.installTicketLocked("done", &ticketState{ticket: &ticket.Ticket{ID: "done", Status: ticket.StatusDone, CompletedAt: &now}})
	first, err := d.todayData("", now)
	require.NoError(t, err)
	require.Equal(t, 1, first.Shipped)
	first.Hours[0].Working = 100
	first.Projects[0].Name = "changed by caller"
	cached, err := d.todayData("", now.Add(time.Second))
	require.NoError(t, err)
	assert.Equal(t, now, cached.UpdatedAt)
	assert.Zero(t, cached.Hours[0].Working)
	assert.Equal(t, "Alpha", cached.Projects[0].Name)

	next, err := d.todayData("", now.Add(3*time.Second))
	require.NoError(t, err)
	assert.Equal(t, first.End, next.Start, "midnight invalidates even a fresh cache")
	assert.Zero(t, next.Shipped)

	d.tickets["done"].ticket.CompletedAt = new(next.Start)
	d.installTicketLocked("done", d.tickets["done"])
	refreshed, err := d.todayData("", next.Start.Add(statsTTL))
	require.NoError(t, err)
	assert.Equal(t, 1, refreshed.Shipped, "the next poll sees the new completion")
}

func todayTestConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{
		LogsDir: t.TempDir(), TicketsDir: t.TempDir(), WorktreesDir: t.TempDir(),
		MaxConcurrentAgents: 3, MaxConcurrentEpicSupervisors: 1,
		Projects: map[string]config.Project{"Alpha": {Path: "/repos/first"}, "Beta": {Path: "/repos/second"}, "Empty": {Path: "/repos/empty"}},
	}
}

func todayTestTape(t *testing.T, path string, tape logfmt.Tape) {
	t.Helper()
	tape.Version, tape.UsageRevision = logfmt.TapeVersion, logfmt.ClaudeUsageRevision
	data, err := json.Marshal(tape)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, data, 0o600))
}
