package pipeline

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func fieldWaitGraph(kind string, when config.WorkflowCondition) *config.WorkflowGraph {
	g := declaredWaitGraph("human")
	g.TicketFields = map[string]string{"route": "sample/value"}
	g.FieldSchemas = pluginwire.TicketFieldCatalog{"route": {Identity: "pkg", Version: 1,
		TicketField: pluginwire.TicketField{Field: pluginwire.Field{Name: "value", Type: kind}}}}
	when.Field = "ticket_fields.route"
	g.Nodes = append(g.Nodes, config.WorkflowNode{ID: "decide", Type: "condition", When: &when})
	g.Edges[0].To = "decide"
	g.Edges = append(g.Edges, graphEdge("decide", "true", "done"), graphEdge("decide", "false", "expired"))
	return g
}

func TestGraphTicketFieldRouting(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		when       config.WorkflowCondition
		value      any
		want       string
	}{
		{"zero", "int", config.WorkflowCondition{In: []any{0, 3}}, 0, "done"},
		{"false", "bool", config.WorkflowCondition{Equals: false}, false, "done"},
		{"empty", "string", config.WorkflowCondition{Equals: ""}, "", "done"},
		{"different", "int", config.WorkflowCondition{NotEquals: 1}, -2, "done"},
		{"missing", "bool", config.WorkflowCondition{NotEquals: true}, nil, "expired"},
		{"missing equals", "bool", config.WorkflowCondition{Equals: false}, nil, "expired"},
		{"missing in", "string", config.WorkflowCondition{In: []any{""}}, nil, "expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := fieldWaitGraph(tc.kind, tc.when)
			doc, err := ticket.ParseBytes([]byte("---\nid: test-1234\n---\n"))
			require.NoError(t, err)
			if tc.value != nil {
				require.NoError(t, doc.PatchPluginFields("sample", "pkg", 1, map[string]any{"value": tc.value}, nil))
			}
			report := SimulateGraphForTicket(g, []GraphScenarioEvent{{Node: "wait", Wait: "released"}}, doc)
			require.Equal(t, "end", report.Stop, report.Reason)
			require.Equal(t, tc.want, report.Cursor)
			preflight := PreflightGraph(g, nil, GraphPreflightLimit)
			require.False(t, preflight.Inconclusive)
			require.Empty(t, preflight.Diagnostics)
		})
	}
}

func TestGraphTicketFieldInvalidComparison(t *testing.T) {
	g := fieldWaitGraph("int", config.WorkflowCondition{NotEquals: "1"})
	state := freshGraphState()
	var err error
	state.TicketFields, err = config.CaptureWorkflowFields(g, &ticket.Ticket{})
	require.NoError(t, err)
	state.Version = GraphStateVersion(g)
	result := AdvanceGraph(g, "decide", state, nil)
	require.True(t, result.Rejected)
	require.Contains(t, result.Reason, "route")
	require.Empty(t, result.Edges)
}

func TestGraphTicketFieldReplay(t *testing.T) {
	g := fieldWaitGraph("string", config.WorkflowCondition{Equals: "urgent"})
	doc, err := ticket.ParseBytes([]byte("---\nid: test-1234\n---\n"))
	require.NoError(t, err)
	require.NoError(t, doc.PatchPluginFields("sample", "pkg", 1, map[string]any{"value": "urgent", "unused": 1}, nil))
	s := freshGraphState()
	s.TicketFields, err = config.CaptureWorkflowFields(g, doc)
	require.NoError(t, err)
	wait := AdvanceGraph(g, "", s, nil)
	require.NotNil(t, wait.Wait, wait.Reason)
	doc.GraphState = registerGraphWait(wait)
	require.NoError(t, doc.PatchPluginFields("sample", "pkg", 1, map[string]any{"value": "low"}, nil))
	events := []GraphScenarioEvent{{Node: "wait", Wait: "released"}}
	require.Equal(t, "done", SimulateGraphForTicket(g, events, doc).Cursor)
	released := ReleaseGraphWait(g, "wait", doc.GraphState, "released")
	require.Equal(t, "done", released.Stage)
	require.Equal(t, map[string]any{"route": "urgent"}, released.State.SelectedFields())

	old := doc.GraphState
	doc.GraphState = nil
	require.Equal(t, "expired", SimulateGraphForTicket(g, events, doc).Cursor)
	require.NoError(t, doc.PatchPluginFields("sample", "pkg", 1, map[string]any{"value": 3}, nil))
	invalid := SimulateGraphForTicket(g, events, doc)
	require.Equal(t, "rejected", invalid.Stop)
	require.Contains(t, invalid.Reason, "sample/value")
	require.Empty(t, invalid.Transitions)

	schema := g.FieldSchemas["route"]
	schema.MaxLength = new(100)
	g.FieldSchemas["route"] = schema
	for _, a := range []GraphAdvance{ReleaseGraphWait(g, "wait", old, "released"), AdvanceGraph(g, "", freshGraphState(), nil), StartGraphAt(g, "wait", s)} {
		require.True(t, a.Rejected)
		require.Contains(t, a.Reason, "sample/value")
		require.Empty(t, a.Edges)
	}
	doc.GraphState = old
	require.Equal(t, "rejected", SimulateGraphForTicket(g, events, doc).Stop)
	delete(g.FieldSchemas, "route")
	preflight := PreflightGraph(g, nil, GraphPreflightLimit)
	require.Len(t, preflight.Diagnostics, 1)
	require.Contains(t, preflight.Diagnostics[0].Reason, "sample/value")
}

func TestPreflightTicketFieldCorrelation(t *testing.T) {
	g := fieldWaitGraph("bool", config.WorkflowCondition{NotEquals: false})
	g.Nodes = append(g.Nodes, config.WorkflowNode{ID: "again", Type: "condition", When: &config.WorkflowCondition{Field: "ticket_fields.route", Equals: false}})
	g.Edges[1].To = "again"
	g.Edges = append(g.Edges, graphEdge("again", "true", "expired"), graphEdge("again", "false", "done"))
	result := PreflightGraph(g, nil, GraphPreflightLimit)
	require.False(t, result.Inconclusive)
	require.Len(t, result.Diagnostics, 1)
	require.Equal(t, "again", result.Diagnostics[0].Node)
	require.Equal(t, `condition branch never taken: "true"`, result.Diagnostics[0].Reason)
	require.True(t, PreflightGraph(g, nil, 2).Inconclusive)
}
