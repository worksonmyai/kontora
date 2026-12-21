package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

// epicMD is a pipeline-less epic file, the shape `kontora new -kind epic`
// writes. status is whatever a hand edit left behind; the daemon derives it.
func (h *testHarness) epicMD(id, status string, children ...string) string {
	list := ""
	if len(children) > 0 {
		list = "children: ["
		for i, c := range children {
			if i > 0 {
				list += ", "
			}
			list += c
		}
		list += "]\n"
	}
	return fmt.Sprintf(`---
id: %s
kontora: true
kind: epic
status: %s
path: %s
%screated: 2026-01-01T00:00:00Z
---
# Epic %s
`, id, status, h.repoDir, list, id)
}

// epicChildMD is a runnable child of an epic. A child with no pipeline is what
// a plain ticket looks like; this one carries one so the daemon can finish it.
func (h *testHarness) epicChildMD(id, status, parent, created string) string {
	return fmt.Sprintf(`---
id: %s
kontora: true
status: %s
pipeline: one-stage
path: %s
parent: %s
created: %s
---
# Child %s
`, id, status, h.repoDir, parent, created, id)
}

func TestEpicContextInAgentPrompt(t *testing.T) {
	cases := []struct {
		name         string
		parent       string
		standalone   bool
		resume       bool
		emptyPrompt  bool
		resumePrompt string
		wantEpic     bool
		supervised   bool
	}{
		{name: "pipeline child", parent: "epc-a", wantEpic: true},
		{name: "standalone child", parent: "epc-a", standalone: true, wantEpic: true},
		{name: "resumed pipeline child", parent: "epc-a", resume: true, wantEpic: true},
		{name: "resumed standalone child", parent: "epc-a", standalone: true, resume: true, wantEpic: true},
		{name: "custom resume prompt", parent: "epc-a", resume: true, resumePrompt: "Continue {{ .Ticket.ID }}", wantEpic: true},
		{name: "supervised pipeline child", parent: "epc-a", wantEpic: true, supervised: true},
		{name: "supervised standalone child", parent: "epc-a", standalone: true, wantEpic: true, supervised: true},
		{name: "supervised resumed pipeline child", parent: "epc-a", resume: true, wantEpic: true, supervised: true},
		{name: "supervised custom resume child", parent: "epc-a", resume: true, resumePrompt: "Continue {{ .Ticket.ID }}", wantEpic: true, supervised: true},
		{name: "no parent"},
		{name: "missing parent", parent: "epc-missing"},
		{name: "ordinary parent", parent: "ordinary"},
		{name: "empty stage prompt", parent: "epc-a", emptyPrompt: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rd := newResumeDaemon(t, "claude", func(_ context.Context, _ int, p RunnerParams) (process.Result, error) {
				if tc.supervised {
					completeEpicInvocation(t, p)
				}
				now := time.Now()
				return process.Result{StartedAt: now, ExitedAt: now}, nil
			})
			epic := rd.h.epicMD("epc-a", "open")
			if tc.supervised {
				// A paused supervisor still supervises its actual children. Its
				// display order intentionally omits this child.
				epic = rd.h.agentEpicMD("epc-a", "paused")
				rd.cfg.SystemPrompt = "Custom brief: do not commit."
			}
			rd.h.writeTicket("epc-a.md", epic+"\nEpic brief that must not be inlined.\n")
			rd.h.writeTicket("ordinary.md", rd.h.taskMD("ordinary", "open", "one-stage"))
			child := rd.h.epicChildMD(resumeTicketID, "todo", tc.parent, "2026-01-02T00:00:00Z")
			if tc.standalone {
				child = strings.Replace(child, "pipeline: one-stage\n", "", 1)
			}
			if tc.emptyPrompt {
				stage := rd.cfg.Stages[resumeStage]
				stage.Prompt = ""
				rd.cfg.Stages[resumeStage] = stage
			}
			rd.cfg.ResumePrompt = tc.resumePrompt
			if tc.resume {
				stage := resumeStage
				if tc.standalone {
					stage = simpleStageName
				}
				plantClaudeSession(t, rd.claudeDir, resumeTestSessionID)
				writeRecordFile(t, rd.cfg, resumeTicketID, stage, resumeRecord{
					SessionID: resumeTestSessionID,
					Stage:     stage,
					Agent:     agentKindClaude,
					Worktree:  rd.wtPath,
					Instance:  rd.d.instanceName,
					StartedAt: time.Now().Add(-time.Minute),
				})
			}

			rd.runWith(t, child, ticket.StatusDone)
			spawns := rd.invocations(t)
			require.Len(t, spawns, 1)
			got := renderedPrompt(spawns[0])
			if tc.wantEpic {
				assert.Contains(t, got, "## Epic context")
				assert.Contains(t, got, "Epic ID: epc-a")
				assert.Contains(t, got, "Epic title: Epic epc-a")
				assert.Contains(t, got, "kontora view --body -- 'epc-a'")
				assert.Contains(t, got, "Before starting work, read the epic brief")
				assert.Contains(t, got, "Keep your work scoped to this child ticket")
			} else {
				assert.NotContains(t, got, "## Epic context")
				assert.NotContains(t, got, "kontora view --body")
			}
			assert.NotContains(t, got, "Epic brief that must not be inlined")
			if tc.supervised {
				assert.Contains(t, got, "## Supervised local delivery")
				assert.Contains(t, got, "## Mandatory supervised result")
				assert.Contains(t, got, "Wait for the reply in the same invocation, within the stage deadline.")
				assert.Contains(t, got, "If no live reply is possible or the obstacle remains, report blocked")
				assert.Contains(t, got, "Children must not publish epic work by any route")
				assert.Contains(t, got, "Narrower user, ticket, and stage instructions win")
				assert.Contains(t, strings.Join(spawns[0].Args, " "), "Custom brief: do not commit.")
				assert.True(t, spawns[0].RequireTermination)
			} else {
				assert.NotContains(t, got, "## Supervised local delivery", "passive epic context grants no authority")
				assert.NotContains(t, got, "## Mandatory supervised result")
				assert.NotContains(t, got, "## Before reporting blocked")
			}
			if tc.resume {
				assert.Contains(t, spawns[0].Args, "--resume")
			}
		})
	}
}

// A passive epic is not work. Whatever status its file carries, it is never
// automatically queued or claimed, so no agent is ever spawned for it.
func TestPassiveEpicIsNeverEnqueuedOrClaimed(t *testing.T) {
	for _, status := range []string{"todo", "in_progress"} {
		t.Run(status, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			time.Sleep(200 * time.Millisecond)

			h.writeTicket("epc-a.md", h.epicMD("epc-a", status))

			// Long enough for the watcher debounce and a scheduler pass.
			time.Sleep(600 * time.Millisecond)
			assert.Empty(t, d.queuedIDs())
			assert.Equal(t, 0, d.RunningAgents())
			// With no children it derives to open, so it never sits runnable.
			assert.Equal(t, ticket.StatusOpen, h.readTask("epc-a.md").Status)

			cancel()
			require.NoError(t, <-errCh)
		})
	}
}

// Crash recovery resets a running kontora ticket to todo. An epic must be left
// out of that: it is never running, and todo is the one status that would spend
// money on it. Its status is derived from the children instead.
func TestCrashRecoveryLeavesAnEpicAlone(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("epc-a.md", h.epicMD("epc-a", "in_progress", "epc-c1"))
	h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "open", "epc-a", "2026-01-02T00:00:00Z"))

	d := h.newDaemon(h.cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()

	// The one open child derives the epic to open, not to todo.
	h.waitForStatus("epc-a.md", ticket.StatusOpen, 5*time.Second)
	assert.Empty(t, d.queuedIDs())
	assert.Equal(t, 0, d.RunningAgents())

	cancel()
	require.NoError(t, <-errCh)
}

// The last child finishing closes the epic on its own, writes the lifecycle
// note and broadcasts, without anyone moving the epic by hand.
func TestChildFinishingDerivesTheEpic(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("epc-a.md", h.epicMD("epc-a", "open", "epc-c1"))
	h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "todo", "epc-a", "2026-01-02T00:00:00Z"))

	d := h.newDaemon(h.cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()

	h.waitForStatus("epc-c1.md", ticket.StatusDone, 15*time.Second)
	epic := h.waitForStatus("epc-a.md", ticket.StatusDone, 5*time.Second)

	notes := ticket.ParseNotes(epic.Body)
	require.Len(t, notes, 1)
	assert.Equal(t, ticket.SystemAuthor, notes[0].Author)
	assert.Contains(t, notes[0].Text, "closed itself when epc-c1 landed")

	cancel()
	require.NoError(t, <-errCh)
}

// Passive epics still refuse verbs that would overwrite their derived status.
// Explicit RunTicket is different: it opts the epic into agent supervision.
func TestPassiveEpicRefusesDerivedStatusVerbs(t *testing.T) {
	h := newHarness(t)
	// A child in human_review holds the epic at in_progress, which is the
	// status pause needs and the one nothing else here changes.
	h.writeTicket("epc-a.md", h.epicMD("epc-a", "open", "epc-c1"))
	h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "human_review", "epc-a", "2026-01-02T00:00:00Z"))
	d := h.newDaemon(h.cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	require.Eventually(t, func() bool {
		return h.readTask("epc-a.md").Status == ticket.StatusInProgress
	}, 5*time.Second, 20*time.Millisecond)

	at := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	cases := []struct {
		name string
		call func() error
	}{
		{name: "move", call: func() error { return d.MoveTicket("epc-a", "done") }},
		{name: "pause", call: func() error { return d.PauseTicket("epc-a") }},
		{name: "schedule", call: func() error {
			return d.ScheduleTicket("epc-a", web.ScheduleTicketRequest{ScheduledAt: at})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			require.ErrorIs(t, err, web.ErrInvalidState)
			epic := h.readTask("epc-a.md")
			assert.Equal(t, ticket.StatusInProgress, epic.Status)
			assert.Empty(t, epic.ScheduledAt)
		})
	}

	cancel()
	require.NoError(t, <-errCh)
}

// Archived is terminal for an epic too. The derivation cannot produce it, so
// without an early return the archive write is followed straight back to the
// derived status, leaving a board card carrying archive stamps.
func TestArchivingAnEpicSticks(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("epc-a.md", h.epicMD("epc-a", "open", "epc-c1"))
	h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "done", "epc-a", "2026-01-02T00:00:00Z"))

	d := h.newDaemon(h.cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	require.Eventually(t, func() bool {
		return h.readTask("epc-a.md").Status == ticket.StatusDone
	}, 5*time.Second, 20*time.Millisecond)

	require.NoError(t, d.ArchiveTicket("epc-a", "filed away"))
	assert.Equal(t, ticket.StatusArchived, h.readTask("epc-a.md").Status)

	// Restoring hands the epic back to the derivation, which is what should own
	// its status again.
	require.NoError(t, d.RestoreTicket("epc-a"))
	assert.Equal(t, ticket.StatusDone, h.readTask("epc-a.md").Status)

	cancel()
	require.NoError(t, <-errCh)
}

func TestUploadingAChildReopensPassiveEpicAndBlocksDependent(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("epc-a.md", h.epicMD("epc-a", "done", "epc-c1"))
	h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "done", "epc-a", "2026-01-02T00:00:00Z"))
	h.writeTicket("dep-a.md", h.depTaskMD("dep-a", "todo", "2026-01-03T00:00:00Z", "epc-a"))
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	require.Equal(t, ticket.StatusDone, h.readTask("epc-a.md").Status)
	require.Equal(t, []string{"dep-a"}, d.queuedIDs())

	child := h.epicChildMD("epc-c2", "open", "epc-a", "2026-01-04T00:00:00Z")
	info, err := d.UploadTicket([]byte(child))
	require.NoError(t, err)
	assert.Equal(t, "open", info.Status)
	assert.Equal(t, ticket.StatusOpen, h.readTask("epc-a.md").Status)
	assert.Empty(t, d.queuedIDs())
}

// An epic's status is a summary of the children it has now, so losing one is a
// reason to derive it again: the last unfinished child leaving finishes it.
func TestDeletingAChildDerivesTheEpic(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("epc-a.md", h.epicMD("epc-a", "open", "epc-c1", "epc-c2"))
	h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "done", "epc-a", "2026-01-02T00:00:00Z"))
	h.writeTicket("epc-c2.md", h.epicChildMD("epc-c2", "human_review", "epc-a", "2026-01-03T00:00:00Z"))

	d := h.newDaemon(h.cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	require.Eventually(t, func() bool {
		return h.readTask("epc-a.md").Status == ticket.StatusInProgress
	}, 5*time.Second, 20*time.Millisecond)

	require.NoError(t, d.DeleteTicket("epc-c2"))
	assert.Equal(t, ticket.StatusDone, h.readTask("epc-a.md").Status)

	cancel()
	require.NoError(t, <-errCh)
}

// Moving a child between epics changes two of them. The save carries only the
// epic it joined, so the one it left has to be derived from the copy the cache
// still holds, or it keeps counting a child it no longer has.
func TestMovingAChildDerivesBothEpics(t *testing.T) {
	cases := []struct {
		name string
		move func(d *Daemon) error
	}{
		{name: "re-parent", move: func(d *Daemon) error { return d.SetParent("epc-c1", "epc-b") }},
		{name: "unparent", move: func(d *Daemon) error { return d.ClearParent("epc-c1") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.writeTicket("epc-a.md", h.epicMD("epc-a", "open", "epc-c1"))
			h.writeTicket("epc-b.md", h.epicMD("epc-b", "open"))
			h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "human_review", "epc-a", "2026-01-02T00:00:00Z"))

			d := h.newDaemon(h.cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			require.Eventually(t, func() bool {
				return h.readTask("epc-a.md").Status == ticket.StatusInProgress
			}, 5*time.Second, 20*time.Millisecond)

			assertTicketIndexesMatchScan(t, d)
			require.NoError(t, tc.move(d))
			assertTicketIndexesMatchScan(t, d)

			// An epic with no children is open, whichever end it is.
			assert.Equal(t, ticket.StatusOpen, h.readTask("epc-a.md").Status)
			if tc.name == "re-parent" {
				assert.Equal(t, ticket.StatusInProgress, h.readTask("epc-b.md").Status)
			}

			cancel()
			require.NoError(t, <-errCh)
		})
	}
}

// trackedKind reports the kind the daemon has cached for a ticket, or "" when
// it does not track one.
func (d *Daemon) trackedKind(id string) ticket.Kind {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ts, ok := d.tickets[id]; ok {
		return ts.ticket.Kind
	}
	return ""
}

// Deleting an epic keeps its work: the children are ordinary tickets filed
// under it, so they lose the parent and nothing else.
func TestDeletingAnEpicKeepsItsChildren(t *testing.T) {
	h := newHarness(t)
	h.writeTicket("epc-a.md", h.epicMD("epc-a", "open", "epc-c1", "epc-c2", "epc-c3"))
	for i, id := range []string{"epc-c1", "epc-c2", "epc-c3"} {
		h.writeTicket(id+".md", h.epicChildMD(id, "open", "epc-a", fmt.Sprintf("2026-01-0%dT00:00:00Z", i+2)))
	}

	d := h.newDaemon(h.cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	require.Eventually(t, func() bool { return d.trackedKind("epc-a") == ticket.KindEpic },
		5*time.Second, 20*time.Millisecond)

	require.NoError(t, d.DeleteTicket("epc-a"))

	for _, id := range []string{"epc-c1", "epc-c2", "epc-c3"} {
		child := h.readTask(id + ".md")
		assert.Equal(t, ticket.StatusOpen, child.Status)
		assert.Empty(t, child.Parent, "%s must survive the delete without a dangling parent", id)
	}

	cancel()
	require.NoError(t, <-errCh)
}

// The brief is the whole reason an epic exists, and an epic spends most of its
// life derived to in_progress or done. Both are statuses an ordinary ticket may
// not be edited in, so the guard has to let an epic through.
func TestEpicBriefIsEditableInEveryDerivedStatus(t *testing.T) {
	h := newHarness(t)
	// A child waiting on a person is neither recovered nor queued, so the epic
	// settles on in_progress and stays there for the length of the test.
	h.writeTicket("epc-a.md", h.epicMD("epc-a", "open", "epc-c1"))
	h.writeTicket("epc-c1.md", h.epicChildMD("epc-c1", "human_review", "epc-a", "2026-01-02T00:00:00Z"))
	h.writeTicket("tst-p1.md", h.taskMD("tst-p1", "done", "one-stage"))

	d := h.newDaemon(h.cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	require.Eventually(t, func() bool {
		return h.readTask("epc-a.md").Status == ticket.StatusInProgress
	}, 5*time.Second, 20*time.Millisecond)

	body := "# Epic epc-a\n\n## Description\n\nEdited while the epic was running.\n"
	require.NoError(t, d.UpdateTicket("epc-a", web.UpdateTicketRequest{Body: &body}))
	assert.Equal(t, body, h.readTask("epc-a.md").Body)

	// An ordinary ticket in a status the guard refuses is still refused: the
	// exemption is the kind, not a hole in the check.
	other := "# changed\n"
	assert.ErrorIs(t, d.UpdateTicket("tst-p1", web.UpdateTicketRequest{Body: &other}), web.ErrInvalidState)

	cancel()
	require.NoError(t, <-errCh)
}
