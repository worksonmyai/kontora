package daemon

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

// schedTaskMD is taskMD with a scheduled_at line and an optional dependency,
// which is what the schedule tests vary. An empty scheduledAt leaves the field
// out entirely.
func (h *testHarness) schedTaskMD(id, status, scheduledAt string, deps ...string) string {
	extra := ""
	if scheduledAt != "" {
		extra += fmt.Sprintf("scheduled_at: %q\n", scheduledAt)
	}
	if len(deps) > 0 {
		extra += "deps: ["
		for i, dep := range deps {
			if i > 0 {
				extra += ", "
			}
			extra += dep
		}
		extra += "]\n"
	}
	return fmt.Sprintf(`---
id: %s
kontora: true
status: %s
pipeline: one-stage
path: %s
%screated: 2026-01-01T00:00:00Z
---
# Test ticket %s
`, id, status, h.repoDir, extra, id)
}

func TestPromoteDueSchedules(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	past := ticket.FormatSchedule(now.Add(-time.Hour))
	future := ticket.FormatSchedule(now.Add(time.Hour))

	cases := []struct {
		name       string
		autoPickUp bool
		files      func(h *testHarness) map[string]string
		// setup runs after the scan and before the promotion pass.
		setup          func(t *testing.T, h *testHarness, d *Daemon)
		wantStatus     ticket.Status
		wantScheduleAt string
		wantQueued     []string
	}{
		{
			name:       "a future schedule leaves the ticket open",
			autoPickUp: true,
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", future)}
			},
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: future,
		},
		{
			name:       "a schedule due exactly now promotes",
			autoPickUp: true,
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", ticket.FormatSchedule(now))}
			},
			wantStatus: ticket.StatusTodo,
			wantQueued: []string{"sch-a"},
		},
		{
			name:       "an overdue schedule promotes and queues",
			autoPickUp: true,
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", past)}
			},
			wantStatus: ticket.StatusTodo,
			wantQueued: []string{"sch-a"},
		},
		{
			name:       "auto_pick_up off promotes but does not queue",
			autoPickUp: false,
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", past)}
			},
			wantStatus: ticket.StatusTodo,
		},
		{
			name:       "an unresolved dependency promotes but holds the queue",
			autoPickUp: true,
			files: func(h *testHarness) map[string]string {
				return map[string]string{
					"sch-a.md": h.schedTaskMD("sch-a", "open", past, "sch-b"),
					"sch-b.md": h.schedTaskMD("sch-b", "todo", ""),
				}
			},
			wantStatus: ticket.StatusTodo,
			wantQueued: []string{"sch-b"},
		},
		{
			name:       "a malformed schedule is left alone",
			autoPickUp: true,
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", "next tuesday")}
			},
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: "next tuesday",
		},
		{
			name:       "a pending annotation defers the promotion",
			autoPickUp: true,
			files: func(h *testHarness) map[string]string {
				md := h.schedTaskMD("sch-a", "open", past)
				return map[string]string{"sch-a.md": md + "\n"}
			},
			setup: func(t *testing.T, h *testHarness, d *Daemon) {
				tk := h.readTask("sch-a.md")
				require.NoError(t, tk.SetField("annotation_return_status", "open"))
				data, err := tk.Marshal()
				require.NoError(t, err)
				h.writeTicket("sch-a.md", string(data))
				d.mu.Lock()
				d.installTicketLocked("sch-a", newTicketState(tk, h.taskPath("sch-a.md")))
				d.mu.Unlock()
			},
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: past,
		},
		{
			name:       "an open plannotator session defers the promotion",
			autoPickUp: true,
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", past)}
			},
			setup: func(_ *testing.T, _ *testHarness, d *Daemon) {
				d.mu.Lock()
				d.plannotator["sch-a"] = func() {}
				d.mu.Unlock()
			},
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: past,
		},
		{
			name:       "a schedule on a ticket that is not managed is ignored",
			autoPickUp: true,
			files: func(_ *testHarness) map[string]string {
				return map[string]string{"sch-a.md": fmt.Sprintf("---\nid: sch-a\nstatus: open\nscheduled_at: %q\n---\n# Foreign\n", past)}
			},
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: past,
		},
		{
			name:       "the file wins over a stale cache",
			autoPickUp: true,
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", past)}
			},
			setup: func(_ *testing.T, h *testHarness, _ *Daemon) {
				// The cache still says due; the file no longer does.
				h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "open", future))
			},
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: future,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			for name, content := range tc.files(h) {
				h.writeTicket(name, content)
			}
			h.cfg.AutoPickUp = new(tc.autoPickUp)
			d := h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))
			if tc.setup != nil {
				tc.setup(t, h, d)
			}

			d.promoteDueSchedules(now)

			got := h.readTask("sch-a.md")
			assert.Equal(t, tc.wantStatus, got.Status)
			assert.Equal(t, tc.wantScheduleAt, got.ScheduledAt)
			assert.ElementsMatch(t, tc.wantQueued, d.queuedIDs())
		})
	}
}

func TestBotScheduleTriggerChainSurvivesRestart(t *testing.T) {
	h, d, a, _ := automationFixture(t)
	a.On = []automation.Trigger{{Event: string(event.StatusChanged)}}
	a, err := d.UpdateAutomation(a.ID, a.Revision, a.Spec)
	require.NoError(t, err)
	b, err := d.CreateAutomation("second", "second", a.Spec)
	require.NoError(t, err)
	root, err := d.RunAutomation(a.ID, "root", nil)
	require.NoError(t, err)

	const child, parent = "sch-child", "sch-parent"
	seedPluginEventTicket(h, d, parent, h.epicMD(parent, "in_progress"))
	tk, err := ticket.ParseBytes([]byte(h.taskMD(child, "todo", "one-stage")))
	require.NoError(t, err)
	require.NoError(t, tk.SetField("parent", parent))
	md, err := tk.Marshal()
	require.NoError(t, err)
	seedPluginEventTicket(h, d, child, string(md))

	// Use one event worker to check the event after real automation routing.
	capture := func(d *Daemon) <-chan event.Event {
		out := make(chan event.Event, 2)
		consumer := d.automationEventConsumer()
		prepare := consumer.Prepare
		consumer.Prepare = func(e event.Event) func(context.Context, event.Event) error {
			handle := prepare(e)
			return func(ctx context.Context, e event.Event) error {
				if handle != nil {
					if err := handle(ctx, e); err != nil {
						return err
					}
				}
				select {
				case out <- e:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		d.events.SetConsumers([]event.Consumer{consumer})
		d.events.Start(t.Context())
		t.Cleanup(d.events.Stop)
		return out
	}
	check := func(d *Daemon, out <-chan event.Event, childStatus, parentStatus string, bRuns int) {
		t.Helper()
		for _, want := range []struct{ id, status string }{{child, childStatus}, {parent, parentStatus}} {
			e := receivePluginEvent(t, out, want.id+" status change")
			require.Equal(t, want.id, e.TicketID)
			require.Equal(t, want.status, e.To)
			require.Equal(t, []string{a.ID}, e.TriggerChain)
		}
		runs, err := d.AutomationRuns(a.ID)
		require.NoError(t, err)
		require.Len(t, runs, 1, "neither the child nor the parent can trigger their ancestor")
		runs, err = d.AutomationRuns(b.ID)
		require.NoError(t, err)
		require.Len(t, runs, bRuns, "unrelated automations are still eligible")
	}

	out := capture(d)
	due := time.Now().Add(time.Hour)
	ctx := withBotTriggerChain(t.Context(), root)
	require.NoError(t, d.scheduleTicket(ctx, child, web.ScheduleTicketRequest{ScheduledAt: ticket.FormatSchedule(due)}))
	check(d, out, "open", "open", 2)
	d.events.Stop()
	automationClose(t, d)

	restarted := h.newDaemon(d.config(), WithConfigPath(d.configPath))
	t.Cleanup(restarted.startAutomations(h.tasksDir))
	require.NoError(t, restarted.automationErr)
	require.NoError(t, restarted.initialScan(h.tasksDir))
	out = capture(restarted)
	restarted.promoteDueSchedules(due)
	check(restarted, out, "todo", "in_progress", 4)
	tk = h.readTask(child + ".md")
	require.Empty(t, tk.ScheduledAt)
	md, err = tk.Marshal()
	require.NoError(t, err)
	require.NotContains(t, string(md), ticket.FieldScheduledTrigger)
}

func TestBotScheduledCreateKeepsTriggerChain(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	out := capturePluginEvents(t, d)
	due := time.Now().Add(time.Hour)
	run := automation.Run{AutomationID: "aut-0123456789abcdef0123456789abcdef"}
	info, err := d.createTicket(withBotTriggerChain(t.Context(), run), web.CreateTicketRequest{
		Title: "Scheduled by a bot", Path: h.repoDir, Pipeline: "one-stage", ScheduledAt: ticket.FormatSchedule(due),
	})
	require.NoError(t, err)
	require.Equal(t, []string{run.AutomationID}, h.readTask(info.ID+".md").ScheduleTriggerChain())
	require.Equal(t, event.TicketCreated, receivePluginEvent(t, out, "scheduled ticket creation").Kind)
	d.promoteDueSchedules(due)
	promoted := receivePluginEvent(t, out, "scheduled ticket pickup")
	require.Equal(t, event.StatusChanged, promoted.Kind)
	require.Equal(t, []string{run.AutomationID}, promoted.TriggerChain)
}

func TestNextScheduleWait(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name  string
		files func(h *testHarness) map[string]string
		want  time.Duration
	}{
		{
			name: "no schedule sleeps until something signals",
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", "")}
			},
			want: scheduleIdle,
		},
		{
			name: "a distant deadline is capped by the wall-clock recheck",
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", ticket.FormatSchedule(now.Add(4*time.Hour)))}
			},
			want: scheduleRecheck,
		},
		{
			name: "a near deadline is waited for exactly",
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", ticket.FormatSchedule(now.Add(20*time.Second)))}
			},
			want: 20 * time.Second,
		},
		{
			name: "the nearest of several wins",
			files: func(h *testHarness) map[string]string {
				return map[string]string{
					"sch-a.md": h.schedTaskMD("sch-a", "open", ticket.FormatSchedule(now.Add(40*time.Second))),
					"sch-b.md": h.schedTaskMD("sch-b", "open", ticket.FormatSchedule(now.Add(10*time.Second))),
				}
			},
			want: 10 * time.Second,
		},
		{
			name: "a deadline already past still sleeps, so a refused promotion cannot spin",
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "open", ticket.FormatSchedule(now.Add(-time.Hour)))}
			},
			want: scheduleFloor,
		},
		{
			name: "a todo ticket carrying a stale timestamp is not a deadline",
			files: func(h *testHarness) map[string]string {
				return map[string]string{"sch-a.md": h.schedTaskMD("sch-a", "todo", ticket.FormatSchedule(now.Add(10*time.Second)))}
			},
			want: scheduleIdle,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			for name, content := range tc.files(h) {
				h.writeTicket(name, content)
			}
			d := h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))

			assert.Equal(t, tc.want, d.nextScheduleWait(now))
		})
	}
}

func TestScheduleTicketAction(t *testing.T) {
	// Far enough out that the past-instant refusal never catches the table.
	at := "2099-09-01T09:00:00Z"

	cases := []struct {
		name  string
		md    func(h *testHarness) string
		setup func(t *testing.T, h *testHarness, d *Daemon)
		req   web.ScheduleTicketRequest
		// wantErr is a substring of the refusal; empty means the call succeeds.
		wantErr        string
		wantStatus     ticket.Status
		wantScheduleAt string
		wantQueued     []string
	}{
		{
			name:           "schedules an open ticket",
			md:             func(h *testHarness) string { return h.schedTaskMD("sch-a", "open", "") },
			req:            web.ScheduleTicketRequest{ScheduledAt: at},
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: at,
		},
		{
			name:           "an offset is normalized to UTC",
			md:             func(h *testHarness) string { return h.schedTaskMD("sch-a", "open", "") },
			req:            web.ScheduleTicketRequest{ScheduledAt: "2099-09-01T11:00:00+02:00"},
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: at,
		},
		{
			name:           "scheduling a queued todo ticket returns it to open and drops it from the queue",
			md:             func(h *testHarness) string { return h.schedTaskMD("sch-a", "todo", "") },
			req:            web.ScheduleTicketRequest{ScheduledAt: at},
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: at,
		},
		{
			name:           "rescheduling replaces the instant",
			md:             func(h *testHarness) string { return h.schedTaskMD("sch-a", "open", "2026-08-01T09:00:00Z") },
			req:            web.ScheduleTicketRequest{ScheduledAt: at},
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: at,
		},
		{
			name:       "clearing removes the field and leaves the ticket open",
			md:         func(h *testHarness) string { return h.schedTaskMD("sch-a", "open", at) },
			req:        web.ScheduleTicketRequest{Clear: true},
			wantStatus: ticket.StatusOpen,
		},
		{
			name:           "a malformed instant is refused",
			md:             func(h *testHarness) string { return h.schedTaskMD("sch-a", "open", "") },
			req:            web.ScheduleTicketRequest{ScheduledAt: "next tuesday"},
			wantErr:        "RFC 3339",
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: "",
		},
		{
			name: "a ticket running on another instance is refused",
			// A claim this daemon does not own survives the crash-recovery scan.
			md: func(h *testHarness) string {
				return fmt.Sprintf("---\nid: sch-a\nkontora: true\nstatus: in_progress\npipeline: one-stage\npath: %s\nclaimed_by: other-instance\n---\n# Test ticket sch-a\n", h.repoDir)
			},
			req:            web.ScheduleTicketRequest{ScheduledAt: at},
			wantErr:        "must be open or todo",
			wantStatus:     ticket.StatusInProgress,
			wantScheduleAt: "",
		},
		{
			name: "a ticket the scheduler just claimed is refused",
			md:   func(h *testHarness) string { return h.schedTaskMD("sch-a", "todo", "") },
			setup: func(_ *testing.T, _ *testHarness, d *Daemon) {
				d.mu.Lock()
				d.running["sch-a"] = func() {}
				d.mu.Unlock()
			},
			req:        web.ScheduleTicketRequest{ScheduledAt: at},
			wantErr:    "while it is running",
			wantStatus: ticket.StatusTodo,
			wantQueued: []string{"sch-a"},
		},
		{
			name:           "a done ticket is refused",
			md:             func(h *testHarness) string { return h.schedTaskMD("sch-a", "done", "") },
			req:            web.ScheduleTicketRequest{ScheduledAt: at},
			wantErr:        "must be open or todo",
			wantStatus:     ticket.StatusDone,
			wantScheduleAt: "",
		},
		{
			name:           "an archived ticket is refused",
			md:             func(h *testHarness) string { return h.schedTaskMD("sch-a", "archived", "") },
			req:            web.ScheduleTicketRequest{ScheduledAt: at},
			wantErr:        "must be open or todo",
			wantStatus:     ticket.StatusArchived,
			wantScheduleAt: "",
		},
		{
			name: "an uninitialized ticket is refused",
			md: func(_ *testHarness) string {
				return "---\nid: sch-a\nstatus: open\n---\n# Foreign\n"
			},
			req:        web.ScheduleTicketRequest{ScheduledAt: at},
			wantErr:    "not initialized",
			wantStatus: ticket.StatusOpen,
		},
		{
			name: "an open plannotator session is refused",
			md:   func(h *testHarness) string { return h.schedTaskMD("sch-a", "open", "") },
			setup: func(_ *testing.T, _ *testHarness, d *Daemon) {
				d.mu.Lock()
				d.plannotator["sch-a"] = func() {}
				d.mu.Unlock()
			},
			req:        web.ScheduleTicketRequest{ScheduledAt: at},
			wantErr:    "plannotator session",
			wantStatus: ticket.StatusOpen,
		},
		{
			name:           "an instant in the past is refused",
			md:             func(h *testHarness) string { return h.schedTaskMD("sch-a", "open", "") },
			req:            web.ScheduleTicketRequest{ScheduledAt: "2020-01-01T00:00:00Z"},
			wantErr:        "is in the past",
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: "",
		},
		{
			name:           "a stale schedule can be cleared from a done ticket",
			md:             func(h *testHarness) string { return h.schedTaskMD("sch-a", "done", at) },
			req:            web.ScheduleTicketRequest{Clear: true},
			wantStatus:     ticket.StatusDone,
			wantScheduleAt: "",
		},
		{
			name: "clearing is refused while the ticket runs",
			md:   func(h *testHarness) string { return h.schedTaskMD("sch-a", "open", at) },
			setup: func(_ *testing.T, _ *testHarness, d *Daemon) {
				d.mu.Lock()
				d.running["sch-a"] = func() {}
				d.mu.Unlock()
			},
			req:            web.ScheduleTicketRequest{Clear: true},
			wantErr:        "while it is running",
			wantStatus:     ticket.StatusOpen,
			wantScheduleAt: at,
		},
		{
			name: "a pending annotation is refused",
			md: func(h *testHarness) string {
				return h.schedTaskMD("sch-a", "open", "") + "\n"
			},
			setup: func(t *testing.T, h *testHarness, d *Daemon) {
				tk := h.readTask("sch-a.md")
				require.NoError(t, tk.SetField("annotation_return_status", "open"))
				data, err := tk.Marshal()
				require.NoError(t, err)
				h.writeTicket("sch-a.md", string(data))
				d.mu.Lock()
				d.installTicketLocked("sch-a", newTicketState(tk, h.taskPath("sch-a.md")))
				d.mu.Unlock()
			},
			req:        web.ScheduleTicketRequest{ScheduledAt: at},
			wantErr:    "annotation run is pending",
			wantStatus: ticket.StatusOpen,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.writeTicket("sch-a.md", tc.md(h))
			d := h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))
			if tc.setup != nil {
				tc.setup(t, h, d)
			}

			err := d.ScheduleTicket("sch-a", tc.req)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}

			got := h.readTask("sch-a.md")
			assert.Equal(t, tc.wantStatus, got.Status)
			assert.Equal(t, tc.wantScheduleAt, got.ScheduledAt)
			assert.ElementsMatch(t, tc.wantQueued, d.queuedIDs())
		})
	}
}

func TestScheduleWaitsForLocalNote(t *testing.T) {
	for _, clearSchedule := range []bool{true, false} {
		t.Run(fmt.Sprintf("clear=%t", clearSchedule), func(t *testing.T) {
			h := newHarness(t)
			now := time.Now()
			path := h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "open", ticket.FormatSchedule(now.Add(-time.Hour))))
			d := h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))
			done := make(chan error, 1)
			require.NoError(t, ticket.WithOfflineWrite(h.tasksDir, func() error {
				tk := h.readTask("sch-a.md")
				_, err := tk.AddNote(ticket.AddNoteOptions{Text: "local note", Author: "fixture"})
				require.NoError(t, err)
				data, err := tk.Marshal()
				require.NoError(t, err)
				go func() {
					if clearSchedule {
						done <- d.ScheduleTicket("sch-a", web.ScheduleTicketRequest{Clear: true})
						return
					}
					d.promoteDueSchedules(now)
					done <- nil
				}()
				select {
				case err := <-done:
					t.Fatalf("schedule write finished while note held the board lock: %v", err)
				case <-time.After(100 * time.Millisecond):
				}
				return os.WriteFile(path, data, 0o600)
			}))
			require.NoError(t, coordinationResult(t, done))
			restarted := h.newDaemon(h.cfg)
			require.NoError(t, restarted.initialScan(h.tasksDir))
			restarted.promoteDueSchedules(now)
			got := h.readTask("sch-a.md")
			require.Contains(t, got.Body, "local note")
			require.Empty(t, got.ScheduledAt)
			if clearSchedule {
				require.Equal(t, ticket.StatusOpen, got.Status)
				require.Empty(t, restarted.queuedIDs())
			} else {
				require.Equal(t, ticket.StatusTodo, got.Status)
				require.Equal(t, []string{"sch-a"}, restarted.queuedIDs())
			}
		})
	}
}

// A sync client can replace the ticket without taking the board lock.
type scheduleSyncBeforeSave struct {
	app.MutationRepository
	data []byte
}

func (r scheduleSyncBeforeSave) Save(st *app.StoredTicket) error {
	if err := os.WriteFile(st.FilePath, r.data, 0o644); err != nil {
		return err
	}
	return r.MutationRepository.Save(st)
}

func TestSchedulePromotionRetriesFromDiskAfterSync(t *testing.T) {
	h := newHarness(t)
	now := time.Now().Truncate(time.Second)
	due := now.Add(30 * time.Second)
	path := h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "open", ticket.FormatSchedule(now)))
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))

	synced := h.readTask("sch-a.md")
	chain := []string{"plugin:later"}
	require.NoError(t, synced.SetScheduleWithTriggerChain(due, chain))
	data, err := synced.Marshal()
	require.NoError(t, err)
	ctx := context.WithValue(t.Context(), schedulePromotionKey{}, true)
	require.NoError(t, d.withTicketMutationScope(ctx, notify.OriginDaemon, func(repo app.MutationRepository) error {
		d.promoteScheduledLocked(scheduleSyncBeforeSave{repo, data}, "sch-a", now)
		return nil
	}))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(data), string(got))
	require.Empty(t, d.queuedIDs())
	require.Equal(t, scheduleRetryInitial, d.nextScheduleWait(now))

	// No watcher event: the retry must discover the new deadline itself.
	retry := now.Add(scheduleRetryInitial)
	d.promoteDueSchedules(retry)
	require.Equal(t, due.Sub(retry), d.nextScheduleWait(retry))
	require.Empty(t, d.queuedIDs())
	d.promoteDueSchedules(due)
	require.Equal(t, []string{"sch-a"}, d.queuedIDs())
	require.Equal(t, chain, h.readTask("sch-a.md").RunTriggerChain())
}

func TestSchedulePromotionUsesOnlyFreshScheduleAncestry(t *testing.T) {
	h := newHarness(t)
	now := time.Now()
	for _, id := range []string{"sch-a", "sch-b"} {
		h.writeTicket(id+".md", h.schedTaskMD(id, "open", ticket.FormatSchedule(now.Add(-time.Hour))))
	}
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	d.tickets["sch-b"].triggerChain = []string{"stale"}
	tk := h.readTask("sch-a.md")
	require.NoError(t, tk.SetScheduleWithTriggerChain(now.Add(-time.Minute), []string{"fresh"}))
	data, err := tk.Marshal()
	require.NoError(t, err)
	h.writeTicket("sch-a.md", string(data))
	d.promoteDueSchedules(now)
	require.Equal(t, []string{"fresh"}, h.readTask("sch-a.md").RunTriggerChain())
	require.Empty(t, h.readTask("sch-b.md").RunTriggerChain())
}

func TestSchedulePluginUsesStatusFromInspectedRevision(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "done", ""))
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "open", ""))

	// The plugin sees the reopened ticket before the watcher does.
	info, err := d.pluginReadTicket(t.Context(), pluginReadTarget{ID: "sch-a"})
	require.NoError(t, err)
	require.Equal(t, "open", info.Status)
	host := &pluginHost{d: d, name: "reviewer"}
	at := ticket.FormatSchedule(time.Now().Add(time.Hour))
	input := pluginWriteInput("sch-a", info.Revision, "schedule", fmt.Sprintf(`"scheduled_at":%q`, at))
	_, err = host.Resource(t.Context(), "tickets.schedule", input)
	require.NoError(t, err)
	require.Equal(t, at, h.readTask("sch-a.md").ScheduledAt)
}

func TestScheduleTicketUnknownID(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))

	err := d.ScheduleTicket("ghost", web.ScheduleTicketRequest{ScheduledAt: "2099-09-01T09:00:00Z"})
	require.ErrorIs(t, err, web.ErrTicketNotFound)
}

// A run asked for by hand answers the schedule, so the timestamp goes with the
// move — and it queues the ticket whether or not automatic pickup is on.
func TestRunNowClearsTheSchedule(t *testing.T) {
	for _, autoPickUp := range []bool{true, false} {
		t.Run(fmt.Sprintf("auto_pick_up=%v", autoPickUp), func(t *testing.T) {
			h := newHarness(t)
			h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "open", "2099-12-01T09:00:00Z"))
			h.cfg.AutoPickUp = new(autoPickUp)
			d := h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))

			require.NoError(t, d.RunTicket("sch-a"))

			got := h.readTask("sch-a.md")
			assert.Equal(t, ticket.StatusTodo, got.Status)
			assert.Empty(t, got.ScheduledAt)
			assert.Equal(t, []string{"sch-a"}, d.queuedIDs())
		})
	}
}

// A write the daemon cannot make must leave the schedule on disk, so a later
// pass tries again rather than losing the ticket in open with no timestamp. It
// must also back the ticket off: a due ticket that keeps failing would otherwise
// hold the loop at its floor and rescan every second for as long as it exists.
func TestPromoteScheduleWriteFailureKeepsTheSchedule(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	past := ticket.FormatSchedule(now.Add(-time.Hour))

	h := newHarness(t)
	tk, err := ticket.ParseBytes([]byte(h.schedTaskMD("sch-a", "open", "")))
	require.NoError(t, err)
	chain := []string{"automation-a"}
	require.NoError(t, tk.SetScheduleWithTriggerChain(now.Add(-time.Hour), chain))
	data, err := tk.Marshal()
	require.NoError(t, err)
	path := h.writeTicket("sch-a.md", string(data))
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))

	require.NoError(t, os.Chmod(path, 0o444))
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })

	d.promoteDueSchedules(now)

	got := h.readTask("sch-a.md")
	assert.Equal(t, ticket.StatusOpen, got.Status)
	assert.Equal(t, past, got.ScheduledAt)
	assert.Equal(t, chain, got.ScheduleTriggerChain())
	assert.Empty(t, d.queuedIDs())
	assert.Equal(t, scheduleRetryInitial, d.nextScheduleWait(now), "a failed promotion must not stay due")

	d.promoteDueSchedules(now.Add(scheduleRetryInitial))
	assert.Equal(t, 2*scheduleRetryInitial, d.nextScheduleWait(now.Add(scheduleRetryInitial)), "each failure doubles the wait")

	// A write that succeeds drops the backoff with the schedule.
	retried := now.Add(3 * scheduleRetryInitial)
	require.NoError(t, os.Chmod(path, 0o644))
	d.promoteDueSchedules(retried)
	got = h.readTask("sch-a.md")
	assert.Equal(t, ticket.StatusTodo, got.Status)
	assert.Empty(t, got.ScheduledAt)
	assert.Equal(t, scheduleIdle, d.nextScheduleWait(retried))
}

// The dequeue that a schedule makes must not outlive a write that failed: the
// file and the cache both still say todo, and nothing else would re-queue it.
func TestScheduleWriteFailureKeepsTheTicketQueued(t *testing.T) {
	h := newHarness(t)
	path := h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "todo", ""))
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	require.Equal(t, []string{"sch-a"}, d.queuedIDs())

	require.NoError(t, os.Chmod(path, 0o444))
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })

	require.Error(t, d.ScheduleTicket("sch-a", web.ScheduleTicketRequest{ScheduledAt: "2099-09-01T09:00:00Z"}))

	got := h.readTask("sch-a.md")
	assert.Equal(t, ticket.StatusTodo, got.Status)
	assert.Empty(t, got.ScheduledAt)
	assert.Equal(t, []string{"sch-a"}, d.queuedIDs())
}

// A run asked for while the scheduler is already starting the ticket must be
// refused. Enqueuing it again is a pop that finds the ticket running and puts it
// straight back, which spins for as long as the real run lasts.
func TestRunTicketRefusesARunningTicket(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "open", ""))
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))

	d.mu.Lock()
	d.running["sch-a"] = func() {}
	d.mu.Unlock()

	require.ErrorContains(t, d.RunTicket("sch-a"), "already running")
	assert.Empty(t, d.queuedIDs())
	assert.Equal(t, ticket.StatusOpen, h.readTask("sch-a.md").Status)
}

// Clearing, rescheduling or deleting the nearest ticket must move the loop's
// next wake-up, and must not act on the ticket the stale deadline named.
func TestScheduleRecalculatesAfterChanges(t *testing.T) {
	now := time.Date(2099, 9, 1, 12, 0, 0, 0, time.UTC)
	near := ticket.FormatSchedule(now.Add(10 * time.Second))
	far := ticket.FormatSchedule(now.Add(45 * time.Second))

	cases := []struct {
		name   string
		change func(t *testing.T, h *testHarness, d *Daemon)
		want   time.Duration
	}{
		{
			name: "clearing the nearest",
			change: func(t *testing.T, _ *testHarness, d *Daemon) {
				require.NoError(t, d.ScheduleTicket("sch-near", web.ScheduleTicketRequest{Clear: true}))
			},
			want: 45 * time.Second,
		},
		{
			name: "moving the nearest later",
			change: func(t *testing.T, _ *testHarness, d *Daemon) {
				require.NoError(t, d.ScheduleTicket("sch-near", web.ScheduleTicketRequest{
					ScheduledAt: ticket.FormatSchedule(now.Add(50 * time.Second)),
				}))
			},
			want: 45 * time.Second,
		},
		{
			name: "deleting the nearest",
			change: func(t *testing.T, h *testHarness, d *Daemon) {
				require.NoError(t, os.Remove(h.taskPath("sch-near.md")))
				d.reconcileRegisteredRemovals()
				d.recheckWatchedTickets(time.Now().Add(ticketRemovalGrace))
			},
			want: 45 * time.Second,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.writeTicket("sch-near.md", h.schedTaskMD("sch-near", "open", near))
			h.writeTicket("sch-far.md", h.schedTaskMD("sch-far", "open", far))
			d := h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))
			require.Equal(t, 10*time.Second, d.nextScheduleWait(now))

			tc.change(t, h, d)

			assert.Equal(t, tc.want, d.nextScheduleWait(now))
			// The stale deadline must not promote what it named.
			d.promoteDueSchedules(now.Add(20 * time.Second))
			assert.Empty(t, d.queuedIDs())
		})
	}
}

// A daemon started over a store with schedules on both sides of now: the future
// one waits, the past one is promoted by the loop's first pass.
func TestScheduleSurvivesRestart(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("sch-past.md", h.schedTaskMD("sch-past", "open", ticket.FormatSchedule(time.Now().Add(-time.Hour))))
	h.writeTicket("sch-future.md", h.schedTaskMD("sch-future", "open", ticket.FormatSchedule(time.Now().Add(24*time.Hour))))

	// No agent may run: the promoted ticket must be observable as todo, not as
	// a run already in flight.
	h.cfg.AutoPickUp = new(false)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()

	promoted := h.waitForStatus("sch-past.md", ticket.StatusTodo, 5*time.Second)
	assert.Empty(t, promoted.ScheduledAt)

	future := h.readTask("sch-future.md")
	assert.Equal(t, ticket.StatusOpen, future.Status)
	assert.NotEmpty(t, future.ScheduledAt)

	cancel()
	require.NoError(t, <-errCh)
}

// The loop must stop with the daemon rather than hold shutdown open.
func TestScheduleReloadReportsMismatchAndWakesWhenFixed(t *testing.T) {
	h := newReloadHarness(t)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{pipelines: migrationGraphPipeline("one-stage", "step1")}))
	now := time.Now()
	scheduled := ticket.FormatSchedule(now.Add(-time.Hour))
	text := strings.Replace(h.schedTaskMD("sch-reload", "open", scheduled), "created:", "stage: step1\ncreated:", 1)
	path := h.writeTicket("sch-reload.md", text)
	require.NoError(t, d.initialScan(h.tasksDir))
	assert.NotContains(t, h.logBuf.String(), "saved workflow assignment is incompatible")

	h.writeConfig(t, h.yaml(configOpts{pipelines: migrationGraphPipeline("one-stage", "step2")}))
	require.NoError(t, d.reloadConfig())
	require.Len(t, d.scheduleWake, 1)
	<-d.scheduleWake
	log := h.logBuf.String()
	assert.Contains(t, log, "saved workflow assignment is incompatible")
	assert.Contains(t, log, "ticket=sch-reload pipeline=one-stage")
	assert.Contains(t, log, `saved stage \"step1\" does not match graph entry \"step2\"`)
	for range 3 {
		d.promoteDueSchedules(now)
		assert.Equal(t, scheduleIdle, d.nextScheduleWait(now))
	}
	assert.Equal(t, log, h.logBuf.String(), "timer scans do not report assignment diagnostics")
	onDisk, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, text, string(onDisk), "a mismatch must not clear, promote or rewrite the ticket")

	require.NoError(t, d.reloadConfig())
	assert.Equal(t, 1, strings.Count(h.logBuf.String(), "saved workflow assignment is incompatible"), "an unchanged mismatch must not be reported again on reload")
	<-d.scheduleWake
	h.writeConfig(t, h.yaml(configOpts{pipelines: migrationGraphPipeline("one-stage", "step1")}))
	require.NoError(t, d.reloadConfig())
	require.Len(t, d.scheduleWake, 1, "an applied fix must wake a sleeping scheduler")
	d.promoteDueSchedules(now)
	promoted := h.readTask("sch-reload.md")
	assert.Equal(t, ticket.StatusTodo, promoted.Status)
	assert.Empty(t, promoted.ScheduledAt)
	assert.Equal(t, "step1", promoted.Stage)
}

func TestScheduleReportsKnownMismatchesAtStartupAndTicketObservation(t *testing.T) {
	h := newReloadHarness(t)
	pipelines := migrationGraphPipeline("one-stage", "step1") + strings.Replace(migrationLegacyPipeline, "one-stage", "old-list", 1)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{pipelines: pipelines}))
	now := time.Now()
	scheduled := ticket.FormatSchedule(now.Add(-time.Hour))
	for _, tc := range []struct{ id, fields string }{
		{"sch-empty", ""},
		{"sch-entry", "stage: step1\n"},
		{"sch-mismatch", "stage: old-stage\n"},
	} {
		text := strings.Replace(h.schedTaskMD(tc.id, "open", scheduled), "created:", tc.fields+"created:", 1)
		h.writeTicket(tc.id+".md", text)
	}
	legacy := strings.Replace(h.taskMD("legacy-mismatch", "paused", "old-list"), "created:", "stage: step1\ngraph_state: {version: 1, execution_id: saved}\ncreated:", 1)
	h.writeTicket("legacy-mismatch.md", legacy)
	require.NoError(t, d.initialScan(h.tasksDir))
	log := h.logBuf.String()
	assert.Equal(t, 2, strings.Count(log, "saved workflow assignment is incompatible"))
	assert.Contains(t, log, "ticket=sch-mismatch pipeline=one-stage")
	assert.Contains(t, log, `saved stage \"old-stage\" does not match graph entry \"step1\"`)
	assert.Contains(t, log, "ticket=legacy-mismatch pipeline=old-list")
	assert.Contains(t, log, "saved graph execution cannot run as a legacy list")
	assert.NotContains(t, log, "ticket=sch-empty pipeline=one-stage")
	assert.NotContains(t, log, "ticket=sch-entry pipeline=one-stage")

	changed := strings.Replace(h.schedTaskMD("sch-empty", "open", scheduled), "created:", "stage: unseen-stage\ncreated:", 1)
	path := h.writeTicket("sch-empty.md", changed)
	d.handleFileChanged(path)
	d.handleFileChanged(path)
	d.promoteDueSchedules(now)
	log = h.logBuf.String()
	assert.Equal(t, 3, strings.Count(log, "saved workflow assignment is incompatible"))
	assert.Contains(t, log, "ticket=sch-empty pipeline=one-stage")
	assert.Contains(t, log, `saved stage \"unseen-stage\" does not match graph entry \"step1\"`)
	onDisk, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, changed, string(onDisk))
}

func TestScheduleFreshObservationReportsMismatchOnce(t *testing.T) {
	h := newReloadHarness(t)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{pipelines: migrationGraphPipeline("one-stage", "step1")}))
	now := time.Now()
	text := h.schedTaskMD("sch-observe", "open", ticket.FormatSchedule(now.Add(-time.Hour)))
	h.writeTicket("sch-observe.md", text) // Empty saved stage is admissible on a cold start.
	require.NoError(t, d.initialScan(h.tasksDir))
	assert.NotContains(t, h.logBuf.String(), "saved workflow assignment is incompatible")

	changed := strings.Replace(text, "created:", "stage: old-stage\ncreated:", 1)
	path := h.writeTicket("sch-observe.md", changed)
	d.promoteDueSchedules(now) // The disk changed before the watcher updated the cache.
	d.promoteDueSchedules(now)
	assert.Equal(t, 1, strings.Count(h.logBuf.String(), "saved workflow assignment is incompatible"))
	assert.Contains(t, h.logBuf.String(), `saved stage \"old-stage\" does not match graph entry \"step1\"`)
	onDisk, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, changed, string(onDisk))
}

func TestScheduleLoopStopsWithTheDaemon(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "open", ticket.FormatSchedule(time.Now().Add(24*time.Hour))))
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()

	h.waitForStatus("sch-a.md", ticket.StatusOpen, 2*time.Second)
	cancel()

	select {
	case err := <-errCh:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not shut down")
	}
}

// Scheduling and running the same ticket at the same moment must leave one
// coherent file, not a todo ticket that still carries a timestamp.
func TestScheduleRacesRunNow(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "open", ""))
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = d.ScheduleTicket("sch-a", web.ScheduleTicketRequest{ScheduledAt: "2099-12-01T09:00:00Z"})
	}()
	go func() {
		defer wg.Done()
		_ = d.RunTicket("sch-a")
	}()
	wg.Wait()

	got := h.readTask("sch-a.md")
	switch got.Status { //nolint:exhaustive // only these two are reachable here
	case ticket.StatusOpen:
		assert.Equal(t, "2099-12-01T09:00:00Z", got.ScheduledAt, "an open ticket keeps the schedule that put it there")
	case ticket.StatusTodo:
		assert.Empty(t, got.ScheduledAt, "a run clears the schedule in the same save")
	default:
		t.Fatalf("unexpected status %s", got.Status)
	}
}

// An uploaded file arrives as a draft. The status clamp says so, and a
// scheduled_at it carries would undo that: a past one starts the agent within
// the second, on a ticket nobody has read.
func TestUploadDropsTheSchedule(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))

	content := "---\nid: up-a\nkontora: true\nstatus: todo\nscheduled_at: \"2020-01-01T00:00:00Z\"\npath: " +
		h.repoDir + "\ninvocation_id: foreign-invocation\nstage: review\nattempt: 3\ngraph_state: {version: 1, execution_id: foreign-execution, revision: 8, definition_fingerprint: foreign}\nhistory: [{stage: review, workflow_execution_id: foreign-execution, node_visit_id: foreign-execution.2}]\n---\n# Uploaded\n"

	info, err := d.UploadTicket([]byte(content))
	require.NoError(t, err)
	assert.Equal(t, "open", info.Status)
	assert.Empty(t, info.ScheduledAt)

	got := h.readTask(info.ID + ".md")
	assert.Equal(t, ticket.StatusOpen, got.Status)
	assert.Empty(t, got.ScheduledAt)
	assert.Nil(t, got.GraphState)
	assert.Empty(t, got.InvocationID)
	assert.Empty(t, got.Stage)
	assert.Zero(t, got.Attempt)
	assert.Len(t, got.History, 1)
	assert.True(t, got.IsImportedRun("review", 0))

	d.promoteDueSchedules(time.Now())
	assert.Empty(t, d.queuedIDs(), "an upload must not queue itself")
}

// Init re-runs on an open ticket, which is exactly where a scheduled one waits.
// An init that queues the ticket answers the schedule; one that leaves it open
// must not, or the remote CLI has no way to re-init without losing the pickup.
func TestInitKeepsTheScheduleOnlyWhenItStaysOpen(t *testing.T) {
	at := "2099-09-01T09:00:00Z"

	cases := []struct {
		name       string
		status     string
		wantStatus ticket.Status
		wantSched  string
	}{
		{name: "the default queues the ticket", wantStatus: ticket.StatusTodo},
		{name: "todo queues the ticket", status: "todo", wantStatus: ticket.StatusTodo},
		{name: "open keeps the schedule", status: "open", wantStatus: ticket.StatusOpen, wantSched: at},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.writeTicket("sch-a.md", h.schedTaskMD("sch-a", "open", at))
			d := h.newDaemon(h.cfg)
			require.NoError(t, d.initialScan(h.tasksDir))

			require.NoError(t, d.InitTicket("sch-a", web.InitTicketRequest{
				Pipeline: "two-stage",
				Path:     h.repoDir,
				Status:   tc.status,
			}))

			got := h.readTask("sch-a.md")
			assert.Equal(t, tc.wantStatus, got.Status)
			assert.Equal(t, tc.wantSched, got.ScheduledAt)
		})
	}
}
