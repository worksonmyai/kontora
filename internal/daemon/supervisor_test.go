package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// harnessTicketDirs maps a harness logs dir to its tickets dir, so runner
// fixtures can find an epic's children from the invocation result path.
var harnessTicketDirs sync.Map

func epicEvidence(t *testing.T, dir string, inv session.Invocation) *session.SupervisorEvidence {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	evidence := &session.SupervisorEvidence{Head: strings.TrimSpace(string(out)), Verification: "fixture checks"}
	logsDir := filepath.Dir(filepath.Dir(filepath.Dir(inv.ResultPath)))
	if tasks, ok := harnessTicketDirs.Load(logsDir); ok {
		files, err := ticket.ListFiles(tasks.(string))
		require.NoError(t, err)
		for _, path := range files {
			if child, err := ticket.ParseFile(path); err == nil && child.Parent == inv.TicketID {
				evidence.Children = append(evidence.Children, session.SupervisorChildEvidence{ID: child.ID, Disposition: "fixture"})
			}
		}
	}
	return evidence
}

const supEpic = "epc-a"

// supervisorFixture runs an activated epic with scripted supervisor turns.
// Turn handlers run in the runner goroutine and may call supervisor tools.
type supervisorFixture struct {
	t     *testing.T
	h     *testHarness
	mu    sync.Mutex
	turns []RunnerParams
	turn  func(n int, p RunnerParams)
	child func(p RunnerParams)
}

func newSupervisorFixture(t *testing.T, turn func(n int, p RunnerParams)) *supervisorFixture {
	t.Helper()
	h := newEpicAgentHarness(t)
	h.cfg.MaxConcurrentEpicSupervisors = 1
	h.cfg.AutoPickUp = new(false)
	return &supervisorFixture{t: t, h: h, turn: turn}
}

func (f *supervisorFixture) runner(_ context.Context, p RunnerParams) (process.Result, error) {
	now := time.Now()
	if p.Env["KONTORA_RESULT_TICKET"] != supEpic {
		if f.child != nil {
			f.child(p)
		}
		return process.Result{StartedAt: now, ExitedAt: now}, nil
	}
	f.mu.Lock()
	f.turns = append(f.turns, p)
	n := len(f.turns)
	f.mu.Unlock()
	f.turn(n, p)
	return process.Result{StartedAt: now, ExitedAt: now}, nil
}

func (f *supervisorFixture) newDaemon(opts ...Option) *Daemon {
	d := f.h.newDaemon(f.h.cfg, append([]Option{WithRunner(f.runner)}, opts...)...)
	d.webAddr.Store(new("127.0.0.1:1"))
	return d
}

func (f *supervisorFixture) turnCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.turns)
}

func (f *supervisorFixture) prompt(n int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return renderedPrompt(f.turns[n-1])
}

func (f *supervisorFixture) epic() *ticket.Ticket { return f.h.readTask(supEpic + ".md") }

// waitParked waits for a yielded turn to finish and release its slot.
func (f *supervisorFixture) waitParked(d *Daemon) *ticket.Ticket {
	f.t.Helper()
	waitFor(f.t, 5*time.Second, "epic parked", func() bool {
		got := f.epic()
		if got.Status != ticket.StatusPaused || got.SupervisorState == nil || got.SupervisorState.Wait == nil {
			return false
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		return !d.supervisorBusyLocked(supEpic)
	})
	return f.epic()
}

// assertIdle checks that no further turn starts.
func (f *supervisorFixture) assertIdle(want int) {
	f.t.Helper()
	time.Sleep(300 * time.Millisecond)
	assert.Equal(f.t, want, f.turnCount())
}

func publishSupervisor(t *testing.T, p RunnerParams, result session.Result) {
	t.Helper()
	inv, err := session.InvocationFromEnv(func(key string) string { return p.Env[key] })
	require.NoError(t, err)
	require.Equal(t, session.SupervisorResultVersion, inv.Version)
	_, err = session.PublishResult(inv.ResultPath, result, inv.Version)
	require.NoError(t, err)
}

func askScope(t *testing.T, p RunnerParams) {
	publishSupervisor(t, p, session.Result{Outcome: "yield", Summary: "Asked about scope.", NextStep: "Apply the answer.",
		Question: &session.SupervisorQuestion{Text: "Keep the old API?", Recommendation: "Keep it for one release."}})
}

func watchChildren(t *testing.T, p RunnerParams, children ...string) {
	publishSupervisor(t, p, session.Result{Outcome: "yield", Summary: "Waiting for children.", NextStep: "Integrate them.", Children: children})
}

func reply(q *ticket.SupervisorQuestion, answer, requestID string) web.SupervisorReplyRequest {
	return web.SupervisorReplyRequest{QuestionID: q.ID, Revision: q.Revision, Answer: answer, RequestID: requestID, Operator: "operator"}
}

// The acceptance scenario: one supervisor slot, auto pickup off, a crash after
// the transition is journaled but before the ticket write, then the same reply
// twice.
func TestSupervisorParksAcrossRestartAndResumesOnReply(t *testing.T) {
	f := newSupervisorFixture(t, func(n int, p RunnerParams) {
		if n == 1 {
			askScope(t, p)
			return
		}
		completeEpicInvocation(t, p)
	})
	marker := filepath.Join(t.TempDir(), "failed-once")
	f.h.cfg.Hooks = config.Hooks{config.HookStageEnd: {{Name: "fail-first-write",
		Run: fmt.Sprintf(`[ -e %q ] || { touch %q; chmod 444 "$KONTORA_TICKET_FILE"; }`, marker, marker)}}}
	f.h.writeTicket("epc-c1.md", f.h.epicChildMD("epc-c1", "done", supEpic, "2026-01-02T00:00:00Z"))
	path := f.h.writeTicket(supEpic+".md", f.h.agentEpicMD(supEpic, "open", "epc-c1"))

	first := f.newDaemon()
	stopFirst := startDaemon(t, first)
	require.NoError(t, first.RunTicket(supEpic))
	waitFor(t, 5*time.Second, "journaled transition", func() bool {
		rec, err := loadExecution(f.h.cfg, supEpic)
		return err == nil && rec.Phase == "transition"
	})
	stopFirst()
	require.Equal(t, ticket.StatusInProgress, f.epic().Status, "the ticket write did not commit")
	require.NoError(t, os.Chmod(path, 0o644))

	d := f.newDaemon()
	stop := startDaemon(t, d)
	defer stop()
	parked := f.waitParked(d)
	q := parked.SupervisorState.Question
	require.NotNil(t, q)
	assert.Equal(t, "Keep the old API?", q.Text)
	assert.Empty(t, parked.LastError)
	assert.Empty(t, parked.InvocationID)
	d.mu.Lock()
	assert.Zero(t, d.epicSem.used, "a parked epic holds no supervisor slot")
	d.mu.Unlock()
	wt, err := worktree.FindWorktreeForBranch(f.h.repoDir, parked.Branch)
	require.NoError(t, err)
	require.DirExists(t, wt, "a parked epic keeps its worktree")
	f.assertIdle(1)

	_, err = d.SupervisorReply(supEpic, web.SupervisorReplyRequest{QuestionID: q.ID, Revision: q.Revision + 1, Answer: "x", RequestID: "stale"})
	require.ErrorIs(t, err, web.ErrInvalidState, "a reply to an older question is refused")

	answer := reply(q, "Keep it for one release.", "reply-1")
	got, err := d.SupervisorReply(supEpic, answer)
	require.NoError(t, err)
	assert.True(t, got.Queued)
	again, err := d.SupervisorReply(supEpic, answer)
	require.NoError(t, err)
	assert.True(t, again.Duplicate)
	assert.False(t, again.Queued)

	done := f.h.waitForStatus(supEpic+".md", ticket.StatusHumanReview, 5*time.Second)
	waitForAgentsDone(t, d, 5*time.Second)
	_, err = d.SupervisorReply(supEpic, reply(q, "Drop it.", "reply-2"))
	require.ErrorIs(t, err, web.ErrInvalidState, "a different answer cannot replace a saved one")

	require.Equal(t, 2, f.turnCount())
	f.mu.Lock()
	assert.Equal(t, f.turns[0].Dir, f.turns[1].Dir, "the next turn runs in the same worktree")
	f.mu.Unlock()
	prompt := f.prompt(2)
	assert.Contains(t, prompt, "Started because: operator replied.")
	assert.Contains(t, prompt, "A (new): Keep it for one release.")
	state := done.SupervisorState
	require.Len(t, state.Decisions, 1)
	assert.True(t, state.Decisions[0].Delivered)
	assert.Nil(t, state.Question)
	assert.Nil(t, state.Wait)
	assert.Equal(t, 2, state.Turns)
	require.NotNil(t, state.Verified)
	assert.NoFileExists(t, executionPath(f.h.cfg, supEpic))
}

func TestSupervisorWakesOnWatchedChildChange(t *testing.T) {
	childWithDeps := func(h *testHarness, status string, deps string) string {
		return strings.Replace(h.epicChildMD("epc-c1", status, supEpic, "2026-01-02T00:00:00Z"), "parent:", "deps: ["+deps+"]\nparent:", 1)
	}
	cases := []struct {
		name       string
		question   bool
		setup      func(t *testing.T, h *testHarness)
		during     func(h *testHarness)
		change     func(h *testHarness)
		wantInput  string
		wantReason string
	}{
		{name: "child done", wantReason: "child epc-c1 changed from active to done",
			change: func(h *testHarness) {
				h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "done", supEpic, "2026-01-02T00:00:00Z"))
			}},
		{name: "child failed", wantReason: "child epc-c1 changed from active to paused",
			change: func(h *testHarness) {
				h.writeTicket("epc-c1.md", strings.Replace(h.epicChildMD("epc-c1", "paused", supEpic, "2026-01-02T00:00:00Z"), "status:", "last_error: boom\nstatus:", 1))
			}},
		{name: "note only",
			change: func(h *testHarness) {
				h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "open", supEpic, "2026-01-02T00:00:00Z")+"\n## Notes\n\nprogress\n")
			}},
		{name: "child change with open question", question: true, wantReason: "child epc-c1 changed from active to done",
			change: func(h *testHarness) {
				h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "done", supEpic, "2026-01-02T00:00:00Z"))
			}},
		{name: "child started during the turn",
			during: func(h *testHarness) {
				h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "in_progress", supEpic, "2026-01-02T00:00:00Z"))
			},
			change: func(*testHarness) {}},
		{name: "stage boundary",
			change: func(h *testHarness) {
				for _, status := range []string{"in_progress", "todo", "in_progress"} {
					h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", status, supEpic, "2026-01-02T00:00:00Z"))
					time.Sleep(50 * time.Millisecond)
				}
			}},
		{name: "dependency resolved", wantInput: "epc-c1 \"Child epc-c1\": open:blocked", wantReason: "child epc-c1 changed from blocked to active",
			setup: func(_ *testing.T, h *testHarness) {
				h.writeTicket("dep-x.md", h.depTaskMD("dep-x", "open", "2026-01-01T00:00:00Z"))
				h.writeTicket("epc-c1.md", childWithDeps(h, "open", "dep-x"))
			},
			change: func(h *testHarness) {
				h.writeTicket("dep-x.md", h.depTaskMD("dep-x", "done", "2026-01-01T00:00:00Z"))
			}},
		{name: "dependency done on a secondary board", wantInput: "epc-c1 \"Child epc-c1\": open,",
			setup: func(t *testing.T, h *testHarness) {
				dir := t.TempDir()
				h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir}}
				require.NoError(t, os.WriteFile(filepath.Join(dir, "ext-1.md"), []byte(h.depTaskMD("ext-1", "done", "2026-01-01T00:00:00Z")), 0o644))
				h.writeTicket("epc-c1.md", childWithDeps(h, "open", "ext-1"))
			},
			change: func(*testHarness) {}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSupervisorFixture(t, nil)
			f.turn = func(n int, p RunnerParams) {
				if n == 1 && tc.during != nil {
					tc.during(f.h)
				}
				switch {
				case n == 1 && tc.question:
					publishSupervisor(t, p, session.Result{Outcome: "yield", Summary: "Asked.", NextStep: "Continue.", Children: []string{"epc-c1"},
						Question: &session.SupervisorQuestion{Text: "Keep the old API?"}})
				case n == 1:
					watchChildren(t, p, "epc-c1")
				default:
					// The open question survives a child wake when it is asked again.
					askScope(t, p)
				}
			}
			if tc.setup != nil {
				tc.setup(t, f.h)
			} else {
				f.h.writeTicket("epc-c1.md", f.h.epicChildMD("epc-c1", "open", supEpic, "2026-01-02T00:00:00Z"))
			}
			f.h.writeTicket(supEpic+".md", f.h.agentEpicMD(supEpic, "open", "epc-c1"))
			d := f.newDaemon()
			stop := startDaemon(t, d)
			defer stop()
			require.NoError(t, d.RunTicket(supEpic))
			parked := f.waitParked(d)
			if tc.wantInput != "" {
				assert.Contains(t, f.prompt(1), tc.wantInput)
			}
			tc.change(f.h)
			if tc.wantReason == "" {
				f.assertIdle(1)
				d.reconcileSupervisors(t.Context())
				f.assertIdle(1)
				assert.Equal(t, ticket.StatusPaused, f.epic().Status)
				return
			}
			waitFor(t, 5*time.Second, "second turn", func() bool { return f.turnCount() == 2 })
			assert.Contains(t, f.prompt(2), "Started because: "+tc.wantReason+".")
			again := f.waitParked(d)
			if tc.question {
				assert.Equal(t, parked.SupervisorState.Question.ID, again.SupervisorState.Question.ID, "an open question keeps its identity")
				assert.Contains(t, f.prompt(2), "Keep the old API?")
			}
		})
	}
}

func TestSupervisorWakesWhenNewChildFinishesBeforeYield(t *testing.T) {
	var d *Daemon
	var childID string
	f := newSupervisorFixture(t, nil)
	f.child = func(p RunnerParams) { completeEpicInvocation(t, p) }
	f.turn = func(n int, p RunnerParams) {
		if n == 1 {
			child, err := useTool(t, d, p, "create", "c1", map[string]any{"title": "Finish child work"})
			require.NoError(t, err)
			childID = child.Target
			_, err = useTool(t, d, p, "start", "s1", map[string]any{"child": childID})
			require.NoError(t, err)
			f.h.waitForStatus(childID+".md", ticket.StatusDone, 5*time.Second)
		}
		watchChildren(t, p, childID)
	}
	f.h.writeTicket(supEpic+".md", f.h.agentEpicMD(supEpic, "open"))
	d = f.newDaemon()
	stop := startDaemon(t, d)
	defer stop()
	require.NoError(t, d.RunTicket(supEpic))
	waitFor(t, 5*time.Second, "second turn after a new child finished", func() bool { return f.turnCount() >= 2 })
	assert.Contains(t, f.prompt(2), "Started because: child "+childID+" changed from active to done.")
	assert.Contains(t, f.prompt(2), childID+` "Finish child work": done`)
	f.waitParked(d)
	f.assertIdle(2)
}

func TestSupervisorPauseWinsOverReply(t *testing.T) {
	cases := []struct {
		name  string
		pause func(t *testing.T, d *Daemon, q *ticket.SupervisorQuestion)
	}{
		{name: "pause before reply", pause: func(t *testing.T, d *Daemon, q *ticket.SupervisorQuestion) {
			require.NoError(t, d.PauseTicket(supEpic))
			got, err := d.SupervisorReply(supEpic, reply(q, "Yes.", "r1"))
			require.NoError(t, err)
			assert.False(t, got.Queued)
		}},
		{name: "unconfirmed termination", pause: func(t *testing.T, d *Daemon, q *ticket.SupervisorQuestion) {
			d.mu.Lock()
			if d.recoveredReservations == nil {
				d.recoveredReservations = map[string]recoveredReservation{}
			}
			d.recoveredReservations[supEpic] = recoveredReservation{}
			d.mu.Unlock()
			got, err := d.SupervisorReply(supEpic, reply(q, "Yes.", "r1"))
			require.NoError(t, err)
			assert.False(t, got.Queued, "no new turn while the old one may still run")
			d.reconcileSupervisors(t.Context())
			require.NoError(t, d.PauseTicket(supEpic))
			d.mu.Lock()
			delete(d.recoveredReservations, supEpic)
			d.mu.Unlock()
			d.reconcileSupervisors(t.Context())
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSupervisorFixture(t, func(n int, p RunnerParams) {
				if n == 1 {
					askScope(t, p)
					return
				}
				completeEpicInvocation(t, p)
			})
			f.h.writeTicket("epc-c1.md", f.h.epicChildMD("epc-c1", "done", supEpic, "2026-01-02T00:00:00Z"))
			f.h.writeTicket(supEpic+".md", f.h.agentEpicMD(supEpic, "open", "epc-c1"))
			d := f.newDaemon()
			stop := startDaemon(t, d)
			defer stop()
			require.NoError(t, d.RunTicket(supEpic))
			parked := f.waitParked(d)
			tc.pause(t, d, parked.SupervisorState.Question)
			f.assertIdle(1)
			got := f.epic()
			assert.Equal(t, ticket.StatusPaused, got.Status)
			require.Len(t, got.SupervisorState.Decisions, 1, "the answer is saved")
			assert.True(t, got.SupervisorState.Wait.Disarmed)
			info := supervisorInfo(got)
			assert.True(t, info.Disarmed)

			require.NoError(t, d.RetryTicket(supEpic), "explicit Resume starts the next turn")
			f.h.waitForStatus(supEpic+".md", ticket.StatusHumanReview, 5*time.Second)
			assert.Contains(t, f.prompt(2), "Started because: operator resumed.")
			assert.Contains(t, f.prompt(2), "A (new): Yes.")
		})
	}
}

func TestSupervisorQueuedWakeYieldsToPause(t *testing.T) {
	f := newSupervisorFixture(t, func(_ int, p RunnerParams) { askScope(t, p) })
	f.h.writeTicket("epc-c1.md", f.h.epicChildMD("epc-c1", "done", supEpic, "2026-01-02T00:00:00Z"))
	f.h.writeTicket(supEpic+".md", f.h.agentEpicMD(supEpic, "open", "epc-c1"))
	d := f.newDaemon()
	// Occupy the only supervisor slot so the woken turn stays queued.
	d.mu.Lock()
	d.epicSem.limit = 0
	d.mu.Unlock()
	stop := startDaemon(t, d)
	defer stop()
	d.mu.Lock()
	d.epicSem.limit = 1
	d.mu.Unlock()
	require.NoError(t, d.RunTicket(supEpic))
	parked := f.waitParked(d)
	d.mu.Lock()
	d.epicSem.limit = 0
	d.mu.Unlock()
	got, err := d.SupervisorReply(supEpic, reply(parked.SupervisorState.Question, "Yes.", "r1"))
	require.NoError(t, err)
	require.True(t, got.Queued)
	require.Equal(t, ticket.StatusTodo, f.epic().Status)
	require.NoError(t, d.PauseTicket(supEpic))
	d.mu.Lock()
	assert.False(t, d.queued[supEpic], "Pause removes the queued turn")
	d.epicSem.limit = 1
	d.mu.Unlock()
	d.signalSupervisors()
	f.assertIdle(1)
	assert.Equal(t, ticket.StatusPaused, f.epic().Status)
}

func useTool(t *testing.T, d *Daemon, p RunnerParams, name, requestID string, args map[string]any) (supervisorToolResult, error) {
	t.Helper()
	out, err := d.UseSupervisorTool(t.Context(), p.Env[supervisorTokenEnv], web.SupervisorToolRequest{Name: name, RequestID: requestID, Arguments: args})
	if err != nil {
		return supervisorToolResult{}, err
	}
	result, _ := out.(supervisorToolResult)
	return result, nil
}

func gitHead(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

func failedChildMD(h *testHarness, id, parent string) string {
	return strings.Replace(h.epicChildMD(id, "paused", parent, "2026-01-02T00:00:00Z"), "status:", "last_error: tests failed\nstatus:", 1)
}

// The supervisor gets one automatic retry per child across all turns, then may
// take the child over. Every write is limited to this epic's children.
func TestSupervisorChildTools(t *testing.T) {
	var d *Daemon
	childRuns := 0
	f := newSupervisorFixture(t, nil)
	f.child = func(RunnerParams) { childRuns++ } // exits without a result, so the child pauses again
	f.turn = func(n int, p RunnerParams) {
		_, err := useTool(t, d, p, "start", "s1", map[string]any{"child": "epc-x1"})
		assert.ErrorIs(t, err, web.ErrSupervisorDenied, "another epic's child")
		_, err = useTool(t, d, p, "start", "s2", map[string]any{"child": "epc-b"})
		assert.ErrorIs(t, err, web.ErrSupervisorDenied, "an epic is not a child")
		if n == 2 {
			_, err = useTool(t, d, p, "retry", "r3", map[string]any{"child": "epc-c1"})
			assert.ErrorIs(t, err, web.ErrInvalidState, "a later turn gets no second retry")
			completeEpicInvocation(t, p)
			return
		}

		_, err = useTool(t, d, p, "takeover", "t0", map[string]any{"child": "epc-c1", "commit": gitHead(t, p.Dir)})
		assert.ErrorIs(t, err, web.ErrInvalidState, "takeover before the retry")
		first, err := useTool(t, d, p, "retry", "r1", map[string]any{"child": "epc-c1"})
		require.NoError(t, err)
		assert.False(t, first.Duplicate)
		repeat, err := useTool(t, d, p, "retry", "r1", map[string]any{"child": "epc-c1"})
		require.NoError(t, err)
		assert.True(t, repeat.Duplicate, "a repeated request ID does not retry twice")
		_, err = useTool(t, d, p, "retry", "r1", map[string]any{"child": "epc-c2"})
		assert.ErrorIs(t, err, web.ErrInvalidState, "a request ID cannot be reused for another target")
		waitFor(t, 5*time.Second, "retried child failed again", func() bool {
			c := f.h.readTask("epc-c1.md")
			if c.Status != ticket.StatusPaused || c.InvocationID != "" || len(c.History) == 0 {
				return false
			}
			d.mu.Lock()
			defer d.mu.Unlock()
			return !d.supervisorBusyLocked("epc-c1")
		})
		_, err = useTool(t, d, p, "retry", "r2", map[string]any{"child": "epc-c1"})
		assert.ErrorIs(t, err, web.ErrInvalidState, "second retry")

		// The closing receipt write failed after the retry ran, and the retried run
		// has since failed and paused again: the repeat must not retry a second time.
		require.NoError(t, d.withTicketMutation(func(repo app.MutationRepository) error {
			epic, err := repo.Get(supEpic)
			if err != nil {
				return err
			}
			state := supervisorStateOf(epic.Ticket)
			state.Receipt("r1").Status = "pending"
			return d.saveEpicState(repo, epic, state)
		}))
		runs := len(f.h.readTask("epc-c1.md").History)
		again, err := useTool(t, d, p, "retry", "r1", map[string]any{"child": "epc-c1"})
		require.NoError(t, err)
		assert.Equal(t, "retried", again.Result)
		c1 := f.h.readTask("epc-c1.md")
		assert.Equal(t, ticket.StatusPaused, c1.Status, "the repeat reconciles instead of retrying")
		assert.Len(t, c1.History, runs)

		_, err = useTool(t, d, p, "takeover", "t1", map[string]any{"child": "epc-c1", "commit": strings.Repeat("d", 40)})
		assert.Error(t, err, "a commit outside the epic head")
		commitFile(t, p.Dir, "c1.txt", "taken over\n", "Finish c1")
		head := gitHead(t, p.Dir)
		_, err = useTool(t, d, p, "takeover", "t2", map[string]any{"child": "epc-c1", "commit": head})
		require.NoError(t, err)

		_, err = useTool(t, d, p, "set-base", "b1", map[string]any{"child": "epc-c2", "base": "release"})
		require.NoError(t, err)
		publishSupervisor(t, p, session.Result{Outcome: "yield", Summary: "Took over c1.", NextStep: "Finish.", Children: []string{"epc-c2"}})
	}
	f.h.writeTicket("epc-c1.md", failedChildMD(f.h, "epc-c1", supEpic))
	f.h.writeTicket("epc-c2.md", f.h.epicChildMD("epc-c2", "open", supEpic, "2026-01-02T00:00:00Z"))
	f.h.writeTicket("epc-b.md", f.h.epicMD("epc-b", "open", "epc-x1"))
	f.h.writeTicket("epc-x1.md", f.h.epicChildMD("epc-x1", "open", "epc-b", "2026-01-02T00:00:00Z"))
	f.h.writeTicket(supEpic+".md", f.h.agentEpicMD(supEpic, "open", "epc-c1", "epc-c2"))
	d = f.newDaemon()
	stop := startDaemon(t, d)
	defer stop()
	require.NoError(t, d.RunTicket(supEpic))
	parked := f.waitParked(d)
	assert.Equal(t, 1, childRuns)
	c1 := f.h.readTask("epc-c1.md")
	assert.Equal(t, ticket.StatusDone, c1.Status)
	assert.Equal(t, "release", f.h.readTask("epc-c2.md").BaseBranch)
	assert.Equal(t, ticket.StatusOpen, f.h.readTask("epc-x1.md").Status)
	state := parked.SupervisorState
	assert.Equal(t, []string{"epc-c1"}, state.Retries)
	assert.Equal(t, []string{"epc-c1"}, state.Takeovers)
	for _, id := range []string{"r1", "t2", "b1"} {
		r := state.Receipt(id)
		require.NotNil(t, r, id)
		assert.Equal(t, "done", r.Status)
	}
	assert.Nil(t, state.Receipt("r2"), "a refused request leaves no receipt")

	f.h.writeTicket("epc-c2.md", f.h.epicChildMD("epc-c2", "done", supEpic, "2026-01-02T00:00:00Z"))
	f.h.waitForStatus(supEpic+".md", ticket.StatusHumanReview, 5*time.Second)
	_, err := d.UseSupervisorTool(t.Context(), f.turns[0].Env[supervisorTokenEnv], web.SupervisorToolRequest{Name: "inspect"})
	assert.ErrorIs(t, err, web.ErrSupervisorCredential, "an ended turn's credential is revoked")
}

func TestSupervisorCompletionEvidence(t *testing.T) {
	cases := []struct {
		name     string
		evidence func(t *testing.T, p RunnerParams) *session.SupervisorEvidence
		wantErr  string
	}{
		{name: "integrated child commit", evidence: func(t *testing.T, p RunnerParams) *session.SupervisorEvidence {
			mustGit(t, p.Dir, "merge", "--no-edit", "first")
			return &session.SupervisorEvidence{Head: gitHead(t, p.Dir), Verification: "go test ./...",
				Children: []session.SupervisorChildEvidence{{ID: "epc-c1", Commit: gitHead(t, p.Dir)}}}
		}},
		{name: "unintegrated child commit", wantErr: "is not in the epic head", evidence: func(t *testing.T, p RunnerParams) *session.SupervisorEvidence {
			out, err := exec.Command("git", "-C", p.Dir, "rev-parse", "first").Output()
			require.NoError(t, err)
			return &session.SupervisorEvidence{Head: gitHead(t, p.Dir), Verification: "go test ./...",
				Children: []session.SupervisorChildEvidence{{ID: "epc-c1", Commit: strings.TrimSpace(string(out))}}}
		}},
		{name: "missing child", wantErr: "epc-c1", evidence: func(t *testing.T, p RunnerParams) *session.SupervisorEvidence {
			return &session.SupervisorEvidence{Head: gitHead(t, p.Dir), Verification: "go test ./...", Children: []session.SupervisorChildEvidence{}}
		}},
		{name: "stale head", wantErr: "head", evidence: func(t *testing.T, p RunnerParams) *session.SupervisorEvidence {
			head := gitHead(t, p.Dir)
			commitFile(t, p.Dir, "late.txt", "late\n", "Late change")
			return &session.SupervisorEvidence{Head: head, Verification: "go test ./...",
				Children: []session.SupervisorChildEvidence{{ID: "epc-c1", Disposition: "no code needed"}}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSupervisorFixture(t, nil)
			f.turn = func(_ int, p RunnerParams) {
				publishSupervisor(t, p, session.Result{Outcome: "complete", Summary: "Done.", Evidence: tc.evidence(t, p)})
			}
			mustGit(t, f.h.repoDir, "checkout", "-b", "first", "main")
			commitFile(t, f.h.repoDir, "first.txt", "first\n", "Child first")
			mustGit(t, f.h.repoDir, "checkout", "main")
			f.h.writeTicket("epc-c1.md", f.h.epicChildMD("epc-c1", "done", supEpic, "2026-01-02T00:00:00Z"))
			f.h.writeTicket(supEpic+".md", f.h.agentEpicMD(supEpic, "open", "epc-c1"))
			d := f.newDaemon()
			stop := startDaemon(t, d)
			defer stop()
			require.NoError(t, d.RunTicket(supEpic))
			if tc.wantErr == "" {
				got := f.h.waitForStatus(supEpic+".md", ticket.StatusHumanReview, 5*time.Second)
				assert.NotNil(t, got.SupervisorState.Verified)
				return
			}
			got := f.h.waitForStatus(supEpic+".md", ticket.StatusPaused, 5*time.Second)
			assert.Contains(t, got.LastError, tc.wantErr)
			assert.Nil(t, got.SupervisorState.Verified)
		})
	}
}

func TestSupervisorClaudeDroppedStreamPauses(t *testing.T) {
	f := newSupervisorFixture(t, func(_ int, p RunnerParams) {
		writeDaemonClaudeSession(t, p, claudeDroppedStream(time.Now()))
	})
	f.h.cfg.Agents["agent1"] = config.Agent{Binary: "claude", Environment: map[string]string{"CLAUDE_CONFIG_DIR": t.TempDir()}}
	f.h.writeTicket("epc-c1.md", f.h.epicChildMD("epc-c1", "done", supEpic, "2026-01-02T00:00:00Z"))
	f.h.writeTicket(supEpic+".md", f.h.agentEpicMD(supEpic, "open", "epc-c1"))
	d := f.newDaemon(WithRunner(func(ctx context.Context, p RunnerParams) (process.Result, error) {
		result, err := f.runner(ctx, p)
		result.Termination = process.TerminationWindowGone
		return result, err
	}))
	stop := startDaemon(t, d)
	defer stop()
	require.NoError(t, d.RunTicket(supEpic))
	got := f.h.waitForStatus(supEpic+".md", ticket.StatusPaused, 5*time.Second)
	require.Len(t, got.History, 1)
	assert.Equal(t, ticket.RunOutcomeFailed, got.History[0].RunOutcome)
	assert.Contains(t, got.LastError, claudeDroppedStreamReason)
	assert.Empty(t, got.Pipeline)
	assert.Nil(t, got.SupervisorState.Wait)
	f.assertIdle(1)
}

type fakePullRequests struct {
	mu            sync.Mutex
	finds, opened int
	open          string
}

func (f *fakePullRequests) Find(context.Context, string, string, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finds++
	return f.open, nil
}

func (f *fakePullRequests) Create(context.Context, string, string, string, string, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened++
	f.open = "https://example.test/acme/widget/pull/1"
	return f.open, nil
}

func TestSupervisorPublication(t *testing.T) {
	approved := &web.SupervisorPublicationRequest{Decision: "pull_request", Remote: "origin", Repository: "acme/widget", Base: "main"}
	cases := []struct {
		name       string
		decision   *web.SupervisorPublicationRequest
		moveRemote bool
		wantDenied bool
		wantPushed bool
	}{
		{name: "local only", wantDenied: true},
		{name: "approved pull request", wantPushed: true,
			decision: &web.SupervisorPublicationRequest{Decision: "pull_request", Remote: "origin", Repository: "acme/widget", Base: "main"}},
		{name: "remote moved to another host after the decision", decision: approved, moveRemote: true, wantDenied: true},
		{name: "changed destination", wantDenied: true,
			decision: &web.SupervisorPublicationRequest{Decision: "pull_request", Remote: "origin", Repository: "acme/other", Base: "main"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var d *Daemon
			prs := &fakePullRequests{}
			f := newSupervisorFixture(t, nil)
			f.turn = func(n int, p RunnerParams) {
				args := map[string]any{"title": "Widget epic", "body": "Combined change."}
				first, err := useTool(t, d, p, "publish", fmt.Sprintf("p%d", n), args)
				if tc.wantDenied {
					assert.ErrorIs(t, err, web.ErrSupervisorDenied)
				} else {
					require.NoError(t, err)
					assert.Equal(t, "https://example.test/acme/widget/pull/1", first.Result)
				}
				completeEpicInvocation(t, p)
			}
			remote := filepath.Join(t.TempDir(), "acme", "widget.git")
			require.NoError(t, os.MkdirAll(remote, 0o755))
			mustGit(t, remote, "init", "--bare", "-q")
			mustGit(t, f.h.repoDir, "remote", "add", "origin", remote)
			f.h.writeTicket("epc-c1.md", f.h.epicChildMD("epc-c1", "done", supEpic, "2026-01-02T00:00:00Z"))
			f.h.writeTicket(supEpic+".md", f.h.agentEpicMD(supEpic, "open", "epc-c1"))
			d = f.newDaemon(WithSupervisorPullRequests(prs))
			stop := startDaemon(t, d)
			defer stop()
			if tc.decision != nil {
				req := *tc.decision
				req.Head, req.RequestID, req.Operator = epicBranch(f.h.cfg, f.epic()), "pub-1", "operator"
				_, err := d.SupervisorPublication(supEpic, req)
				require.NoError(t, err)
			}
			if tc.moveRemote {
				// Same owner/name, another location: the path check alone would pass.
				moved := filepath.Join(t.TempDir(), "acme", "widget.git")
				require.NoError(t, os.MkdirAll(moved, 0o755))
				mustGit(t, moved, "init", "--bare", "-q")
				mustGit(t, f.h.repoDir, "remote", "set-url", "origin", moved)
				defer func() {
					err := exec.Command("git", "-C", moved, "rev-parse", "--verify", ticketBranch(f.h.cfg, f.epic())).Run()
					assert.Error(t, err, "nothing pushed to the moved remote")
				}()
			}
			for round := 1; round <= 2; round++ {
				// The second round is rework on the same branch and destination.
				if round == 2 {
					require.NoError(t, d.MoveTicket(supEpic, "open"))
				}
				require.NoError(t, d.RunTicket(supEpic))
				waitFor(t, 5*time.Second, "turn finished", func() bool {
					return f.turnCount() == round && f.epic().Status == ticket.StatusHumanReview
				})
				waitForAgentsDone(t, d, 5*time.Second)
			}
			err := exec.Command("git", "-C", remote, "rev-parse", "--verify", ticketBranch(f.h.cfg, f.epic())).Run()
			assert.Equal(t, tc.wantPushed, err == nil, "branch on the remote")
			if tc.wantPushed {
				assert.Equal(t, 1, prs.opened, "rework reuses the one pull request")
				assert.Equal(t, "https://example.test/acme/widget/pull/1", f.epic().SupervisorState.Publication.PullRequest)
			} else {
				assert.Zero(t, prs.opened+prs.finds)
			}
		})
	}
}
