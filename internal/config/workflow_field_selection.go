package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func validateFieldSelectionsYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode || node.ShortTag() != "!!map" {
		return fmt.Errorf("line %d: ticket_fields must map aliases to plugin/field strings", node.Line)
	}
	for i := 1; i < len(node.Content); i += 2 {
		value := node.Content[i]
		if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!str" {
			return fmt.Errorf("line %d: ticket_fields.%s must be a plugin/field string", value.Line, node.Content[i-1].Value)
		}
	}
	return nil
}

// Check the source tags too: YAML decoding can turn binary into strings and
// skip nulls, including an extra operator with a null operand.
func validateFieldOperandsYAML(node *yaml.Node) error {
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		if key == "field" {
			continue
		}
		values := []*yaml.Node{value}
		if key == "in" {
			if value.Kind != yaml.SequenceNode || value.ShortTag() != "!!seq" {
				return fmt.Errorf("line %d: ticket field in must be a list", value.Line)
			}
			values = value.Content
		}
		for _, v := range values {
			if v.Kind != yaml.ScalarNode || (v.ShortTag() != "!!str" && v.ShortTag() != "!!int" && v.ShortTag() != "!!bool") {
				return fmt.Errorf("line %d: ticket field %s requires string, integer or boolean operands", v.Line, key)
			}
		}
	}
	return nil
}

func (c *Config) resolveWorkflowFields(g *WorkflowGraph) error {
	g.FieldSchemas = nil
	if len(g.TicketFields) == 0 {
		return nil
	}
	if c.TicketFields != nil {
		g.FieldSchemas = make(pluginwire.TicketFieldCatalog, len(g.TicketFields))
	}
	seen := make(map[string]string, len(g.TicketFields))
	for _, alias := range slices.Sorted(maps.Keys(g.TicketFields)) {
		if !toolAlias.MatchString(alias) {
			return fmt.Errorf("ticket_fields: invalid alias %q (start with a lowercase letter and use up to 40 lowercase ASCII letters, digits or underscores)", alias)
		}
		key := g.TicketFields[alias]
		instance, name, _ := strings.Cut(key, "/")
		if !ValidPluginKey(instance) || len(instance) > pluginwire.MaxLocalIDLength || strings.ContainsAny(instance, "*\r\n") || !pluginwire.ValidLocalID(name) {
			return fmt.Errorf("ticket_fields.%s: expected plugin/field, got %q", alias, key)
		}
		// Simulation treats aliases as independent inputs.
		if previous, found := seen[key]; found {
			return fmt.Errorf("ticket_fields.%s: %q already selected as %q", alias, key, previous)
		}
		seen[key] = alias
		if err := c.checkPluginType(key); err != nil {
			return fmt.Errorf("ticket_fields.%s: %w", alias, err)
		}
		if c.Plugins[instance].Package == "" {
			return fmt.Errorf("ticket_fields.%s: plugin %q requires an API 2 package", alias, instance)
		}
		if c.TicketFields == nil { // Descriptor checks deferred, not an empty catalog.
			continue
		}
		schema, ok := c.TicketFields[key]
		if !ok {
			return fmt.Errorf("ticket_fields.%s: unknown ticket field %q", alias, key)
		}
		schema.TicketField = schema.Clone()
		// Enum order affects board sorting but not equality or workflow contracts.
		slices.Sort(schema.Enum)
		g.FieldSchemas[alias] = schema
	}
	return nil
}

func (g *WorkflowGraph) validateFieldOperands(alias string, values []any) error {
	if g == nil || g.TicketFields[alias] == "" {
		return fmt.Errorf("ticket field alias %q is not selected", alias)
	}
	field := g.FieldSchemas[alias].Field
	seen := make(map[any]bool, len(values))
	for _, value := range values {
		// Even a deferred draft must use a homogeneous set of safe scalars.
		var kind string
		switch value.(type) {
		case string:
			kind = "string"
		case int:
			kind = "int"
		case bool:
			kind = "bool"
		default:
			return fmt.Errorf("expected a string, integer or boolean")
		}
		if g.FieldSchemas == nil && field.Type == "" {
			field.Type = kind
		}
		if _, err := pluginwire.ValidateTicketFieldValue(field, value); err != nil {
			return err
		}
		if seen[value] {
			return fmt.Errorf("duplicate value %v", value)
		}
		seen[value] = true
	}
	return nil
}
