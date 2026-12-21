package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestFinalOutcomeUsesOneTicketFieldAssignment(t *testing.T) {
	schema := pluginwire.TicketFieldSchema{Name: "priority", Type: "string", Enum: []string{"high", "low"}}
	g := &WorkflowGraph{Version: 2, Entry: "run",
		TicketFields: map[string]string{"p": "triage/priority"},
		FieldSchemas: pluginwire.TicketFieldCatalog{"p": schema},
		Nodes: []WorkflowNode{
			{ID: "run", Type: "agent", FinalOutcome: true, Verdicts: []string{"ok"}},
			{ID: "priority", Type: "condition", When: &WorkflowCondition{Field: "ticket_fields.p", NotEquals: "low"}},
			{ID: "again", Type: "condition", When: &WorkflowCondition{Field: "ticket_fields.p", Equals: "low"}},
			{ID: "verdict", Type: "condition", When: &WorkflowCondition{Field: "verdict", Equals: "ok"}},
			{ID: "done", Type: "end", Status: "done"}, {ID: "stop", Type: "end", Status: "paused"},
		},
		Edges: []WorkflowEdge{
			{From: WorkflowPort{Node: "run", Port: "complete"}, To: "priority"},
			{From: WorkflowPort{Node: "priority", Port: "true"}, To: "again"},
			{From: WorkflowPort{Node: "priority", Port: "false"}, To: "stop"},
			{From: WorkflowPort{Node: "again", Port: "true"}, To: "verdict"},
			{From: WorkflowPort{Node: "again", Port: "false"}, To: "stop"},
			{From: WorkflowPort{Node: "verdict", Port: "true"}, To: "done"},
			{From: WorkflowPort{Node: "verdict", Port: "false"}, To: "stop"},
		},
	}
	validate := func() error {
		nodes, adjacent := g.index()
		return validateWorkflowFinalOutcomes(g, nodes, adjacent)
	}
	require.ErrorContains(t, validate(), "final_outcome requires a path")
	g.Nodes[2].When = &WorkflowCondition{Field: "ticket_fields.p", NotEquals: "low"}
	require.NoError(t, validate())
	// No other present enum value remains; absence must not satisfy not_equals.
	schema.Enum = []string{"low"}
	g.FieldSchemas["p"] = schema
	require.ErrorContains(t, validate(), "final_outcome requires a path")

	// A pattern can constrain the width without an explicit min_length.
	schema.Enum = nil
	for pattern, operand := range map[string]string{`^[A-Z]{2}$`: "US", `^\pL{2}$`: "ÅÖ"} {
		schema.Pattern = pattern
		g.FieldSchemas["p"] = schema
		g.Nodes[1].When.NotEquals = operand
		g.Nodes[2].When.NotEquals = operand
		require.NoError(t, validate(), pattern)
	}
}
