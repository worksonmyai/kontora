package app

import (
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func workflowWaitFixture(t *testing.T) (*config.Config, *memRepo, *spyRuntime, *Service) {
	t.Helper()
	cfg, repo, runtime, svc := workflowFixture(t)
	tkt := repo.tickets["graph-1"].Ticket
	state := tkt.GraphState.Clone()
	state.Version = 2
	state.Wait = &ticket.WorkflowWait{
		ID: "wait-1", Kind: "timer", Phase: "pending", ExecutionID: state.ExecutionID,
		NodeID: tkt.Stage, VisitID: state.VisitID, InvocationID: "waiting-invocation",
		Until:    time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
		Deadline: time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC), Next: "continue here",
	}
	require.NoError(t, tkt.SetField("graph_state", state))
	return cfg, repo, runtime, svc
}

func TestWorkflowWaitPauseAndRetry(t *testing.T) {
	_, repo, runtime, svc := workflowWaitFixture(t)
	before := repo.tickets["graph-1"].Ticket.Clone()
	result, err := svc.SetStatus("graph-1", ticket.StatusPaused)
	require.NoError(t, err, "pending waits are already paused but still need disarming")
	assert.Equal(t, "paused", result.Status)
	paused := repo.tickets["graph-1"].Ticket
	assert.True(t, paused.GraphState.Wait.Disarmed)
	assert.Equal(t, before.GraphState.Revision+1, paused.GraphState.Revision)
	result, err = svc.Retry("graph-1")
	require.NoError(t, err)
	got := repo.tickets["graph-1"].Ticket
	assert.Equal(t, "paused", result.Status)
	assert.Equal(t, ticket.StatusPaused, got.Status)
	assert.Equal(t, before.GraphState.Wait, got.GraphState.Wait)
	assert.Equal(t, before.GraphState.Revision+2, got.GraphState.Revision)
	assert.Equal(t, before.GraphState.LastResult, got.GraphState.LastResult)
	assert.Equal(t, before.GraphState.LoopCounts, got.GraphState.LoopCounts)
	assert.Equal(t, []string{"graph-1"}, runtime.cancelled)
}

func TestWorkflowWaitControlsCannotBypassAuthority(t *testing.T) {
	for _, action := range []string{"todo", "open", "done", "human_review", "init", "skip", "stage", "reentry"} {
		t.Run(action, func(t *testing.T) {
			cfg, repo, runtime, svc := workflowWaitFixture(t)
			before := repo.tickets["graph-1"].Ticket.Clone()
			beforeBytes, err := before.Marshal()
			require.NoError(t, err)
			switch action {
			case "init":
				_, err = svc.Init("graph-1", InitRequest{Status: "todo"})
			case "skip":
				_, err = svc.Skip("graph-1")
			case "stage":
				_, err = svc.SetStage("graph-1", "test")
			case "reentry":
				err = ValidateWorkflowReentry(cfg, before)
			default:
				_, err = svc.SetStatus("graph-1", ticket.Status(action))
			}
			require.ErrorIs(t, err, ErrInvalidState)
			afterBytes, marshalErr := repo.tickets["graph-1"].Ticket.Marshal()
			require.NoError(t, marshalErr)
			assert.Equal(t, beforeBytes, afterBytes)
			assert.Empty(t, repo.saved)
			assert.Empty(t, runtime.enqueued)
		})
	}
}

func TestWorkflowWaitRetryRefusals(t *testing.T) {
	for _, tc := range []struct {
		phase    string
		disarmed bool
		want     string
	}{
		{"probing", true, `workflow wait "wait-1" has unresolved state (phase "probing")`},
		{"recovery_required", true, `workflow wait "wait-1" has unresolved state (phase "recovery_required")`},
		{"unknown", true, `workflow wait "wait-1" has unresolved state (phase "unknown")`},
		{"pending", false, "workflow wait is already armed"},
		{"ready", false, "workflow wait is already armed"},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			_, repo, runtime, svc := workflowWaitFixture(t)
			state := repo.tickets["graph-1"].Ticket.GraphState.Clone()
			state.Wait.Phase, state.Wait.Disarmed = tc.phase, tc.disarmed
			require.NoError(t, repo.tickets["graph-1"].Ticket.SetField("graph_state", state))
			_, err := svc.Retry("graph-1")
			require.ErrorIs(t, err, ErrInvalidState)
			assert.ErrorContains(t, err, tc.want)
			if tc.disarmed {
				assert.ErrorContains(t, err, `"kontora retry graph-1"`)
			}
			assert.Equal(t, state, repo.tickets["graph-1"].Ticket.GraphState)
			assert.Empty(t, repo.saved)
			assert.Empty(t, runtime.enqueued)
		})
	}
}

func TestWorkflowWaitRetryInterruptedContinuation(t *testing.T) {
	for _, kind := range []string{"timer", "check"} {
		t.Run(kind, func(t *testing.T) {
			_, repo, runtime, svc := workflowWaitFixture(t)
			tkt := repo.tickets["graph-1"].Ticket
			state := tkt.GraphState.Clone()
			state.Wait.Kind, state.Wait.Phase = kind, "ready"
			require.NoError(t, tkt.SetField("graph_state", state))
			require.NoError(t, tkt.SetField("invocation_id", "interrupted-continuation"))

			_, err := svc.Retry(tkt.ID)
			require.ErrorIs(t, err, ErrInvalidState)
			require.ErrorContains(t, err, `workflow invocation "interrupted-continuation" is unresolved`)
			assert.ErrorContains(t, err, `"kontora retry graph-1"`)
			assert.Empty(t, repo.saved)
			assert.Empty(t, runtime.enqueued)

			_, err = svc.SetStatus(tkt.ID, ticket.StatusPaused)
			require.NoError(t, err)
			paused := repo.tickets[tkt.ID].Ticket.Clone()
			require.True(t, paused.GraphState.Wait.Disarmed)
			require.Equal(t, "interrupted-continuation", paused.InvocationID)
			_, err = svc.Retry(tkt.ID)
			require.ErrorIs(t, err, ErrInvalidState)
			require.ErrorContains(t, err, `workflow invocation "interrupted-continuation" is unresolved`)
			assert.Equal(t, paused.GraphState, repo.tickets[tkt.ID].Ticket.GraphState)
			assert.Empty(t, runtime.enqueued)
		})
	}
}

func TestWorkflowWaitRetryDeadline(t *testing.T) {
	const pluginKind = "checks/ci"
	for _, tc := range []struct {
		name       string
		kind       string
		deadlineIn time.Duration
		pollCount  int
		probeError string
		refused    bool
	}{
		{name: "failed probe at deadline", kind: pluginKind, pollCount: 2, probeError: "unavailable", refused: true},
		{name: "no probe after deadline", kind: pluginKind, deadlineIn: -time.Minute, refused: true},
		{name: "failed probe before deadline", kind: pluginKind, deadlineIn: time.Minute, pollCount: 1, probeError: "unavailable"},
		{name: "no probe before deadline", kind: pluginKind, deadlineIn: time.Minute},
		{name: "successful probe after deadline", kind: pluginKind, deadlineIn: -time.Minute, pollCount: 1},
		{name: "built-in wait after deadline", kind: "human", deadlineIn: -time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cfg, repo, runtime, svc := workflowWaitFixture(t)
				graph := cfg.Pipelines["graph"].Graph
				graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "gate", Type: "wait", Mode: tc.kind})
				tkt := repo.tickets["graph-1"].Ticket
				state := tkt.GraphState.Clone()
				state.Wait = &ticket.WorkflowWait{
					ID: "gate-wait", Kind: tc.kind, Phase: "pending", ExecutionID: state.ExecutionID,
					NodeID: "gate", VisitID: state.VisitID, Deadline: time.Now().Add(tc.deadlineIn).UTC(),
					Disarmed: true, PollCount: tc.pollCount, ProbeError: tc.probeError,
				}
				require.NoError(t, tkt.SetField("stage", "gate"))
				require.NoError(t, tkt.SetField("graph_state", state))
				lastError := tkt.LastError

				result, err := svc.Retry(tkt.ID)
				got := repo.tickets[tkt.ID].Ticket
				if tc.refused {
					require.ErrorIs(t, err, ErrInvalidState)
					assert.ErrorContains(t, err, "deadline")
					assert.ErrorContains(t, err, "workflow-restart")
					assert.Empty(t, repo.saved)
					assert.Empty(t, runtime.enqueued)
					assert.Equal(t, state, got.GraphState)
					assert.Equal(t, lastError, got.LastError)
					return
				}
				require.NoError(t, err)
				assert.Equal(t, "paused", result.Status)
				assert.Equal(t, state.Revision+1, got.GraphState.Revision)
				wantWait := state.Wait.Clone()
				wantWait.Disarmed = false
				assert.Equal(t, wantWait, got.GraphState.Wait)
			})
		})
	}
}

func TestWorkflowWaitRetryDeliveryCommit(t *testing.T) {
	const delivery = `{"repo":"github.com/owner/repo","commit_source":"delivery"}`
	const head = `{"repo":"github.com/owner/repo","commit_source":"head"}`
	for _, tc := range []struct {
		name, settings, commit string
		marked, refused        bool
	}{
		{name: "older delivery wait without commit", settings: delivery, refused: true},
		{name: "delivery requirement survives definition edit", settings: head, marked: true, refused: true},
		{name: "frozen delivery commit", settings: delivery, marked: true, commit: "030b3b4d65d938d49f527f56458c2c956d0452e3"},
		{name: "head wait without descriptor requiring commit", settings: head},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, repo, runtime, svc := workflowWaitFixture(t)
			graph := cfg.Pipelines["graph"].Graph
			graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "gate", Type: "wait", Mode: "github/checks", With: []byte(tc.settings)})
			tkt := repo.tickets["graph-1"].Ticket
			state := tkt.GraphState.Clone()
			state.Wait = &ticket.WorkflowWait{
				ID: "gate-wait", NodeID: "gate", Kind: "github/checks", Phase: "pending", ExecutionID: state.ExecutionID,
				VisitID: state.VisitID, Disarmed: true, Worktree: "/worktree", RequiredCommit: tc.commit, DeliveryCommitRequired: tc.marked,
			}
			require.NoError(t, tkt.SetField("stage", "gate"))
			require.NoError(t, tkt.SetField("graph_state", state))
			require.NoError(t, tkt.SetField("last_error", "invalid delivery report"))

			result, err := svc.Retry(tkt.ID)
			got := repo.tickets[tkt.ID].Ticket
			if tc.refused {
				require.ErrorIs(t, err, ErrInvalidState)
				assert.ErrorContains(t, err, "workflow-restart")
				assert.Equal(t, state, got.GraphState)
				assert.Equal(t, "invalid delivery report", got.LastError)
				assert.Empty(t, repo.saved)
				assert.Empty(t, runtime.enqueued)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "paused", result.Status)
			assert.False(t, got.GraphState.Wait.Disarmed)
			assert.Equal(t, tc.commit, got.GraphState.Wait.RequiredCommit)
		})
	}
}

func TestWorkflowReadyContinuationReentry(t *testing.T) {
	cfg, repo, _, svc := workflowWaitFixture(t)
	tkt := repo.tickets["graph-1"].Ticket
	state := tkt.GraphState.Clone()
	state.Wait.Phase, state.Continuation = "ready", true
	require.NoError(t, tkt.SetField("graph_state", state))
	require.NoError(t, ValidateWorkflowReentry(cfg, tkt))
	_, err := svc.SetStatus("graph-1", ticket.StatusTodo)
	require.ErrorIs(t, err, ErrInvalidState, "a move is not a wait release")
	_, err = svc.SetStatus("graph-1", ticket.StatusPaused)
	require.NoError(t, err)
	require.ErrorIs(t, ValidateWorkflowReentry(cfg, repo.tickets["graph-1"].Ticket), ErrInvalidState)
	result, err := svc.Retry("graph-1")
	require.NoError(t, err)
	assert.Equal(t, "todo", result.Status)
	got := repo.tickets["graph-1"].Ticket
	assert.True(t, got.GraphState.Continuation)
	assert.Equal(t, "ready", got.GraphState.Wait.Phase)
	assert.Equal(t, "wait-1", got.GraphState.Wait.ID)
	assert.False(t, got.GraphState.Wait.Disarmed)
}

func TestWorkflowWaitCancellationInvalidatesAuthority(t *testing.T) {
	_, repo, runtime, svc := workflowWaitFixture(t)
	before := repo.tickets["graph-1"].Ticket.Clone()
	_, err := svc.SetStatus("graph-1", ticket.StatusCancelled)
	require.NoError(t, err)
	got := repo.tickets["graph-1"].Ticket
	assert.Nil(t, got.GraphState.Wait)
	assert.Nil(t, got.GraphState.Wake)
	assert.False(t, got.GraphState.Continuation)
	require.Len(t, got.GraphState.WaitHistory, 1)
	assert.Equal(t, *before.GraphState.Wait, got.GraphState.WaitHistory[0])
	assert.Equal(t, before.GraphState.Revision+1, got.GraphState.Revision)
	assert.Equal(t, []string{"graph-1"}, runtime.cancelled)
}

func TestWorkflowWaitRetryIdentityGuards(t *testing.T) {
	for _, tc := range []struct{ change, want string }{
		{"version", "invalid workflow wait identity"},
		{"execution", "invalid workflow wait identity"},
		{"visit", "invalid workflow wait identity"},
		{"node", "invalid workflow wait identity"},
		{"overflow", "graph revision overflow"},
		{"invocation", `workflow invocation "unrecovered" is unresolved`},
	} {
		t.Run(tc.change, func(t *testing.T) {
			_, repo, runtime, svc := workflowWaitFixture(t)
			tkt := repo.tickets["graph-1"].Ticket
			state := tkt.GraphState.Clone()
			switch tc.change {
			case "version":
				state.Version = 1
			case "execution":
				state.Wait.ExecutionID = "stale"
			case "visit":
				state.Wait.VisitID = "stale"
			case "node":
				state.Wait.NodeID = "test"
			case "overflow":
				state.Revision = math.MaxUint64
			case "invocation":
				require.NoError(t, tkt.SetField("invocation_id", "unrecovered"))
			}
			require.NoError(t, tkt.SetField("graph_state", state))
			_, err := svc.Retry("graph-1")
			require.ErrorIs(t, err, ErrInvalidState)
			assert.ErrorContains(t, err, tc.want)
			assert.Equal(t, state, repo.tickets[tkt.ID].Ticket.GraphState)
			assert.Empty(t, repo.saved)
			assert.Empty(t, runtime.enqueued)
		})
	}
}

func TestWorkflowWaitControlNodeRetry(t *testing.T) {
	cfg, repo, _, svc := workflowWaitFixture(t)
	cfg.Pipelines["graph"].Graph.Nodes = append(cfg.Pipelines["graph"].Graph.Nodes, config.WorkflowNode{ID: "gate", Type: "wait", Mode: "human"})
	tkt := repo.tickets["graph-1"].Ticket
	state := tkt.GraphState.Clone()
	state.Wait.NodeID, state.Wait.Kind, state.Wait.Disarmed = "gate", "human", true
	// An entry control wait has no executable node visit yet.
	state.Visit, state.VisitID, state.Wait.VisitID = 0, "", ""
	require.NoError(t, tkt.SetField("stage", "gate"))
	require.NoError(t, tkt.SetField("graph_state", state))
	_, err := svc.Retry("graph-1")
	require.NoError(t, err)
	assert.Equal(t, ticket.StatusPaused, repo.tickets["graph-1"].Ticket.Status)
	assert.False(t, repo.tickets["graph-1"].Ticket.GraphState.Wait.Disarmed)
}
