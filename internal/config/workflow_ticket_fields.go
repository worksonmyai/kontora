package config

import (
	"fmt"
	"maps"
	"slices"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func workflowFieldContract(g *WorkflowGraph, alias string) (ticket.WorkflowField, error) {
	key := g.TicketFields[alias]
	schema, ok := g.FieldSchemas[alias]
	if !ok || key == "" {
		return ticket.WorkflowField{}, fmt.Errorf("ticket field %q (%s) cannot be resolved", alias, key)
	}
	// Labels and board controls do not affect workflow interpretation.
	schema.Label, schema.Doc, schema.Filterable, schema.Sortable = "", "", false, false
	return ticket.WorkflowField{Key: key, Contract: (pluginwire.TicketFieldCatalog{key: schema}).Revision()}, nil
}

func CaptureWorkflowFields(g *WorkflowGraph, t *ticket.Ticket) (map[string]ticket.WorkflowField, error) {
	if g == nil || len(g.TicketFields) == 0 {
		return nil, nil
	}
	out := make(map[string]ticket.WorkflowField, len(g.TicketFields))
	if t == nil {
		return nil, fmt.Errorf("ticket field selection %v requires a ticket", slices.Sorted(maps.Keys(g.TicketFields)))
	}
	raw, err := t.PluginFields()
	for _, alias := range slices.Sorted(maps.Keys(g.TicketFields)) {
		field, contractErr := workflowFieldContract(g, alias)
		if contractErr != nil {
			return nil, contractErr
		}
		if err != nil {
			return nil, fmt.Errorf("ticket field %q (%s): %w", alias, field.Key, err)
		}
		values, invalid := pluginwire.ProjectTicketFields(pluginwire.TicketFieldCatalog{field.Key: g.FieldSchemas[alias]}, raw)
		if len(invalid) != 0 {
			return nil, fmt.Errorf("ticket field %q (%s) has an invalid value or incompatible stored contract", alias, field.Key)
		}
		field.Value = values[field.Key]
		out[alias] = field
	}
	return out, nil
}

// ValidateWorkflowFields uses only the saved execution and the compiled graph.
// A retry must never fill a missing snapshot from today's ticket.
func ValidateWorkflowFields(g *WorkflowGraph, s *ticket.GraphState) error {
	var saved map[string]ticket.WorkflowField
	if s != nil {
		saved = s.TicketFields
	}
	if len(saved) == 0 && (g == nil || len(g.TicketFields) == 0) {
		return nil
	}
	for _, alias := range slices.Sorted(maps.Keys(saved)) {
		if g == nil || g.TicketFields[alias] == "" {
			return fmt.Errorf("ticket field %q (%s) is no longer selected; restart the workflow", alias, saved[alias].Key)
		}
	}
	for _, alias := range slices.Sorted(maps.Keys(g.TicketFields)) {
		want, err := workflowFieldContract(g, alias)
		if err != nil {
			return err
		}
		field, ok := saved[alias]
		if !ok || field.Key != want.Key || field.Contract != want.Contract {
			return fmt.Errorf("ticket field %q (%s) has no matching execution snapshot; restore the contract or restart the workflow", alias, want.Key)
		}
		if field.Value != nil {
			value, err := pluginwire.ValidateTicketFieldValue(g.FieldSchemas[alias].Field, field.Value)
			if err != nil || value != field.Value {
				return fmt.Errorf("ticket field %q (%s) has an invalid execution value", alias, want.Key)
			}
		}
	}
	return nil
}
