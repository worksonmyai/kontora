package daemon

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func TestWorkflowControlReplayRecordsFailureAndRetries(t *testing.T) {
	f := workflowEventFixture(t, "human", false)
	s := f.tkt.GraphState.Clone()
	s.Wait.Worktree = filepath.Join(f.h.wtDir, "approval")
	eventTestGit(t, f.h.repoDir, "worktree", "add", "-b", f.tkt.Branch, s.Wait.Worktree, "HEAD")
	var err error
	s.Wait.Repository, err = worktree.CommonDir(f.h.repoDir)
	require.NoError(t, err)
	require.NoError(t, f.tkt.SetField("graph_state", s))
	f.write(t)

	eventPath, event := manualReleaseEvent(t, f.d, f.tkt, f.path, eventHumanRequest(f))
	require.NoError(t, saveWorkflowEvent(eventPath, event))
	// Save the decision but leave the ticket at its source revision.
	require.NoError(t, os.Chmod(f.path, 0444))
	t.Cleanup(func() { require.NoError(t, os.Chmod(f.path, 0644)) })
	require.ErrorIs(t, f.d.applyWorkflowEvent(event, event.Applications[0]), os.ErrPermission)
	require.NoError(t, os.Chmod(f.path, 0644))
	journal := workflowControlPath(f.h.cfg, f.tkt.ID)
	decision, err := os.ReadFile(journal)
	require.NoError(t, err)
	missing := s.Wait.Worktree + "-missing"
	require.NoError(t, os.Rename(s.Wait.Worktree, missing))
	before := f.h.readTask(f.tkt.ID + ".md")

	clock := newWorkflowWaitTestClock()
	d := f.h.newDaemon(f.h.cfg, WithWorkflowWaitClock(clock))
	d.reconcileWorkflowEvents()
	got := f.h.readTask(before.ID + ".md")
	require.Contains(t, got.LastError, "replay saved workflow transition: workflow wait worktree")
	require.NoError(t, before.SetField("last_error", got.LastError))
	want, err := before.Marshal()
	require.NoError(t, err)
	data, err := os.ReadFile(f.path)
	require.NoError(t, err)
	require.Equal(t, want, data, "replay failure must change only last_error")
	data, err = os.ReadFile(journal)
	require.NoError(t, err)
	require.Equal(t, decision, data)
	stored, err := readWorkflowEvent(eventPath)
	require.NoError(t, err)
	require.False(t, stored.Applications[0].Applied)
	require.False(t, d.queued[before.ID])
	key := currentWorkflowWaitKey(before)
	require.Equal(t, clock.Now().Add(time.Second), d.workflowWaitRetries[key])

	require.NoError(t, os.Rename(missing, s.Wait.Worktree))
	receipt, err := d.WorkflowRelease(before.ID, *event.Human)
	require.NoError(t, err)
	require.Equal(t, event.Receipt, receipt)
	require.FileExists(t, journal)
	require.Equal(t, got, f.h.readTask(before.ID+".md"))
	clock.Advance(time.Second)
	d.reconcileWorkflowEvents()
	got = f.h.readTask(before.ID + ".md")
	require.Equal(t, "work", got.Stage)
	require.Empty(t, got.LastError)
	require.Len(t, got.GraphState.WaitHistory, 1)
	require.Equal(t, event.Receipt, got.GraphState.WaitHistory[0].Receipt)
	require.NoFileExists(t, journal)
	require.NotContains(t, d.workflowWaitRetries, key)
	stored, err = readWorkflowEvent(eventPath)
	require.NoError(t, err)
	require.True(t, stored.Applications[0].Applied)
}

func TestWorkflowControlDiscoversLiteralLogsDir(t *testing.T) {
	h := newHarness(t)
	h.cfg.LogsDir = filepath.Join(h.logsDir, "logs[dev]")
	h.cfg.Pipelines["control"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{
		Version: 2, Entry: "first",
		Nodes: []config.WorkflowNode{
			{ID: "first", Type: "wait", Mode: "human"},
			{ID: "second", Type: "wait", Mode: "human"},
			{ID: "done", Type: "end", Status: "done"},
		},
		Edges: []config.WorkflowEdge{
			{From: config.WorkflowPort{Node: "first", Port: "released"}, To: "second"},
			{From: config.WorkflowPort{Node: "second", Port: "released"}, To: "done"},
		},
	}}
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(newWorkflowWaitTestClock()))
	const id = "tst-control"
	path := h.writeTicket(id+".md", h.taskMD(id, "todo", "control"))
	d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
	d.runTicket(t.Context(), id)

	journal := workflowControlPath(h.cfg, id)
	for _, stage := range []string{"first", "second"} {
		parked := h.readTask(id + ".md")
		require.Equal(t, stage, parked.Stage)
		req := eventHumanRequest(&resultFixture{tkt: parked})
		req.RequestID = stage
		_, err := d.WorkflowRelease(id, req)
		require.NoError(t, err)
		require.FileExists(t, journal)
	}
	got := h.readTask(id + ".md")
	require.Equal(t, ticket.StatusDone, got.Status)
	require.Len(t, got.GraphState.WaitHistory, 2)
	d.reconcileControlTransitions()
	require.NoFileExists(t, journal)
}

func TestWorkflowControlUnreadableJournalKeepsWaitPending(t *testing.T) {
	f := workflowEventFixture(t, "human", false)
	journal := workflowControlPath(f.h.cfg, f.tkt.ID)
	require.NoError(t, os.MkdirAll(journal, 0700))
	d := f.d
	before := f.h.readTask(f.tkt.ID + ".md")
	req := eventHumanRequest(f)
	receipt, err := d.WorkflowRelease(f.tkt.ID, req)
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.Nil(t, receipt)
	require.NoFileExists(t, d.workflowEventPath("human", req.RequestID))
	require.DirExists(t, journal)
	require.Equal(t, before, f.h.readTask(f.tkt.ID+".md"))
}

func TestWorkflowControlJournalRemovalFailureRetriesWithoutTicketError(t *testing.T) {
	f := workflowEventFixture(t, "human", false)
	_, err := f.d.WorkflowRelease(f.tkt.ID, eventHumanRequest(f))
	require.NoError(t, err)
	before := f.h.readTask(f.tkt.ID + ".md")
	require.Equal(t, "work", before.Stage)
	journal := workflowControlPath(f.h.cfg, f.tkt.ID)
	require.FileExists(t, journal)
	dir := filepath.Dir(journal)
	require.NoError(t, os.Chmod(dir, 0500))
	t.Cleanup(func() { require.NoError(t, os.Chmod(dir, 0700)) })

	var logs bytes.Buffer
	clock := newWorkflowWaitTestClock()
	d := f.h.newDaemon(f.h.cfg, WithWorkflowWaitClock(clock), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	d.reconcileControlTransitions()
	require.Contains(t, logs.String(), "remove workflow control journal")
	require.Contains(t, logs.String(), journal)
	require.NotContains(t, logs.String(), "replay workflow transition")
	require.True(t, workflowControlPending(f.h.cfg, before.ID))
	require.Equal(t, before, f.h.readTask(before.ID+".md"))
	key := currentWorkflowWaitKey(f.tkt)
	require.Equal(t, clock.Now().Add(time.Second), d.workflowWaitRetries[key])

	require.NoError(t, os.Chmod(dir, 0700))
	d.reconcileControlTransitions()
	require.FileExists(t, journal)
	clock.Advance(time.Second)
	d.reconcileControlTransitions()
	require.NoFileExists(t, journal)
	require.Equal(t, before, f.h.readTask(before.ID+".md"))
	require.NotContains(t, d.workflowWaitRetries, key)
}
