package pluginwire

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"unicode/utf8"
)

const (
	TicketFieldVersion = 1
	MaxTicketFields    = 64 // per instance
)

// TicketFieldNumbers preserves numeric tokens in interface values until the
// field validator can check integer syntax and range without float64 rounding.
func TicketFieldNumbers(base jsonv2.Options) jsonv2.Options {
	prior, _ := jsonv2.GetOption(base, jsonv2.WithUnmarshalers)
	return jsonv2.WithUnmarshalers(jsonv2.JoinUnmarshalers(prior, fieldNumberDecoder))
}

var fieldNumberDecoder = jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, dst *any) error {
	if dec.PeekKind() != '0' {
		return errors.ErrUnsupported
	}
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	*dst = json.Number(raw)
	return nil
})

// TicketField keeps display and query options outside the value contract.
type TicketField struct {
	Field
	Label      string `json:"label,omitempty"`
	Filterable bool   `json:"filterable,omitempty"`
	Sortable   bool   `json:"sortable,omitempty"`
}

type TicketFieldSchema struct {
	TicketField
	Identity string `json:"identity"`
	Version  int    `json:"version"`
}

// TicketFieldCatalog is keyed by configured instance/local name.
type TicketFieldCatalog map[string]TicketFieldSchema

// Clone detaches the mutable parts of a validated scalar declaration.
func (f TicketField) Clone() TicketField {
	cloneBound := func(n *int) *int {
		if n == nil {
			return nil
		}
		return new(*n)
	}
	f.Enum = slices.Clone(f.Enum)
	f.Min, f.Max = cloneBound(f.Min), cloneBound(f.Max)
	f.MinLength, f.MaxLength = cloneBound(f.MinLength), cloneBound(f.MaxLength)
	return f
}

func (c TicketFieldCatalog) Clone() TicketFieldCatalog {
	out := maps.Clone(c)
	for key, schema := range out {
		schema.TicketField = schema.Clone()
		out[key] = schema
	}
	return out
}

// Revision covers the entire applied schema, including presentation options
// and enum order. Unlike Contract.Equal, it must invalidate stale sort cursors.
func (c TicketFieldCatalog) Revision() string {
	if len(c) == 0 {
		c = TicketFieldCatalog{}
	}
	data, _ := json.Marshal(c) // Validated scalars only; JSON sorts map keys.
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (d Descriptor) checkTicketFieldFeature() error {
	required := slices.Contains(d.RequiredFeatures, "ticket_fields")
	if (required || len(d.TicketFields) != 0) && d.APIVersion != 2 {
		return errors.New("ticket_fields require API 2")
	}
	if len(d.TicketFields) != 0 && !required {
		return errors.New("ticket_fields require ticket_fields in required_features")
	}
	return nil
}

func (d Descriptor) validateTicketFields() error {
	if err := d.checkTicketFieldFeature(); err != nil {
		return err
	}
	if len(d.TicketFields) > MaxTicketFields {
		return fmt.Errorf("ticket_fields cannot exceed %d fields", MaxTicketFields)
	}
	seen := make(map[string]bool, len(d.TicketFields))
	for _, f := range d.TicketFields {
		switch {
		case !ValidLocalID(f.Name):
			return fmt.Errorf("invalid ticket field name %q", f.Name)
		case seen[f.Name]:
			return fmt.Errorf("duplicate ticket field %q", f.Name)
		case f.Label != "" && (!validWebViewLabel(f.Label) || !plainDisplayText(f.Label)):
			return fmt.Errorf("ticket field %q: invalid label", f.Name)
		}
		seen[f.Name] = true
		v, err := ticketFieldValidator(&f.Field)
		if err != nil {
			return fmt.Errorf("ticket field %q: %w", f.Name, err)
		}
		choices := f.Enum
		f.Enum = nil // Check that each choice also satisfies the string constraints.
		if err := CheckList("enum", choices, func(s string) bool {
			return utf8.ValidString(s) && v.text(&f.Field, s, "enum", true) == nil
		}); err != nil {
			return fmt.Errorf("ticket field %q: %w", f.Name, err)
		}
	}
	return nil
}

func ticketFieldValidator(f *Field) (*fieldValidator, error) {
	switch {
	case f.Required || f.Default != nil:
		return nil, errors.New("ticket fields must be optional without a default")
	case f.Sensitive || f.Type == "credential":
		return nil, errors.New("ticket fields cannot be sensitive or credentials")
	case f.Type != "string" && f.Type != "int" && f.Type != "bool":
		return nil, errors.New("ticket fields must have type string, int or bool")
	}
	v := newFieldValidator()
	return v, v.field(f, 2, 1)
}

// ValidateTicketFieldValue validates a present scalar. JSON numbers and Lua
// numbers must represent safe integers; strings are never parsed as numbers.
func ValidateTicketFieldValue(f Field, value any) (any, error) {
	v, err := ticketFieldValidator(&f)
	if err != nil {
		return nil, err
	}
	if f.Type == "int" {
		var n int64
		switch x := value.(type) {
		case int:
			n = int64(x)
		case int64:
			n = x
		case json.Number:
			n, err = x.Int64()
		case float64:
			n = int64(x)
			if float64(n) != x {
				return nil, errors.New("value must be an integer")
			}
		default:
			return nil, errors.New("value must be an integer")
		}
		if err != nil || n < -maxFieldInteger || n > maxFieldInteger {
			return nil, errors.New("value must be a safe integer")
		}
		if err := checkBounds("field", "value", int(n), f.Min, f.Max); err != nil {
			return nil, err
		}
		return int(n), nil
	}
	if s, ok := value.(string); ok && !utf8.ValidString(s) {
		return nil, errors.New("value must be valid UTF-8")
	}
	if err := v.value(&f, value, "value", true); err != nil {
		return nil, err
	}
	return value, nil
}

// CompareTicketFieldValues compares normalized, present values in ascending
// order. Callers place missing and invalid values last in either direction.
func CompareTicketFieldValues(f Field, a, b any) int {
	switch f.Type {
	case "int":
		return cmp.Compare(a.(int), b.(int))
	case "bool":
		if a == b {
			return 0
		}
		if a.(bool) {
			return 1
		}
		return -1
	default:
		if len(f.Enum) != 0 {
			return cmp.Compare(slices.Index(f.Enum, a.(string)), slices.Index(f.Enum, b.(string)))
		}
		return cmp.Compare(a.(string), b.(string))
	}
}
