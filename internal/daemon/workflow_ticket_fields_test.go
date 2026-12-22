package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func selectWorkflowTestField(g *config.WorkflowGraph, field pluginwire.Field) {
	g.TicketFields = map[string]string{"route": "triage/" + field.Name}
	g.FieldSchemas = pluginwire.TicketFieldCatalog{"route": {
		Identity: "test-triage", Version: 1, TicketField: pluginwire.TicketField{Field: field},
	}}
}

func selectWorkflowPriority(g *config.WorkflowGraph) {
	selectWorkflowTestField(g, pluginwire.Field{Name: "priority", Type: "string", Enum: []string{"low", "urgent"}})
}

func saveWorkflowPriority(t *testing.T, tk *ticket.Ticket, value string) {
	t.Helper()
	require.NoError(t, tk.PatchPluginFields("triage", "test-triage", 1, map[string]any{"priority": value, "other": "not selected"}, nil))
}

func TestWorkflowTicketFieldFingerprint(t *testing.T) {
	for _, tc := range []struct {
		kind string
		in   []any
	}{{"string", []any{"z", "a"}}, {"int", []any{10, 2}}, {"bool", []any{true, false}}} {
		t.Run(tc.kind, func(t *testing.T) {
			when := &config.WorkflowCondition{Field: "ticket_fields.route", In: slices.Clone(tc.in)}
			g := &config.WorkflowGraph{Nodes: []config.WorkflowNode{{ID: "test", Type: "condition", When: when}}}
			selectWorkflowTestField(g, pluginwire.Field{Name: "priority", Type: tc.kind})
			fingerprint := func() string {
				fp, err := workflowFingerprint(&config.Config{}, &ticket.Ticket{}, g)
				require.NoError(t, err)
				return fp
			}
			before := fingerprint()
			assert.Equal(t, tc.in, when.In)
			slices.Reverse(when.In)
			schema := g.FieldSchemas["route"]
			schema.Label, schema.Sortable = "New label", true
			g.FieldSchemas["route"] = schema
			assert.Equal(t, before, fingerprint())
			schema.Version++
			g.FieldSchemas["route"] = schema
			assert.NotEqual(t, before, fingerprint())
		})
	}
}

func TestWorkflowTicketFieldsNotSelected(t *testing.T) {
	h := newHarness(t)
	tk, err := ticket.Parse(strings.NewReader(h.taskMD("tst-unselected", "todo", "graph")))
	require.NoError(t, err)
	g := workflowAdmissionGraph()
	before, err := workflowFingerprint(h.cfg, tk, g)
	require.NoError(t, err)
	h.cfg.TicketFields = pluginwire.TicketFieldCatalog{"triage/priority": {Identity: "test-triage", Version: 1,
		TicketField: pluginwire.TicketField{Field: pluginwire.Field{Name: "priority", Type: "bool"}}}}
	saveWorkflowPriority(t, tk, "urgent") // Invalid for the unrelated declaration.
	after, err := workflowFingerprint(h.cfg, tk, g)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	state, _, err := workflowPickupCursor(tk, g, after, newSessionID)
	require.NoError(t, err)
	assert.Nil(t, state.TicketFields)
	require.NoError(t, tk.SetField("graph_state", state))
	data, err := tk.Marshal()
	require.NoError(t, err)
	assert.NotContains(t, string(data), "ticket_fields:")
}

func TestWorkflowTicketFieldAdmissionAndPreview(t *testing.T) {
	h := newHarness(t)
	tk, err := ticket.Parse(strings.NewReader(h.taskMD("tst-route", "todo", "graph")))
	require.NoError(t, err)
	g := workflowAdmissionGraph()
	selectWorkflowPriority(g)
	g.Entry = "route"
	g.Nodes = append(g.Nodes, config.WorkflowNode{ID: "route", Type: "condition", When: &config.WorkflowCondition{Field: "ticket_fields.route", Equals: "urgent"}})
	g.Edges = append(g.Edges, conditionTestEdge("route", "true", "work"), conditionTestEdge("route", "false", "next"))
	h.cfg.Pipelines[tk.Pipeline] = config.PipelineDefinition{Graph: g}
	preview := func(stage string) {
		t.Helper()
		var p web.RunPreview
		require.NoError(t, previewGraphRun(h.cfg, tk, h.cfg.Pipelines[tk.Pipeline], &p))
		assert.Equal(t, []string{stage}, p.Stages)
	}
	preview("next") // Optional absence.
	saveWorkflowPriority(t, tk, "invalid")
	require.ErrorContains(t, previewGraphRun(h.cfg, tk, h.cfg.Pipelines[tk.Pipeline], &web.RunPreview{}), "triage/priority")
	saveWorkflowPriority(t, tk, "urgent")
	preview("work")
	assert.Nil(t, tk.GraphState)
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initializeWorkflow(h.cfg, tk, g))
	require.Equal(t, "work", tk.Stage)
	assert.Equal(t, map[string]any{"route": "urgent"}, tk.GraphState.SelectedFields())
	before := tk.GraphState.Clone()
	saveWorkflowPriority(t, tk, "low")
	preview("work")
	assert.Equal(t, before, tk.GraphState)
	for _, change := range []string{"contract", "selection", "missing snapshot", "unresolved"} {
		t.Run(change, func(t *testing.T) {
			changed := *g
			selectWorkflowPriority(&changed)
			tk := tk.Clone()
			switch change {
			case "contract":
				schema := changed.FieldSchemas["route"]
				schema.Identity = "replacement"
				changed.FieldSchemas["route"] = schema
			case "selection":
				changed.TicketFields["route"] = "other/priority"
			case "missing snapshot":
				tk.GraphState.TicketFields = nil
			case "unresolved":
				changed.FieldSchemas = nil
			}
			err := previewGraphRun(h.cfg, tk, config.PipelineDefinition{Graph: &changed}, &web.RunPreview{})
			require.ErrorContains(t, err, "route")
			require.ErrorIs(t, d.initializeWorkflow(h.cfg, tk, &changed), errWorkflowNoSpawn)
			assert.Contains(t, tk.LastError, "route")
			assert.Equal(t, before.DefinitionFingerprint, tk.GraphState.DefinitionFingerprint)
		})
	}
}

func TestWorkflowTicketFieldWaitAndRestart(t *testing.T) {
	f := workflowEventFixture(t, "human", false)
	g := f.h.cfg.Pipelines[f.tkt.Pipeline].Graph
	selectWorkflowPriority(g)
	g.Nodes = append(g.Nodes, config.WorkflowNode{ID: "route", Type: "condition", When: &config.WorkflowCondition{Field: "ticket_fields.route", Equals: "urgent"}})
	g.Edges[0].To = "route"
	g.Edges = append(g.Edges, conditionTestEdge("route", "true", "work"), conditionTestEdge("route", "false", "stop"))
	saveWorkflowPriority(t, f.tkt, "urgent")
	f.write(t)
	require.NoError(t, f.d.WorkflowRestart(f.tkt.ID))
	f.tkt = f.h.readTask(f.tkt.ID + ".md")
	require.NotNil(t, f.tkt.GraphState.Wait)
	require.Equal(t, "urgent", f.tkt.GraphState.SelectedFields()["route"])
	saveWorkflowPriority(t, f.tkt, "low")
	f.write(t)
	// A new daemon knows only the saved ticket, not the admission snapshot in memory.
	d := f.h.newDaemon(f.h.cfg)
	f.tkt = f.h.readTask(f.tkt.ID + ".md")
	d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
	req := eventHumanRequest(f)
	schema := g.FieldSchemas["route"]
	changed := schema
	changed.Version++
	g.FieldSchemas["route"] = changed
	_, err := d.WorkflowRelease(f.tkt.ID, req)
	require.ErrorContains(t, err, "triage/priority")
	g.FieldSchemas["route"] = schema
	_, err = d.WorkflowRelease(f.tkt.ID, req)
	require.NoError(t, err)
	got := f.h.readTask(f.tkt.ID + ".md")
	assert.Equal(t, "work", got.Stage)
	assert.Equal(t, map[string]any{"route": "urgent"}, got.GraphState.SelectedFields())
	require.NoError(t, d.WorkflowRestart(got.ID))
	restarted := f.h.readTask(got.ID + ".md")
	assert.NotEqual(t, got.GraphState.ExecutionID, restarted.GraphState.ExecutionID)
	assert.Equal(t, map[string]any{"route": "low"}, restarted.GraphState.SelectedFields())
}

func TestWorkflowTicketFieldRetry(t *testing.T) {
	f := workflowActionFixture(t)
	g := f.h.cfg.Pipelines[f.tkt.Pipeline].Graph
	selectWorkflowPriority(g)
	saveWorkflowPriority(t, f.tkt, "urgent")
	state := f.tkt.GraphState.Clone()
	var err error
	state.DefinitionFingerprint, err = workflowFingerprint(f.h.cfg, f.tkt, g)
	require.NoError(t, err)
	state.TicketFields, err = config.CaptureWorkflowFields(g, f.tkt)
	require.NoError(t, err)
	require.NoError(t, f.tkt.SetField("graph_state", state))
	f.rec.GraphBefore = state.Clone()
	f.rec.Invocation.DefinitionFingerprint = state.DefinitionFingerprint
	f.rec.RunnerTermination = process.TerminationProcessGroupGone
	require.NoError(t, saveExecution(f.h.cfg, f.rec))
	saveWorkflowPriority(t, f.tkt, "invalid")
	f.write(t)
	f.d.installTicketLocked(f.tkt.ID, newTicketState(f.tkt, f.path))
	f.d.reserveRecoveredExecutionLocked(f.tkt)
	g.TicketFields["route"] = "other/priority"
	require.ErrorContains(t, f.d.RetryTicket(f.tkt.ID), "route")
	g.TicketFields["route"] = "triage/priority"
	require.NoError(t, f.d.RetryTicket(f.tkt.ID))
	got := f.h.readTask(f.tkt.ID + ".md")
	require.Equal(t, ticket.StatusTodo, got.Status)
	assert.Equal(t, state.ExecutionID, got.GraphState.ExecutionID)
	assert.Equal(t, map[string]any{"route": "urgent"}, got.GraphState.SelectedFields())
}

func TestWorkflowTicketFieldResultReplay(t *testing.T) {
	for _, mode := range []string{"live edit", "contract changed", "journal changed"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkflowRecoveryFixture(t)
			g := f.h.cfg.Pipelines[f.tkt.Pipeline].Graph
			selectWorkflowTestField(g, pluginwire.Field{Name: "count", Type: "int"})
			set := func(count int) {
				t.Helper()
				require.NoError(t, f.tkt.PatchPluginFields("triage", "test-triage", 1, map[string]any{"count": count}, nil))
			}
			set(0)
			fields, err := config.CaptureWorkflowFields(g, f.tkt)
			require.NoError(t, err)
			state := f.tkt.GraphState.Clone()
			state.TicketFields = fields
			require.NoError(t, f.tkt.SetField("graph_state", state))
			f.rec.GraphBefore = state.Clone()
			after := f.tkt.Clone()
			state = state.Clone()
			state.Revision++
			if mode == "journal changed" {
				field := state.TicketFields["route"]
				field.Value = 7
				state.TicketFields["route"] = field
			}
			require.NoError(t, after.SetField("graph_state", state))
			require.NoError(t, after.SetField("status", "todo"))
			require.NoError(t, after.SetField("history", []ticket.HistoryEntry{{InvocationID: f.rec.Invocation.ID, Stage: f.tkt.Stage}}))
			require.NoError(t, persistTransition(f.h.cfg, f.rec, after))
			set(7)
			f.write(t)
			if mode == "contract changed" {
				selectWorkflowTestField(g, pluginwire.Field{Name: "count", Type: "bool"})
			}
			got := f.reconcile(t)
			assert.Equal(t, map[string]any{"route": 0}, got.GraphState.SelectedFields())
			if mode == "live edit" {
				assert.Equal(t, ticket.StatusTodo, got.Status)
				assert.Equal(t, state.Revision, got.GraphState.Revision)
			} else {
				assert.Equal(t, ticket.StatusPaused, got.Status)
				assert.Contains(t, got.LastError, "ticket field")
				assert.Empty(t, got.History)
			}
		})
	}
}

func TestWorkflowTicketFieldRestartFrom(t *testing.T) {
	f := workflowRestartFromFixture(t)
	selectWorkflowPriority(f.h.cfg.Pipelines[f.tkt.Pipeline].Graph)
	saveWorkflowPriority(t, f.tkt, "invalid")
	f.write(t)
	_, err := f.d.WorkflowRestartPreview(f.tkt.ID, "fix-review")
	require.ErrorContains(t, err, "triage/priority")
	saveWorkflowPriority(t, f.tkt, "urgent")
	f.write(t)
	first, err := f.d.WorkflowRestartPreview(f.tkt.ID, "fix-review")
	require.NoError(t, err)
	saveWorkflowPriority(t, f.tkt, "low")
	f.write(t)
	_, err = f.d.WorkflowRestartFrom(f.tkt.ID, web.WorkflowRestartFromRequest{Node: "fix-review", PreviewToken: first.PreviewToken})
	require.ErrorIs(t, err, web.ErrInvalidState)
	fresh, err := f.d.WorkflowRestartPreview(f.tkt.ID, "fix-review")
	require.NoError(t, err)
	_, err = f.d.WorkflowRestartFrom(f.tkt.ID, web.WorkflowRestartFromRequest{Node: "fix-review", PreviewToken: fresh.PreviewToken})
	require.NoError(t, err)
	got := f.h.readTask(f.tkt.ID + ".md")
	assert.Equal(t, map[string]any{"route": "low"}, got.GraphState.SelectedFields())
}
