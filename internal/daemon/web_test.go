package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/stats"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/watcher"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestDaemon_NewTicketPublicationRefusesCollisions(t *testing.T) {
	for _, suffix := range []string{".md", ".notes.json"} {
		for _, symlink := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/symlink=%t", suffix, symlink), func(t *testing.T) {
				h := newHarness(t)
				d := h.newDaemon(h.cfg)
				events := capturePluginEvents(t, d)
				id := "tst-collision"
				path := filepath.Join(h.tasksDir, id+".md")
				collision := filepath.Join(h.tasksDir, id+suffix)
				if symlink {
					require.NoError(t, os.Symlink("missing", collision))
				} else {
					require.NoError(t, os.WriteFile(collision, []byte("claimed contents"), 0o644))
				}
				tk, err := ticket.ParseBytes([]byte(h.taskMD(id, "open", "one-stage")))
				require.NoError(t, err)
				_, err = d.createTicketFile(tk, path)
				require.Error(t, err)
				if suffix != ".md" || !symlink {
					require.ErrorIs(t, err, os.ErrExist)
				}
				assert.NotContains(t, d.tickets, id)
				d.events.Publish(event.Event{ID: "end"})
				require.Equal(t, "end", receivePluginEvent(t, events, "sentinel end").ID)
				if symlink {
					target, err := os.Readlink(collision)
					require.NoError(t, err)
					assert.Equal(t, "missing", target)
				} else {
					got, err := os.ReadFile(collision)
					require.NoError(t, err)
					assert.Equal(t, "claimed contents", string(got))
				}
			})
		}
	}
}

func TestDaemon_NewTicketPublicationRefusesTrackedID(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const id = "tst-tracked"
	seedPluginEventTicket(h, d, id, h.taskMD(id, "open", "one-stage"))
	path := h.taskPath(id + ".md")
	require.NoError(t, os.Remove(path))
	out := capturePluginEvents(t, d)

	existing := d.tickets[id]
	_, err := d.createTicketFile(existing.ticket, path)
	require.ErrorIs(t, err, os.ErrExist)
	require.NoFileExists(t, path)
	require.Same(t, existing, d.tickets[id])
	d.events.Publish(event.Event{ID: "end"})
	require.Equal(t, "end", receivePluginEvent(t, out, "sentinel end").ID)
}

func TestDaemon_CreateTicket_HoldsBoardLockThroughObservation(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	require.NoError(t, ticket.WithBoardMutation(h.tasksDir, func() error { return nil }))
	contender, err := os.OpenFile(filepath.Join(h.tasksDir, ".kontora", "mutation.lock"), os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, contender.Close()) })

	var observedID string
	var lockErr error
	d.events.SetConsumers([]event.Consumer{{Name: "probe", Accept: func(e event.Event) bool {
		if e.Kind == event.TicketCreated {
			// Accept runs during publication. Probe from a separate descriptor without waiting.
			observedID = e.TicketID
			lockErr = syscall.Flock(int(contender.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			if lockErr == nil {
				_ = syscall.Flock(int(contender.Fd()), syscall.LOCK_UN)
			}
		}
		return false
	}}})
	d.events.Start(t.Context())
	t.Cleanup(d.events.Stop)

	created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Follow-up", Path: h.repoDir, Status: "open"})
	require.NoError(t, err)
	require.Equal(t, created.ID, observedID, "creation event was not published")
	require.ErrorIs(t, lockErr, syscall.EWOULDBLOCK, "another writer could acquire the board lock during creation publication")
}

func TestPluginEventAttributionCreateThenMove(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	out := capturePluginEvents(t, d)

	request, err := json.Marshal(web.CreateTicketRequest{Title: "Follow-up", Path: h.repoDir, Status: "open"})
	require.NoError(t, err)
	result, err := d.pluginHost("writer").CreateTicket(t.Context(), request)
	require.NoError(t, err)
	var info web.TicketInfo
	require.NoError(t, json.Unmarshal(result, &info))
	path := h.taskPath(info.ID + ".md")
	require.True(t, d.isSelfWrite(path))
	d.handleEvent(watcher.Event{Op: watcher.OpChanged, Path: path})
	require.NoError(t, d.MoveTicket(info.ID, "human_review"))
	d.handleEvent(watcher.Event{Op: watcher.OpChanged, Path: path})

	edited := h.readTask(info.ID + ".md")
	require.NoError(t, edited.SetField("status", "open"))
	data, err := edited.Marshal()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o644))
	d.handleEvent(watcher.Event{Op: watcher.OpChanged, Path: path})
	d.events.Publish(event.Event{ID: "end"})

	for _, want := range []struct {
		kind     event.Kind
		from, to string
		plugin   string
	}{
		{event.TicketCreated, "", "open", "writer"},
		{event.StatusChanged, "open", "human_review", ""},
		{event.StatusChanged, "human_review", "open", ""},
	} {
		got := receivePluginEvent(t, out, fmt.Sprintf("%s for %s (%s to %s)", want.kind, info.ID, want.from, want.to))
		assert.Equal(t, info.ID, got.TicketID)
		assert.Equal(t, want.kind, got.Kind)
		assert.Equal(t, want.from, got.From)
		assert.Equal(t, want.to, got.To)
		assert.Equal(t, want.plugin, got.Plugin)
		assert.Equal(t, want.plugin != "", got.ViaPlugin)
	}
	require.Equal(t, "end", receivePluginEvent(t, out, "sentinel end").ID)
}

func TestDaemon_ListTickets(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	h.writeTicket("tst-l01.md", h.taskMD("tst-l01", "todo", "one-stage"))
	h.writeTicket("tst-l02.md", h.taskMD("tst-l02", "open", "two-stage"))

	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()

	// Wait for tst-l01 to complete (proves daemon is running).
	h.waitForStatus("tst-l01.md", ticket.StatusDone, 10*time.Second)

	// Poll in-memory state — d.tickets is updated after worktree cleanup,
	// which runs after the file is written.
	require.Eventually(t, func() bool {
		info, err := d.GetTicket("tst-l01")
		return err == nil && info.Status == "done"
	}, 5*time.Second, 50*time.Millisecond, "tst-l01 should be done in d.tickets")

	tickets := d.ListTickets(web.ListTicketsOptions{})
	require.Len(t, tickets, 2)

	ids := map[string]web.TicketInfo{}
	for _, ti := range tickets {
		ids[ti.ID] = ti
	}

	assert.Equal(t, "done", ids["tst-l01"].Status)
	assert.Equal(t, "open", ids["tst-l02"].Status)
	assert.Equal(t, []string{"step1"}, ids["tst-l01"].Stages)
	assert.Equal(t, []string{"step1", "step2"}, ids["tst-l02"].Stages)

	// UpdatedAt is derived from the markdown file's mtime and should be
	// populated for every ticket the daemon tracks.
	for _, id := range []string{"tst-l01", "tst-l02"} {
		require.NotNil(t, ids[id].UpdatedAt, "%s should have UpdatedAt set", id)
		path := filepath.Join(h.tasksDir, id+".md")
		st, err := os.Stat(path)
		require.NoError(t, err)
		assert.True(t, ids[id].UpdatedAt.Equal(st.ModTime()),
			"%s UpdatedAt %s should match file mtime %s", id, ids[id].UpdatedAt, st.ModTime())
	}

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_MergeStatePayload(t *testing.T) {
	h := mergeStateFixture(t, "done", "kontora/work")
	d := h.newDaemon(h.cfg)
	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-errCh)
	})

	require.Eventually(t, func() bool {
		listed := d.ListTickets(web.ListTicketsOptions{})
		return len(listed) == 1 && listed[0].MergeState == "unmerged" && listed[0].MergeTarget == "main"
	}, 5*time.Second, 20*time.Millisecond)
	detail, err := d.GetTicket("tst-merge")
	require.NoError(t, err)
	require.Equal(t, "unmerged", detail.MergeState)
	require.Equal(t, "main", detail.MergeTarget)
}

// The HUMAN REVIEW column orders by the last stage run. That clock lives in the
// history, which only the detail projection ships, so the board reads the
// finished_at the daemon derives for both projections. It has to hold still when
// the file is rewritten: a note or a `ticket link` moves only the mtime.
func TestDaemon_FinishedAt(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	reviewMD := fmt.Sprintf(`---
id: tst-fin
kontora: true
status: human_review
pipeline: two-stage
path: %s
created: 2026-01-01T00:00:00Z
history:
  - stage: step1
    completed_at: 2026-04-20T10:00:00Z
  - stage: step2
    completed_at: 2026-04-20T11:30:00Z
  - stage: step2
    started_at: 2026-04-20T12:00:00Z
---
# Test ticket tst-fin
`, h.repoDir)
	path := h.writeTicket("tst-fin.md", reviewMD)
	// A ticket parked by hand: no run, so no finish time in either projection.
	h.writeTicket("tst-nofin.md", fmt.Sprintf(`---
id: tst-nofin
kontora: true
status: human_review
pipeline: two-stage
path: %s
created: 2026-01-01T00:00:00Z
---
# Test ticket tst-nofin
`, h.repoDir))

	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()

	listed := func(id string) web.TicketInfo {
		t.Helper()
		for _, ti := range d.ListTickets(web.ListTicketsOptions{}) {
			if ti.ID == id {
				return ti
			}
		}
		return web.TicketInfo{}
	}
	require.Eventually(t, func() bool { return listed("tst-fin").ID != "" && listed("tst-nofin").ID != "" },
		5*time.Second, 20*time.Millisecond, "both tickets should be tracked")

	lastRun := time.Date(2026, 4, 20, 11, 30, 0, 0, time.UTC)
	board := listed("tst-fin")
	require.NotNil(t, board.FinishedAt, "the board card needs the finish time to sort by")
	assert.Equal(t, lastRun, board.FinishedAt.UTC(), "the newest run that finished, not the open one")

	detail, err := d.GetTicket("tst-fin")
	require.NoError(t, err)
	require.NotNil(t, detail.FinishedAt)
	assert.Equal(t, lastRun, detail.FinishedAt.UTC(), "both projections report the same finish time")

	assert.Nil(t, listed("tst-nofin").FinishedAt, "nothing ran, so there is no finish time")
	noRunDetail, err := d.GetTicket("tst-nofin")
	require.NoError(t, err)
	assert.Nil(t, noRunDetail.FinishedAt)

	// Rewriting the file is what the mtime reports and the finish time ignores.
	require.NoError(t, os.WriteFile(path, []byte(reviewMD+"\nA note nobody ran.\n"), 0o644))
	require.Eventually(t, func() bool {
		got := listed("tst-fin")
		return got.UpdatedAt != nil && got.UpdatedAt.After(*board.UpdatedAt)
	}, 5*time.Second, 20*time.Millisecond, "the mtime should move after the rewrite")
	assert.Equal(t, lastRun, listed("tst-fin").FinishedAt.UTC(), "the rewrite is not a run")

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_GetTicket(t *testing.T) {
	for _, tc := range []struct {
		name, parent, parentKind, execution string
		wantEpicChild                       bool
	}{
		{name: "no parent"},
		{name: "passive epic", parent: "epc-parent", parentKind: "epic", wantEpicChild: true},
		{name: "agent epic", parent: "epc-parent", parentKind: "epic", execution: "agent", wantEpicChild: true},
		{name: "ordinary parent", parent: "epc-parent", parentKind: "ticket"},
		{name: "missing parent", parent: "epc-missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			md := h.taskMD("tst-g01", "open", "one-stage")
			if tc.parent != "" {
				md = strings.Replace(md, "status: open", "parent: "+tc.parent+"\nstatus: open", 1)
			}
			h.writeTicket("tst-g01.md", md)
			if tc.parentKind != "" {
				parent := fmt.Sprintf("---\nid: epc-parent\nkind: %s\nstatus: archived\npath: %s\n", tc.parentKind, h.repoDir)
				if tc.execution != "" {
					parent += "epic_execution: " + tc.execution + "\n"
				}
				h.writeTicket("epc-parent.md", parent+"---\n# Parent\n")
			}
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			require.Eventually(t, func() bool {
				info, err := d.GetTicket("tst-g01")
				return err == nil && info.EpicChild == tc.wantEpicChild
			}, 5*time.Second, 20*time.Millisecond)

			info, err := d.GetTicket("tst-g01")
			require.NoError(t, err)
			assert.Equal(t, "tst-g01", info.ID)
			assert.Equal(t, "open", info.Status)
			assert.Contains(t, info.Body, "Test ticket tst-g01")
			assert.Equal(t, tc.wantEpicChild, info.EpicChild)
			listed := d.ListTickets(web.ListTicketsOptions{})
			require.Len(t, listed, 1, "hidden parent need not appear on the board")
			assert.Equal(t, tc.wantEpicChild, listed[0].EpicChild)
			cancel()
			require.NoError(t, <-errCh)
		})
	}
}

func TestDaemon_GetTicket_NotFound(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	_, err := d.GetTicket("nonexistent")
	assert.ErrorIs(t, err, web.ErrTicketNotFound)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_PauseTicket(t *testing.T) {
	h := newHarness(t)
	cfg := h.defaultConfig("sleep", "sleep")
	cfg.Agents["agent1"] = config.Agent{Binary: "sleep", Args: []string{"30"}}
	cfg.Stages["step1"] = config.Stage{Prompt: ""}
	d := h.newDaemon(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	h.writeTicket("tst-p01.md", h.taskMD("tst-p01", "todo", "one-stage"))
	h.waitForStatus("tst-p01.md", ticket.StatusInProgress, 5*time.Second)

	err := d.PauseTicket("tst-p01")
	require.NoError(t, err)

	h.waitForStatus("tst-p01.md", ticket.StatusPaused, 5*time.Second)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_RetryTicket(t *testing.T) {
	h := newHarness(t)
	cfg := h.defaultConfig("sleep", "sleep")
	cfg.Agents["agent1"] = config.Agent{Binary: "sleep", Args: []string{"30"}}
	cfg.Stages["step1"] = config.Stage{Prompt: ""}
	d := h.newDaemon(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	h.writeTicket("tst-r01.md", h.taskMD("tst-r01", "todo", "one-stage"))
	h.waitForStatus("tst-r01.md", ticket.StatusInProgress, 5*time.Second)

	// Pause first, then retry.
	require.NoError(t, d.PauseTicket("tst-r01"))
	h.waitForStatus("tst-r01.md", ticket.StatusPaused, 5*time.Second)

	require.NoError(t, d.RetryTicket("tst-r01"))

	// Should become running again.
	h.waitForStatus("tst-r01.md", ticket.StatusInProgress, 5*time.Second)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_SkipStage(t *testing.T) {
	h := newHarness(t)
	cfg := h.defaultConfig("sleep", "true")
	cfg.Agents["agent1"] = config.Agent{Binary: "sleep", Args: []string{"30"}}
	cfg.Stages["step1"] = config.Stage{Prompt: ""}
	cfg.Stages["step2"] = config.Stage{Prompt: ""}
	d := h.newDaemon(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	h.writeTicket("tst-s01.md", h.taskMD("tst-s01", "todo", "two-stage"))
	h.waitForStatus("tst-s01.md", ticket.StatusInProgress, 5*time.Second)

	// Pause first (can't skip a running ticket without pausing).
	require.NoError(t, d.PauseTicket("tst-s01"))
	h.waitForStatus("tst-s01.md", ticket.StatusPaused, 5*time.Second)
	require.Eventually(t, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		_, running := d.running["tst-s01"]
		_, live := d.liveRuns["tst-s01"]
		return !running && !live
	}, 5*time.Second, 10*time.Millisecond)

	// Skip step1 → step2.
	require.NoError(t, d.SkipStage("tst-s01"))

	// Agent2 is "true" so it should complete quickly.
	h.waitForStatus("tst-s01.md", ticket.StatusDone, 10*time.Second)

	result := h.readTask("tst-s01.md")
	assert.Equal(t, "step2", result.Stage)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_SetStage(t *testing.T) {
	cases := []struct {
		name string
		// running writes the ticket as todo and waits for the daemon to pick it
		// up. A file written with status: in_progress is reset to todo by crash
		// recovery at startup, so it is the only way to get a live agent.
		running bool
		// claimed registers the ticket in d.running without touching the file,
		// which is the window between a scheduler claim and the in_progress
		// write: the cached status still says the ticket is parked. The fixture
		// stays paused so the scheduler does not pick it up for real.
		claimed    bool
		status     string
		target     string // ticket id passed to SetStage, empty means the fixture
		stage      string
		wantErr    error
		wantStage  string
		wantStatus ticket.Status
	}{
		{name: "paused ticket moves stage", status: "paused", stage: "step1", wantStage: "step1", wantStatus: ticket.StatusPaused},
		{name: "done ticket moves stage", status: "done", stage: "step1", wantStage: "step1", wantStatus: ticket.StatusDone},
		{name: "unknown stage", status: "paused", stage: "nonexistent", wantErr: web.ErrInvalidState, wantStage: "step2", wantStatus: ticket.StatusPaused},
		{name: "unknown ticket", status: "paused", target: "nonexistent", stage: "step1", wantErr: web.ErrTicketNotFound, wantStage: "step2", wantStatus: ticket.StatusPaused},
		{name: "running ticket", running: true, stage: "step2", wantErr: web.ErrInvalidState, wantStage: "step1", wantStatus: ticket.StatusInProgress},
		{name: "ticket claimed but not yet marked running", claimed: true, status: "paused", stage: "step1", wantErr: web.ErrInvalidState, wantStage: "step2", wantStatus: ticket.StatusPaused},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := h.defaultConfig("sleep", "true")
			cfg.Agents["agent1"] = config.Agent{Binary: "sleep", Args: []string{"30"}}
			cfg.Stages["step1"] = config.Stage{Prompt: ""}
			cfg.Stages["step2"] = config.Stage{Prompt: ""}
			d := h.newDaemon(cfg)

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			errCh := runDaemonReady(ctx, t, d)

			if tc.running {
				h.writeTicket("tst-ss1.md", h.taskMD("tst-ss1", "todo", "two-stage"))
				h.waitForStatus("tst-ss1.md", ticket.StatusInProgress, 5*time.Second)
			} else {
				// Start the ticket at step2 so a move to step1 is visible.
				h.writeTicket("tst-ss1.md", fmt.Sprintf(`---
id: tst-ss1
kontora: true
status: %s
pipeline: two-stage
stage: step2
path: %s
created: 2026-01-01T00:00:00Z
---
# Test set-stage
`, tc.status, h.repoDir))
				require.Eventually(t, func() bool {
					_, err := d.GetTicket("tst-ss1")
					return err == nil
				}, 5*time.Second, 50*time.Millisecond)
			}

			target := tc.target
			if target == "" {
				target = "tst-ss1"
			}

			if tc.claimed {
				d.mu.Lock()
				d.running["tst-ss1"] = func() {}
				d.mu.Unlock()
			}

			err := d.SetStage(target, tc.stage)

			if tc.claimed {
				d.mu.Lock()
				delete(d.running, "tst-ss1")
				d.mu.Unlock()
			}
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}

			// Only the stage may change — status and attempt stay untouched.
			result := h.readTask("tst-ss1.md")
			assert.Equal(t, tc.wantStage, result.Stage)
			assert.Equal(t, tc.wantStatus, result.Status)
			assert.Equal(t, 0, result.Attempt)

			cancel()
			require.NoError(t, <-errCh)
		})
	}
}

func TestDaemon_MoveTicket(t *testing.T) {
	cases := []struct {
		name        string
		initial     string
		newStatus   string
		wantErr     error
		checkStatus bool // false when daemon may race the status forward
	}{
		{name: "open to todo", initial: "open", newStatus: "todo"},
		{name: "done to todo", initial: "done", newStatus: "todo"},
		{name: "cancelled to todo", initial: "cancelled", newStatus: "todo"},
		{name: "open to done", initial: "open", newStatus: "done", checkStatus: true},
		{name: "open to cancelled", initial: "open", newStatus: "cancelled", checkStatus: true},
		{name: "invalid status", initial: "open", newStatus: "invalid", wantErr: web.ErrInvalidState},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			ticketID := fmt.Sprintf("tst-m%s", tc.newStatus[:2])
			h.writeTicket(ticketID+".md", h.taskMD(ticketID, tc.initial, "one-stage"))

			errCh := runDaemonReady(ctx, t, d)

			err := d.MoveTicket(ticketID, tc.newStatus)
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
				if tc.checkStatus {
					result := h.readTask(ticketID + ".md")
					assert.Equal(t, ticket.Status(tc.newStatus), result.Status)
				}
			}

			cancel()
			require.NoError(t, <-errCh)
		})
	}

	t.Run("open to done sets kontora", func(t *testing.T) {
		h := newHarness(t)
		d := h.newDaemon(h.cfg)

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		h.writeTicket("tst-mnk.md", `---
id: tst-mnk
status: open
created: 2026-01-01T00:00:00Z
---
# Test ticket tst-mnk
`)

		errCh := runDaemonReady(ctx, t, d)

		require.NoError(t, d.MoveTicket("tst-mnk", "done"))

		result := h.readTask("tst-mnk.md")
		assert.Equal(t, ticket.StatusDone, result.Status)
		assert.True(t, result.Kontora, "kontora should be set after move")

		cancel()
		require.NoError(t, <-errCh)
	})

	t.Run("move to custom status", func(t *testing.T) {
		h := newHarness(t)
		h.cfg.Statuses = []string{"review", "qa"}
		d := h.newDaemon(h.cfg)

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		h.writeTicket("tst-mcs.md", h.taskMD("tst-mcs", "open", "one-stage"))

		errCh := runDaemonReady(ctx, t, d)

		require.NoError(t, d.MoveTicket("tst-mcs", "review"))
		result := h.readTask("tst-mcs.md")
		assert.Equal(t, ticket.Status("review"), result.Status)

		cancel()
		require.NoError(t, <-errCh)
	})

	t.Run("reject unknown status with custom statuses configured", func(t *testing.T) {
		h := newHarness(t)
		h.cfg.Statuses = []string{"review", "qa"}
		d := h.newDaemon(h.cfg)

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		h.writeTicket("tst-mru.md", h.taskMD("tst-mru", "open", "one-stage"))

		errCh := runDaemonReady(ctx, t, d)

		err := d.MoveTicket("tst-mru", "bogus")
		assert.ErrorIs(t, err, web.ErrInvalidState)

		cancel()
		require.NoError(t, <-errCh)
	})
}

func TestDaemon_DeleteTicket(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-del.md", h.taskMD("tst-del", "open", "one-stage"))

	errCh := runDaemonReady(ctx, t, d)

	ch, unsub := d.Subscribe()
	defer unsub()

	err := d.DeleteTicket("tst-del")
	require.NoError(t, err)

	_, statErr := os.Stat(h.tasksDir + "/tst-del.md")
	assert.ErrorIs(t, statErr, os.ErrNotExist)

	_, err = d.GetTicket("tst-del")
	assert.ErrorIs(t, err, web.ErrTicketNotFound)

	select {
	case ev := <-ch:
		assert.Equal(t, "ticket_deleted", ev.Type)
		assert.Equal(t, "tst-del", ev.Ticket.ID)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for ticket_deleted event")
	}

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_DeleteTicket_RejectsOutsideTicketsDir(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	outsidePath := filepath.Join(t.TempDir(), "tst-outside.md")
	require.NoError(t, os.WriteFile(outsidePath, []byte(h.taskMD("tst-outside", "open", "one-stage")), 0o644))

	tkt, err := ticket.ParseFile(outsidePath)
	require.NoError(t, err)

	d.installTicketLocked(tkt.ID, &ticketState{ticket: tkt, filePath: outsidePath})

	err = d.DeleteTicket(tkt.ID)
	require.ErrorContains(t, err, "outside tickets dir")

	_, statErr := os.Stat(outsidePath)
	require.NoError(t, statErr)
}

func TestDaemon_Subscribe_ReceivesUpdates(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	ch, unsub := d.Subscribe()
	defer unsub()

	h.writeTicket("tst-sub.md", fmt.Sprintf(`---
id: tst-sub
kontora: true
status: todo
pipeline: one-stage
path: %s
created: 2026-01-01T00:00:00Z
summary: what the stage did
last_error: it failed once
last_log: step1.log
history:
  - stage: step1
    agent: agent1
    exit_code: 0
    run: 0
---
# Test ticket tst-sub

Body text the board never renders.

## Notes

**2026-01-01T00:00:00Z**

a note
`, h.repoDir))

	// Should receive at least one event about tst-sub.
	deadline := time.After(10 * time.Second)
	var got web.TicketInfo
	for got.ID == "" {
		select {
		case ev := <-ch:
			if ev.Ticket.ID == "tst-sub" {
				got = ev.Ticket
			}
		case <-deadline:
			t.Fatal("timed out waiting for SSE event")
		}
	}

	assert.Empty(t, got.Body, "ticket_updated must not carry the body")
	// The board sorts human_review by history, and the open detail panel
	// renders the rest of these straight off the event.
	assert.NotEmpty(t, got.History)
	assert.NotEmpty(t, got.Notes)
	assert.Equal(t, "what the stage did", got.Summary)
	assert.Equal(t, "it failed once", got.LastError)
	assert.Equal(t, "step1.log", got.LastLog)

	raw, err := json.Marshal(got)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `"body"`)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_WebServerStarts(t *testing.T) {
	for _, tc := range []struct {
		name, fixture, data, override, wantErr string
		disabled                               bool
	}{
		{name: "no token"},
		{name: "missing file", fixture: "missing", wantErr: "no such file"},
		{name: "empty file", fixture: "file", wantErr: "is empty"},
		{name: "invalid bytes", fixture: "file", data: "private-token\x00", wantErr: "printable ASCII"},
		{name: "FIFO", fixture: "fifo", wantErr: "regular file"},
		{name: "override skips file", fixture: "missing", override: "env-token"},
		{name: "invalid override", fixture: "missing", override: "env-token\ninvalid", wantErr: "invalid HTTP header character"},
		{name: "disabled listener skips file", fixture: "missing", disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Web = config.Web{Enabled: new(!tc.disabled), Host: "127.0.0.1"}
			if tc.fixture != "" {
				path := filepath.Join(t.TempDir(), "token")
				h.cfg.Web.Token.File = path
				switch tc.fixture {
				case "file":
					require.NoError(t, os.WriteFile(path, []byte(tc.data), 0o600))
				case "fifo":
					require.NoError(t, syscall.Mkfifo(path, 0o600))
				}
			}
			d := h.newDaemon(h.cfg, WithWebTokenOverride(tc.override))
			if tc.wantErr != "" {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				err := d.Run(ctx)
				require.ErrorContains(t, err, tc.wantErr)
				assert.NotContains(t, err.Error(), "private-token")
				assert.NotContains(t, err.Error(), "env-token")
				assert.Nil(t, d.webAddr.Load())
				return
			}
			runDaemon(t, d)
			if tc.disabled {
				assert.Nil(t, d.webAddr.Load())
			} else {
				require.NotNil(t, d.webAddr.Load())
			}
		})
	}
}

func TestDaemon_WebServerAPI(t *testing.T) {
	h := newHarness(t)
	enabled := true
	h.cfg.Web = config.Web{Enabled: &enabled, Host: "127.0.0.1", Port: 0}

	// We need to expose the server address somehow. Since the Server is
	// created inside Run(), we'll start the web server ourselves to test
	// the full integration.
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	h.writeTicket("tst-api.md", h.taskMD("tst-api", "open", "one-stage"))

	errCh := runDaemonReady(ctx, t, d)

	// Create our own web server pointing at the daemon.
	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, d.tmuxSession, testLogger(t))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	defer func() { _ = srv.Shutdown(context.Background()) }()

	addr := srv.Addr()

	// GET /api/tickets
	resp, err := http.Get(fmt.Sprintf("http://%s/api/tickets", addr))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	var result struct{ Tickets []web.TicketInfo }
	require.NoError(t, json.Unmarshal(body, &result))
	require.Len(t, result.Tickets, 1)
	assert.Equal(t, "tst-api", result.Tickets[0].ID)
	assert.Equal(t, "open", result.Tickets[0].Status)

	// GET /api/tickets/{id}
	resp2, err := http.Get(fmt.Sprintf("http://%s/api/tickets/tst-api", addr))
	require.NoError(t, err)
	defer resp2.Body.Close()
	assert.Equal(t, http.StatusOK, resp2.StatusCode)

	// GET /api/tickets/{id} - not found
	resp3, err := http.Get(fmt.Sprintf("http://%s/api/tickets/nonexistent", addr))
	require.NoError(t, err)
	defer resp3.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp3.StatusCode)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_UpdateTicket(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-upd.md", `---
id: tst-upd
status: open
pipeline: one-stage
path: ~/old/path
created: 2026-01-01T00:00:00Z
---
# Original body
`)

	errCh := runDaemonReady(ctx, t, d)

	newBody := "# Updated body\n\nNew content.\n"
	newPipeline := "two-stage"
	newPath := "~/new/path"
	err := d.UpdateTicket("tst-upd", web.UpdateTicketRequest{
		Body:     &newBody,
		Pipeline: &newPipeline,
		Path:     &newPath,
	})
	require.NoError(t, err)

	result := h.readTask("tst-upd.md")
	assert.Equal(t, "# Updated body\n\nNew content.\n", result.Body)
	assert.Equal(t, "two-stage", result.Pipeline)
	assert.Equal(t, "~/new/path", result.Path)
	assert.Equal(t, ticket.StatusOpen, result.Status)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_UpdateTicketChecksFreshSavedPipelineState(t *testing.T) {
	const graphState = "graph_state: {version: 1, execution_id: saved, definition_fingerprint: fingerprint}\n"
	for _, tc := range []struct{ name, source, target, saved, want string }{
		{"graph to list", "new-graph", "one-stage", "stage: step1\n" + graphState, "saved graph execution"},
		{"graph to standalone", "new-graph", "none", "stage: step1\n" + graphState, "saved graph execution"},
		{"matching legacy stage to graph", "one-stage", "new-graph", "stage: step1\n", "saved stage"},
		{"legacy schedule without stage to graph", "one-stage", "new-graph", "scheduled_at: 2090-01-02T03:04:05Z\n", "saved schedule"},
		{"missing graph cursor", "new-graph", "other-graph", "stage: step1\n" + graphState, "saved graph cursor"},
		{"incompatible saved loop counts", "new-graph", "compatible-graph", "stage: step1\ngraph_state: {version: 1, execution_id: saved, definition_fingerprint: fingerprint, loop_counts: {old-loop: 1}}\n", "invalid graph loop count"},
		{"missing legacy cursor", "old-list", "one-stage", "stage: step2\n", "does not exist in the legacy list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReloadHarness(t)
			pipelines := migrationLegacyPipeline + migrationGraphPipeline("new-graph", "step1") + migrationGraphPipeline("other-graph", "step2") + migrationGraphPipeline("compatible-graph", "step1") + `  old-list:
    - {stage: step2, agent: agent2, on_success: done, on_failure: pause}
`
			d := h.newDaemonWithConfig(t, h.yaml(configOpts{pipelines: pipelines}))
			text := h.taskMD("tst-edit", "open", tc.source)
			h.writeTicket("tst-edit.md", text)
			require.NoError(t, d.initialScan(h.tasksDir))

			// Simulate an edit the watcher has not read yet. The cache has no
			// cursor, schedule, or execution, so it alone would allow the move.
			current := strings.Replace(text, "created:", tc.saved+"created:", 1)
			path := h.writeTicket("tst-edit.md", current)
			err := d.UpdateTicket("tst-edit", web.UpdateTicketRequest{Pipeline: &tc.target, Body: new("Must not be saved\n")})
			require.ErrorIs(t, err, web.ErrInvalidState)
			assert.ErrorContains(t, err, tc.want)
			assert.ErrorContains(t, err, "workflow migration guide")
			onDisk, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, current, string(onDisk))

			// Forms may re-send the current pipeline along with unrelated fields.
			body := "A valid body-only edit\n"
			require.NoError(t, d.UpdateTicket("tst-edit", web.UpdateTicketRequest{Pipeline: &tc.source, Body: &body}))
			updated := h.readTask("tst-edit.md")
			before, err := ticket.ParseBytes([]byte(current))
			require.NoError(t, err)
			assert.Equal(t, body, updated.Body)
			assert.Equal(t, before.Pipeline, updated.Pipeline)
			assert.Equal(t, before.Stage, updated.Stage)
			assert.Equal(t, before.ScheduledAt, updated.ScheduledAt)
			assert.Equal(t, before.GraphState, updated.GraphState)
		})
	}
}

func TestDaemon_UpdateTicketKeepsCompatibleGraphExecution(t *testing.T) {
	h := newReloadHarness(t)
	pipelines := migrationGraphPipeline("first-graph", "step1") + migrationGraphPipeline("second-graph", "step1")
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{pipelines: pipelines}))
	before := strings.Replace(h.taskMD("tst-edit", "paused", "first-graph"), "created:", "stage: step1\ngraph_state: {version: 1, execution_id: saved, definition_fingerprint: fingerprint, revision: 5, visit: 1, visit_id: saved.1}\ncreated:", 1)
	h.writeTicket("tst-edit.md", before)
	require.NoError(t, d.initialScan(h.tasksDir))
	require.NoError(t, d.UpdateTicket("tst-edit", web.UpdateTicketRequest{Pipeline: new("second-graph")}))
	updated := h.readTask("tst-edit.md")
	original, err := ticket.ParseBytes([]byte(before))
	require.NoError(t, err)
	assert.Equal(t, "second-graph", updated.Pipeline)
	assert.Equal(t, original.Stage, updated.Stage)
	assert.Equal(t, original.GraphState, updated.GraphState)
}

func TestDaemon_UpdateTicketRejectsIncompatibleConditionAssignment(t *testing.T) {
	h := newReloadHarness(t)
	const command = `  %s:
    version: 2
    entry: work
    nodes:
      - {id: work, type: agent, stage: step1, agent: agent1}
      - {id: gate, type: condition, command: "true"}
      - {id: finish, type: end, status: done}
      - {id: stop, type: end, status: paused}
    edges:
      - {from: {node: work, port: complete}, to: gate}
      - {from: {node: work, port: failed}, to: stop}
      - {from: {node: gate, port: 'true'}, to: finish}
      - {from: {node: gate, port: 'false'}, to: stop}
`
	const declarative = `  declarative:
    version: 2
    entry: work
    nodes:
      - {id: work, type: agent, stage: step1, agent: agent1}
      - {id: verify, type: check, command: "true", timeout: 1m}
      - {id: gate, type: condition, when: {field: exit_code, equals: 0}}
      - {id: finish, type: end, status: done}
      - {id: stop, type: end, status: paused}
    edges:
      - {from: {node: work, port: complete}, to: verify}
      - {from: {node: work, port: failed}, to: stop}
      - {from: {node: verify, port: pass}, to: gate}
      - {from: {node: verify, port: fail}, to: stop}
      - {from: {node: gate, port: 'true'}, to: finish}
      - {from: {node: gate, port: 'false'}, to: stop}
`
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{pipelines: fmt.Sprintf(command, "command") + fmt.Sprintf(command, "compatible") + declarative}))
	const fields = `stage: gate
graph_state:
  version: 1
  execution_id: saved
  definition_fingerprint: fingerprint
  revision: 5
  visit: 1
  visit_id: saved.1
  last_result: {node_id: work, visit_id: saved.1, invocation_id: run, outcome: complete, exit_code: 0}
`
	cases := []struct{ id, source, target, wantError string }{
		{"tst-mode", "command", "declarative", "changes between a command and a declarative condition"},
		// With the old definition removed, the saved result still establishes
		// that the target condition cannot interpret the cursor.
		{"tst-producer", "removed", "declarative", "condition requires a check exit code"},
		{"tst-compatible", "command", "compatible", ""},
	}
	contents := func(id, source string) string {
		return strings.Replace(h.taskMD(id, "paused", source), "created:", fields+"created:", 1)
	}
	for _, tc := range cases {
		h.writeTicket(tc.id+".md", contents(tc.id, tc.source))
	}
	require.NoError(t, d.initialScan(h.tasksDir))
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			before := h.readTask(tc.id + ".md")
			body := "Edited body\n"
			err := d.UpdateTicket(tc.id, web.UpdateTicketRequest{Pipeline: &tc.target, Body: &body})
			if tc.wantError != "" {
				require.ErrorIs(t, err, web.ErrInvalidState)
				assert.ErrorContains(t, err, tc.wantError)
				data, err := os.ReadFile(filepath.Join(h.tasksDir, tc.id+".md"))
				require.NoError(t, err)
				assert.Equal(t, contents(tc.id, tc.source), string(data))
				return
			}
			require.NoError(t, err)
			after := h.readTask(tc.id + ".md")
			assert.Equal(t, tc.target, after.Pipeline)
			assert.Equal(t, body, after.Body)
			assert.Equal(t, ticket.StatusPaused, after.Status)
			assert.Equal(t, before.Stage, after.Stage)
			assert.Equal(t, before.GraphState, after.GraphState)
		})
	}
}

func TestDaemon_UpdateTicketWakesScheduleWhenPipelineEditMakesItEligible(t *testing.T) {
	h := newReloadHarness(t)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{}))
	now := time.Now()
	scheduled := ticket.FormatSchedule(now.Add(-time.Hour))
	text := strings.Replace(h.schedTaskMD("tst-edit", "open", scheduled), "created:", "stage: step2\ncreated:", 1)
	h.writeTicket("tst-edit.md", text)
	require.NoError(t, d.initialScan(h.tasksDir))
	require.Equal(t, scheduleIdle, d.nextScheduleWait(now))
	require.NoError(t, d.UpdateTicket("tst-edit", web.UpdateTicketRequest{Pipeline: new("two-stage")}))
	require.Len(t, d.scheduleWake, 1)
	updated := h.readTask("tst-edit.md")
	assert.Equal(t, ticket.StatusOpen, updated.Status)
	assert.Equal(t, "step2", updated.Stage)
	assert.Equal(t, scheduled, updated.ScheduledAt)
	assert.Equal(t, scheduleFloor, d.nextScheduleWait(now))
}

func TestDaemon_UpdateTicketAdoptsScheduledStageDriftBeforeWatcher(t *testing.T) {
	for _, tc := range []struct {
		name, before, edited string
		wasPending, pending  bool
	}{
		{"becomes eligible", "step2", "step1", false, true},
		{"becomes incompatible", "step1", "step2", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReloadHarness(t)
			d := h.newDaemonWithConfig(t, h.yaml(configOpts{}))
			now := time.Now()
			scheduled := ticket.FormatSchedule(now.Add(-time.Hour))
			text := strings.Replace(h.schedTaskMD("tst-edit", "open", scheduled), "created:", "stage: "+tc.before+"\ncreated:", 1)
			h.writeTicket("tst-edit.md", text)
			require.NoError(t, d.initialScan(h.tasksDir))
			require.Equal(t, tc.wasPending, d.nextScheduleWait(now) == scheduleFloor)
			require.Empty(t, d.scheduleWake)
			warnings := func() int { return strings.Count(h.logBuf.String(), "saved workflow assignment is incompatible") }
			before := warnings()

			// The body save adopts the unseen stage edit and the watcher will
			// ignore the resulting self-write. Save must wake the timer itself.
			path := h.writeTicket("tst-edit.md", strings.Replace(text, "stage: "+tc.before, "stage: "+tc.edited, 1))
			body := "Edited body\n"
			require.NoError(t, d.UpdateTicket("tst-edit", web.UpdateTicketRequest{Body: &body}))
			assert.True(t, d.isSelfWrite(path))
			require.Len(t, d.scheduleWake, 1)
			assert.Equal(t, tc.pending, d.nextScheduleWait(now) == scheduleFloor)
			updated := h.readTask("tst-edit.md")
			assert.Equal(t, tc.edited, updated.Stage)
			assert.Equal(t, scheduled, updated.ScheduledAt)
			assert.Equal(t, ticket.StatusOpen, updated.Status)
			assert.Equal(t, body, updated.Body)
			if !tc.pending {
				before++
			}
			assert.Equal(t, before, warnings())

			// Another body edit with no assignment change doesn't wake or warn.
			<-d.scheduleWake
			require.NoError(t, d.UpdateTicket("tst-edit", web.UpdateTicketRequest{Body: new("Second body\n")}))
			assert.Empty(t, d.scheduleWake)
			assert.Equal(t, before, warnings())
		})
	}
}

func TestDaemon_AddNote(t *testing.T) {
	h := newHarness(t)
	h.cfg.Author = "alexander"
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-note.md", noteTicket)

	errCh := runDaemonReady(ctx, t, d)

	require.NoError(t, d.AddNote("tst-note", web.AddNoteRequest{Text: "blocked on review"}))

	notes := ticket.ParseNotes(h.readTask("tst-note.md").Body)
	require.Len(t, notes, 1)
	assert.Equal(t, "blocked on review", notes[0].Text)
	assert.Equal(t, "alexander", notes[0].Author, "an empty author signs as the config's")
	assert.Regexp(t, `^[a-z0-9]{4}$`, notes[0].ID)

	info, err := d.GetTicket("tst-note")
	require.NoError(t, err)
	require.Len(t, info.Notes, 1)
	assert.Equal(t, web.AuthorKindHuman, info.Notes[0].AuthorKind)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_AddNote_AgentAuthorAndReply(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-note.md", noteTicket)

	errCh := runDaemonReady(ctx, t, d)

	require.NoError(t, d.AddNote("tst-note", web.AddNoteRequest{Text: "done", Author: "agent1"}))
	info, err := d.GetTicket("tst-note")
	require.NoError(t, err)
	require.Len(t, info.Notes, 1)
	assert.Equal(t, "agent1", info.Notes[0].Author)
	assert.Equal(t, web.AuthorKindAgent, info.Notes[0].AuthorKind, "an author a config agent is named after is an agent")
	parent := info.Notes[0].ID

	require.NoError(t, d.AddNote("tst-note", web.AddNoteRequest{Text: "ack", Parent: parent}))
	info, err = d.GetTicket("tst-note")
	require.NoError(t, err)
	require.Len(t, info.Notes, 2)
	assert.Equal(t, parent, info.Notes[1].ParentID)

	before := h.readTask("tst-note.md").Body
	err = d.AddNote("tst-note", web.AddNoteRequest{Text: "deeper", Parent: info.Notes[1].ID})
	assert.ErrorIs(t, err, web.ErrNoteNested)
	assert.Equal(t, before, h.readTask("tst-note.md").Body, "a refused reply leaves the file alone")

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_EditAndDeleteNote(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-note.md", noteTicket)

	errCh := runDaemonReady(ctx, t, d)

	require.NoError(t, d.AddNote("tst-note", web.AddNoteRequest{Text: "keep", Author: "alexander"}))
	require.NoError(t, d.AddNote("tst-note", web.AddNoteRequest{Text: "parent", Author: "alexander"}))
	info, err := d.GetTicket("tst-note")
	require.NoError(t, err)
	keep, parent := info.Notes[0].ID, info.Notes[1].ID
	require.NoError(t, d.AddNote("tst-note", web.AddNoteRequest{Text: "reply", Parent: parent}))

	require.NoError(t, d.EditNote("tst-note", keep, "keep, revised"))
	info, err = d.GetTicket("tst-note")
	require.NoError(t, err)
	assert.Equal(t, "keep, revised", info.Notes[0].Text)
	assert.True(t, info.Notes[0].Edited)

	assert.ErrorIs(t, d.EditNote("tst-note", "zzzz", "nope"), web.ErrNoteNotFound)

	require.NoError(t, d.DeleteNote("tst-note", parent))
	info, err = d.GetTicket("tst-note")
	require.NoError(t, err)
	require.Len(t, info.Notes, 1, "the parent takes its reply with it")
	assert.Equal(t, keep, info.Notes[0].ID)

	assert.ErrorIs(t, d.DeleteNote("tst-note", "zzzz"), web.ErrNoteNotFound)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_SetReaction(t *testing.T) {
	h := newHarness(t)
	h.cfg.Author = "alexander"
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-note.md", noteTicket)

	errCh := runDaemonReady(ctx, t, d)

	require.NoError(t, d.AddNote("tst-note", web.AddNoteRequest{Text: "hi", Author: "alexander"}))
	info, err := d.GetTicket("tst-note")
	require.NoError(t, err)
	noteID := info.Notes[0].ID
	body := h.readTask("tst-note.md").Body

	events, unsubscribe := d.Subscribe()
	defer unsubscribe()

	require.NoError(t, d.SetReaction("tst-note", noteID, "\U0001F44D", "", true))
	info, err = d.GetTicket("tst-note")
	require.NoError(t, err)
	require.Len(t, info.Notes[0].Reactions, 1)
	assert.Equal(t, web.ReactionInfo{Emoji: "\U0001F44D", Actors: []string{"alexander"}}, info.Notes[0].Reactions[0])
	assert.Equal(t, body, h.readTask("tst-note.md").Body, "a reaction never touches the body")

	assert.Eventually(t, func() bool {
		select {
		case ev := <-events:
			return ev.Type == "ticket_updated" && len(ev.Ticket.Notes) == 1 && len(ev.Ticket.Notes[0].Reactions) == 1
		default:
			return false
		}
	}, 2*time.Second, 20*time.Millisecond, "the reaction reaches every client over SSE")

	sidecar := filepath.Join(h.tasksDir, "tst-note.notes.json")
	require.FileExists(t, sidecar)

	require.NoError(t, d.SetReaction("tst-note", noteID, "\U0001F44D", "alexander", false))
	state, err := ticket.LoadNoteReactions(h.tasksDir, "tst-note")
	require.NoError(t, err)
	assert.Empty(t, state.For(noteID))
	assert.Equal(t, body, h.readTask("tst-note.md").Body)

	// The sidecar is invisible to the store, and its write is not a .md write,
	// so neither the listing nor the watcher sees it.
	require.NoError(t, d.DeleteTicket("tst-note"))
	assert.NoFileExists(t, sidecar)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_SetReaction_MintsLegacyNoteID(t *testing.T) {
	h := newHarness(t)
	h.cfg.Author = "alexander"
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-note.md", noteTicket+"\n## Notes\n\n**2026-08-08T10:00:00Z**\n\nlegacy\n")

	errCh := runDaemonReady(ctx, t, d)

	info, err := d.GetTicket("tst-note")
	require.NoError(t, err)
	require.Len(t, info.Notes, 1)
	require.Equal(t, "#0", info.Notes[0].ID, "a legacy note is addressed by position until it is acted on")
	assert.Empty(t, info.Notes[0].Author)
	assert.Empty(t, info.Notes[0].AuthorKind)

	require.NoError(t, d.SetReaction("tst-note", "#0", "\U0001F44D", "", true))

	info, err = d.GetTicket("tst-note")
	require.NoError(t, err)
	require.Len(t, info.Notes, 1)
	assert.Regexp(t, `^[a-z0-9]{4}$`, info.Notes[0].ID)
	assert.Equal(t, "legacy", info.Notes[0].Text)
	require.Len(t, info.Notes[0].Reactions, 1)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_AddNote_NotFound(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	err := d.AddNote("does-not-exist", web.AddNoteRequest{Text: "x"})
	assert.ErrorIs(t, err, web.ErrTicketNotFound)

	cancel()
	require.NoError(t, <-errCh)
}

const noteTicket = `---
id: tst-note
status: open
pipeline: one-stage
path: ~/some/path
created: 2026-01-01T00:00:00Z
---
# Note target
`

func TestDaemon_SetSummary(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-ssum.md", `---
id: tst-ssum
status: open
pipeline: one-stage
path: ~/some/path
created: 2026-01-01T00:00:00Z
---
# Summary target
`)

	errCh := runDaemonReady(ctx, t, d)

	require.NoError(t, d.SetSummary("tst-ssum", "implemented the fix"))

	result := h.readTask("tst-ssum.md")
	assert.Equal(t, "implemented the fix", result.Summary)

	err := d.SetSummary("does-not-exist", "x")
	assert.ErrorIs(t, err, web.ErrTicketNotFound)

	cancel()
	require.NoError(t, <-errCh)
}

func TestNormalizeRemoteURL(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"scp syntax", "git@github.com:owner/repo.git", "https://github.com/owner/repo"},
		{"https with suffix", "https://github.com/owner/repo.git", "https://github.com/owner/repo"},
		{"https without suffix", "https://github.com/owner/repo", "https://github.com/owner/repo"},
		{"trailing slash", "https://github.com/owner/repo/", "https://github.com/owner/repo"},
		{"ssh scheme", "ssh://git@github.com/owner/repo.git", "https://github.com/owner/repo"},
		{"ssh port dropped", "ssh://git@git.example.com:2222/owner/repo.git", "https://git.example.com/owner/repo"},
		{"git scheme", "git://github.com/owner/repo.git", "https://github.com/owner/repo"},
		{"newline from git output", "git@github.com:owner/repo.git\n", "https://github.com/owner/repo"},
		{"nested group", "https://gitlab.com/group/sub/repo.git", "https://gitlab.com/group/sub/repo"},
		// The token belongs to the machine, not to everyone looking at the page.
		{"credentials stripped", "https://user:token@github.com/owner/repo.git", "https://github.com/owner/repo"},
		{"local path", "/Users/a/projects/repo", ""},
		{"file url", "file:///Users/a/projects/repo", ""},
		{"windows path", "C:/projects/repo", ""},
		{"javascript url", "javascript:alert(1)//host/repo", ""},
		{"host only", "https://github.com", ""},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, normalizeRemoteURL(tc.raw))
		})
	}
}

func TestDaemon_GetChanges(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// A ticket whose branch has one commit ahead of main, one with no branch
	// field, and one whose branch does not exist in the repo.
	ticketMD := func(id, branchLine string) string {
		return fmt.Sprintf(`---
id: %s
status: open
pipeline: one-stage
path: %s
%screated: 2026-01-01T00:00:00Z
---
# Changes target %s
`, id, h.repoDir, branchLine, id)
	}
	h.writeTicket("tst-chg.md", ticketMD("tst-chg", "branch: feat-x\n"))
	h.writeTicket("tst-nob.md", ticketMD("tst-nob", ""))
	h.writeTicket("tst-gone.md", ticketMD("tst-gone", "branch: deleted-branch\n"))

	for _, args := range [][]string{
		{"remote", "add", "origin", "git@github.com:owner/repo.git"},
		{"checkout", "-b", "feat-x"},
		{"commit", "--allow-empty", "-m", "add feature"},
		{"checkout", "main"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = h.repoDir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	writeFileOnBranch(t, h.repoDir, "feat-x", "a.txt", "one\ntwo\n")

	errCh := runDaemonReady(ctx, t, d)

	changes, err := d.GetChanges("tst-chg")
	require.NoError(t, err)
	assert.Equal(t, "main", changes.Base)
	assert.Equal(t, "feat-x", changes.Branch)
	require.Len(t, changes.Commits, 2)
	assert.Equal(t, "add a.txt", changes.Commits[0].Subject)
	assert.Equal(t, "add feature", changes.Commits[1].Subject)
	assert.NotEmpty(t, changes.Commits[0].SHA)
	require.Len(t, changes.Files, 1)
	assert.Equal(t, web.FileChangeInfo{Path: "a.txt", Added: 2, Deleted: 0}, changes.Files[0])
	assert.Equal(t, "https://github.com/owner/repo", changes.Remote)

	// No branch field: empty payload, not an error.
	changes, err = d.GetChanges("tst-nob")
	require.NoError(t, err)
	assert.Empty(t, changes.Branch)
	assert.Empty(t, changes.Commits)
	assert.Empty(t, changes.Files)

	// Branch missing from the repo: empty payload, not an error.
	changes, err = d.GetChanges("tst-gone")
	require.NoError(t, err)
	assert.Equal(t, "deleted-branch", changes.Branch)
	assert.Empty(t, changes.Commits)
	assert.Empty(t, changes.Files)

	_, err = d.GetChanges("does-not-exist")
	assert.ErrorIs(t, err, web.ErrTicketNotFound)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_GetChangesCache(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	repo := h.repoDir
	tk := &ticket.Ticket{ID: "tst-chg", Path: repo, Branch: "feature", BaseBranch: "origin/release"}
	d.installTicketLocked(tk.ID, &ticketState{ticket: tk})
	get := func() web.ChangesInfo {
		t.Helper()
		changes, err := d.GetChanges(tk.ID)
		require.NoError(t, err)
		return changes
	}
	mustGit(t, repo, "update-ref", "refs/remotes/origin/release", "main")
	mustGit(t, repo, "branch", "feature")
	writeFileOnBranch(t, repo, "feature", "a.txt", "one\n")

	trace := filepath.Join(t.TempDir(), "git.trace")
	t.Setenv("GIT_TRACE", trace)
	for _, remote := range []string{"", "https://example.com/owner/repo", ""} {
		mustGit(t, repo, "config", "remote.origin.url", remote)
		changes := get()
		assert.Equal(t, remote, changes.Remote)
		assert.Equal(t, "origin/release", changes.Base)
		require.Len(t, changes.Commits, 1)
		require.Len(t, changes.Files, 1)
		assert.Equal(t, "add a.txt", changes.Commits[0].Subject)
		assert.Equal(t, "a.txt", changes.Files[0].Path)
		changes.Commits[0].Subject = "mutated"
		changes.Files[0].Path = "mutated"
	}
	commands, err := os.ReadFile(trace)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(commands), "git log "))
	assert.Equal(t, 1, strings.Count(string(commands), "git diff "))

	writeFileOnBranch(t, repo, "feature", "b.txt", "two\n")
	mustGit(t, repo, "tag", "feature", "main")
	changes := get()
	assert.Len(t, changes.Commits, 2)
	assert.Len(t, changes.Files, 2)

	mustGit(t, repo, "update-ref", "refs/remotes/origin/release", "refs/heads/feature")
	changes = get()
	assert.Empty(t, changes.Commits)
	assert.Empty(t, changes.Files)

	// A local branch takes precedence over a remote-tracking branch with the same name.
	mustGit(t, repo, "branch", "origin/release", "main")
	assert.Len(t, get().Files, 2)
	mustGit(t, repo, "tag", "-f", "feature", "refs/heads/feature")
	mustGit(t, repo, "branch", "-D", "feature")
	changes = get()
	assert.Equal(t, "feature", changes.Branch)
	assert.Empty(t, changes.Commits)
	assert.Empty(t, changes.Files)
}

func TestDaemon_GetChain(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// The design's graph: three deps feed tst-u8ax, which feeds the open
	// ticket, which feeds the goal. tst-arch is archived, so it never shows on
	// the board and must still land in the chain.
	chainMD := func(id, status, deps string) string {
		return fmt.Sprintf(`---
id: %s
status: %s
pipeline: one-stage
path: %s
%screated: 2026-01-01T00:00:00Z
---
# Chain node %s
`, id, status, h.repoDir, deps, id)
	}
	h.writeTicket("tst-itf5.md", chainMD("tst-itf5", "done", ""))
	h.writeTicket("tst-arch.md", chainMD("tst-arch", "archived", ""))
	h.writeTicket("tst-qv0y.md", chainMD("tst-qv0y", "paused", ""))
	h.writeTicket("tst-u8ax.md", chainMD("tst-u8ax", "open", "deps: [tst-itf5, tst-arch, tst-qv0y]\n"))
	h.writeTicket("tst-d3q9.md", chainMD("tst-d3q9", "open", "deps: [tst-u8ax]\n"))
	h.writeTicket("tst-uvby.md", chainMD("tst-uvby", "open", "deps: [tst-d3q9, tst-gone]\n"))

	errCh := runDaemonReady(ctx, t, d)

	chain, err := d.GetChain("tst-d3q9")
	require.NoError(t, err)
	assert.Equal(t, "tst-d3q9", chain.ID)
	assert.Equal(t, ticket.ChainVerdictBlocked, chain.Verdict)
	assert.Equal(t, 3, chain.Position)
	assert.Equal(t, 4, chain.PathLength)
	assert.Equal(t, "tst-uvby", chain.Goal)
	assert.Equal(t, 6, chain.Total)
	assert.Equal(t, 2, chain.Done)

	ids := make([]string, len(chain.Nodes))
	byID := map[string]web.ChainNode{}
	for i, n := range chain.Nodes {
		ids[i] = n.ID
		byID[n.ID] = n
	}
	assert.Equal(t, []string{"tst-itf5", "tst-arch", "tst-qv0y", "tst-u8ax", "tst-d3q9", "tst-uvby"}, ids)

	// Titles and statuses come off the store, so an archived ticket resolves
	// like any other and a dep with no file does not.
	assert.Equal(t, "Chain node tst-arch", byID["tst-arch"].Title)
	assert.Equal(t, "archived", byID["tst-arch"].Status)
	assert.True(t, byID["tst-qv0y"].HoldsChain)
	assert.Equal(t, web.ChainWaits{Open: 1, Total: 3}, byID["tst-u8ax"].WaitsOn)
	assert.Equal(t, web.ChainNode{ID: "tst-uvby", Depth: 3, Direction: ticket.ChainDownstream,
		OnCriticalPath: true, Status: "open", Title: "Chain node tst-uvby",
		WaitsOn: web.ChainWaits{Open: 2, Total: 2}}, byID["tst-uvby"])

	_, err = d.GetChain("does-not-exist")
	assert.ErrorIs(t, err, web.ErrTicketNotFound)

	cancel()
	require.NoError(t, <-errCh)
}

// writeFileOnBranch commits a file on the given branch and returns to main.
func writeFileOnBranch(t *testing.T, repoDir, branch, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(repoDir, name), []byte(content), 0o644))
	for _, args := range [][]string{
		{"checkout", branch},
		{"add", name},
		{"commit", "-m", "add " + name},
		{"checkout", "main"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
}

func TestDaemon_UpdateTicket_DoneRejects(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-uno.md", `---
id: tst-uno
status: done
kontora: true
pipeline: one-stage
stage: step1
path: `+h.repoDir+`
created: 2026-01-01T00:00:00Z
---
# Done ticket
`)

	errCh := runDaemonReady(ctx, t, d)

	newBody := "should fail"
	err := d.UpdateTicket("tst-uno", web.UpdateTicketRequest{Body: &newBody})
	assert.ErrorIs(t, err, web.ErrInvalidState)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_UpdateTicket_InvalidPipeline(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-uip.md", `---
id: tst-uip
status: open
created: 2026-01-01T00:00:00Z
---
# Ticket
`)

	errCh := runDaemonReady(ctx, t, d)

	badPipeline := "nonexistent-pipeline"
	err := d.UpdateTicket("tst-uip", web.UpdateTicketRequest{Pipeline: &badPipeline})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unknown pipeline")

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_InitTicket(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Write a non-kontora ticket.
	h.writeTicket("tst-init.md", `---
id: tst-init
status: open
created: 2026-01-01T00:00:00Z
---
# Ticket to init
`)

	errCh := runDaemonReady(ctx, t, d)

	// Should be visible but not kontora.
	info, err := d.GetTicket("tst-init")
	require.NoError(t, err)
	assert.Equal(t, "open", info.Status)
	assert.False(t, info.Kontora)

	// Init it.
	err = d.InitTicket("tst-init", web.InitTicketRequest{
		Pipeline: "one-stage",
		Path:     h.repoDir,
	})
	require.NoError(t, err)

	// Should now process through to done.
	result := h.waitForStatus("tst-init.md", ticket.StatusDone, 10*time.Second)
	assert.True(t, result.Kontora)
	assert.Equal(t, "one-stage", result.Pipeline)
	assert.Equal(t, h.repoDir, result.Path)

	cancel()
	require.NoError(t, <-errCh)
}

// A managed ticket may be initialized again while it waits in open, which is
// how the dashboard queues one. Any later status belongs to a run.
func TestDaemon_InitTicket_AlreadyKontora(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-iak.md", h.taskMD("tst-iak", "human_review", "one-stage"))

	errCh := runDaemonReady(ctx, t, d)

	err := d.InitTicket("tst-iak", web.InitTicketRequest{
		Pipeline: "one-stage",
		Path:     h.repoDir,
	})
	assert.ErrorIs(t, err, web.ErrInvalidState)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_RemoteInit_MovesForeignTicketToTodo(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	// Register a foreign (non-kontora) ticket without running the scheduler, so
	// the assertion observes the post-init state directly rather than the daemon
	// picking it up and racing forward.
	path := h.writeTicket("tst-rinit.md", `---
id: tst-rinit
status: open
created: 2026-01-01T00:00:00Z
---
# Foreign ticket
`)
	tk, err := ticket.ParseFile(path)
	require.NoError(t, err)
	d.installTicketLocked("tst-rinit", newTicketState(tk, path))

	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, d.tmuxSession, testLogger(t))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	defer func() { _ = srv.Shutdown(context.Background()) }()

	c := remote.New("http://"+srv.Addr(), "")
	require.NoError(t, c.Init("tst-rinit", web.InitTicketRequest{
		Pipeline:   "one-stage",
		Path:       h.repoDir,
		BaseBranch: new("release/next"),
	}))

	// The foreign ticket is now kontora-managed, todo, at the first stage.
	result := h.readTask("tst-rinit.md")
	assert.True(t, result.Kontora)
	assert.Equal(t, ticket.StatusTodo, result.Status)
	assert.Equal(t, "one-stage", result.Pipeline)
	assert.Equal(t, "step1", result.Stage)
	assert.Equal(t, h.repoDir, result.Path)
	assert.Equal(t, "release/next", result.BaseBranch)
}

func TestDaemon_RawConfig(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	const valid = "agents:\n  claude:\n    binary: claude\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(valid), 0o644))
	d.configPath = cfgPath

	got, err := d.GetRawConfig()
	require.NoError(t, err)
	assert.Equal(t, valid, got)

	// A valid replacement is written to disk and reloaded before the call
	// returns. Live fields take effect; restart-only fields keep their running
	// value.
	inMemoryBefore := d.config()
	const updated = "max_concurrent_agents: 7\nbranch_prefix: reloaded\nagents:\n  claude:\n    binary: claude\n"
	require.NoError(t, d.PutRawConfig(updated))

	onDisk, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, updated, string(onDisk))
	assert.NotSame(t, inMemoryBefore, d.config(), "a saved config must be reloaded in memory")
	assert.Equal(t, "reloaded", d.config().BranchPrefix, "live fields take effect immediately")
	assert.Equal(t, 7, d.config().MaxConcurrentAgents)

	// An invalid config is rejected before the write, so the on-disk file and
	// the running config are both left intact.
	afterSave := d.config()
	err = d.PutRawConfig("max_concurrent_agents: 3\nunknown_field: x\n")
	require.ErrorIs(t, err, web.ErrInvalidConfig)
	onDiskAfter, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, updated, string(onDiskAfter), "rejected config must not overwrite the file")
	assert.Same(t, afterSave, d.config(), "rejected config must not change the running config")
}

func TestDaemon_RawConfig_NoPathConfigured(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg) // no WithConfigPath

	_, err := d.GetRawConfig()
	require.ErrorIs(t, err, web.ErrConfigPathNotSet)

	err = d.PutRawConfig("agents:\n  claude:\n    binary: claude\n")
	require.ErrorIs(t, err, web.ErrConfigPathNotSet)
}

func TestDaemon_GetConfig_ReturnsAgents(t *testing.T) {
	h := newHarness(t)
	h.cfg.Agents["agent1"] = config.Agent{
		Binary: "claude",
		Args:   []string{"--model", "claude-sonnet-4-5"},
		Effort: "high",
	}
	h.cfg.Agents["agent2"] = config.Agent{
		Binary: "nono",
		Args:   []string{"run", "--", "pi", "--model=openai/gpt-5.4", "--thinking", "medium"},
	}
	h.cfg.Agents["agent3"] = config.Agent{Binary: "custom-agent"}
	d := h.newDaemon(h.cfg)

	cfg := d.GetConfig()
	assert.Equal(t, []string{"agent1", "agent2", "agent3"}, cfg.Agents, "the legacy name list remains available and sorted")
	assert.Equal(t, []string{"agent1", "agent2"}, cfg.BotAgents)
	assert.Equal(t, []web.AgentInfo{
		{Name: "agent1", Model: "claude-sonnet-4-5", Effort: "high"},
		{Name: "agent2", Model: "openai/gpt-5.4", Effort: "medium"},
		{Name: "agent3"},
	}, cfg.AgentInfos, "metadata uses each agent's effective defaults in the same order")
}

func TestDaemon_CreateTicket_WithAgent(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	info, err := d.CreateTicket(web.CreateTicketRequest{
		Title:  "Agent ticket",
		Path:   h.repoDir,
		Agent:  "agent1",
		Status: "open",
	})
	require.NoError(t, err)
	assert.Equal(t, "agent1", info.Agent)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_CreateTicket_WithBody(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	info, err := d.CreateTicket(web.CreateTicketRequest{
		Title:  "Body ticket",
		Path:   h.repoDir,
		Body:   "Ticket description.\n\nWith paragraphs.",
		Status: "open",
	})
	require.NoError(t, err)
	assert.NotEmpty(t, info.ID)

	// Verify the file on disk contains the body.
	result := h.readTask(info.ID + ".md")
	assert.Contains(t, result.Body, "Ticket description.")
	assert.Contains(t, result.Body, "With paragraphs.")

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_CreateTicket_InvalidRepoLeavesNoSelfWrite(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	_, err := d.CreateTicket(web.CreateTicketRequest{
		Title:  "Not a repo",
		Path:   t.TempDir(),
		Status: "todo",
	})
	require.Error(t, err)

	d.selfWritesMu.Lock()
	defer d.selfWritesMu.Unlock()
	assert.Empty(t, d.selfWrites, "a failed creation must leave no suppression behind")
}

func TestDaemon_CreateTicket_UnknownAgent(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	_, err := d.CreateTicket(web.CreateTicketRequest{
		Title:  "Bad agent",
		Path:   h.repoDir,
		Agent:  "nonexistent",
		Status: "open",
	})
	require.ErrorIs(t, err, web.ErrUnknownAgent)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_CreateTicket_UnknownPipeline(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	_, err := d.CreateTicket(web.CreateTicketRequest{
		Title:    "Bad pipeline",
		Path:     h.repoDir,
		Pipeline: "nonexistent",
		Status:   "open",
	})
	require.ErrorIs(t, err, web.ErrUnknownPipeline)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_InitTicket_WithAgent(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	h.writeTicket("tst-ia.md", `---
id: tst-ia
status: open
created: 2026-01-01T00:00:00Z
---
# Ticket to init with agent
`)

	errCh := runDaemonReady(ctx, t, d)

	err := d.InitTicket("tst-ia", web.InitTicketRequest{
		Pipeline: "one-stage",
		Path:     h.repoDir,
		Agent:    "agent2",
	})
	require.NoError(t, err)

	// The ticket should have the agent field set.
	result := h.readTask("tst-ia.md")
	assert.Equal(t, "agent2", result.Agent)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_InitTicket_UnknownAgent(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-iua.md", `---
id: tst-iua
status: open
created: 2026-01-01T00:00:00Z
---
# Ticket with bad agent
`)

	errCh := runDaemonReady(ctx, t, d)

	err := d.InitTicket("tst-iua", web.InitTicketRequest{
		Pipeline: "one-stage",
		Path:     h.repoDir,
		Agent:    "nonexistent",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown agent")

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_UpdateTicket_Agent(t *testing.T) {
	cases := []struct {
		name   string
		status string
	}{
		{"open", "open"},
		{"paused", "paused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := h.defaultConfig("sleep", "sleep")
			cfg.Agents["agent1"] = config.Agent{Binary: "sleep", Args: []string{"30"}}
			cfg.Stages["step1"] = config.Stage{Prompt: ""}
			d := h.newDaemon(cfg)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			ticketID := "tst-ua" + tc.status[:2]
			h.writeTicket(ticketID+".md", fmt.Sprintf(`---
id: %s
status: %s
kontora: true
pipeline: one-stage
stage: step1
path: %s
created: 2026-01-01T00:00:00Z
---
# Agent update test
`, ticketID, tc.status, h.repoDir))

			errCh := runDaemonReady(ctx, t, d)

			agent := "agent2"
			err := d.UpdateTicket(ticketID, web.UpdateTicketRequest{Agent: &agent})
			require.NoError(t, err)

			result := h.readTask(ticketID + ".md")
			assert.Equal(t, "agent2", result.Agent)

			// Verify AgentOverride in API response
			info, err := d.GetTicket(ticketID)
			require.NoError(t, err)
			assert.True(t, info.AgentOverride)

			// Clear agent
			empty := ""
			err = d.UpdateTicket(ticketID, web.UpdateTicketRequest{Agent: &empty})
			require.NoError(t, err)

			result = h.readTask(ticketID + ".md")
			assert.Equal(t, "", result.Agent)

			info, err = d.GetTicket(ticketID)
			require.NoError(t, err)
			assert.False(t, info.AgentOverride)

			cancel()
			require.NoError(t, <-errCh)
		})
	}
}

func TestDaemon_UpdateTicket_AgentUnknown(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-uau.md", `---
id: tst-uau
status: open
created: 2026-01-01T00:00:00Z
---
# Ticket
`)

	errCh := runDaemonReady(ctx, t, d)

	badAgent := "nonexistent"
	err := d.UpdateTicket("tst-uau", web.UpdateTicketRequest{Agent: &badAgent})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unknown agent")

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_UpdateTicket_InProgressRejects(t *testing.T) {
	h := newHarness(t)
	cfg := h.defaultConfig("sleep", "sleep")
	cfg.Agents["agent1"] = config.Agent{Binary: "sleep", Args: []string{"30"}}
	cfg.Stages["step1"] = config.Stage{Prompt: ""}
	d := h.newDaemon(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	h.writeTicket("tst-uip.md", h.taskMD("tst-uip", "todo", "one-stage"))
	h.waitForStatus("tst-uip.md", ticket.StatusInProgress, 5*time.Second)

	agent := "agent2"
	err := d.UpdateTicket("tst-uip", web.UpdateTicketRequest{Agent: &agent})
	assert.ErrorIs(t, err, web.ErrInvalidState)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_UpdateTicket_CustomStatus(t *testing.T) {
	h := newHarness(t)
	h.cfg.Statuses = []string{"review", "qa"}
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h.writeTicket("tst-ucs.md", h.taskMD("tst-ucs", "review", "one-stage"))

	errCh := runDaemonReady(ctx, t, d)

	newBody := "# Updated from custom status\n"
	err := d.UpdateTicket("tst-ucs", web.UpdateTicketRequest{Body: &newBody})
	require.NoError(t, err)

	result := h.readTask("tst-ucs.md")
	assert.Equal(t, "# Updated from custom status\n", result.Body)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_UpdateTicket_UnknownStatusRejects(t *testing.T) {
	h := newHarness(t)
	h.cfg.Statuses = []string{"review"}
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Manually write a ticket with a status that is not in the configured custom statuses.
	h.writeTicket("tst-uuk.md", h.taskMD("tst-uuk", "bogus", "one-stage"))

	errCh := runDaemonReady(ctx, t, d)

	newBody := "should fail"
	err := d.UpdateTicket("tst-uuk", web.UpdateTicketRequest{Body: &newBody})
	assert.ErrorIs(t, err, web.ErrInvalidState)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_InitTicket_NotFound(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	errCh := runDaemonReady(ctx, t, d)

	err := d.InitTicket("nonexistent", web.InitTicketRequest{
		Pipeline: "one-stage",
		Path:     h.repoDir,
	})
	assert.ErrorIs(t, err, web.ErrTicketNotFound)

	cancel()
	require.NoError(t, <-errCh)
}

func TestDaemon_GetConfig_ReturnsProjectsSortedByName(t *testing.T) {
	h := newHarness(t)
	h.cfg.Projects = map[string]config.Project{
		"widget-api": {Path: "~/projects/widget-api", Pipeline: "one-stage"},
		"kontora":    {Path: h.repoDir, Pipeline: "two-stage", EpicChildPipeline: "one-stage", Agent: "agent2"},
	}
	h.cfg.DefaultPipeline = "two-stage"
	d := h.newDaemon(h.cfg)

	assert.Equal(t, "two-stage", d.GetConfig().DefaultPipeline)
	got := d.GetConfig().Projects
	require.Len(t, got, 2)
	assert.Equal(t, web.ProjectInfo{
		Name:              "kontora",
		Path:              h.repoDir,
		ResolvedPath:      h.repoDir,
		Pipeline:          "two-stage",
		EpicChildPipeline: "one-stage",
		Agent:             "agent2",
	}, got[0])
	assert.Equal(t, web.ProjectInfo{
		Name:         "widget-api",
		Path:         "~/projects/widget-api",
		ResolvedPath: config.NormalizeRepoPath("~/projects/widget-api"),
		Pipeline:     "one-stage",
	}, got[1])
}

func TestDaemon_GetConfig_HomeDir(t *testing.T) {
	for _, tc := range []struct {
		name string
		home string
	}{
		{name: "available", home: t.TempDir()},
		{name: "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			t.Setenv("HOME", tc.home)
			h.cfg.Projects = map[string]config.Project{
				"bare":  {Path: "~"},
				"named": {Path: "~someone/repo"},
				"repo":  {Path: "~/src/../repo//"},
			}
			info := h.newDaemon(h.cfg).GetConfig()
			assert.Equal(t, tc.home, info.HomeDir)
			require.Len(t, info.Projects, 3)
			assert.Equal(t, "~", info.Projects[0].ResolvedPath)
			assert.Equal(t, "~someone/repo", info.Projects[1].ResolvedPath)
			assert.Equal(t, "~/src/../repo//", info.Projects[2].Path)

			data, err := json.Marshal(info)
			require.NoError(t, err)
			var payload map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(data, &payload))
			if tc.home == "" {
				assert.NotContains(t, payload, "home_dir")
				assert.Equal(t, "~/repo", info.Projects[2].ResolvedPath)
			} else {
				var homeDir string
				require.NoError(t, json.Unmarshal(payload["home_dir"], &homeDir))
				assert.Equal(t, tc.home, homeDir)
				assert.Equal(t, filepath.Join(homeDir, "repo"), info.Projects[2].ResolvedPath)
			}
		})
	}
}

func TestDaemon_CreateTicket_ProjectDefaults(t *testing.T) {
	cases := []struct {
		name         string
		req          web.CreateTicketRequest
		wantPipeline string
		wantAgent    string
	}{
		{
			name:         "blank fields take project defaults",
			req:          web.CreateTicketRequest{Title: "Inherited"},
			wantPipeline: "two-stage",
			wantAgent:    "agent2",
		},
		{
			name:         "explicit values win",
			req:          web.CreateTicketRequest{Title: "Explicit", Pipeline: "one-stage", Agent: "agent1"},
			wantPipeline: "one-stage",
			wantAgent:    "agent1",
		},
		{
			name:      "none opts the pipeline out",
			req:       web.CreateTicketRequest{Title: "Standalone", Pipeline: "none"},
			wantAgent: "agent2",
		},
		{
			name:         "none opts the agent out",
			req:          web.CreateTicketRequest{Title: "No agent", Agent: "none"},
			wantPipeline: "two-stage",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Projects = map[string]config.Project{
				"repo": {Path: h.repoDir, Pipeline: "two-stage", Agent: "agent2"},
			}
			d := h.newDaemon(h.cfg)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			errCh := runDaemonReady(ctx, t, d)

			req := tc.req
			req.Path = h.repoDir
			req.Status = "open"
			info, err := d.CreateTicket(req)
			require.NoError(t, err)

			created := h.readTask(info.ID + ".md")
			assert.Equal(t, tc.wantPipeline, created.Pipeline)
			assert.Equal(t, tc.wantAgent, created.Agent)

			cancel()
			require.NoError(t, <-errCh)
		})
	}
}

func TestDaemon_GetConfig_ExposesStageMetadata(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	infos := map[string]web.PipelineInfo{}
	for _, p := range d.GetConfig().PipelineInfos {
		infos[p.Name] = p
	}
	assert.Equal(t, []string{"step1"}, infos["retry-stage"].Stages)
	assert.Equal(t, []int{1}, infos["retry-stage"].MaxRetries)
	assert.Equal(t, []string{"step1", "step2"}, infos["two-stage"].Stages)
	assert.Equal(t, []string{"agent1", "agent2"}, infos["two-stage"].StageAgents)
}

// newPiActivityPoller exposes the same tape and cursor fields for a live ticket
// run and an idle Assistant thread backed by a Pi session.
func newPiActivityPoller(t *testing.T, kind string) (*Daemon, string, func(int, string) (web.ActivityInfo, error)) {
	t.Helper()
	h := newHarness(t)
	d := h.newDaemon(h.assistantConfig("pi"))
	if kind == "assistant" {
		thread, err := d.CreateAssistantThread(web.CreateAssistantThreadRequest{})
		require.NoError(t, err)
		dir, err := d.assistantThreadStore(d.config(), thread.ID).PiSessionDir(thread.ID)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		return d, filepath.Join(dir, "s.jsonl"), func(after int, etag string) (web.ActivityInfo, error) {
			info, err := d.AssistantActivity(web.AssistantActivityQuery{ID: thread.ID, After: after, IfNoneMatch: etag})
			return web.ActivityInfo{Tape: info.Tape, Offset: info.Offset, ETag: info.ETag, NotModified: info.NotModified}, err
		}
	}
	const id, stage = "tst-poll", "step1"
	dir := t.TempDir()
	path := h.writeTicket(id+".md", h.taskMD(id, "in_progress", "one-stage"))
	tk, err := ticket.ParseFile(path)
	require.NoError(t, err)
	d.installTicketLocked(id, newTicketState(tk, path))
	d.setLiveRun(id, liveRun{stage: stage, params: RunnerParams{SessionDir: dir}})
	return d, filepath.Join(dir, "s.jsonl"), func(after int, etag string) (web.ActivityInfo, error) {
		return d.GetActivity(web.ActivityQuery{ID: id, Stage: stage, After: after, IfNoneMatch: etag})
	}
}

func TestDaemon_ActivityConcurrentAppend(t *testing.T) {
	for _, kind := range []string{"ticket", "assistant"} {
		t.Run(kind, func(t *testing.T) {
			d, path, read := newPiActivityPoller(t, kind)
			require.NoError(t, os.WriteFile(path, []byte(piSessionJSONL), 0o644))
			appendText := func(text string) {
				f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
				require.NoError(t, err)
				_, err = fmt.Fprintf(f, "{\"type\":\"message\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":%q}]}}\n", text)
				require.NoError(t, err)
				require.NoError(t, f.Close())
			}
			first, err := read(0, "")
			require.NoError(t, err)
			require.NotNil(t, first.Tape)
			require.NotEmpty(t, first.ETag)
			held := slices.Clone(first.Tape.Events)
			original := len(held)
			etag := first.ETag
			appendText("before parsing")
			calls := 0
			d.transcripts.parse = func(r io.Reader, pi bool) (logfmt.Tape, error) {
				calls++
				tape, err := parseTranscript(r, pi)
				appendText(fmt.Sprintf("during parse %d", calls))
				return tape, err
			}
			for i := range 3 {
				got, err := read(len(held), etag)
				require.NoError(t, err)
				require.False(t, got.NotModified)
				require.NotNil(t, got.Tape)
				require.Empty(t, got.ETag)
				held = append(held[:got.Offset], got.Tape.Events...)
				require.Len(t, held, original+i+1, "overlapping writes must not erase displayed history")
				assert.Len(t, d.transcripts.entries, 1, "only the initial stable version may be cached")
				etag = got.ETag
			}
			assert.Equal(t, 3, calls)
			d.transcripts.parse = nil
			got, err := read(len(held), etag)
			require.NoError(t, err)
			require.NotNil(t, got.Tape)
			assert.False(t, got.NotModified)
			assert.NotEmpty(t, got.ETag)
			held = append(held[:got.Offset], got.Tape.Events...)
			assert.Len(t, held, original+4)
			unchanged, err := read(len(held), got.ETag)
			require.NoError(t, err)
			assert.True(t, unchanged.NotModified)
		})
	}
}

func TestDaemon_ActivityLateToolResultAndRevision(t *testing.T) {
	for _, kind := range []string{"ticket", "assistant"} {
		t.Run(kind, func(t *testing.T) {
			_, path, read := newPiActivityPoller(t, kind)
			require.NoError(t, os.WriteFile(path, []byte(piPendingTool), 0o644))
			first, err := read(0, "")
			require.NoError(t, err)
			require.NotEmpty(t, first.ETag)
			require.NotNil(t, first.Tape)
			require.Len(t, first.Tape.Events, 2)
			after := first.Tape.StableCount()
			require.Equal(t, 1, after)

			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			require.NoError(t, err)
			_, err = f.WriteString(piTextlessResult)
			require.NoError(t, err)
			require.NoError(t, f.Close())
			delta, err := read(after, first.ETag)
			require.NoError(t, err)
			require.False(t, delta.NotModified)
			require.NotEmpty(t, delta.ETag)
			assert.NotEqual(t, first.ETag, delta.ETag)
			assert.Equal(t, 1, delta.Offset)
			require.NotNil(t, delta.Tape)
			require.Len(t, delta.Tape.Events, 1)
			assert.Equal(t, "ok", delta.Tape.Events[0].ResultState)
			assert.Empty(t, delta.Tape.Events[0].Result)

			withoutValidator, err := read(after, "")
			require.NoError(t, err)
			assert.Equal(t, delta, withoutValidator, "older clients still get the suffix")
			after = delta.Offset + delta.Tape.StableCount()
			require.Equal(t, 2, after)
			unchanged, err := read(after, delta.ETag)
			require.NoError(t, err)
			assert.True(t, unchanged.NotModified)

			for _, tc := range []struct{ name, etag string }{
				{"unversioned validator", web.ContentETag([]byte("old tape"), "")},
				{"different parser revision", web.ContentETag([]byte("old tape"), "-tape-v1-r1")},
			} {
				t.Run(tc.name, func(t *testing.T) {
					// The file has not changed. This cursor skips all current events
					// unless the server notices it came from a different parser.
					refreshed, err := read(after, tc.etag)
					require.NoError(t, err)
					assert.False(t, refreshed.NotModified)
					assert.Zero(t, refreshed.Offset)
					assert.Equal(t, delta.ETag, refreshed.ETag)
					require.NotNil(t, refreshed.Tape)
					assert.Equal(t, []logfmt.Event{first.Tape.Events[0], delta.Tape.Events[0]}, refreshed.Tape.Events)

					unchanged, err := read(refreshed.Tape.StableCount(), refreshed.ETag)
					require.NoError(t, err)
					assert.True(t, unchanged.NotModified)
				})
			}
		})
	}
}

func TestDaemon_LiveActivityOversizedConditional(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	cc := t.TempDir()
	dir := filepath.Join(cc, "projects", "p")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, "s.jsonl")
	content := strings.Repeat(claudeTextJSONL(strings.Repeat("x", 17<<10)), 2000)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	lr := liveRun{stage: "step1", params: RunnerParams{SessionID: "s", Env: map[string]string{"CLAUDE_CONFIG_DIR": cc}}}
	calls := 0
	d.transcripts.parse = func(r io.Reader, pi bool) (logfmt.Tape, error) {
		calls++
		return parseTranscript(r, pi)
	}
	q := web.ActivityQuery{ID: "known", Stage: lr.stage}
	first, ok := d.liveActivity(q, lr)
	require.True(t, ok)
	require.NotNil(t, first.Tape)
	require.Len(t, first.Tape.Events, 2001)
	require.False(t, first.Tape.Truncated)
	require.NotEmpty(t, first.ETag)
	require.Empty(t, d.transcripts.entries)
	q.IfNoneMatch = first.ETag
	for _, after := range []int{0, 2001, 9999} {
		q.After = after
		got, ok := d.liveActivity(q, lr)
		require.True(t, ok)
		require.True(t, got.NotModified)
		assert.Equal(t, first.ETag, got.ETag)
		assert.Nil(t, got.Tape)
	}
	assert.Equal(t, 1, calls, "unchanged oversized sessions must validate before parsing or cloning")
	if os.Geteuid() != 0 {
		require.NoError(t, os.Chmod(path, 0))
		_, ok := d.liveActivity(q, lr)
		assert.False(t, ok, "an unreadable file must not validate")
		require.NoError(t, os.Chmod(path, 0o644))
		recovered, ok := d.liveActivity(q, lr)
		require.True(t, ok)
		assert.True(t, recovered.NotModified)
		assert.Equal(t, 1, calls)
	}
	q.Run++
	q.After = 0
	changed, ok := d.liveActivity(q, lr)
	require.True(t, ok)
	assert.False(t, changed.NotModified)
	assert.NotEqual(t, first.ETag, changed.ETag)
	require.NotNil(t, changed.Tape)
	assert.Equal(t, 2, calls)
	require.NoError(t, os.WriteFile(path, []byte(claudeTextJSONL("replacement")), 0o644))
	changed, ok = d.liveActivity(q, lr)
	require.True(t, ok)
	assert.False(t, changed.NotModified)
	require.NotNil(t, changed.Tape)
	require.NotEmpty(t, changed.Tape.Events)
	assert.Equal(t, "replacement", changed.Tape.Events[len(changed.Tape.Events)-1].Text)
	assert.Equal(t, 3, calls)
}

func BenchmarkLiveActivityOversizedConditional(b *testing.B) {
	cc := b.TempDir()
	dir := filepath.Join(cc, "projects", "p")
	require.NoError(b, os.MkdirAll(dir, 0o755))
	content := strings.Repeat(claudeTextJSONL(strings.Repeat("x", 17<<10)), 2000)
	require.NoError(b, os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte(content), 0o644))
	lr := liveRun{stage: "step1", params: RunnerParams{SessionID: "s", Env: map[string]string{"CLAUDE_CONFIG_DIR": cc}}}
	d := &Daemon{}
	q := web.ActivityQuery{ID: "known", Stage: lr.stage}
	first, ok := d.liveActivity(q, lr)
	require.True(b, ok)
	require.NotEmpty(b, first.ETag)
	q.IfNoneMatch = first.ETag
	b.ReportAllocs()
	for b.Loop() {
		got, ok := d.liveActivity(q, lr)
		require.True(b, ok)
		require.True(b, got.NotModified)
	}
}

func TestDaemon_LiveActivityCacheDetached(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(piSessionJSONL), 0o644))
	lr := liveRun{stage: "step1", params: RunnerParams{SessionDir: dir}}
	calls := 0
	d.transcripts.parse = func(r io.Reader, pi bool) (logfmt.Tape, error) { calls++; return parseTranscript(r, pi) }
	q := web.ActivityQuery{ID: "known", Stage: "step1"}
	first, ok := d.liveActivity(q, lr)
	require.True(t, ok)
	require.NotEmpty(t, first.ETag)
	expected := cloneTape(*first.Tape, true)
	first.Tape.Events[0].Model = "mutated"
	for _, after := range []int{0, 1, 999, 0} {
		q.After = after
		got, ok := d.liveActivity(q, lr)
		require.True(t, ok)
		want := cloneTape(expected, true)
		offset := want.SliceAt(after)
		assert.Equal(t, offset, got.Offset)
		assert.Equal(t, want, *got.Tape)
	}
	q.IfNoneMatch = first.ETag
	unchanged, ok := d.liveActivity(q, lr)
	require.True(t, ok)
	assert.True(t, unchanged.NotModified)
	assert.Equal(t, 1, calls)
	require.NoError(t, os.WriteFile(path, []byte(piSessionJSONL+"{}\n"), 0o644))
	got, ok := d.liveActivity(q, lr)
	require.True(t, ok)
	assert.False(t, got.NotModified)
	assert.Equal(t, 2, calls)
}

func TestDaemon_ActivityImportedRuns(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	path := h.writeTicket("tst-import.md", `---
id: tst-import
status: done
imported_history_count: 2
history:
 - {stage: review}
 - {stage: plan}
 - {stage: review, run: 1}
---
# Imported
`)
	tk, err := ticket.ParseFile(path)
	require.NoError(t, err)
	d.installTicketLocked(tk.ID, newTicketState(tk, path))
	dir := filepath.Join(h.logsDir, tk.ID)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "review.log"), []byte("local"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "review.0.events.json"), []byte(`{"version":1,"events":[]}`), 0o644))
	for _, stage := range []string{"review", "plan"} {
		_, err := d.GetActivity(web.ActivityQuery{ID: tk.ID, Stage: stage})
		assert.ErrorIs(t, err, web.ErrLogNotFound)
	}
	got, err := d.GetActivity(web.ActivityQuery{ID: tk.ID, Stage: "review", Run: 1})
	require.NoError(t, err)
	assert.Equal(t, "local", got.Content)
}

func TestDaemon_GetLogsExact(t *testing.T) {
	for _, tc := range []struct {
		name, stage, want string
		run               int
		registered        *liveRun
		running           bool
	}{
		{name: "unproven latest legacy log", stage: "step1", run: 2},
		{name: "unproven older legacy log", stage: "step1", run: 1},
		{name: "imported", stage: "step1"},
		{name: "no matching occurrence", stage: "step1", run: 10},
		{name: "missing file", stage: "plan"},
		{name: "registration pending", stage: "step1", run: 3, running: true},
		{name: "legacy while rerunning", stage: "step1", run: 2, running: true},
		{name: "registered rework despite ticket stage", stage: "rework", want: "registered capture", running: true,
			registered: &liveRun{stage: "rework", rawPath: "selected.log"}},
		{name: "rework cannot answer for interrupted stage", stage: "step1", run: 3, running: true,
			registered: &liveRun{stage: "rework", params: RunnerParams{LogFile: "selected.log"}}},
		{name: "missing live capture does not fall back", stage: "rework", running: true,
			registered: &liveRun{stage: "rework", rawPath: "missing.log"}},
		{name: "matching live occurrence", stage: "step1", run: 3, want: "registered capture", running: true,
			registered: &liveRun{stage: "step1", run: 3, rawPath: "selected.log"}},
		{name: "live occurrence with only a shared capture", stage: "rework", running: true,
			registered: &liveRun{stage: "rework", params: RunnerParams{LogFile: "rework.log"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			path := h.writeTicket("tst-raw.md", `---
id: tst-raw
status: paused
stage: step1
imported_history_count: 1
history:
  - {stage: step1}
  - {stage: plan}
  - {stage: step1}
  - {stage: step1}
---
# Raw logs
`)
			tk, err := ticket.ParseFile(path)
			require.NoError(t, err)
			if tc.running {
				require.NoError(t, tk.SetField("status", ticket.StatusInProgress))
			}
			d.installTicketLocked(tk.ID, newTicketState(tk, path))
			// Exact export works from the daemon's tracked ticket, not disk state.
			require.NoError(t, os.Remove(path))
			dir := session.TicketDir(h.logsDir, tk.ID)
			require.NoError(t, os.MkdirAll(dir, 0o755))
			for name, content := range map[string]string{
				"step1.log": "shared legacy", "rework.log": "unrelated rework", "selected.log": "registered capture",
				"plan.0.events.json": `{"version":1,"events":[{"kind":"text","text":"not raw output"}]}`,
			} {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
			}
			if tc.registered != nil {
				lr := *tc.registered
				if lr.rawPath != "" {
					lr.rawPath = filepath.Join(dir, lr.rawPath)
				}
				d.setLiveRun(tk.ID, lr)
			}
			got, err := d.GetLogs(web.LogQuery{ID: tk.ID, Stage: tc.stage, Run: &tc.run})
			if tc.want == "" {
				require.ErrorIs(t, err, web.ErrLogNotFound)
				assert.Empty(t, got)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			}
		})
	}
}

func TestDaemon_GetLatestConditionLog(t *testing.T) {
	h := newHarness(t)
	h.cfg.Pipelines["workflow"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
		Nodes: []config.WorkflowNode{{ID: "choose", Type: "condition", Command: "test -f ready"}},
	}}
	d := h.newDaemon(h.cfg)
	path := h.writeTicket("tst-condition.md", "---\nid: tst-condition\npipeline: workflow\nstatus: paused\nstage: choose\n---\n# Condition logs\n")
	tk, err := ticket.ParseFile(path)
	require.NoError(t, err)
	d.installTicketLocked(tk.ID, newTicketState(tk, path))
	dir := filepath.Join(h.logsDir, tk.ID, "conditions")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	// Exact named logs use the daemon's tracked ticket and never fall back.
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "..", "unrelated.log"), []byte("unrelated output"), 0o600))
	for _, stageOnly := range []bool{false, true} {
		q := web.LogQuery{ID: tk.ID, Stage: "choose", StageOnly: stageOnly}
		_, err := d.GetLogs(q)
		require.ErrorIs(t, err, web.ErrLogNotFound)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "choose.00000000000000000001-a.log"), []byte("condition output"), 0o600))
	for _, stageOnly := range []bool{false, true} {
		got, err := d.GetLogs(web.LogQuery{ID: tk.ID, Stage: "choose", StageOnly: stageOnly})
		require.NoError(t, err)
		assert.Equal(t, "condition output", got)
	}
}

func TestDaemon_ActivityPreviewAndExactIdentity(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	path := h.writeTicket("tst-preview.md", h.taskMD("tst-preview", "paused", "one-stage"))
	tk, err := ticket.ParseFile(path)
	require.NoError(t, err)
	require.NoError(t, tk.SetField("history", []ticket.HistoryEntry{{Stage: "step1"}}))
	d.installTicketLocked(tk.ID, newTicketState(tk, path))
	// Neither endpoint needs the ticket file or a store-wide prefix resolver.
	require.NoError(t, os.Remove(path))
	dir := filepath.Join(h.logsDir, tk.ID)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	logPath := filepath.Join(dir, "step1.log")
	full := "prefix€xyz"
	require.NoError(t, os.WriteFile(logPath, []byte(full), 0o644))
	for _, tc := range []struct {
		name    string
		tail    int
		content string
		start   int64
		unnamed bool
	}{
		{name: "full", content: full},
		{name: "preview", tail: 5, content: "xyz", start: 9},
		{name: "large window", tail: 100, content: full},
		{name: "unnamed preview", tail: 5, content: "xyz", start: 9, unnamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := web.ActivityQuery{ID: tk.ID, Stage: "step1", LogTailBytes: tc.tail}
			if tc.unnamed {
				q.Stage = ""
			}
			got, err := d.GetActivity(q)
			require.NoError(t, err)
			assert.Equal(t, tc.content, got.Content)
			assert.Equal(t, tc.start, got.ContentStart)
			assert.EqualValues(t, len(full), got.ContentSize)
			assert.Equal(t, tc.start > 0, got.ContentTruncated)
			require.NotEmpty(t, got.ETag)
			q.IfNoneMatch = got.ETag
			again, err := d.GetActivity(q)
			require.NoError(t, err)
			assert.True(t, again.NotModified)
			assert.Empty(t, again.Content)
			for _, stageOnly := range []bool{false, true} {
				exported, err := d.GetLogs(web.LogQuery{ID: tk.ID, Stage: "step1", StageOnly: stageOnly})
				require.NoError(t, err)
				assert.Equal(t, full, exported)
			}
			_, err = d.GetLogs(web.LogQuery{ID: tk.ID, Stage: "step1", Run: new(0)})
			assert.ErrorIs(t, err, web.ErrLogNotFound)
		})
	}
}

func TestDaemon_ActivityGraphVisitPreviews(t *testing.T) {
	for _, tc := range []struct {
		name, visit, invocation string
		run                     int
		stale                   bool
	}{
		{name: "earlier visit", visit: "execution.1"},
		{name: "retried visit", visit: "execution.2", run: 1, stale: true},
		{name: "retained invocation on retried visit", visit: "execution.2", invocation: "inv-1", run: 1},
		{name: "latest retry with no invocation log", visit: "execution.2", run: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			path := h.writeTicket("tst-graph-preview.md", h.taskMD("tst-graph-preview", "paused", "one-stage"))
			tk, err := ticket.ParseFile(path)
			require.NoError(t, err)
			require.NoError(t, tk.SetField("history", []ticket.HistoryEntry{
				{Stage: "check", NodeVisitID: "execution.1"},
				{Stage: "check", Run: 1, NodeVisitID: "execution.2", InvocationID: "inv-1"},
				{Stage: "check", Run: 2, NodeVisitID: "execution.2", InvocationID: "inv-2"},
			}))
			d.installTicketLocked(tk.ID, newTicketState(tk, path))
			log := session.GraphLogPath(h.logsDir, tk.ID, "check", tc.visit)
			require.NoError(t, os.MkdirAll(filepath.Dir(log), 0o755))
			require.NoError(t, os.WriteFile(log, []byte("prefix "+tc.visit), 0o600))
			full := "prefix " + tc.visit
			if tc.invocation != "" {
				full = "invocation " + tc.visit
				log = session.GraphLogPath(h.logsDir, tk.ID, "check", tc.visit, tc.invocation)
				require.NoError(t, os.WriteFile(log, []byte(full), 0o600))
			}
			require.NoError(t, os.WriteFile(session.LogPath(h.logsDir, tk.ID, "check"), []byte("wrong legacy log"), 0o600))
			q := web.ActivityQuery{ID: tk.ID, Stage: "check", Run: tc.run, LogTailBytes: len(tc.visit)}
			got, err := d.GetActivity(q)
			require.NoError(t, err)
			assert.Equal(t, tc.visit, got.Content)
			assert.Equal(t, tc.stale, got.Stale)
			assert.True(t, got.ContentTruncated)
			q.IfNoneMatch = got.ETag
			again, err := d.GetActivity(q)
			require.NoError(t, err)
			assert.True(t, again.NotModified)

			export := web.LogQuery{ID: tk.ID, Stage: "check", Run: &tc.run}
			raw, err := d.GetLogs(export)
			if tc.invocation == "" {
				require.ErrorIs(t, err, web.ErrLogNotFound)
				assert.Empty(t, raw)
			} else {
				require.NoError(t, err)
				assert.Equal(t, full, raw)
				require.NoError(t, os.Remove(log))
				_, err = d.GetLogs(export)
				assert.ErrorIs(t, err, web.ErrLogNotFound, "the visit log still exists")
			}
		})
	}
}

func TestDaemon_ActivityValidatorTransitions(t *testing.T) {
	for _, change := range []string{"window", "run", "stale", "live", "sidecar", "session", "replacement", "truncation", "missing", "malformed sidecar"} {
		t.Run(change, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			path := h.writeTicket("tst-v.md", h.taskMD("tst-v", "paused", "one-stage"))
			tk, err := ticket.ParseFile(path)
			require.NoError(t, err)
			d.installTicketLocked(tk.ID, newTicketState(tk, path))
			dir := filepath.Join(h.logsDir, tk.ID)
			require.NoError(t, os.MkdirAll(dir, 0o755))
			logPath := filepath.Join(dir, "step1.log")
			require.NoError(t, os.WriteFile(logPath, []byte("original"), 0o644))
			q := web.ActivityQuery{ID: tk.ID, Stage: "step1", LogTailBytes: 4}
			first, err := d.GetActivity(q)
			require.NoError(t, err)
			require.NotEmpty(t, first.ETag)
			q.IfNoneMatch = first.ETag
			switch change {
			case "window":
				q.LogTailBytes = 0
			case "run":
				q.Run = 1
			case "stale":
				tk.History = append(tk.History, ticket.HistoryEntry{Stage: "step1"}, ticket.HistoryEntry{Stage: "step1", Run: 1})
			case "live":
				tk.Status = ticket.StatusInProgress
				tk.Stage = "step1"
			case "sidecar", "malformed sidecar":
				content := `{"version":1,"events":[]}`
				if change == "malformed sidecar" {
					content = "{bad"
				}
				require.NoError(t, os.WriteFile(filepath.Join(dir, "step1.0.events.json"), []byte(content), 0o644))
			case "session":
				sessionDir := filepath.Join(dir, "session")
				require.NoError(t, os.Mkdir(sessionDir, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(sessionDir, "s.jsonl"), []byte(piSessionJSONL), 0o644))
				d.liveRuns[tk.ID] = liveRun{stage: "step1", params: RunnerParams{SessionDir: sessionDir}}
			case "replacement":
				st, err := os.Stat(logPath)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(logPath+".new", []byte("replaced"), 0o644))
				require.NoError(t, os.Chtimes(logPath+".new", st.ModTime(), st.ModTime()))
				require.NoError(t, os.Rename(logPath+".new", logPath))
			case "truncation":
				require.NoError(t, os.Truncate(logPath, 2))
			case "missing":
				require.NoError(t, os.Remove(logPath))
			}
			got, err := d.GetActivity(q)
			if change == "missing" {
				require.ErrorIs(t, err, web.ErrLogNotFound)
				return
			}
			if change == "malformed sidecar" {
				require.ErrorContains(t, err, "parsing activity sidecar")
				return
			}
			require.NoError(t, err)
			assert.False(t, got.NotModified)
			assert.NotEqual(t, first.ETag, got.ETag)
			if change == "sidecar" || change == "session" {
				assert.Equal(t, "events", got.Source)
				require.NotNil(t, got.Tape)
			}
		})
	}
}

func TestDaemon_GetActivity(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	path := h.writeTicket("tst-act.md", `---
id: tst-act
kontora: true
status: paused
pipeline: retry-stage
stage: step1
history:
  - stage: step1
    agent: agent1
    exit_code: 1
    run: 0
  - stage: step1
    agent: agent1
    exit_code: 1
    run: 1
---
# Activity ticket
`)
	tk, err := ticket.ParseFile(path)
	require.NoError(t, err)
	d.installTicketLocked("tst-act", newTicketState(tk, path))

	logDir := filepath.Join(h.logsDir, "tst-act")
	require.NoError(t, os.MkdirAll(logDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(logDir, "step1.log"), []byte("newest run output"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(logDir, "step1.1.events.json"),
		[]byte(`{"version":1,"agent":"claude","events":[]}`), 0o644))

	t.Run("a run with a sidecar reports source events", func(t *testing.T) {
		got, err := d.GetActivity(web.ActivityQuery{ID: "tst-act", Stage: "step1", Run: 1})
		require.NoError(t, err)
		assert.Equal(t, "events", got.Source)
		assert.Equal(t, 1, got.Run)
		assert.False(t, got.Stale)
		assert.False(t, got.Live)
		require.NotNil(t, got.Tape)
	})

	t.Run("a finished run answers 304 for its own validator", func(t *testing.T) {
		first, err := d.GetActivity(web.ActivityQuery{ID: "tst-act", Stage: "step1", Run: 1})
		require.NoError(t, err)
		require.NotEmpty(t, first.ETag)

		again, err := d.GetActivity(web.ActivityQuery{ID: "tst-act", Stage: "step1", Run: 1, IfNoneMatch: first.ETag})
		require.NoError(t, err)
		assert.True(t, again.NotModified)
		assert.Nil(t, again.Tape, "a 304 must not parse the transcript")
		assert.Equal(t, first.ETag, again.ETag)
	})

	modernHistory := []ticket.HistoryEntry{{Stage: "step1"}, {Stage: "step1", Run: 1}}
	legacyHistory := []ticket.HistoryEntry{
		{Stage: "step1"}, {Stage: "step2"}, {Stage: "step1"}, {Stage: "step1"},
	}
	graphHistory := []ticket.HistoryEntry{
		{Stage: "step1", NodeVisitID: "first"},
		{Stage: "step1", NodeVisitID: "second", Run: 1},
		{Stage: "step1", NodeVisitID: "second", Run: 2},
	}
	for _, tc := range []struct {
		name       string
		history    []ticket.HistoryEntry
		run        int
		running    bool
		graphVisit string
		logFile    string
		stale      bool
		live       bool
	}{
		{name: "an older run without a sidecar is stale plaintext", history: modernHistory, stale: true},
		{name: "the newest run without a sidecar is not stale", history: modernHistory, run: 1},
		{name: "legacy first occurrence is stale", history: legacyHistory, stale: true},
		{name: "legacy middle occurrence is stale", history: legacyHistory, run: 1, stale: true},
		{name: "legacy newest occurrence is not stale", history: legacyHistory, run: 2},
		{name: "another stage does not make the latest occurrence stale", history: legacyHistory[:2]},
		{name: "stored run values do not define artifact indexes", run: 1,
			history: []ticket.HistoryEntry{{Stage: "step1", Run: 3}, {Stage: "step1", Run: 7}}},
		{name: "a fallback taken while the stage runs again is stale", history: modernHistory[:1], running: true, stale: true},
		{name: "legacy latest finished occurrence is stale while running", history: legacyHistory, run: 2, running: true, stale: true},
		{name: "legacy live occurrence uses the next index", history: legacyHistory, run: 3, running: true, stale: true, live: true},
		{name: "a fallback without history is not stale"},
		{name: "an earlier graph visit is not stale", history: graphHistory, logFile: "step1.first.log"},
		{name: "a retried graph visit shares stale output", history: graphHistory, run: 1, logFile: "step1.second.log", stale: true},
		{name: "the latest graph retry is not stale", history: graphHistory, run: 2, logFile: "step1.second.log"},
		{name: "a graph visit running again is stale", history: graphHistory, run: 2, running: true,
			graphVisit: "second", logFile: "step1.second.log", stale: true},
		{name: "another running graph visit does not make an earlier visit stale", history: graphHistory, running: true,
			graphVisit: "second", logFile: "step1.first.log"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			status := "paused"
			if tc.running {
				status = "in_progress"
			}
			tk, err := ticket.ParseBytes([]byte(h.taskMD("tst-fallback", status, "retry-stage")))
			require.NoError(t, err)
			require.NoError(t, tk.SetField("stage", "step1"))
			require.NoError(t, tk.SetField("history", tc.history))
			if tc.graphVisit != "" {
				require.NoError(t, tk.SetField("graph_state", &ticket.GraphState{VisitID: tc.graphVisit}))
			}
			data, err := tk.Marshal()
			require.NoError(t, err)
			path := h.writeTicket(tk.ID+".md", string(data))
			d.installTicketLocked(tk.ID, newTicketState(tk, path))

			logDir := filepath.Join(h.logsDir, tk.ID)
			require.NoError(t, os.MkdirAll(logDir, 0o755))
			logFile := tc.logFile
			if logFile == "" {
				logFile = "step1.log"
			}
			require.NoError(t, os.WriteFile(filepath.Join(logDir, logFile), []byte("newest run output"), 0o644))

			got, err := d.GetActivity(web.ActivityQuery{ID: tk.ID, Stage: "step1", Run: tc.run})
			require.NoError(t, err)
			assert.Equal(t, "log", got.Source)
			assert.Equal(t, "step1", got.Stage)
			assert.Equal(t, tc.run, got.Run)
			assert.Equal(t, tc.stale, got.Stale)
			assert.Equal(t, tc.live, got.Live)
			assert.Equal(t, "newest run output", got.Content)
			assert.Nil(t, got.Tape)
		})
	}

	t.Run("an unknown ticket is not found", func(t *testing.T) {
		_, err := d.GetActivity(web.ActivityQuery{ID: "nope", Stage: "step1", Run: 0})
		assert.ErrorIs(t, err, web.ErrTicketNotFound)
	})
}

// TestDaemon_GetActivity_Live covers reads of a run still in flight, which the
// daemon serves from the session JSONL the agent is appending to rather than
// from the sidecar written when the stage exits.
func TestDaemon_GetActivity_Live(t *testing.T) {
	// liveTicket registers a ticket running its first run of step1.
	liveTicket := func(t *testing.T, h *testHarness, id string) *Daemon {
		t.Helper()
		d := h.newDaemon(h.cfg)
		path := h.writeTicket(id+".md", "---\nid: "+id+`
kontora: true
status: in_progress
pipeline: retry-stage
stage: step1
---
# Live ticket
`)
		tk, err := ticket.ParseFile(path)
		require.NoError(t, err)
		d.installTicketLocked(id, newTicketState(tk, path))
		return d
	}

	claudeLines := []string{
		`{"type":"assistant","message":{"model":"m1","content":[{"type":"text","text":"planning"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./..."}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
	}

	// plantClaudeSession writes the session JSONL a Claude run appends to and
	// returns the config directory holding it alongside the file itself.
	plantClaudeSession := func(t *testing.T, id, sessionID string, lines []string) (claudeDir, file string) {
		t.Helper()
		claudeDir = t.TempDir()
		dir := filepath.Join(claudeDir, "projects", "-worktree-"+id)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		file = filepath.Join(dir, sessionID+".jsonl")
		require.NoError(t, os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o644))
		return claudeDir, file
	}

	// plantClaudeRun plants a session and registers it as the first run of step1.
	plantClaudeRun := func(t *testing.T, d *Daemon, id, sessionID string, lines []string) string {
		t.Helper()
		claudeDir, file := plantClaudeSession(t, id, sessionID, lines)
		d.setLiveRun(id, liveRun{
			stage: "step1",
			run:   0,
			params: RunnerParams{
				SessionID: sessionID,
				Env:       map[string]string{"CLAUDE_CONFIG_DIR": claudeDir},
			},
			startedAt: time.Now(),
		})
		return file
	}

	t.Run("a truncated trailing line yields the complete events only", func(t *testing.T) {
		h := newHarness(t)
		d := liveTicket(t, h, "tst-lv1")
		plantClaudeRun(t, d, "tst-lv1", "sess-1",
			append(slices.Clone(claudeLines), `{"type":"assistant","message":{"content":[{"type":"te`))

		got, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv1", Stage: "step1", Run: 0})
		require.NoError(t, err)
		assert.Equal(t, "events", got.Source)
		assert.True(t, got.Live)
		require.NotNil(t, got.Tape)
		assert.Equal(t, []string{"model", "text", "tool"}, eventKinds(got.Tape))
		assert.Equal(t, "ok", got.Tape.Events[2].Result)
	})

	t.Run("a pi retry reads its own attempt, not the previous one", func(t *testing.T) {
		h := newHarness(t)
		d := liveTicket(t, h, "tst-lv2")

		dir := piSessionDir(h.cfg, "tst-lv2", "step1")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		previous := filepath.Join(dir, "attempt-1.jsonl")
		require.NoError(t, os.WriteFile(previous,
			[]byte(`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"first attempt"}]}}`+"\n"), 0o644))
		hourAgo := time.Now().Add(-time.Hour)
		require.NoError(t, os.Chtimes(previous, hourAgo, hourAgo))

		d.setLiveRun("tst-lv2", liveRun{
			stage:     "step1",
			run:       0,
			params:    RunnerParams{SessionDir: dir},
			startedAt: time.Now(),
		})

		// Until pi creates this attempt's file the newest one in the shared
		// directory belongs to the previous attempt and must not be served.
		got, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv2", Stage: "step1", Run: 0})
		require.NoError(t, err)
		assert.Equal(t, "events", got.Source)
		assert.True(t, got.Live)
		require.NotNil(t, got.Tape)
		assert.Equal(t, "pi", got.Tape.Agent)
		assert.Empty(t, got.Tape.Events)

		require.NoError(t, os.WriteFile(filepath.Join(dir, "attempt-2.jsonl"),
			[]byte(`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"second attempt"}]}}`+"\n"), 0o644))

		got, err = d.GetActivity(web.ActivityQuery{ID: "tst-lv2", Stage: "step1", Run: 0})
		require.NoError(t, err)
		require.NotNil(t, got.Tape)
		require.Len(t, got.Tape.Events, 1)
		assert.Equal(t, "second attempt", got.Tape.Events[0].Text)
	})

	t.Run("a session directory outside the stage's is read from where the run got it", func(t *testing.T) {
		// An annotation run that opens a new pi session keeps it out of the stage's
		// directory, so the stage name does not name the directory to read.
		h := newHarness(t)
		d := liveTicket(t, h, "tst-lv5")

		dir := piSessionDir(h.cfg, "tst-lv5", "step1-annotation")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "annotation.jsonl"),
			[]byte(`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"rewriting the ticket"}]}}`+"\n"), 0o644))

		d.setLiveRun("tst-lv5", liveRun{
			stage:     "step1",
			run:       0,
			params:    RunnerParams{SessionDir: dir},
			startedAt: time.Now(),
		})

		got, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv5", Stage: "step1", Run: 0})
		require.NoError(t, err)
		require.NotNil(t, got.Tape)
		require.Len(t, got.Tape.Events, 1)
		assert.Equal(t, "rewriting the ticket", got.Tape.Events[0].Text)
	})

	t.Run("a run with no session file yet is an empty live tape", func(t *testing.T) {
		h := newHarness(t)
		d := liveTicket(t, h, "tst-lv3")
		d.setLiveRun("tst-lv3", liveRun{
			stage:     "step1",
			run:       0,
			params:    RunnerParams{SessionID: "sess-missing", Env: map[string]string{"CLAUDE_CONFIG_DIR": t.TempDir()}},
			startedAt: time.Now(),
		})

		got, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv3", Stage: "step1", Run: 0})
		require.NoError(t, err)
		assert.Equal(t, "events", got.Source)
		assert.True(t, got.Live)
		require.NotNil(t, got.Tape)
		assert.Equal(t, logfmt.TapeVersion, got.Tape.Version)
		assert.Equal(t, "claude", got.Tape.Agent)
		assert.Empty(t, got.Tape.Events)
	})

	t.Run("a run with no session at all serves the live plaintext log", func(t *testing.T) {
		h := newHarness(t)
		d := liveTicket(t, h, "tst-lv4")
		d.setLiveRun("tst-lv4", liveRun{stage: "step1", run: 0, startedAt: time.Now()})

		logDir := filepath.Join(h.logsDir, "tst-lv4")
		require.NoError(t, os.MkdirAll(logDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(logDir, "step1.log"), []byte("direct runner output"), 0o644))

		got, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv4", Stage: "step1", Run: 0})
		require.NoError(t, err)
		assert.Equal(t, "log", got.Source)
		assert.True(t, got.Live)
		assert.Equal(t, "direct runner output", got.Content)
	})

	t.Run("a run that has not registered yet is live and empty", func(t *testing.T) {
		h := newHarness(t)
		d := liveTicket(t, h, "tst-lv5")

		// Nothing registered and no log on disk: the seconds between the ticket
		// flipping to in_progress and the invocation starting.
		got, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv5", Stage: "step1", Run: 0})
		require.NoError(t, err)
		assert.Equal(t, "log", got.Source)
		assert.True(t, got.Live)
		assert.Empty(t, got.Content)
	})

	t.Run("a run older than the live one is not live", func(t *testing.T) {
		h := newHarness(t)
		d := liveTicket(t, h, "tst-lv6")
		plantClaudeRun(t, d, "tst-lv6", "sess-6", claudeLines)

		logDir := filepath.Join(h.logsDir, "tst-lv6")
		require.NoError(t, os.MkdirAll(logDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(logDir, "step1.log"), []byte("earlier attempt"), 0o644))

		got, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv6", Stage: "step1", Run: 1})
		require.NoError(t, err)
		assert.False(t, got.Live, "run 1 is not the run registered as live")
		assert.Equal(t, "log", got.Source)
		assert.True(t, got.Stale)
	})

	t.Run("a rework run does not answer for the stage it interrupts", func(t *testing.T) {
		h := newHarness(t)
		d := liveTicket(t, h, "tst-lv9")

		// Rework runs while the ticket's stage field still names the pipeline
		// stage it interrupted, so a client polling that stage must not be given
		// the rework transcript under its name.
		claudeDir, _ := plantClaudeSession(t, "tst-lv9", "sess-9", claudeLines)
		d.setLiveRun("tst-lv9", liveRun{
			stage: config.ReworkStageName,
			run:   0,
			params: RunnerParams{
				SessionID: "sess-9",
				Env:       map[string]string{"CLAUDE_CONFIG_DIR": claudeDir},
			},
			startedAt: time.Now(),
		})

		logDir := filepath.Join(h.logsDir, "tst-lv9")
		require.NoError(t, os.MkdirAll(logDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(logDir, "step1.log"), []byte("step1 output"), 0o644))

		got, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv9", Stage: "step1", Run: 0})
		require.NoError(t, err)
		assert.False(t, got.Live, "the run in flight is rework, not step1")
		assert.Equal(t, "log", got.Source)
		assert.Equal(t, "step1 output", got.Content)
		assert.True(t, got.Stale)

		// Asked for by name, the rework run reads live like any other.
		got, err = d.GetActivity(web.ActivityQuery{ID: "tst-lv9", Stage: config.ReworkStageName, Run: 0})
		require.NoError(t, err)
		assert.True(t, got.Live)
		require.NotNil(t, got.Tape)
		assert.Equal(t, []string{"model", "text", "tool"}, eventKinds(got.Tape))
	})

	t.Run("the cursor clamps to the stable prefix and reports its offset", func(t *testing.T) {
		h := newHarness(t)
		d := liveTicket(t, h, "tst-lv7")
		plantClaudeRun(t, d, "tst-lv7", "sess-7", append(slices.Clone(claudeLines),
			`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"/x.go"}}]}}`))

		// The tape is model, text, answered tool, pending tool. Everything from
		// the pending tool on may still be rewritten, so a cursor past it is
		// pulled back.
		got, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv7", Stage: "step1", Run: 0, After: 99})
		require.NoError(t, err)
		assert.Equal(t, 3, got.Offset)
		require.NotNil(t, got.Tape)
		require.Len(t, got.Tape.Events, 1)
		assert.Equal(t, "Read", got.Tape.Events[0].Tool)

		got, err = d.GetActivity(web.ActivityQuery{ID: "tst-lv7", Stage: "step1", Run: 0, After: 1})
		require.NoError(t, err)
		assert.Equal(t, 1, got.Offset)
		assert.Len(t, got.Tape.Events, 3)
	})

	t.Run("the cursor replaces revised usage and a shifted subagent section", func(t *testing.T) {
		h := newHarness(t)
		const id = "tst-lv-usage"
		d := liveTicket(t, h, id)
		path := plantClaudeRun(t, d, id, "sess-usage", []string{
			`{"type":"assistant","message":{"model":"claude-opus-4-6","usage":{"output_tokens":2},"content":[{"type":"text","text":"parent"}]}}`,
		})
		child := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents", "agent-01.jsonl")
		appendFile(t, child, `{"type":"assistant","message":{"id":"b","model":"claude-haiku-4-5","usage":{"output_tokens":3},"content":[{"type":"text","text":"delegated"}]}}`+"\n")

		q := web.ActivityQuery{ID: id, Stage: "step1"}
		first, err := d.GetActivity(q)
		require.NoError(t, err)
		require.NotEmpty(t, first.ETag)
		require.NotNil(t, first.Tape)
		require.Len(t, first.Tape.Events, 5)
		// The browser sees no pending tools, so it sends the full row count.
		// The server must not retain child rows when the parent's length changes.
		q.After, q.IfNoneMatch = len(first.Tape.Events), first.ETag
		appendFile(t, child, `{"type":"assistant","message":{"id":"b","usage":{"output_tokens":5},"content":[{"type":"thinking"}]}}`+"\n")
		childDelta, err := d.GetActivity(q)
		require.NoError(t, err)
		require.NotNil(t, childDelta.Tape)
		require.Zero(t, childDelta.Offset)
		assert.NotEqual(t, first.ETag, childDelta.ETag)
		assert.Equal(t, 7, childDelta.Tape.Totals.Output)

		q.After, q.IfNoneMatch = len(childDelta.Tape.Events), childDelta.ETag
		appendFile(t, path, `{"type":"assistant","message":{"usage":{"output_tokens":6},"content":[{"type":"text","text":"parent again"}]}}`+"\n")
		parentDelta, err := d.GetActivity(q)
		require.NoError(t, err)
		require.NotNil(t, parentDelta.Tape)
		require.Zero(t, parentDelta.Offset)
		assert.Equal(t, 13, parentDelta.Tape.Totals.Output)
		require.Len(t, parentDelta.Tape.Events, 6)
		assert.Equal(t, "parent again", parentDelta.Tape.Events[2].Text)
		assert.Equal(t, "[Subagent agent-01]", parentDelta.Tape.Events[3].Text)
		assert.Equal(t, &logfmt.Usage{Output: 5}, parentDelta.Tape.Events[5].Usage)
	})

	t.Run("a completed run returns the full sidecar regardless of the live cursor", func(t *testing.T) {
		h := newHarness(t)
		id := "tst-late"
		d := liveTicket(t, h, id)
		dir := t.TempDir()
		path := filepath.Join(dir, "s.jsonl")
		require.NoError(t, os.WriteFile(path, []byte(piPendingTool+piTextlessResult), 0o644))
		d.setLiveRun(id, liveRun{stage: "step1", params: RunnerParams{SessionDir: dir}})
		q := web.ActivityQuery{ID: id, Stage: "step1"}
		live, err := d.GetActivity(q)
		require.NoError(t, err)
		require.NotNil(t, live.Tape)
		q.After, q.IfNoneMatch = live.Tape.StableCount(), live.ETag
		require.Equal(t, 2, q.After)
		require.NotEmpty(t, q.IfNoneMatch)

		out := filepath.Join(h.logsDir, id, "step1.0.events.json")
		_, err = d.materializeSessionEvents(path, true, out, logfmt.Usage{})
		require.NoError(t, err)
		d.tickets[id].ticket.Status = ticket.StatusDone
		d.installTicketLocked(id, d.tickets[id])
		delete(d.liveRuns, id)
		finished, err := d.GetActivity(q)
		require.NoError(t, err)
		assert.False(t, finished.Live)
		assert.Zero(t, finished.Offset)
		require.NotNil(t, finished.Tape)
		assert.Equal(t, live.Tape.Events, finished.Tape.Events)
	})

	t.Run("the validator changes only when the session file does", func(t *testing.T) {
		h := newHarness(t)
		d := liveTicket(t, h, "tst-lv8")
		file := plantClaudeRun(t, d, "tst-lv8", "sess-8", claudeLines)

		first, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv8", Stage: "step1", Run: 0})
		require.NoError(t, err)
		require.NotEmpty(t, first.ETag)

		again, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv8", Stage: "step1", Run: 0, IfNoneMatch: first.ETag})
		require.NoError(t, err)
		assert.True(t, again.NotModified)
		assert.Nil(t, again.Tape, "a 304 must not parse the transcript")
		assert.Equal(t, first.ETag, again.ETag)

		f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0o644)
		require.NoError(t, err)
		_, err = f.WriteString(`{"type":"assistant","message":{"content":[{"type":"text","text":"more"}]}}` + "\n")
		require.NoError(t, err)
		require.NoError(t, f.Close())

		grown, err := d.GetActivity(web.ActivityQuery{ID: "tst-lv8", Stage: "step1", Run: 0, IfNoneMatch: first.ETag})
		require.NoError(t, err)
		assert.False(t, grown.NotModified)
		assert.NotEqual(t, first.ETag, grown.ETag)
		require.NotNil(t, grown.Tape)
		assert.Equal(t, "more", grown.Tape.Events[len(grown.Tape.Events)-1].Text)
	})
}

func eventKinds(tape *logfmt.Tape) []string {
	out := make([]string, len(tape.Events))
	for i, e := range tape.Events {
		out[i] = e.Kind
	}
	return out
}

// --- GetStats ---

// statsTicketMD writes a ticket with completion timestamps and a history,
// which taskMD does not model.
func statsTicketMD(id, status, pipeline, path, agent string, completedDaysAgo int, history string) string {
	now := time.Now()
	created := now.AddDate(0, 0, -(completedDaysAgo + 2)).Format(time.RFC3339)
	started := now.AddDate(0, 0, -(completedDaysAgo + 1)).Format(time.RFC3339)
	completed := now.AddDate(0, 0, -completedDaysAgo).Format(time.RFC3339)
	return fmt.Sprintf(`---
id: %s
kontora: true
status: %s
pipeline: %s
path: %s
agent: %s
created: %s
started_at: %s
completed_at: %s
history:
%s---
# Test ticket %s
`, id, status, pipeline, path, agent, created, started, completed, history, id)
}

func statsRunYAML(stage, agent string, run int, startedDaysAgo int, dur time.Duration) string {
	started := time.Now().AddDate(0, 0, -startedDaysAgo)
	return fmt.Sprintf("  - stage: %s\n    agent: %s\n    exit_code: 0\n    run: %d\n    started_at: %s\n    completed_at: %s\n",
		stage, agent, run, started.Format(time.RFC3339), started.Add(dur).Format(time.RFC3339))
}

// statsRunLegacyYAML is a history row as written before the run index existed:
// no `run:` key, so every one of them decodes as run 0.
func statsRunLegacyYAML(stage, agent string, startedDaysAgo int, dur time.Duration) string {
	started := time.Now().AddDate(0, 0, -startedDaysAgo)
	return fmt.Sprintf("  - stage: %s\n    agent: %s\n    exit_code: 0\n    started_at: %s\n    completed_at: %s\n",
		stage, agent, started.Format(time.RFC3339), started.Add(dur).Format(time.RFC3339))
}

func statsAnnotationYAML(stage, agent string, startedDaysAgo int, dur time.Duration) string {
	started := time.Now().AddDate(0, 0, -startedDaysAgo)
	return fmt.Sprintf("  - stage: %s\n    agent: %s\n    exit_code: 0\n    run: 0\n    kind: annotation\n    started_at: %s\n    completed_at: %s\n",
		stage, agent, started.Format(time.RFC3339), started.Add(dur).Format(time.RFC3339))
}

func writeSidecar(t *testing.T, logsDir, ticketID, stage string, run int, tape logfmt.Tape) {
	t.Helper()
	dir := filepath.Join(logsDir, ticketID)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	data, err := json.Marshal(tape)
	require.NoError(t, err)
	name := fmt.Sprintf("%s.%d.events.json", stage, run)
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o644))
}

func TestDaemon_GetStats(t *testing.T) {
	h := newHarness(t)
	otherRepo := filepath.Join(t.TempDir(), "acme-web")
	require.NoError(t, os.MkdirAll(otherRepo, 0o755))
	h.cfg.Projects = map[string]config.Project{"kontora": {Path: h.repoDir}}
	d := h.newDaemon(h.cfg)

	// Two runs of the same stage, so the second is a retry.
	shippedHistory := statsRunYAML("step1", "agent1", 0, 4, 6*time.Minute) +
		statsRunYAML("step1", "agent1", 1, 4, 12*time.Minute)
	h.writeTicket("kon-s1.md", statsTicketMD("kon-s1", "done", "one-stage", h.repoDir, "agent1", 3, shippedHistory))
	h.writeTicket("kon-s2.md", statsTicketMD("kon-s2", "archived", "one-stage", h.repoDir, "agent2", 5,
		statsRunYAML("step1", "agent2", 0, 6, 9*time.Minute)))
	h.writeTicket("kon-s3.md", statsTicketMD("kon-s3", "done", "one-stage", otherRepo, "agent1", 4,
		statsRunYAML("step1", "agent1", 0, 5, 3*time.Minute)))
	h.writeTicket("kon-s4.md", h.taskMD("kon-s4", "todo", "one-stage"))
	h.writeTicket("kon-s5.md", h.taskMD("kon-s5", "todo", "one-stage"))
	h.writeTicket("kon-s6.md", h.taskMD("kon-s6", "human_review", "one-stage"))
	// Claimed elsewhere, so the scan leaves it in_progress instead of
	// recovering it into the queue.
	h.writeTicket("kon-s7.md", `---
id: kon-s7
kontora: true
status: in_progress
pipeline: one-stage
path: `+h.repoDir+`
agent: agent2
claimed_by: another-instance
created: 2026-01-01T00:00:00Z
---
# Test ticket kon-s7
`)

	// agent1's first run has a complete Claude tape; its retry has no sidecar
	// at all. agent2's run has a tape whose session records carried no usage
	// keys, so it declares its counts partial.
	writeSidecar(t, h.logsDir, "kon-s1", "step1", 0, logfmt.Tape{
		Version: logfmt.TapeVersion, Agent: "claude", UsageRevision: logfmt.ClaudeUsageRevision, Model: "sonnet-4.6",
		Totals: logfmt.Usage{Input: 1000, Output: 200, CacheCreate: 50, CacheRead: 250},
	})
	writeSidecar(t, h.logsDir, "kon-s2", "step1", 0, logfmt.Tape{
		Version: logfmt.TapeVersion, Agent: "pi", Model: "opus-5",
		Partial: []string{logfmt.PartialTime, logfmt.PartialUsage, logfmt.PartialIsError},
	})

	require.NoError(t, d.initialScan(h.tasksDir))
	// One agent in flight. Starting a real one would need a live pipeline run;
	// the scheduler map is what GetStats reads.
	d.mu.Lock()
	d.running["kon-s7"] = func() {}
	d.mu.Unlock()

	t.Run("filters, archived tickets and live capacity", func(t *testing.T) {
		res, err := d.GetStats(web.StatsQuery{Days: 98, Project: "kontora", Pipeline: "one-stage"})
		require.NoError(t, err)

		assert.Equal(t, 2, res.Totals.Shipped, "done plus archived, and not the other project's ticket")
		assert.Equal(t, 3, res.Totals.Runs)
		assert.Equal(t, int64(1300), res.Totals.TokensIn, "input plus both cache categories")
		assert.Equal(t, int64(200), res.Totals.TokensOut)
		assert.Equal(t, int64(50), res.Totals.TokensCacheCreate, "a subset of tokens_in, not an addition")
		assert.Equal(t, int64(250), res.Totals.TokensCacheRead)

		require.Len(t, res.Stages, 1)
		assert.Equal(t, "step1", res.Stages[0].Name)
		assert.Equal(t, (9 * time.Minute).Milliseconds(), res.Stages[0].P50MS)

		agents := map[string]stats.Agent{}
		for _, a := range res.Agents {
			agents[a.Name] = a
		}
		require.Len(t, agents, 2)
		assert.Equal(t, "sonnet-4.6", agents["agent1"].Model)
		require.NotNil(t, agents["agent1"].TokensPerRun)
		assert.Equal(t, int64(1500), *agents["agent1"].TokensPerRun, "averaged over the one run with usable counts")
		assert.Nil(t, agents["agent2"].TokensPerRun, "a partial tape records no counts, which is not zero")

		assert.Equal(t, 1, res.Live.Running)
		assert.Equal(t, []string{"agent2"}, res.Live.Busy)
		assert.Equal(t, 4, res.Live.Slots)
		assert.Equal(t, 2, res.Live.Queued)
		assert.Equal(t, 1, res.Live.InReview)
		// The queue was filled by the scan a moment ago. These tickets were
		// created in January, so a wait read off `created` would be months.
		assert.GreaterOrEqual(t, res.Live.OldestWaitMS, int64(0))
		assert.Less(t, res.Live.OldestWaitMS, time.Minute.Milliseconds(),
			"the wait is measured from the enqueue, not from the ticket's created date")

		listed := d.ListTickets(web.ListTicketsOptions{})
		for _, ti := range listed {
			assert.NotEqual(t, "kon-s2", ti.ID, "the board list hides the archived ticket the stats include")
		}
	})

	t.Run("an unconfigured project falls back to its path basename", func(t *testing.T) {
		res, err := d.GetStats(web.StatsQuery{Days: 98})
		require.NoError(t, err)

		names := map[string]int{}
		for _, p := range res.Projects {
			names[p.Name] = p.Done
		}
		assert.Equal(t, 2, names["kontora"])
		assert.Equal(t, 1, names["acme-web"])
	})

	t.Run("a repeated query inside the TTL is served from the cache", func(t *testing.T) {
		before, err := d.GetStats(web.StatsQuery{Days: 35})
		require.NoError(t, err)
		require.Equal(t, 1, before.Live.Running)

		d.mu.Lock()
		d.running["kon-s1"] = func() {}
		d.mu.Unlock()
		t.Cleanup(func() {
			d.mu.Lock()
			delete(d.running, "kon-s1")
			d.mu.Unlock()
		})

		same, err := d.GetStats(web.StatsQuery{Days: 35})
		require.NoError(t, err)
		assert.Equal(t, 1, same.Live.Running, "the whole payload is cached, live capacity included")

		fresh, err := d.GetStats(web.StatsQuery{Days: 35, Project: "kontora"})
		require.NoError(t, err)
		assert.Equal(t, 2, fresh.Live.Running, "a query the cache has not seen is computed now")
	})

	t.Run("an unknown project filters everything out", func(t *testing.T) {
		res, err := d.GetStats(web.StatsQuery{Days: 98, Project: "gone"})
		require.NoError(t, err)
		assert.Equal(t, 0, res.Totals.Shipped)
		assert.Empty(t, res.Projects)
		assert.Equal(t, new(false), res.ProjectMatched)
		assert.Equal(t, 1, res.Live.Running, "live capacity is not window-filtered")
	})

	t.Run("the live dot follows the agent of the run in flight", func(t *testing.T) {
		// kon-s7 carries `agent: agent2`, but the stage it is running was given
		// to agent1. The row that lights up must be the one doing the work.
		d.setLiveRun("kon-s7", liveRun{stage: "step1", agent: "agent1", startedAt: time.Now()})
		t.Cleanup(func() { d.clearLiveRun("kon-s7") })

		res, err := d.GetStats(web.StatsQuery{Days: 182})
		require.NoError(t, err)
		assert.Equal(t, []string{"agent1"}, res.Live.Busy)
	})
}

func TestDaemon_GetStats_ProjectMembershipAfterSave(t *testing.T) {
	h := newReloadHarness(t)
	projectConfig := func(name string) string {
		return h.yaml(configOpts{extra: fmt.Sprintf("projects:\n  %s:\n    path: %q\n", name, h.repoDir)})
	}
	const oldProject, newProject = "old-project", "new-project"
	original := projectConfig(oldProject)
	d := h.newDaemonWithConfig(t, original)
	h.writeTicket("kon-shipped.md", statsTicketMD("kon-shipped", "done", "one-stage", h.repoDir, "agent1", 3,
		statsRunYAML("step1", "agent1", 0, 4, time.Minute)))
	require.NoError(t, d.initialScan(h.tasksDir))

	shipped := func(project string) int {
		t.Helper()
		result, err := d.GetStats(web.StatsQuery{Days: 7, Project: project})
		require.NoError(t, err)
		return result.Totals.Shipped
	}
	require.Equal(t, 1, shipped(oldProject))
	require.Zero(t, shipped(newProject))
	require.NoError(t, d.PutRawConfigIf(projectConfig(newProject), original))
	assert.Zero(t, shipped(oldProject))
	assert.Equal(t, 1, shipped(newProject))
}

func TestDaemon_GetStats_ClosedTicketKeepsBasenameAfterProjectRemoval(t *testing.T) {
	h := newReloadHarness(t)
	name := filepath.Base(h.repoDir)
	original := h.yaml(configOpts{extra: fmt.Sprintf("projects:\n  %q:\n    path: %q\n", name, h.repoDir)})
	d := h.newDaemonWithConfig(t, original)
	h.writeTicket("kon-closed.md", statsTicketMD("kon-closed", "closed", "one-stage", h.repoDir, "agent1", 3,
		statsRunYAML("step1", "agent1", 0, 4, time.Minute)))
	require.NoError(t, d.initialScan(h.tasksDir))
	assert.Empty(t, d.ListTickets(web.ListTicketsOptions{}))
	assert.Empty(t, d.ListArchivedTickets())

	query := web.StatsQuery{Days: 7, Project: name, Pipeline: "one-stage"}
	before, err := d.GetStats(query)
	require.NoError(t, err)
	require.Equal(t, 1, before.Totals.Runs)
	require.NoError(t, d.PutRawConfigIf(h.yaml(configOpts{}), original))

	after, err := d.GetStats(query)
	require.NoError(t, err)
	assert.Equal(t, new(true), after.ProjectMatched)
	assert.Equal(t, 1, after.Totals.Runs)

	for _, q := range []web.StatsQuery{
		{Days: 1, Project: name, Pipeline: "one-stage"},
		{Days: 7, Project: name, Pipeline: "other-pipeline"},
	} {
		empty, err := d.GetStats(q)
		require.NoError(t, err)
		assert.Equal(t, new(true), empty.ProjectMatched)
		assert.Zero(t, empty.Totals.Runs)
	}
}

// TestDaemon_GetStatsRunIndex covers the history shapes the run index cannot be
// read off: rows written before the field existed, and an annotation row that
// takes the sidecar key its stage's next run would otherwise have had.
func TestDaemon_GetStatsRunIndex(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	// Written before the run index landed (a209f5b, 2026-08-08): two runs of
	// one stage, neither carrying a `run:` key, so both decode as run 0.
	h.writeTicket("kon-r1.md", statsTicketMD("kon-r1", "done", "one-stage", h.repoDir, "agent1", 3,
		statsRunLegacyYAML("step1", "agent1", 5, 4*time.Minute)+
			statsRunLegacyYAML("step1", "agent1", 5, 8*time.Minute)))
	// An annotation ran against step1 before step1 itself ever did. The stage
	// run that follows is the stage's first attempt, not a retry of it.
	h.writeTicket("kon-r2.md", statsTicketMD("kon-r2", "done", "one-stage", h.repoDir, "agent1", 3,
		statsAnnotationYAML("step1", "annotator", 6, time.Minute)+
			statsRunYAML("step1", "agent1", 1, 5, 5*time.Minute)))

	// The annotation took sidecar key 0, so the stage run's tape is key 1. The
	// two totals are disjoint because that is what the writer produces: a
	// sidecar carries what its own invocation added, not the session's totals.
	writeSidecar(t, h.logsDir, "kon-r2", "step1", 0, logfmt.Tape{
		Version: logfmt.TapeVersion, Agent: "claude", UsageRevision: logfmt.ClaudeUsageRevision, Model: "sonnet-4.6",
		Totals: logfmt.Usage{Input: 200, Output: 60, CacheCreate: 10, CacheRead: 90},
	})
	writeSidecar(t, h.logsDir, "kon-r2", "step1", 1, logfmt.Tape{
		Version: logfmt.TapeVersion, Agent: "claude", UsageRevision: logfmt.ClaudeUsageRevision, Model: "sonnet-4.6",
		Totals: logfmt.Usage{Input: 800, Output: 100, CacheCreate: 20, CacheRead: 180},
	})

	require.NoError(t, d.initialScan(h.tasksDir))

	res, err := d.GetStats(web.StatsQuery{Days: 98})
	require.NoError(t, err)

	require.Len(t, res.Stages, 1)
	assert.Equal(t, 3, res.Stages[0].Runs)
	assert.InDelta(t, 100.0/3, res.Stages[0].RetryPct, 0.01,
		"one of the three stage runs is a second attempt, counted positionally")
	assert.Zero(t, res.Totals.FirstPassPct, "legacy history has no verified task completion")
	assert.Equal(t, 3, res.Stages[0].Unknown)

	agents := map[string]stats.Agent{}
	for _, a := range res.Agents {
		agents[a.Name] = a
	}
	require.Len(t, agents, 1, "the annotator ran no stage, so it has no quality row")
	require.NotNil(t, agents["agent1"].TokensPerRun)
	assert.Equal(t, int64(1100), *agents["agent1"].TokensPerRun,
		"the stage run's own tape, keyed past the annotation that came before it")
	assert.Equal(t, int64(1300), res.Totals.TokensIn, "the annotation's spend is real and still counted")
	assert.Equal(t, int64(30), res.Totals.TokensCacheCreate)
	assert.Equal(t, int64(270), res.Totals.TokensCacheRead)
}

// TestDaemon_GetStatsNoPipeline covers a ticket that ran without a pipeline.
// That path writes no history row, so the ticket's own fields have to stand in
// for the run, tokens included.
func TestDaemon_GetStatsNoPipeline(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)

	now := time.Now()
	h.writeTicket("kon-p1.md", fmt.Sprintf(`---
id: kon-p1
kontora: true
status: done
path: %s
created: %s
started_at: %s
completed_at: %s
---
# Test ticket kon-p1
`, h.repoDir,
		now.AddDate(0, 0, -3).Format(time.RFC3339),
		now.AddDate(0, 0, -2).Format(time.RFC3339),
		now.AddDate(0, 0, -2).Add(20*time.Minute).Format(time.RFC3339)))
	writeSidecar(t, h.logsDir, "kon-p1", simpleStageName, 0, logfmt.Tape{
		Version: logfmt.TapeVersion, Agent: "claude", UsageRevision: logfmt.ClaudeUsageRevision, Model: "sonnet-4.6",
		Totals: logfmt.Usage{Input: 500, Output: 90, CacheCreate: 25, CacheRead: 175},
	})

	require.NoError(t, d.initialScan(h.tasksDir))

	res, err := d.GetStats(web.StatsQuery{Days: 98})
	require.NoError(t, err)

	assert.Equal(t, 1, res.Totals.Shipped)
	assert.Equal(t, 1, res.Totals.Runs, "the run happened even though nothing wrote a history row")
	require.Len(t, res.Stages, 1)
	assert.Equal(t, simpleStageName, res.Stages[0].Name)
	assert.Equal(t, (20 * time.Minute).Milliseconds(), res.Stages[0].P50MS)
	assert.Equal(t, int64(700), res.Totals.TokensIn, "the sidecar is on disk; nothing was asking for it")
	assert.Equal(t, int64(25), res.Totals.TokensCacheCreate)
	assert.Equal(t, int64(175), res.Totals.TokensCacheRead)
	require.Len(t, res.Agents, 1)
	assert.Equal(t, "agent1", res.Agents[0].Name, "the ticket names no agent, so the configured default ran")
	assert.Equal(t, (24*time.Hour + 20*time.Minute).Milliseconds(), res.Totals.MedianCycleMS,
		"created to completed, not the run's own 20 minutes")
}

// A child's wall time bounds its whole run, not its current stage: the
// frontmatter's started_at is rewritten at every spawn, so a ticket that ran
// four stages would otherwise report only the fourth.
func TestChildInfo_WallBounds(t *testing.T) {
	cfg := &config.Config{Pipelines: map[string]config.PipelineDefinition{
		"two-stage": {Legacy: config.Pipeline{{Stage: "step1"}, {Stage: "step2"}}},
	}}
	at := func(mins int) *time.Time {
		v := time.Date(2026, 8, 12, 9, 0, 0, 0, time.UTC).Add(time.Duration(mins) * time.Minute)
		return &v
	}
	fourStages := []ticket.HistoryEntry{
		{Stage: "step1", StartedAt: at(0), CompletedAt: at(10)},
		{Stage: "step2", StartedAt: at(10), CompletedAt: at(25)},
		{Stage: "step1", StartedAt: at(25), CompletedAt: at(40)},
		{Stage: "step2", StartedAt: at(40), CompletedAt: at(70)},
	}

	cases := []struct {
		name string
		tk   ticket.Ticket
		want web.TicketChild
	}{
		{
			name: "history bounds a finished run",
			tk: ticket.Ticket{
				ID: "kid-a", Status: ticket.StatusDone, Pipeline: "two-stage", Stage: "step2",
				StartedAt: at(40), CompletedAt: at(70), History: fourStages,
			},
			want: web.TicketChild{
				ID: "kid-a", Status: "done", Stage: "step2", StageIndex: 2, StageCount: 2,
				StartedAt: at(0), CompletedAt: at(70),
			},
		},
		{
			name: "a running child has no completion",
			tk: ticket.Ticket{
				ID: "kid-b", Status: ticket.StatusInProgress, Pipeline: "two-stage", Stage: "step2",
				StartedAt: at(40), CompletedAt: at(70), History: fourStages,
			},
			want: web.TicketChild{
				ID: "kid-b", Status: "in_progress", ExecutionActive: true, Stage: "step2", StageIndex: 2, StageCount: 2,
				StartedAt: at(0),
			},
		},
		{
			name: "no history falls back to the ticket's own stamps",
			tk: ticket.Ticket{
				ID: "kid-c", Status: ticket.StatusDone, Pipeline: "two-stage", Stage: "step1",
				StartedAt: at(5), CompletedAt: at(30),
			},
			want: web.TicketChild{
				ID: "kid-c", Status: "done", Stage: "step1", StageIndex: 1, StageCount: 2,
				StartedAt: at(5), CompletedAt: at(30),
			},
		},
		{
			name: "a history row with no pickup leaves the frontmatter stamp",
			tk: ticket.Ticket{
				ID: "kid-d", Status: ticket.StatusDone, Pipeline: "two-stage", Stage: "step1",
				StartedAt: at(5),
				History:   []ticket.HistoryEntry{{Stage: "step1", CompletedAt: at(30)}},
			},
			want: web.TicketChild{
				ID: "kid-d", Status: "done", Stage: "step1", StageIndex: 1, StageCount: 2,
				StartedAt: at(5), CompletedAt: at(30),
			},
		},
		{
			name: "a pipeline nothing configures leaves no stage position",
			tk: ticket.Ticket{
				ID: "kid-e", Status: ticket.StatusTodo, Pipeline: "gone", Stage: "step1",
			},
			want: web.TicketChild{ID: "kid-e", Status: "todo", Stage: "step1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tk := tc.tk
			assert.Equal(t, tc.want, childInfo(cfg, &tk))
		})
	}
}

func TestDaemon_ArchiveListAndRoundTrip(t *testing.T) {
	h := newHarness(t)
	h.cfg.Projects = map[string]config.Project{"kontora": {Path: h.repoDir}}
	d := h.newDaemon(h.cfg)

	// Three runs of one stage: the wall column must span the first start to
	// the last completion, not the newest run alone.
	history := statsRunYAML("step1", "agent1", 0, 9, 10*time.Minute) +
		statsRunYAML("step1", "agent1", 1, 8, 20*time.Minute) +
		statsRunYAML("step1", "agent1", 2, 7, 30*time.Minute)
	h.writeTicket("kon-a1.md", statsTicketMD("kon-a1", "done", "one-stage", h.repoDir, "agent1", 5, history))
	h.writeTicket("kon-a2.md", h.taskMD("kon-a2", "todo", "one-stage"))
	require.NoError(t, d.initialScan(h.tasksDir))

	assert.Empty(t, d.ListArchivedTickets(), "nothing is archived yet")

	require.NoError(t, d.ArchiveTicket("kon-a1", "superseded by kon-a2"))

	rows := d.ListArchivedTickets()
	require.Len(t, rows, 1)
	row := rows[0]
	assert.Equal(t, "kon-a1", row.ID)
	assert.Equal(t, "Test ticket kon-a1", row.Title)
	assert.Equal(t, "kontora", row.Project)
	assert.Equal(t, "one-stage", row.Pipeline)
	assert.Equal(t, "agent1", row.Agent)
	assert.Equal(t, "done", row.Status, "the row's status is the ticket's archived_from")
	assert.Equal(t, "web", row.ArchivedBy)
	require.NotNil(t, row.ArchivedAt)
	// First run started 9 days ago, last completed 7 days ago plus 30 minutes.
	assert.Equal(t, int((2*24*time.Hour + 30*time.Minute).Seconds()), row.WallSeconds)

	for _, ti := range d.ListTickets(web.ListTicketsOptions{}) {
		assert.NotEqual(t, "kon-a1", ti.ID, "an archived ticket leaves the board list")
	}

	info, err := d.GetTicket("kon-a1")
	require.NoError(t, err)
	assert.Equal(t, "archived", info.Status)
	assert.Equal(t, "done", info.ArchivedFrom)
	assert.Equal(t, "superseded by kon-a2", info.ArchiveNote)

	require.ErrorIs(t, d.ArchiveTicket("kon-a2", ""), web.ErrInvalidState, "a todo ticket cannot be archived")

	require.NoError(t, d.RestoreTicket("kon-a1"))
	assert.Empty(t, d.ListArchivedTickets())
	info, err = d.GetTicket("kon-a1")
	require.NoError(t, err)
	assert.Equal(t, "done", info.Status)
	assert.Empty(t, info.ArchivedFrom)
	assert.Empty(t, info.ArchivedBy)
	assert.Nil(t, info.ArchivedAt)
	assert.Empty(t, info.ArchiveNote)

	require.ErrorIs(t, d.RestoreTicket("kon-a1"), web.ErrInvalidState, "a done ticket cannot be restored")
}

func TestDaemon_ArchiveListScalarAgent(t *testing.T) {
	h := newHarness(t)
	h.cfg.DefaultAgent = "agent1"
	h.cfg.Pipelines["archive-test"] = config.PipelineDefinition{Legacy: config.Pipeline{{Stage: "work", Agent: "agent2"}}}
	d := h.newDaemon(h.cfg)
	cases := []struct {
		id, fields, agent string
	}{
		{"arc-default", "kontora: true\n", "agent1"},
		{"arc-stage", "pipeline: archive-test\nstage: work\n", "agent2"},
		{"arc-override", "pipeline: archive-test\nstage: work\nagent: agent1\n", "agent1"},
		{"arc-missing", "kontora: true\npipeline: archive-test\nstage: missing\n", ""},
		{"arc-passive", "kontora: true\nkind: epic\n", ""},
		{"arc-supervisor", "kontora: true\nkind: epic\nepic_execution: agent\n", "agent1"},
	}
	for _, tc := range cases {
		h.writeTicket(tc.id+".md", "---\nid: "+tc.id+"\nstatus: archived\n"+tc.fields+"---\n# Archive scalar\n")
	}
	require.NoError(t, d.initialScan(h.tasksDir))
	rows := d.ListArchivedTickets()
	require.Len(t, rows, len(cases))
	byID := make(map[string]web.ArchivedTicketInfo, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	for _, tc := range cases {
		assert.Equal(t, tc.agent, byID[tc.id].Agent, tc.id)
		assert.NotNil(t, byID[tc.id].ArchivedAt, "legacy archive falls back to mtime")
	}
}

// The dashboard resolves a ticket's channel the way the daemon does, so it
// needs the same three inputs. Names only: a channel's chat id or webhook URL
// is not something a browser has any use for.
func TestDaemon_GetConfig_NotifyChannelNamesOnly(t *testing.T) {
	h := newHarness(t)
	h.cfg.Notifications.Channels = map[string]config.NotifyChannel{
		"tg":  {Type: config.NotifyTelegram, ChatID: "-100123"},
		"ops": {Type: config.NotifyWebhook, URL: "https://hooks.example.com/abc"},
	}
	h.cfg.Notifications.Default = []string{"tg"}
	h.cfg.Notifications.DefaultStatuses = []string{"paused", "human_review", "waiting"}
	h.cfg.Projects = map[string]config.Project{
		"kontora": {Path: h.repoDir, Notify: []string{}, NotifyChannels: []string{"ops"}},
	}
	d := h.newDaemon(h.cfg)

	got := d.GetConfig()
	assert.Equal(t, []string{"ops", "tg"}, got.Channels)
	assert.Equal(t, []string{"tg"}, got.DefaultChannels)
	assert.Equal(t, []string{"ops"}, got.Projects[0].NotifyChannels)
	assert.Equal(t, []string{"paused", "human_review", "waiting"}, got.DefaultNotify)
	assert.Equal(t, []string{}, got.Projects[0].Notify)

	payload, err := json.Marshal(got)
	require.NoError(t, err)
	assert.NotContains(t, string(payload), "hooks.example.com")
	assert.NotContains(t, string(payload), "-100123")
	assert.Contains(t, string(payload), `"default_notify":["paused","human_review","waiting"]`)
	assert.Contains(t, string(payload), `"notify":[]`)
}
