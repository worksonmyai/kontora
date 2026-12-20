package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func activityWatchFixture(t *testing.T, id string) (*Daemon, func(wantUpdate bool)) {
	t.Helper()
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Stage: "step1", Status: ticket.StatusInProgress}})
	events, unsubscribe := d.Subscribe()
	t.Cleanup(unsubscribe)
	var watcher activityWatcher
	return d, func(wantUpdate bool) {
		t.Helper()
		watcher.poll(t.Context(), d)
		if wantUpdate {
			require.Len(t, events, 1)
			require.Equal(t, web.TicketEvent{Type: "activity_updated", Ticket: web.TicketInfo{ID: id}}, <-events)
		}
		require.Empty(t, events)
	}
}

func TestActivityWatcherPi(t *testing.T) {
	const id = "tst-pi"
	d, poll := activityWatchFixture(t, id)
	dir := t.TempDir()
	old := filepath.Join(dir, "old.jsonl")
	appendFile(t, old, piAssistantLine(1, 2, 0, 0))
	before := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(old, before, before))
	lr := liveRun{stage: "step1", startedAt: time.Now(), params: RunnerParams{SessionDir: dir}, rawPath: filepath.Join(dir, "pty.log")}
	d.setLiveRun(id, lr)
	appendFile(t, lr.rawPath, "terminal output")
	poll(false)

	path := filepath.Join(dir, "current.jsonl")
	appendFile(t, path, piAssistantLine(1, 2, 0, 0))
	poll(true)
	appendFile(t, path, piAssistantLine(3, 4, 0, 0))
	appendFile(t, path, piAssistantLine(5, 6, 0, 0))
	poll(true)
	require.Empty(t, d.transcripts.entries)
	info, err := d.GetActivity(web.ActivityQuery{ID: id, Stage: lr.stage})
	require.NoError(t, err)
	require.True(t, info.Live)
	require.NotNil(t, info.Tape)
	appendFile(t, lr.rawPath, "more terminal output")
	poll(false)

	newer := filepath.Join(dir, "newer.jsonl")
	appendFile(t, newer, piAssistantLine(7, 8, 0, 0))
	later := time.Now().Add(time.Minute)
	require.NoError(t, os.Chtimes(newer, later, later))
	require.NoError(t, os.Chtimes(dir, later, later))
	poll(true)
	poll(false)
	lr.run++
	lr.startedAt = later.Add(time.Hour)
	d.setLiveRun(id, lr)
	poll(true) // The previous tape no longer belongs to the active run.
	appendFile(t, path, piAssistantLine(9, 10, 0, 0))
	poll(false)
	d.clearLiveRun(id)
	require.NoError(t, os.Chtimes(path, lr.startedAt, lr.startedAt))
	poll(false)
}

func TestActivityWatcherClaude(t *testing.T) {
	const id = "tst-claude"
	d, poll := activityWatchFixture(t, id)
	dir := t.TempDir()
	project := filepath.Join(dir, "projects", "-worktree")
	main := filepath.Join(project, "session.jsonl")
	child := filepath.Join(project, "session", "subagents", "agent-1.jsonl")
	d.setLiveRun(id, liveRun{stage: "rework", params: RunnerParams{SessionID: "session", Env: map[string]string{"CLAUDE_CONFIG_DIR": dir}}})
	appendFile(t, filepath.Join(project, "other.jsonl"), claudeTextJSONL("other"))
	poll(false)
	appendFile(t, main, claudeTextJSONL("start"))
	poll(true)
	appendFile(t, filepath.Join(filepath.Dir(child), "unrelated.jsonl"), "ignored")
	poll(false)
	appendFile(t, child, claudeTextJSONL("task"))
	poll(true)
	appendFile(t, child, claudeTextJSONL("step"))
	poll(true)
	appendFile(t, child, claudeTextJSONL("done"))
	appendFile(t, main, claudeTextJSONL("end"))
	poll(true)
	poll(false)
	require.NoError(t, os.Remove(child))
	poll(true)
	poll(false)
}

func TestActivityWatcherLogs(t *testing.T) {
	const id = "tst-log"
	d, poll := activityWatchFixture(t, id)
	shared := session.LogPath(d.config().LogsDir, id, "step1")
	_, raw, err := prepareRawCapture(d.config().LogsDir, id, "step1", shared)
	require.NoError(t, err)
	d.setLiveRun(id, liveRun{stage: "step1", rawPath: raw})
	poll(false)
	appendFile(t, shared, "first")
	poll(true)
	require.NoError(t, os.WriteFile(raw, []byte("other"), 0o600))
	later := time.Now().Add(time.Minute)
	require.NoError(t, os.Chtimes(raw, later, later))
	poll(true)
	require.NoError(t, os.Truncate(raw, 0))
	poll(true)
	poll(false)

	d.clearLiveRun(id)
	tk := d.tickets[id].ticket
	tk.GraphState = &ticket.GraphState{VisitID: "visit"}
	tk.InvocationID = "invocation"
	d.installTicketLocked(id, d.tickets[id])
	d.running[id] = func() {}
	appendFile(t, shared, "old run")
	poll(false)
	log := graphLogPath(d.config(), tk)
	appendFile(t, log, "check")
	poll(true)
	delete(d.running, id)
	appendFile(t, log, "late write")
	poll(false)
}

func TestActivityWatcherSubscriberAndBatchLimits(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const count = activityBatch + 3
	for i := range count {
		id := fmt.Sprintf("tst-%02d", i)
		d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Stage: "step1", Status: ticket.StatusInProgress}})
		path := session.LogPath(h.logsDir, id, "step1")
		d.setLiveRun(id, liveRun{stage: "step1", rawPath: path})
		appendFile(t, path, "output")
	}
	var watcher activityWatcher
	watcher.poll(t.Context(), d)
	require.Empty(t, watcher.last)
	events, unsubscribe := d.Subscribe()
	defer unsubscribe()
	watcher.poll(t.Context(), d)
	require.Len(t, events, activityBatch)
	watcher.poll(t.Context(), d)
	require.Len(t, events, count)
	seen := make(map[string]bool)
	for range count {
		seen[(<-events).Ticket.ID] = true
	}
	require.Len(t, seen, count)
	watcher.poll(t.Context(), d)
	require.Empty(t, events)
	unsubscribe()
	watcher.poll(t.Context(), d)
	require.Empty(t, watcher.last)
}

func TestActivityWatcherLoopStops(t *testing.T) {
	const id = "tst-loop"
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id, Stage: "step1", Status: ticket.StatusInProgress}})
	path := session.LogPath(h.logsDir, id, "step1")
	d.setLiveRun(id, liveRun{stage: "step1", rawPath: path})
	events, unsubscribe := d.Subscribe()
	defer unsubscribe()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.activityLoop(ctx)
	}()
	appendFile(t, path, "live")
	select {
	case ev := <-events:
		require.Equal(t, "activity_updated", ev.Type)
	case <-time.After(5 * time.Second):
		t.Fatal("no live activity update")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("activity watcher did not stop")
	}
}

func BenchmarkActivityWatcher(b *testing.B) {
	dir := b.TempDir()
	for _, name := range []string{"step.log", "pi/run.jsonl", "projects/p/s.jsonl", "projects/p/s/subagents/agent-1.jsonl"} {
		path := filepath.Join(dir, name)
		require.NoError(b, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(b, os.WriteFile(path, []byte("output"), 0o600))
	}
	d := &Daemon{
		broker: web.NewSSEBroker(), tickets: make(map[string]*ticketState),
		liveRuns: map[string]liveRun{
			"log":    {rawPath: filepath.Join(dir, "step.log")},
			"pi":     {params: RunnerParams{SessionDir: filepath.Join(dir, "pi")}},
			"claude": {params: RunnerParams{SessionID: "s", Env: map[string]string{"CLAUDE_CONFIG_DIR": dir}}},
		},
	}
	for id := range d.liveRuns {
		d.installTicketLocked(id, &ticketState{ticket: &ticket.Ticket{ID: id}})
	}
	events, unsubscribe := d.Subscribe()
	defer unsubscribe()
	var watcher activityWatcher
	watcher.poll(b.Context(), d)
	require.Len(b, events, len(d.liveRuns))
	b.ReportAllocs()
	for b.Loop() {
		watcher.poll(b.Context(), d)
	}
	require.Len(b, events, len(d.liveRuns))
}
