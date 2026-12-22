package config

import (
	"fmt"
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// TicketFieldPort checks the predicate against the same compiled declaration
// that validated the snapshot. Invalid operands must not satisfy not_equals.
func (g *WorkflowGraph) TicketFieldPort(alias string, when *WorkflowCondition, value any) (string, error) {
	_, operands := when.Comparison()
	if len(operands) == 0 {
		return "", fmt.Errorf("ticket field %q requires a comparison", alias)
	}
	if err := g.validateFieldOperands(alias, operands); err != nil {
		return "", fmt.Errorf("ticket field %q: %w", alias, err)
	}
	return when.ticketFieldPort(value), nil
}

// An absent optional field takes the false edge even for not_equals.
func (w WorkflowCondition) ticketFieldPort(value any) string {
	op, operands := w.Comparison()
	return strconv.FormatBool(value != nil && (slices.Contains(operands, value) != (op == "not_equals")))
}

// WorkflowFieldCases enumerates representative assignments for a validated
// graph. One assignment applies to the whole path, including repeated tests
// after loops. Keep the product lazy so callers can enforce their state budget.
// The second result is false if a constrained string domain could not be covered.
func WorkflowFieldCases(g *WorkflowGraph) (iter.Seq[map[string]any], bool) {
	type domain struct {
		field  pluginwire.Field
		values []any
		seen   map[any]bool
		other  bool
	}
	domains := make(map[string]*domain)
	if g != nil {
		for _, n := range g.Nodes {
			if n.When == nil {
				continue
			}
			alias, ok := strings.CutPrefix(n.When.Field, "ticket_fields.")
			if !ok {
				continue
			}
			if g.TicketFields[alias] == "" {
				continue
			}
			d := domains[alias]
			op, operands := n.When.Comparison()
			if d == nil {
				d = &domain{field: g.FieldSchemas[alias].Field, values: []any{nil}, seen: make(map[any]bool)}
				domains[alias] = d
				// Draft validation may precede descriptor resolution.
				if g.FieldSchemas == nil && len(operands) > 0 {
					switch operands[0].(type) {
					case bool:
						d.field.Type = "bool"
					case string:
						d.field.Type = "string"
					case int:
						d.field.Type = "int"
					}
				}
			}
			d.other = d.other || op == "not_equals"
			for _, v := range operands {
				switch v.(type) {
				case bool, int, string:
				default:
					continue // The interpreter rejects malformed operands.
				}
				if !d.seen[v] {
					d.seen[v] = true
					d.values = append(d.values, v)
				}
			}
		}
	}
	keys := slices.Sorted(maps.Keys(domains))
	complete := true
	for _, key := range keys {
		d := domains[key]
		// With only equals/in the absent case already covers every unlisted value.
		if d.other {
			v, covered := unlistedWorkflowValue(d.field, d.seen)
			complete = complete && covered
			if v != nil {
				d.values = append(d.values, v)
			}
		}
	}
	return func(yield func(map[string]any) bool) {
		values := make(map[string]any, len(keys))
		var walk func(int) bool
		walk = func(i int) bool {
			if i == len(keys) {
				return yield(maps.Clone(values))
			}
			key := keys[i]
			for _, v := range domains[key].values {
				values[key] = v
				if !walk(i + 1) {
					return false
				}
			}
			return true
		}
		walk(0)
	}, complete
}

// All unlisted present values are equivalent. Never manufacture a witness
// outside an enum or range, or assume an arbitrary regexp admits another string.
func unlistedWorkflowValue(f pluginwire.Field, seen map[any]bool) (any, bool) {
	switch f.Type {
	case "bool":
		for _, b := range []bool{false, true} {
			if !seen[b] {
				return b, true
			}
		}
	case "int":
		start, step := 0, 1
		if f.Min != nil {
			start = *f.Min
		} else if f.Max != nil {
			start, step = *f.Max, -1
		}
		for seen[start] {
			start += step
		}
		if _, err := pluginwire.ValidateTicketFieldValue(f, start); err == nil {
			return start, true
		}
	case "string":
		if len(f.Enum) != 0 {
			for _, s := range f.Enum {
				if !seen[s] {
					return s, true
				}
			}
			return nil, true
		}
		if !seen[""] {
			if _, err := pluginwire.ValidateTicketFieldValue(f, ""); err == nil {
				return "", true
			}
		}
		if f.MaxLength != nil && *f.MaxLength == 0 {
			return nil, true
		}
		size := 1
		if f.MinLength != nil {
			size = max(size, *f.MinLength)
		}
		// A pattern can require a fixed width even without a declared minimum.
		// Try each known operand width once, in deterministic order.
		widths := map[int]bool{size: true}
		if f.Pattern != "" {
			for operand := range seen {
				if s, ok := operand.(string); ok {
					widths[utf8.RuneCountInString(s)] = true
				}
			}
		}
		for _, size := range slices.Sorted(maps.Keys(widths)) {
			if size == 0 || size > 64<<10 {
				continue // Bound synthetic allocations.
			}
			for _, r := range "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789" {
				s := strings.Repeat(string(r), size)
				if !seen[s] {
					if _, err := pluginwire.ValidateTicketFieldValue(f, s); err == nil {
						return s, true
					}
				}
			}
		}
		return nil, false
	}
	return nil, true
}
