package daemon

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/tmux"
	"github.com/worksonmyai/kontora/internal/web"
)

func workflowActionFixture(t *testing.T) *resultFixture {
	t.Helper()
	f := newWorkflowRecoveryFixture(t)
	graph := &config.WorkflowGraph{Version: 2, Entry: "step2", Nodes: []config.WorkflowNode{
		{ID: "step2", Type: "agent", Stage: "step1", Agent: "agent1"},
		{ID: "review-loop", Type: "loop", Max: 3},
		{ID: "stop", Type: "end", Status: "paused"},
	}, Edges: []config.WorkflowEdge{
		{From: config.WorkflowPort{Node: "step2", Port: "complete"}, To: "review-loop"},
		{From: config.WorkflowPort{Node: "step2", Port: "failed"}, To: "stop"},
		{From: config.WorkflowPort{Node: "review-loop", Port: "repeat"}, To: "step2"},
		{From: config.WorkflowPort{Node: "review-loop", Port: "exhausted"}, To: "stop"},
	}}
	f.h.cfg.Pipelines[f.tkt.Pipeline] = config.PipelineDefinition{Graph: graph}
	fingerprint, err := workflowFingerprint(f.h.cfg, f.tkt, graph)
	require.NoError(t, err)
	state := f.tkt.GraphState.Clone()
	state.DefinitionFingerprint = fingerprint
	state.VisitID = state.ExecutionID + ".4"
	require.NoError(t, f.tkt.SetField("graph_state", state))
	require.NoError(t, f.tkt.SetField("status", "paused"))
	f.rec.GraphBefore = state.Clone()
	f.rec.Invocation.DefinitionFingerprint = fingerprint
	f.rec.Invocation.NodeVisitID = state.VisitID
	f.rec.Phase = "recovery_required"
	f.write(t)
	require.NoError(t, saveExecution(f.h.cfg, f.rec))
	f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
	return f
}

func TestWorkflowRetryInterruptedInvocation(t *testing.T) {
	for _, action := range []struct {
		name       string
		from, want ticket.Status
		call       func(*Daemon, string) error
	}{
		{"retry", ticket.StatusPaused, ticket.StatusTodo, (*Daemon).RetryTicket},
		{"run", ticket.StatusOpen, ticket.StatusTodo, (*Daemon).RunTicket},
		{"init todo", ticket.StatusOpen, ticket.StatusTodo, func(d *Daemon, id string) error {
			return d.InitTicket(id, web.InitTicketRequest{Status: "todo"})
		}},
		{"init open", ticket.StatusOpen, ticket.StatusOpen, func(d *Daemon, id string) error {
			return d.InitTicket(id, web.InitTicketRequest{Status: "open"})
		}},
		{"prepare transfer", ticket.StatusOpen, ticket.StatusOpen, func(d *Daemon, id string) error {
			packet := web.TransferPacket{Request: web.TransferRequest{ID: id, Source: "primary", Destination: transferLaptop, InvocationID: "inv-result"}}
			if _, err := d.PeerTransfer(t.Context(), transferLaptop, "prepare", packet); err != nil {
				return err
			}
			packet.Request.InvocationID = ""
			_, err := d.PeerTransfer(t.Context(), transferLaptop, "snapshot", packet)
			return err
		}},
		{"move todo", ticket.StatusOpen, ticket.StatusTodo, func(d *Daemon, id string) error {
			return d.MoveTicket(id, "todo")
		}},
	} {
		for _, change := range []string{"stopped invocation", "unconfirmed stop", "stale execution", "stale revision", "replacement invocation", "live invocation"} {
			t.Run(action.name+"/"+change, func(t *testing.T) {
				f := workflowActionFixture(t)
				f.d.reserveRecoveredExecutionLocked(f.tkt)
				f.rec.RunnerTermination = process.TerminationProcessGroupGone
				require.NoError(t, f.tkt.SetField("status", string(action.from)))
				state := f.tkt.GraphState.Clone()
				if strings.HasPrefix(action.name, "init ") {
					graph := f.h.cfg.Pipelines[f.tkt.Pipeline].Graph
					graph.Entry = "prepare"
					graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "prepare", Type: "agent", Stage: "step1", Agent: "agent1"})
					graph.Edges = append(graph.Edges, config.WorkflowEdge{From: config.WorkflowPort{Node: "prepare", Port: "complete"}, To: f.tkt.Stage})
					fingerprint, err := workflowFingerprint(f.h.cfg, f.tkt, graph)
					require.NoError(t, err)
					state.DefinitionFingerprint = fingerprint
					f.rec.GraphBefore = state.Clone()
					f.rec.Invocation.DefinitionFingerprint = fingerprint
				}
				switch change {
				case "unconfirmed stop":
					f.rec.RunnerTermination = process.TerminationUnknown
				case "stale execution":
					state.ExecutionID = "replacement-execution"
				case "stale revision":
					state.Revision++
				case "replacement invocation":
					require.NoError(t, f.tkt.SetField("invocation_id", "replacement"))
				case "live invocation":
					delete(f.d.recoveredReservations, f.tkt.ID)
				}
				require.NoError(t, f.tkt.SetField("graph_state", state))
				f.write(t)
				require.NoError(t, saveExecution(f.h.cfg, f.rec))
				before, err := os.ReadFile(f.path)
				require.NoError(t, err)
				if action.name == "run" {
					journalPath := executionPath(f.h.cfg, f.tkt.ID)
					journal, err := os.ReadFile(journalPath)
					require.NoError(t, err)
					info, err := f.d.GetTicketDetail(f.tkt.ID)
					require.NoError(t, err)
					require.NotNil(t, info.RunPreview)
					if change == "stopped invocation" {
						assert.Empty(t, info.RunPreview.Error)
						assert.Equal(t, []string{f.tkt.Stage}, info.RunPreview.Stages)
					} else {
						assert.NotEmpty(t, info.RunPreview.Error)
					}
					after, err := os.ReadFile(f.path)
					require.NoError(t, err)
					assert.Equal(t, before, after)
					afterJournal, err := os.ReadFile(journalPath)
					require.NoError(t, err)
					assert.Equal(t, journal, afterJournal)
				}
				err = action.call(f.d, f.tkt.ID)
				if change != "stopped invocation" {
					require.ErrorIs(t, err, web.ErrInvalidState)
					if change == "unconfirmed stop" {
						require.ErrorContains(t, err, "previous workflow invocation is not confirmed stopped")
					}
					after, err := os.ReadFile(f.path)
					require.NoError(t, err)
					assert.Equal(t, before, after)
					assert.Equal(t, 1, f.d.sem.used)
					assert.Empty(t, f.d.queued)
					require.FileExists(t, executionPath(f.h.cfg, f.tkt.ID))
					return
				}
				require.NoError(t, err)
				got := f.h.readTask(f.tkt.ID + ".md")
				assert.Equal(t, f.tkt.Stage, got.Stage)
				assert.Equal(t, state.ExecutionID, got.GraphState.ExecutionID)
				assert.Equal(t, state.VisitID, got.GraphState.VisitID)
				assert.Equal(t, state.LoopCounts, got.GraphState.LoopCounts)
				assert.Equal(t, action.want, got.Status)
				assert.Empty(t, got.InvocationID)
				assert.Empty(t, got.LastError)
				assert.Empty(t, f.d.runningBranches)
				assert.Empty(t, f.d.recoveredReservations)
				assert.Zero(t, f.d.sem.used)
				assert.Equal(t, action.want == ticket.StatusTodo, f.d.queued[got.ID])
				require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
			})
		}
	}
}

func TestWorkflowMoveToTodoReturnsRunInputError(t *testing.T) {
	f := workflowActionFixture(t)
	definition := f.h.cfg.Pipelines[f.tkt.Pipeline]
	definition.Inputs = []config.InputDefinition{{ID: "issue", Type: config.InputText, Required: true}}
	f.h.cfg.Pipelines[f.tkt.Pipeline] = definition
	f.rec.RunnerTermination = process.TerminationProcessGroupGone
	require.NoError(t, saveExecution(f.h.cfg, f.rec))
	require.NoError(t, f.tkt.SetField("status", "open"))
	f.write(t)

	err := f.d.MoveTicket(f.tkt.ID, "todo")
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.ErrorContains(t, err, `requires input "issue"`)
	got := f.h.readTask(f.tkt.ID + ".md")
	assert.Equal(t, ticket.StatusOpen, got.Status)
	assert.Empty(t, got.InvocationID)
	assert.Empty(t, f.d.queuedIDs())
	require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
}

type failedRecoverySave struct {
	app.MutationRepository
	err error
}

func (r failedRecoverySave) Save(*app.StoredTicket) error { return r.err }

func TestWorkflowOpenRecoveryAcknowledgementReplay(t *testing.T) {
	for _, tc := range []struct {
		name             string
		saved, edit, run bool
	}{
		{name: "save fails before restart"},
		{name: "save fails before Run", run: true},
		{name: "restart after save", saved: true},
		{name: "binding changed before replay", edit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := workflowActionFixture(t)
			require.NoError(t, f.tkt.SetField("status", "open"))
			require.NoError(t, f.tkt.SetField("last_error", "stopped after move"))
			f.rec.RunnerTermination = process.TerminationProcessGroupGone
			f.write(t)
			require.NoError(t, saveExecution(f.h.cfg, f.rec))
			saveErr := errors.New("test ticket save failure")
			err := f.d.withTicketMutation(func(repo app.MutationRepository) error {
				st, err := repo.Get(f.tkt.ID)
				if err != nil {
					return err
				}
				return f.d.settleOpenWorkflowInvocationLocked(f.h.cfg, failedRecoverySave{repo, saveErr}, st, &workflowRunWrite{})
			})
			require.ErrorIs(t, err, saveErr)
			ack, err := loadExecution(f.h.cfg, f.tkt.ID)
			require.NoError(t, err)
			require.Equal(t, "acknowledged", ack.Phase)
			require.Equal(t, ticket.StatusOpen, ack.RecoveryStatus)
			before := f.h.readTask(f.tkt.ID + ".md")
			require.Equal(t, f.rec.Invocation.ID, before.InvocationID)
			if tc.saved {
				require.NoError(t, f.d.installRecoveryAcknowledgement(f.tkt, ack))
				f.write(t)
			} else if tc.edit {
				require.NoError(t, f.tkt.SetField("invocation_id", "replacement-invocation"))
				f.write(t)
			}
			got := f.h.readTask(f.tkt.ID + ".md")
			require.Equal(t, ticket.StatusOpen, got.Status)
			if tc.run {
				info, err := f.d.GetTicketDetail(f.tkt.ID)
				require.NoError(t, err)
				require.NotNil(t, info.RunPreview)
				require.Empty(t, info.RunPreview.Error)
				require.NoError(t, f.d.RunTicket(f.tkt.ID))
				got = f.h.readTask(f.tkt.ID + ".md")
				require.Equal(t, ticket.StatusTodo, got.Status)
			} else {
				got = f.reconcile(t)
				assert.Equal(t, ticket.StatusOpen, got.Status)
			}
			if tc.edit {
				assert.Equal(t, "replacement-invocation", got.InvocationID)
				require.FileExists(t, executionPath(f.h.cfg, got.ID))
				return
			}
			assert.Empty(t, got.InvocationID)
			assert.Empty(t, got.LastError)
			assert.Equal(t, before.GraphState.VisitID, got.GraphState.VisitID)
			assert.Equal(t, before.GraphState.Revision+1, got.GraphState.Revision)
			require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
		})
	}
}

func TestWorkflowRecoveryAcknowledgementReplay(t *testing.T) {
	for _, point := range []string{"before ticket save", "after ticket save", "operator move after save"} {
		t.Run(point, func(t *testing.T) {
			f := workflowActionFixture(t)
			f.rec.Phase = "acknowledged"
			f.rec.HookTermination = "pending"
			f.rec.RecoveryState = f.tkt.GraphState.Clone()
			f.rec.RecoveryState.Revision++
			if point != "before ticket save" {
				require.NoError(t, f.d.installRecoveryAcknowledgement(f.tkt, f.rec))
				if point == "operator move after save" {
					require.NoError(t, f.tkt.SetField("status", "open"))
				}
				f.write(t)
			}
			require.NoError(t, saveExecution(f.h.cfg, f.rec))
			f.d.reserveRecoveredExecutionLocked(f.tkt)
			got := f.reconcile(t)
			assert.Equal(t, f.rec.RecoveryState, got.GraphState)
			if point == "operator move after save" {
				assert.Equal(t, ticket.StatusOpen, got.Status)
			}
			assert.Empty(t, got.InvocationID)
			assert.Empty(t, f.d.runningBranches)
			assert.Zero(t, f.d.sem.used)
			require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
		})
	}
}

func TestWorkflowRestartAction(t *testing.T) {
	for _, tc := range []struct {
		name        string
		interrupted bool
		launch      launchjournal.State
		pendingHook bool
		wantRefusal bool
	}{
		{name: "stopped workflow"},
		{name: "stopped interruption", interrupted: true, launch: launchjournal.Stopped},
		{name: "changed definition after interruption", interrupted: true, launch: launchjournal.Stopped},
		{name: "saved acknowledgement after definition change", interrupted: true, launch: launchjournal.Stopped},
		{name: "unconfirmed interruption", interrupted: true, wantRefusal: true},
		{name: "worktree still reserved", interrupted: true, launch: launchjournal.Intent, wantRefusal: true},
		{name: "hook may still be running", interrupted: true, launch: launchjournal.Stopped, pendingHook: true, wantRefusal: true},
		{name: "terminal entry"},
		{name: "legacy stage without graph state"},
		{name: "deployment entry without a worktree", wantRefusal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := workflowActionFixture(t)
			mode := tc.name
			legacy := mode == "legacy stage without graph state"
			if mode == "changed definition after interruption" || mode == "saved acknowledgement after definition change" {
				f.h.cfg.SystemPrompt += " changed"
			}
			if tc.interrupted {
				f.d.journalRunner = true
				f.d.reserveRecoveredExecutionLocked(f.tkt)
				f.rec.RunnerTermination = process.TerminationWindowGone
				f.rec.PendingHistory = new(ticket.HistoryEntry{
					Stage: f.tkt.Stage, InvocationID: f.rec.Invocation.ID, ExitCode: -1,
				})
				setGraphHistoryProvenance(f.rec.PendingHistory, f.rec)
				if tc.pendingHook {
					f.rec.HookTermination = "pending"
				}
				if mode == "saved acknowledgement after definition change" {
					f.rec.Phase = "acknowledged"
					f.rec.RecoveryState = f.tkt.GraphState.Clone()
					f.rec.RecoveryState.Revision++
				}
				require.NoError(t, saveExecution(f.h.cfg, f.rec))
				if tc.launch != "" {
					j, err := f.d.ticketLaunchJournal()
					require.NoError(t, err)
					require.NoError(t, j.Replace(nil, launchjournal.Record{
						TicketID: f.tkt.ID, Instance: f.d.instanceName, Generation: "test-launch", State: tc.launch,
						Invocation: f.rec.Invocation.ID, Started: executionOf(f.tkt).started,
					}))
				}
			}
			switch mode {
			case "terminal entry":
				f.h.cfg.Pipelines[f.tkt.Pipeline] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "done", Nodes: []config.WorkflowNode{{ID: "done", Type: "end", Status: "done"}}}}
			case "deployment entry without a worktree":
				f.h.cfg.Pipelines[f.tkt.Pipeline] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "ship",
					Nodes: []config.WorkflowNode{{ID: "ship", Type: "wait", Mode: "deployment", Environment: "production"}, {ID: "done", Type: "end", Status: "done"}},
					Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "ship", Port: "released"}, To: "done"}}}}
			}
			if !tc.interrupted {
				require.NoError(t, os.Remove(executionPath(f.h.cfg, f.tkt.ID)))
				require.NoError(t, f.tkt.SetField("invocation_id", ""))
				require.NoError(t, f.tkt.SetField("stage", "stop"))
				state := f.tkt.GraphState.Clone()
				state.Transitions = []ticket.GraphTransition{{From: "review-loop", Port: "exhausted", To: "stop", LoopCount: 3, Revision: 7}}
				require.NoError(t, f.tkt.SetField("graph_state", state))
				if legacy {
					require.NoError(t, f.tkt.SetField("stage", "step1"))
					require.NoError(t, f.tkt.DeleteField("graph_state"))
				}
				f.write(t)
			}
			before := f.h.readTask(f.tkt.ID + ".md")
			err := f.d.WorkflowRestart(f.tkt.ID)
			got := f.h.readTask(f.tkt.ID + ".md")
			if tc.wantRefusal {
				require.ErrorIs(t, err, web.ErrInvalidState)
				assert.Equal(t, before, got)
				if tc.interrupted {
					require.FileExists(t, executionPath(f.h.cfg, got.ID))
					assert.Equal(t, 1, f.d.sem.used)
				} else {
					require.ErrorContains(t, err, "deployment wait requires an existing worktree")
					require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
					assert.Zero(t, f.d.sem.used)
				}
				assert.Empty(t, f.d.queued)
				return
			}
			require.NoError(t, err)
			if legacy {
				assert.Equal(t, "step2", got.Stage)
				assert.Equal(t, ticket.StatusTodo, got.Status)
				assert.Empty(t, got.GraphState.PreviousExecutions)
				return
			}
			assert.NotEqual(t, before.GraphState.ExecutionID, got.GraphState.ExecutionID)
			assert.Empty(t, got.GraphState.LoopCounts)
			if mode == "terminal entry" {
				assert.Equal(t, "done", got.Stage)
				assert.Equal(t, ticket.StatusDone, got.Status)
				assert.NotNil(t, got.CompletedAt)
				assert.Empty(t, f.d.queued)
			} else {
				assert.Equal(t, "step2", got.Stage)
				assert.Equal(t, ticket.StatusTodo, got.Status)
				assert.Equal(t, map[string]string{"step2": "step1"}, got.GraphState.NodeTemplates)
				assert.Equal(t, map[string]int{"review-loop": 3}, got.GraphState.LoopLimits)
			}
			if tc.interrupted {
				assertWorkflowRecoveryHistory(t, f, got)
				assert.Empty(t, got.InvocationID)
				assert.Empty(t, got.LastError)
				assert.Zero(t, f.d.sem.used)
				assert.True(t, f.d.queued[got.ID])
				require.NoFileExists(t, executionPath(f.h.cfg, got.ID))
			} else {
				assert.Equal(t, before.History, got.History)
			}
			assert.Equal(t, before.Branch, got.Branch)
			require.Len(t, got.GraphState.PreviousExecutions, 1)
			assert.Equal(t, before.GraphState.Transitions, got.GraphState.PreviousExecutions[0].Transitions)
			assert.NotEqual(t, graphLogPath(f.h.cfg, before), graphLogPath(f.h.cfg, got))
		})
	}
}

func TestWorkflowRetryRefusesLegacyStage(t *testing.T) {
	f := workflowActionFixture(t)
	require.NoError(t, os.Remove(executionPath(f.h.cfg, f.tkt.ID)))
	require.NoError(t, f.tkt.DeleteField("invocation_id"))
	require.NoError(t, f.tkt.DeleteField("graph_state"))
	require.NoError(t, f.tkt.SetField("stage", "step1"))
	f.write(t)

	err := f.d.RetryTicket(f.tkt.ID)
	require.ErrorIs(t, err, web.ErrInvalidState)
	assert.ErrorContains(t, err, `a new graph workflow must start at entry "step2"; saved stage is "step1"; use workflow-restart`)
	assert.Equal(t, ticket.StatusPaused, f.h.readTask(f.tkt.ID+".md").Status)
	assert.False(t, f.d.queued[f.tkt.ID])
}

func TestWorkflowControlsAdoptPreviousInstanceClaim(t *testing.T) {
	const previous = "previous-name"
	for _, control := range []struct {
		name string
		run  func(*Daemon, string) error
	}{
		{"retry", (*Daemon).RetryTicket},
		{"restart", (*Daemon).WorkflowRestart},
	} {
		for _, tc := range []struct {
			name, merge string
			edit        func(*launchjournal.Record)
			adopt       bool
		}{
			{name: "stopped launch", adopt: true},
			{name: "stopped unlaunched claim", adopt: true, edit: func(r *launchjournal.Record) {
				r.ClaimOwner, r.ClaimStarted = r.Instance, r.Started
				r.Instance, r.Started, r.Invocation = "", "", ""
			}},
			{name: "ready launch", edit: func(r *launchjournal.Record) {
				r.State = launchjournal.Ready
				r.Window = tmux.WindowIdentity{SocketPath: "/tmp/socket", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
			}},
			{name: "different instance", edit: func(r *launchjournal.Record) { r.Instance = "third-name" }},
			{name: "different start time", edit: func(r *launchjournal.Record) { r.Started = "2026-01-01T02:00:00Z" }},
			{name: "supervisor launch", edit: func(r *launchjournal.Record) { r.Supervisor = true }},
			{name: "poll launch", edit: func(r *launchjournal.Record) { r.Poll = "poll" }},
			{name: "condition launch", edit: func(r *launchjournal.Record) { r.Evaluation = "evaluation" }},
			{name: "missing record"},
			{name: "inherited claim", merge: "<<: {claimed_by: previous-name}"},
			{name: "shadowed claim", merge: "<<: {claimed_by: another-owner}\nclaimed_by: previous-name"},
		} {
			t.Run(control.name+"/"+tc.name, func(t *testing.T) {
				f := workflowActionFixture(t)
				id := f.tkt.ID
				require.NoError(t, os.Remove(executionPath(f.h.cfg, id)))
				require.NoError(t, f.tkt.DeleteField("invocation_id"))
				require.NoError(t, f.tkt.SetField("claimed_by", previous))
				if control.name == "restart" {
					require.NoError(t, f.tkt.DeleteField("graph_state"))
					require.NoError(t, f.tkt.SetField("stage", "step1"))
				}
				f.write(t)
				if tc.merge != "" {
					data, err := os.ReadFile(f.path)
					require.NoError(t, err)
					withMerge := strings.Replace(string(data), "claimed_by: previous-name", tc.merge, 1)
					require.NotEqual(t, string(data), withMerge)
					require.NoError(t, os.WriteFile(f.path, []byte(withMerge), 0600))
				}
				if tc.name != "missing record" {
					j, err := f.d.ticketLaunchJournal()
					require.NoError(t, err)
					r := launchjournal.Record{TicketID: id, Instance: previous, Generation: "former-launch",
						State: launchjournal.Stopped, Started: executionOf(f.tkt).started}
					if control.name == "retry" {
						r.Invocation = f.rec.Invocation.ID
					}
					if tc.edit != nil {
						tc.edit(&r)
					}
					require.NoError(t, j.Replace(nil, r))
				}
				before, err := os.ReadFile(f.path)
				require.NoError(t, err)

				err = control.run(f.d, id)
				if !tc.adopt {
					require.ErrorIs(t, err, web.ErrInvalidState)
					after, err := os.ReadFile(f.path)
					require.NoError(t, err)
					assert.Equal(t, before, after)
					assert.False(t, f.d.queued[id])
					return
				}
				require.NoError(t, err)
				got := f.h.readTask(id + ".md")
				assert.Equal(t, ticket.StatusTodo, got.Status)
				assert.Equal(t, "step2", got.Stage)
				assert.True(t, f.d.queued[id])
				after, err := os.ReadFile(f.path)
				require.NoError(t, err)
				assert.NotContains(t, string(after), "claimed_by:")
			})
		}
	}
}

func TestWorkflowControlsRefuseChangedClaimOrExecutionAtSave(t *testing.T) {
	for _, action := range []string{"retry", "restart"} {
		for _, change := range []string{"owner", "started_at", "revision"} {
			t.Run(action+"/"+change, func(t *testing.T) {
				f := workflowActionFixture(t)
				id := f.tkt.ID
				require.NoError(t, os.Remove(executionPath(f.h.cfg, id)))
				require.NoError(t, f.tkt.DeleteField("invocation_id"))
				require.NoError(t, f.tkt.SetField("claimed_by", "previous-name"))
				f.write(t)
				j, err := f.d.ticketLaunchJournal()
				require.NoError(t, err)
				require.NoError(t, j.Replace(nil, launchjournal.Record{TicketID: id, Generation: "former-claim", State: launchjournal.Stopped,
					ClaimOwner: f.tkt.ClaimedBy, ClaimStarted: executionOf(f.tkt).started}))

				write := &workflowRunWrite{retry: action == "retry"}
				ctx := context.WithValue(t.Context(), workflowRunWriteKey{}, write)
				var changed []byte
				prepare := func(repo app.MutationRepository, st *app.StoredTicket) error {
					write.expect(st)
					if err := f.d.prepareWorkflowRunLocked(f.h.cfg, repo, st, write.retry); err != nil {
						return err
					}
					// Simulate a file writer that does not take the board lock.
					other := f.tkt.Clone()
					switch change {
					case "owner":
						require.NoError(t, other.SetField("claimed_by", "another-owner"))
					case "started_at":
						require.NoError(t, other.SetField("started_at", derefTime(other.StartedAt).AddDate(0, 0, 1)))
					case "revision":
						other.GraphState.Revision++
						require.NoError(t, other.SetField("graph_state", other.GraphState))
					}
					changed, err = other.Marshal()
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(f.path, changed, 0600))
					return nil
				}
				if write.retry {
					_, err = f.d.buildServiceContext(ctx).RetryWithSetup(id, prepare)
				} else {
					err = f.d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
						st, err := repo.Get(id)
						if err != nil {
							return err
						}
						if err := prepare(repo, st); err != nil {
							return err
						}
						graph := f.h.cfg.Pipelines[st.Ticket.Pipeline].Graph
						state := &ticket.GraphState{Version: workflowStateVersion(graph), ExecutionID: newSessionID(),
							DefinitionFingerprint: st.Ticket.GraphState.DefinitionFingerprint}
						return f.d.commitWorkflowRestartLocked(f.h.cfg, repo, st, pipeline.AdvanceGraph(graph, "", state, nil))
					})
				}
				require.ErrorIs(t, mapAppError(err), web.ErrInvalidState)
				require.ErrorContains(t, err, "ticket claim or workflow execution changed")
				after, err := os.ReadFile(f.path)
				require.NoError(t, err)
				assert.Equal(t, changed, after)
				assert.False(t, f.d.queued[id])
			})
		}
	}
}

func TestWorkflowUnsupportedAutomation(t *testing.T) {
	for _, action := range []string{"annotate", "claim annotate", "park annotate", "rework"} {
		t.Run(action, func(t *testing.T) {
			f := workflowActionFixture(t)
			status := "open"
			if action == "rework" {
				status = "human_review"
			}
			require.NoError(t, f.tkt.SetField("status", status))
			f.write(t)
			f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
			before := f.h.readTask(f.tkt.ID + ".md")
			var err error
			switch action {
			case "annotate":
				err = f.d.StartPlannotatorAnnotate(f.tkt.ID)
			case "claim annotate":
				_, err = f.d.claimAnnotateSession(f.tkt.ID, func() {})
			case "park annotate":
				err = f.d.parkForAnnotation(f.tkt.ID)
			case "rework":
				err = f.d.transitionToRework(context.Background(), f.tkt.ID, t.TempDir(), "review feedback")
			}
			require.ErrorIs(t, err, web.ErrInvalidState)
			assert.Equal(t, before, f.h.readTask(f.tkt.ID+".md"))
		})
	}
}

// workflowRestartFromFixture is a stopped execution that exhausted its fix
// budget. Approval passes a human gate and a deployment wait.
func workflowRestartFromFixture(t *testing.T) *resultFixture {
	t.Helper()
	f := workflowActionFixture(t)
	graph := fixReviewGraph()
	graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "gate", Type: "wait", Mode: "human"},
		config.WorkflowNode{ID: "ship", Type: "wait", Mode: "deployment", Environment: "production"})
	graph.Edges[4].To = "gate" // approved.true
	graph.Edges = append(graph.Edges, config.WorkflowEdge{From: config.WorkflowPort{Node: "gate", Port: "released"}, To: "ship"},
		config.WorkflowEdge{From: config.WorkflowPort{Node: "ship", Port: "released"}, To: "accept"})
	f.h.cfg.Pipelines[f.tkt.Pipeline] = config.PipelineDefinition{Graph: graph}
	fingerprint, err := workflowFingerprint(f.h.cfg, f.tkt, graph)
	require.NoError(t, err)
	require.NoError(t, os.Remove(executionPath(f.h.cfg, f.tkt.ID)))
	require.NoError(t, f.tkt.SetField("invocation_id", ""))
	require.NoError(t, f.tkt.SetField("stage", "stop"))
	require.NoError(t, f.tkt.SetField("graph_state", &ticket.GraphState{Version: 2, ExecutionID: "old-execution", Revision: 9,
		DefinitionFingerprint: fingerprint, Visit: 4, VisitID: "old-execution.4", LoopCounts: map[string]int{"fix-budget": 1},
		Transitions: []ticket.GraphTransition{{From: "fix-budget", Port: "exhausted", To: "stop", LoopCount: 1, Revision: 9}}}))
	f.write(t)
	f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
	return f
}

func TestWorkflowRestartFrom(t *testing.T) {
	for _, tc := range []struct {
		name, node   string
		setup        func(t *testing.T, f *resultFixture)
		previewFails bool
		warnings     []string
		afterPreview func(t *testing.T, f *resultFixture)
		token        string
		want         string
		check        func(t *testing.T, f *resultFixture, got *ticket.Ticket)
	}{
		{name: "agent after exhaustion", node: "fix-review", check: func(t *testing.T, f *resultFixture, got *ticket.Ticket) {
			assert.Equal(t, "fix-review", got.Stage)
			assert.Equal(t, ticket.StatusTodo, got.Status)
			assert.Equal(t, uint64(1), got.GraphState.Visit)
			assert.Empty(t, got.GraphState.LoopCounts)
			assert.Empty(t, got.GraphState.Transitions)
			assert.True(t, f.d.queued[got.ID])
		}},
		{name: "loop spends a fresh repeat", node: "fix-budget", check: func(t *testing.T, _ *resultFixture, got *ticket.Ticket) {
			assert.Equal(t, "fix-review", got.Stage)
			assert.Equal(t, map[string]int{"fix-budget": 1}, got.GraphState.LoopCounts)
		}},
		{name: "human wait", node: "gate", check: func(t *testing.T, f *resultFixture, got *ticket.Ticket) {
			assert.Equal(t, "gate", got.Stage)
			assert.Equal(t, ticket.StatusPaused, got.Status)
			require.NotNil(t, got.GraphState.Wait)
			assert.Equal(t, "human", got.GraphState.Wait.Kind)
			assert.Equal(t, got.GraphState.ExecutionID, got.GraphState.Wait.ExecutionID)
			assert.False(t, f.d.queued[got.ID])
		}},
		{name: "previous handoff starts without one", node: "fix-budget", setup: func(_ *testing.T, f *resultFixture) {
			f.h.cfg.Pipelines[f.tkt.Pipeline].Graph.Nodes[4].Handoff = config.WorkflowHandoffPrevious
		}, warnings: []string{"fix-review uses handoff: previous, but a restarted execution has no earlier node output, so it runs without a handoff."},
			check: func(t *testing.T, _ *resultFixture, got *ticket.Ticket) {
				assert.Equal(t, "fix-review", got.Stage)
				assert.Nil(t, got.GraphState.Handoff)
			}},
		{name: "deployment wait without a worktree", node: "ship", previewFails: true, want: "deployment wait requires an existing worktree"},
		{name: "condition", node: "approved", want: "needs a predecessor result"},
		{name: "end", node: "stop", want: "an end node cannot start"},
		{name: "unknown node", node: "missing", want: "unknown workflow node"},
		{name: "stale token", node: "fix-review", token: "stale", want: "preview the restart again"},
		{name: "config reload after preview", node: "fix-review", afterPreview: func(_ *testing.T, f *resultFixture) {
			f.h.cfg.RuntimeRevision = f.d.configRevision(f.h.cfg) + 1
		}, want: "preview the restart again"},
		{name: "ticket edited after preview", node: "fix-review", afterPreview: func(t *testing.T, f *resultFixture) {
			require.NoError(t, f.tkt.SetField("agent", "agent2"))
			f.write(t)
		}, want: "preview the restart again"},
		{name: "active wait", node: "fix-review", setup: func(t *testing.T, f *resultFixture) {
			state := f.tkt.GraphState.Clone()
			state.Wait = &ticket.WorkflowWait{ID: "wait-1", Kind: "human", Phase: "pending", ExecutionID: state.ExecutionID, NodeID: "gate"}
			require.NoError(t, f.tkt.SetField("graph_state", state))
		}, want: "owns the next transition"},
		{name: "continuation", node: "fix-review", setup: func(t *testing.T, f *resultFixture) {
			state := f.tkt.GraphState.Clone()
			state.Continuation = true
			require.NoError(t, f.tkt.SetField("graph_state", state))
		}, want: "owns the next transition"},
		{name: "plugin poll", node: "fix-review", setup: func(_ *testing.T, f *resultFixture) {
			f.d.workflowPluginPolls[f.tkt.ID] = &pluginWaitPoll{cancel: func() {}}
		}, want: "probe to stop"},
		{name: "interrupted invocation", node: "fix-review", setup: func(t *testing.T, f *resultFixture) {
			require.NoError(t, saveExecution(f.h.cfg, f.rec))
		}, want: "use Restart at entry to check the previous run"},
		{name: "foreign claim", node: "fix-review", setup: func(t *testing.T, f *resultFixture) {
			require.NoError(t, f.tkt.SetField("claimed_by", "other-instance"))
		}, want: "claimed by another owner"},
		{name: "blocked by dependency", node: "fix-review", setup: func(t *testing.T, f *resultFixture) {
			path := f.h.writeTicket("tst-dep.md", f.h.taskMD("tst-dep", "open", ""))
			f.d.installTicketLocked("tst-dep", newTicketState(f.h.readTask("tst-dep.md"), path))
			require.NoError(t, f.tkt.SetField("deps", []string{"tst-dep"}))
		}, previewFails: true, want: "blocked by dependencies"},
		{name: "no saved execution", node: "fix-review", setup: func(t *testing.T, f *resultFixture) {
			require.NoError(t, f.tkt.DeleteField("graph_state"))
		}, want: "restart at entry instead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := workflowRestartFromFixture(t)
			if tc.setup != nil {
				tc.setup(t, f)
				f.write(t)
				f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
			}
			before := f.h.readTask(f.tkt.ID + ".md")
			preview, err := f.d.WorkflowRestartPreview(f.tkt.ID, tc.node)
			assert.Equal(t, before, f.h.readTask(f.tkt.ID+".md"), "preview writes nothing")
			if tc.previewFails {
				require.Error(t, err, "the preview refuses what apply would refuse")
			}
			if err == nil {
				assert.Equal(t, tc.warnings, preview.Warnings)
				token := preview.PreviewToken
				if tc.token != "" {
					token = tc.token
				}
				if tc.afterPreview != nil {
					tc.afterPreview(t, f)
					before = f.h.readTask(f.tkt.ID + ".md")
				}
				_, err = f.d.WorkflowRestartFrom(f.tkt.ID, web.WorkflowRestartFromRequest{Node: tc.node, PreviewToken: token})
			}
			got := f.h.readTask(f.tkt.ID + ".md")
			if tc.want != "" {
				require.ErrorIs(t, err, web.ErrInvalidState)
				assert.ErrorContains(t, err, tc.want)
				assert.Equal(t, before, got)
				assert.False(t, f.d.queued[got.ID])
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.node, got.GraphState.StartNode)
			assert.NotEqual(t, before.GraphState.ExecutionID, got.GraphState.ExecutionID)
			assert.Equal(t, before.History, got.History)
			assert.Equal(t, before.Branch, got.Branch)
			require.Len(t, got.GraphState.PreviousExecutions, 1)
			assert.Equal(t, "old-execution", got.GraphState.PreviousExecutions[0].ExecutionID)
			assert.Equal(t, before.GraphState.Transitions, got.GraphState.PreviousExecutions[0].Transitions)
			tc.check(t, f, got)
		})
	}
}

func TestWorkflowRestartFromFencesOlderSnapshots(t *testing.T) {
	f := workflowRestartFromFixture(t)
	require.NoError(t, f.tkt.SetField("status", "done"))
	f.write(t)
	f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
	finished := f.h.readTask(f.tkt.ID + ".md")
	require.NoError(t, f.d.persistControlCleanup(finished))
	staleCfg := f.d.config()

	preview, err := f.d.WorkflowRestartPreview(f.tkt.ID, "fix-review")
	require.NoError(t, err)
	_, err = f.d.WorkflowRestartFrom(f.tkt.ID, web.WorkflowRestartFromRequest{Node: "fix-review", PreviewToken: preview.PreviewToken})
	require.NoError(t, err)

	f.d.mu.Lock()
	assert.False(t, f.d.controlCleanupCurrentLocked(finished), "cleanup scheduled for the finished execution must not touch the new one")
	f.d.mu.Unlock()
	f.d.reconcileControlCleanup()
	assert.FileExists(t, controlCleanupPath(f.h.cfg, f.tkt.ID))

	reloaded := *staleCfg
	f.d.cfg.Store(&reloaded)
	restarted := f.h.readTask(f.tkt.ID + ".md")
	_, cancelClaim, claimed, claimedPath, _, err := f.d.claimExecution(context.Background(), staleCfg, f.tkt.ID, f.d.ticketLog(f.tkt.ID))
	if cancelClaim != nil {
		cancelClaim()
	}
	require.ErrorIs(t, err, errExecutionChanged)
	assert.Nil(t, claimed)
	assert.Empty(t, claimedPath)
	assert.Equal(t, restarted, f.h.readTask(f.tkt.ID+".md"), "a stale pickup must not claim the new execution")
	assert.True(t, f.d.queued[f.tkt.ID])

	// Same config, but the worker read the ticket before a second restart.
	firstRestart := f.d.tickets[f.tkt.ID].ticket.Clone()
	preview, err = f.d.WorkflowRestartPreview(f.tkt.ID, "fix-review")
	require.NoError(t, err)
	_, err = f.d.WorkflowRestartFrom(f.tkt.ID, web.WorkflowRestartFromRequest{Node: "fix-review", PreviewToken: preview.PreviewToken})
	require.NoError(t, err)
	restarted = f.h.readTask(f.tkt.ID + ".md")
	require.NotEqual(t, firstRestart.GraphState.ExecutionID, restarted.GraphState.ExecutionID)
	f.d.installTicketLocked(f.tkt.ID, newTicketState(firstRestart, f.path))
	_, cancelClaim, claimed, claimedPath, _, err = f.d.claimExecution(context.Background(), f.d.config(), f.tkt.ID, f.d.ticketLog(f.tkt.ID))
	if cancelClaim != nil {
		cancelClaim()
	}
	require.ErrorIs(t, err, errExecutionChanged)
	assert.Nil(t, claimed)
	assert.Empty(t, claimedPath)
	assert.Equal(t, restarted, f.h.readTask(f.tkt.ID+".md"), "a pickup that read the earlier restart must not claim the later one")
}
