package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func mutationTicket(t *testing.T) *ticket.Ticket {
	t.Helper()
	tk, err := ticket.ParseBytes([]byte("---\nid: tst-change\nstatus: open\npath: /repo\npipeline: deploy\n---\n# Ship it\n"))
	require.NoError(t, err)
	return tk
}

func requireMutationKinds(t *testing.T, events []event.Event, kinds ...event.Kind) {
	t.Helper()
	var got []event.Kind
	for _, e := range events {
		got = append(got, e.Kind)
	}
	require.Equal(t, kinds, got)
}

func TestTicketMutationEventsStatusAndRevision(t *testing.T) {
	cfg := &config.Config{Projects: map[string]config.Project{"app": {Path: "/repo"}}}
	before := mutationTicket(t)
	write := ticketWrite{plugin: event.PluginWrite{Name: "writer", Kind: event.TicketCreated}, triggerChain: []string{"automation"}}
	events := ticketMutationEvents(cfg, nil, before, write)
	requireMutationKinds(t, events, event.TicketCreated)
	e := events[0]
	require.Equal(t, "tst-change", e.TicketID)
	require.Equal(t, "Ship it", e.Title)
	require.Equal(t, "app", e.Project)
	require.Empty(t, e.From)
	require.Equal(t, "open", e.To)
	require.Equal(t, "writer", e.Plugin)
	require.True(t, e.ViaPlugin)
	require.Empty(t, e.ID)
	require.True(t, e.At.IsZero())
	require.Equal(t, pluginTicketRevision(before), e.Revision)

	after := before.Clone()
	after.FilePath = "/new/path.md"
	require.Empty(t, ticketMutationEvents(cfg, before, after, write))
	require.NoError(t, after.SetField("custom", "private"))
	events = ticketMutationEvents(cfg, before, after, ticketWrite{})
	requireMutationKinds(t, events, event.TicketUpdated)
	require.NotEqual(t, e.Revision, events[0].Revision)

	require.NoError(t, after.SetField("status", "closed"))
	write.plugin.Kind = event.StatusChanged
	events = ticketMutationEvents(cfg, before, after, write)
	requireMutationKinds(t, events, event.StatusChanged, event.TicketUpdated)
	require.Equal(t, "open", events[0].From)
	require.Equal(t, "closed", events[0].To)
	require.Equal(t, events, ticketMutationEvents(cfg, before, after, write))
	write.triggerChain[0] = "changed"
	for _, e := range events {
		require.Equal(t, "writer", e.Plugin)
		require.True(t, e.ViaPlugin)
		require.Equal(t, []string{"automation"}, e.TriggerChain)
		require.Equal(t, "closed", e.Status)
		require.Equal(t, pluginTicketRevision(after), e.Revision)
	}
	write.plugin.Kind = event.TicketUpdated
	events = ticketMutationEvents(cfg, before, after, write)
	require.False(t, events[0].ViaPlugin, "a note writer must not claim an unseen status change")
	require.Empty(t, events[0].Plugin)
}

func TestTicketMutationEventsNotes(t *testing.T) {
	cfg := &config.Config{}
	before := mutationTicket(t)
	before.SetBody(before.Body + "\n## Notes\n\n**2026-01-02**\n\nOld note\n")
	after := before.Clone()
	reply, err := after.AddNote(ticket.AddNoteOptions{Text: "private reply", ParentID: "#0"})
	require.NoError(t, err)
	other, err := after.AddNote(ticket.AddNoteOptions{Text: "private note"})
	require.NoError(t, err)
	write := ticketWrite{plugin: event.PluginWrite{Name: "writer", Kind: event.TicketUpdated}}
	events := ticketMutationEvents(cfg, before, after, write)
	requireMutationKinds(t, events, event.TicketUpdated, event.NoteAdded, event.NoteAdded)
	require.Equal(t, reply.ID, events[1].NoteID, "minting the parent ID is not a new note")
	require.Equal(t, other.ID, events[2].NoteID)
	require.Equal(t, "writer", events[2].Plugin)
	data, err := json.Marshal(events)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private")
	require.NotContains(t, string(data), "writer")

	edited := after.Clone()
	_, err = edited.EditNote(other.ID, "revision")
	require.NoError(t, err)
	require.NoError(t, edited.DeleteNote(reply.ID))
	requireMutationKinds(t, ticketMutationEvents(cfg, after, edited, write), event.TicketUpdated)

	// Removing a structured note shifts the legacy note's positional ID.
	shifted := before.Clone()
	shifted.SetBody("# Ship it\n\n## Notes\n\n**2026-01-01 · author · abcd**\n\nEarlier\n\n**2026-01-02**\n\nOld note\n")
	requireMutationKinds(t, ticketMutationEvents(cfg, shifted, before, write), event.TicketUpdated)
}

func watchTicketRunEvents(t *testing.T, d *Daemon) func() []event.Event {
	t.Helper()
	read := watchLaunchObservations(t, d)
	routes := d.pluginSubscriptions.Load()
	for _, kind := range []event.Kind{event.StageCompleted, event.StageFailed, event.WorktreeRemoved, event.OutputsPublished} {
		s := pluginSubscription{Subscription: "audit/" + string(kind), Identity: "audit-v1", name: "audit", kind: kind}
		routes.byID[s.Subscription] = s
		routes.durable = append(routes.durable, s)
	}
	return read
}

func TestTicketMutationEventsSimpleExit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		exit     int
		override ticket.Status
		crash    bool
		want     []event.Kind
	}{
		{name: "success", want: []event.Kind{event.StageCompleted, event.WorktreeRemoved}},
		{name: "failure", exit: 1, want: []event.Kind{event.StageFailed}},
		{name: "interrupted journal commit", crash: true, want: []event.Kind{event.StageCompleted}},
		{name: "operator pause", override: ticket.StatusPaused},
		{name: "plugin cancellation", override: ticket.StatusCancelled, want: []event.Kind{event.WorktreeRemoved}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			const id = "tst-simple"
			seedPluginEventTicket(h, d, id, simpleTaskMD(id, "open", h.repoDir))
			require.NoError(t, d.pluginHost("writer").RunTicket(t.Context(), id))
			read := watchTicketRunEvents(t, d)
			if tc.crash {
				d.pluginJournal.Checkpoint = func(point string) error {
					if point == "after-replace" {
						return errors.New("interrupted before commit")
					}
					return nil
				}
			}
			d.runner = func(_ context.Context, p RunnerParams) (process.Result, error) {
				p.OnReady()
				if tc.override == ticket.StatusPaused {
					require.NoError(t, d.PauseTicket(id))
				}
				if tc.override == ticket.StatusCancelled {
					ctx := subscriptionContext(t.Context(), "stopper", event.Event{TriggerChain: []string{"plugin:root"}})
					require.NoError(t, d.pluginHost("stopper").MoveTicket(ctx, id, string(tc.override)))
				}
				return process.Result{ExitCode: tc.exit, Termination: process.TerminationProcessGroupGone}, nil
			}
			d.runTicket(t.Context(), id)
			saved := h.readTask(id + ".md")
			require.Empty(t, saved.History)
			if tc.crash {
				require.Equal(t, ticket.StatusDone, saved.Status)
				require.NoError(t, d.openPluginJournal(h.tasksDir))
			}
			events := read()
			requireMutationKinds(t, events, append([]event.Kind{event.WorktreeCreated, event.StageStarted}, tc.want...)...)
			if tc.override != "" {
				require.Equal(t, tc.override, saved.Status)
				if tc.override == ticket.StatusCancelled {
					require.Equal(t, []string{"plugin:root", "plugin:stopper"}, events[2].TriggerChain)
				}
				return
			}
			start, end := events[1], events[2]
			require.Equal(t, simpleStageName, end.Stage)
			require.Equal(t, start.RunID, end.RunID)
			require.Equal(t, pluginTicketRevision(saved), end.Revision)
			require.Equal(t, string(saved.Status), end.Status)
			require.Equal(t, []string{"plugin:writer"}, end.TriggerChain)
			require.Empty(t, end.Plugin)
		})
	}
}

func TestTicketMutationEventsStageOutcomes(t *testing.T) {
	cfg := &config.Config{Pipelines: map[string]config.PipelineDefinition{"deploy": {
		Legacy: config.Pipeline{{Stage: "ship", OnSuccess: "human_review"}},
	}}}
	before := mutationTicket(t)
	require.NoError(t, before.SetField("status", "in_progress"))
	require.NoError(t, before.SetField("history", []ticket.HistoryEntry{{Stage: "ship", RunOutcome: ticket.RunOutcomeFailed}}))
	for _, tc := range []struct {
		name    string
		outcome ticket.RunOutcome
		exit    int
		kind    string
		want    []event.Kind
	}{
		{"success", ticket.RunOutcomeComplete, 0, "", []event.Kind{event.StageCompleted, event.OutputsPublished, event.WorkflowCompleted}},
		{"legacy", "", 0, "", []event.Kind{event.StageCompleted, event.WorkflowCompleted}},
		{"failed", ticket.RunOutcomeFailed, 0, "", []event.Kind{event.StageFailed}},
		{"blocked", ticket.RunOutcomeBlocked, 0, "", []event.Kind{event.StageFailed}},
		{"protocol", ticket.RunOutcomeProtocolError, 0, "", []event.Kind{event.StageFailed}},
		{"nonzero", ticket.RunOutcomeComplete, 1, "", []event.Kind{event.StageFailed}},
		{"waiting", ticket.RunOutcomeWaiting, 0, "", nil},
		{"annotation", "", 0, ticket.KindAnnotation, nil},
		{"in-place action", ticket.RunOutcomeComplete, 0, ticket.KindAction, []event.Kind{event.OutputsPublished}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := before.Clone()
			require.NoError(t, after.SetField("status", "human_review"))
			row := ticket.HistoryEntry{Stage: "ship", InvocationID: "run", Kind: tc.kind, RunOutcome: tc.outcome, ExitCode: tc.exit,
				Outputs: &runoutput.Outputs{Issues: []runoutput.Issue{{Title: "private"}}}}
			require.NoError(t, after.SetField("history", append(after.History, row)))
			events := ticketMutationEvents(cfg, before, after, ticketWrite{})
			requireMutationKinds(t, events, append([]event.Kind{event.StatusChanged, event.TicketUpdated}, tc.want...)...)
			if len(tc.want) != 0 {
				require.Equal(t, "1", events[2].RunID)
			}
			require.NoError(t, after.SetField("imported_history_count", 2))
			requireMutationKinds(t, ticketMutationEvents(cfg, before, after, ticketWrite{}), event.StatusChanged, event.TicketUpdated)
		})
	}
}

func TestTicketMutationEventsAcceptedWorkflow(t *testing.T) {
	graph := &config.WorkflowGraph{Version: 2, Entry: "build", Nodes: []config.WorkflowNode{
		{ID: "build", Type: "action", Mode: "ci/build"},
		{ID: "checks", Type: "wait", Mode: "ci/checks", Timeout: config.Duration{Duration: time.Hour}},
		{ID: "approve", Type: "wait", Mode: "human"},
		{ID: "end", Type: "end", Status: "paused"},
	}, Edges: []config.WorkflowEdge{
		{From: config.WorkflowPort{Node: "build", Port: "sent"}, To: "checks"},
		{From: config.WorkflowPort{Node: "checks", Port: "passed"}, To: "approve"},
		{From: config.WorkflowPort{Node: "checks", Port: "timeout"}, To: "end"},
		{From: config.WorkflowPort{Node: "approve", Port: "released"}, To: "end"},
	}}
	cfg := &config.Config{Pipelines: map[string]config.PipelineDefinition{"deploy": {Graph: graph}}}
	before := mutationTicket(t)
	start := pipeline.AdvanceGraph(graph, "", &ticket.GraphState{ExecutionID: "exec", DefinitionFingerprint: "definition"}, nil)
	require.NoError(t, installGraphAdvance(before, start))
	require.NoError(t, before.SetField("status", "in_progress"))
	built := pipeline.AdvanceGraph(graph, before.Stage, before.GraphState, &pipeline.GraphCompletion{
		NodeID: "build", VisitID: "exec.1", InvocationID: "builder", Outcome: "complete", Port: "sent",
	})
	require.False(t, built.Rejected, built.Reason)
	built.State.Wait = &ticket.WorkflowWait{ID: "probe", NodeID: "checks", ExecutionID: "exec", VisitID: "exec.1", Kind: "ci/checks", Phase: "pending", Output: "private diagnostic"}
	parked := before.Clone()
	require.NoError(t, installGraphAdvance(parked, built))
	outputs := &runoutput.Outputs{Documents: []runoutput.Document{{Title: "private report", Path: "report.md"}}}
	require.NoError(t, parked.SetField("history", []ticket.HistoryEntry{{
		Stage: "build", InvocationID: "builder", WorkflowExecutionID: "exec", DefinitionFingerprint: "definition", NodeVisitID: "exec.1",
		RunOutcome: ticket.RunOutcomeComplete, Summary: "private result", Outputs: outputs,
	}}))
	events := ticketMutationEvents(cfg, before, parked, ticketWrite{})
	requireMutationKinds(t, events, event.StatusChanged, event.TicketUpdated, event.StageCompleted, event.OutputsPublished, event.WaitEntered)
	for _, e := range events[2:4] {
		require.Equal(t, "build", e.Stage)
		require.Equal(t, "builder", e.InvocationID)
		require.Equal(t, "exec.1", e.VisitID)
	}
	require.Equal(t, "probe", events[4].WaitID)
	require.Equal(t, "checks", events[4].Stage)

	timedOut := parked.Clone()
	timeout := pipeline.ReleaseGraphWait(graph, parked.Stage, parked.GraphState, "timeout")
	require.False(t, timeout.Rejected, timeout.Reason)
	require.NoError(t, installGraphAdvance(timedOut, timeout))
	requireMutationKinds(t, ticketMutationEvents(cfg, parked, timedOut, ticketWrite{}), event.TicketUpdated, event.WaitReleased, event.WorkflowCompleted)

	passed := pipeline.ReleaseGraphWait(graph, parked.Stage, parked.GraphState, "passed")
	require.False(t, passed.Rejected, passed.Reason)
	passed.State.Transitions[len(parked.GraphState.Transitions)].Outputs = outputs.Clone()
	passed.State.Wait = &ticket.WorkflowWait{ID: "manual", NodeID: "approve", ExecutionID: "exec", VisitID: "exec.1", Kind: "human", Phase: "pending"}
	approval := parked.Clone()
	require.NoError(t, installGraphAdvance(approval, passed))
	released := ticketMutationEvents(cfg, parked, approval, ticketWrite{})
	requireMutationKinds(t, released, event.TicketUpdated, event.WaitReleased, event.OutputsPublished, event.WaitEntered)
	for _, e := range released[1:3] {
		require.Equal(t, "checks", e.Stage)
		require.Equal(t, "probe", e.WaitID)
		require.Equal(t, "passed", e.Port)
		require.Equal(t, passed.State.Revision, e.WorkflowRevision)
		require.Equal(t, "exec", e.ExecutionID)
	}
	require.Equal(t, "manual", released[3].WaitID)
	data, err := json.Marshal(append(events, released...))
	require.NoError(t, err)
	require.NotContains(t, string(data), "private")

	accepted := approval.GraphState.Clone()
	accepted.Wait.Receipt = &ticket.WorkflowReceipt{ID: "receipt", Reason: "private reason"}
	end := pipeline.ReleaseGraphWait(graph, approval.Stage, accepted, "released")
	require.False(t, end.Rejected, end.Reason)
	finished := approval.Clone()
	require.NoError(t, installGraphAdvance(finished, end))
	requireMutationKinds(t, ticketMutationEvents(cfg, approval, finished, ticketWrite{}), event.TicketUpdated, event.WaitReleased, event.WorkflowCompleted)
	edited := finished.Clone()
	edited.SetBody("# New title")
	requireMutationKinds(t, ticketMutationEvents(cfg, finished, edited, ticketWrite{}), event.TicketUpdated)
}

func TestTicketMutationEventsWaitAuthority(t *testing.T) {
	cfg := &config.Config{}
	parked := mutationTicket(t)
	require.NoError(t, parked.SetField("status", "paused"))
	state := &ticket.GraphState{ExecutionID: "exec", Revision: 1, Wait: &ticket.WorkflowWait{ID: "timer", NodeID: "agent", Kind: "timer", Phase: "pending", InvocationID: "sleep"}}
	require.NoError(t, parked.SetField("graph_state", state))
	paused := parked.Clone()
	state.Wait.Disarmed = true
	state.Revision++
	require.NoError(t, paused.SetField("graph_state", state))
	requireMutationKinds(t, ticketMutationEvents(cfg, parked, paused, ticketWrite{}), event.TicketUpdated)

	ready := parked.Clone()
	require.NoError(t, wakeWorkflowAgent(ready, "timer"))
	events := ticketMutationEvents(cfg, parked, ready, ticketWrite{})
	requireMutationKinds(t, events, event.StatusChanged, event.TicketUpdated, event.WaitReleased)
	require.Equal(t, "timer", events[2].WaitID)
	require.Equal(t, "sleep", events[2].InvocationID)
	resumed := ready.Clone()
	retainFinishedWait(resumed.GraphState)
	require.NoError(t, resumed.SetField("graph_state", resumed.GraphState))
	requireMutationKinds(t, ticketMutationEvents(cfg, ready, resumed, ticketWrite{}), event.TicketUpdated)
	requireMutationKinds(t, ticketMutationEvents(cfg, parked, resumed, ticketWrite{}), event.StatusChanged, event.TicketUpdated, event.WaitReleased)

	cancelled := parked.Clone()
	cancelled.GraphState.Wait = &ticket.WorkflowWait{ID: "approval", NodeID: "approve", Kind: "human", Phase: "pending"}
	require.NoError(t, cancelled.SetField("graph_state", cancelled.GraphState))
	stopped := cancelled.Clone()
	retainFinishedWait(stopped.GraphState)
	require.NoError(t, stopped.SetField("graph_state", stopped.GraphState))
	require.NoError(t, stopped.SetField("status", "cancelled"))
	requireMutationKinds(t, ticketMutationEvents(cfg, cancelled, stopped, ticketWrite{}), event.StatusChanged, event.TicketUpdated)
}
