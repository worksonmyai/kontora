package app

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/testutil"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestBugHuntAppParentChangesRejectRunningChild(t *testing.T) {
	repo := newMemRepo()
	repo.add("epic-a", "---\nid: epic-a\nkind: epic\nstatus: in_progress\n---\n# Epic A\n")
	repo.add("epic-b", "---\nid: epic-b\nkind: epic\nstatus: open\n---\n# Epic B\n")
	repo.add("child-a", "---\nid: child-a\nparent: epic-a\nstatus: wait_for_data\nrunning_status: wait_for_data\nkontora: true\n---\n# Child A\n")
	svc := New(Static(testCfg()), repo, &spyRuntime{})
	_, err := svc.SetParent("child-a", "epic-a")
	require.NoError(t, err, "repeating a parent is a no-op")
	_, err = svc.SetParent("child-a", "epic-b")
	require.ErrorIs(t, err, ErrInvalidState)
	_, err = svc.ClearParent("child-a")
	require.ErrorIs(t, err, ErrInvalidState)
	require.Empty(t, repo.saved)
	require.NoError(t, repo.tickets["child-a"].Ticket.SetField("status", string(ticket.StatusPaused)))
	_, err = svc.SetParent("child-a", "epic-b")
	require.NoError(t, err)
	require.Equal(t, "epic-b", repo.tickets["child-a"].Ticket.Parent)
}

func TestBugHuntAppRetryPausedArmedContinuation(t *testing.T) {
	_, repo, runtime, svc := workflowWaitFixture(t)
	tk := repo.tickets["graph-1"].Ticket
	state := tk.GraphState.Clone()
	state.Wait.Phase, state.Continuation = "ready", true
	require.NoError(t, tk.SetField("graph_state", state))
	result, err := svc.Retry(tk.ID)
	require.NoError(t, err)
	require.Equal(t, string(ticket.StatusTodo), result.Status)
	got := repo.tickets[tk.ID].Ticket.GraphState
	require.Equal(t, state.Wait, got.Wait)
	require.True(t, got.Continuation)
	require.Equal(t, state.Revision+1, got.Revision)
	require.Equal(t, []string{tk.ID}, runtime.enqueued)
}

func TestBugHuntAppRetargetPlansAllChildrenBeforeSaving(t *testing.T) {
	path := testutil.InitRepo(t)
	cfg := epicTestCfg(path)
	cfg.Pipelines["commit-no-push"] = config.PipelineDefinition{}
	repo := newMemRepo()
	repo.add("epic-a", fmt.Sprintf("---\nid: epic-a\nkind: epic\nepic_execution: agent\nstatus: paused\nkontora: true\npath: %q\n---\n# Epic\n", path))
	repo.add("child-a", fmt.Sprintf("---\nid: child-a\nparent: epic-a\nstatus: open\npipeline: default\npath: %q\n---\n# Child A\n", path))
	repo.add("child-b", fmt.Sprintf("---\nid: child-b\nparent: epic-a\nstatus: open\npipeline: default\nkontora: true\npath: %q\n---\n# Child B\n", path))
	runtime := &spyRuntime{}
	svc := New(Static(cfg), repo, runtime)
	_, err := svc.Retry("epic-a")
	require.ErrorContains(t, err, "has no stages")
	require.Empty(t, repo.saved)
	require.Empty(t, runtime.enqueued)
	require.Equal(t, "default", repo.tickets["child-a"].Ticket.Pipeline)
}
