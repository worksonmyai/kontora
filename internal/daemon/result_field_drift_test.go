package daemon

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func fieldDriftFixture(t *testing.T, transition bool) *resultFixture {
	t.Helper()
	f := newWorkflowRecoveryFixture(t)
	g := f.h.cfg.Pipelines[f.tkt.Pipeline].Graph
	selectWorkflowPriority(g)
	saveWorkflowPriority(t, f.tkt, "urgent")
	state := f.tkt.GraphState.Clone()
	var err error
	state.TicketFields, err = config.CaptureWorkflowFields(g, f.tkt)
	require.NoError(t, err)
	state.DefinitionFingerprint, err = workflowFingerprint(f.h.cfg, f.tkt, g)
	require.NoError(t, err)
	require.NoError(t, f.tkt.SetField("graph_state", state))
	f.rec.GraphBefore = state.Clone()
	f.rec.Invocation.DefinitionFingerprint = state.DefinitionFingerprint
	f.rec.RunnerTermination = process.TerminationProcessGroupGone
	f.write(t)
	if transition {
		after := f.tkt.Clone()
		next := state.Clone()
		next.Revision++
		require.NoError(t, after.SetField("graph_state", next))
		require.NoError(t, after.SetField("status", "todo"))
		require.NoError(t, after.SetField("history", []ticket.HistoryEntry{{InvocationID: f.rec.Invocation.ID, Stage: f.tkt.Stage, Summary: "completed once"}}))
		require.NoError(t, persistTransition(f.h.cfg, f.rec, after))
	} else {
		require.NoError(t, saveExecution(f.h.cfg, f.rec))
	}
	return f
}

func TestResultTransitionFieldContractRestored(t *testing.T) {
	f := fieldDriftFixture(t, true)
	g := f.h.cfg.Pipelines[f.tkt.Pipeline].Graph
	f.d.journalRunner = true
	g.TicketFields = nil
	for range 2 {
		got := f.reconcile(t)
		require.Equal(t, ticket.StatusPaused, got.Status)
		require.Contains(t, got.LastError, "route")
		require.Empty(t, got.History)
		require.Equal(t, f.rec.GraphBefore, got.GraphState)
		saved, err := loadExecution(f.h.cfg, got.ID)
		require.NoError(t, err)
		require.Equal(t, "transition", saved.Phase)
		require.Equal(t, f.rec.Transition, saved.Transition)
	}
	selectWorkflowPriority(g)
	f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
	require.ErrorContains(t, f.d.RetryTicket(f.tkt.ID), "previous invocation journal")
	got := f.reconcile(t)
	require.Equal(t, ticket.StatusTodo, got.Status)
	require.Empty(t, got.InvocationID)
	require.Empty(t, got.LastError)
	require.Equal(t, f.rec.Transition.GraphState, got.GraphState)
	require.Equal(t, []ticket.HistoryEntry{f.rec.Transition.History}, got.History)
	require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
}

func TestResultFieldSnapshotParking(t *testing.T) {
	for _, mode := range []string{"running", "transition", "journal alias missing", "replacement visit"} {
		t.Run(mode, func(t *testing.T) {
			f := fieldDriftFixture(t, mode == "transition")
			f.d.journalRunner = mode == "transition"
			state := f.tkt.GraphState.Clone()
			if mode == "journal alias missing" {
				f.rec.GraphBefore.TicketFields = nil
				require.NoError(t, saveExecution(f.h.cfg, f.rec))
			} else {
				state.TicketFields = nil
			}
			if mode == "replacement visit" {
				state.VisitID = "other"
			}
			require.NoError(t, f.tkt.SetField("graph_state", state))
			f.write(t)
			require.False(t, executionMatches(f.tkt, f.rec))
			got := f.reconcile(t)
			require.Empty(t, got.History)
			require.Equal(t, state, got.GraphState)
			require.Equal(t, f.rec.Invocation.ID, got.InvocationID)
			if mode == "replacement visit" {
				require.True(t, got.IsRunning())
				return
			}
			require.Equal(t, ticket.StatusPaused, got.Status)
			require.Contains(t, got.LastError, "ticket field")
			saved, err := loadExecution(f.h.cfg, got.ID)
			require.NoError(t, err)
			require.Equal(t, "recovery_required", saved.Phase)
			require.False(t, executionLifecycleMatches(got, saved))
		})
	}
}
