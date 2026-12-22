package ticket

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
)

// A selected but absent field still records the contract checked at admission.
type WorkflowField struct {
	Key      string `yaml:"key" json:"key"`
	Contract string `yaml:"contract" json:"contract"`
	Value    any    `yaml:"value,omitempty" json:"value,omitempty"`
}

// MarshalYAML preserves leading blank lines in frozen text across graph updates.
func (f WorkflowField) MarshalYAML() (any, error) {
	type plain WorkflowField
	if text, ok := f.Value.(string); ok {
		f.Value = yamlText(text)
	}
	return plain(f), nil
}

// Recovery journals use JSON, while Markdown decodes integer scalars as int.
func (f *WorkflowField) UnmarshalJSON(data []byte) error {
	type plain WorkflowField
	var value plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(&value); err != nil {
		return err
	}
	switch v := value.Value.(type) {
	case json.Number:
		n, err := strconv.Atoi(v.String())
		if err != nil {
			return fmt.Errorf("invalid integer for workflow field %q", value.Key)
		}
		value.Value = n
	case nil, string, bool:
	default:
		return fmt.Errorf("invalid scalar for workflow field %q", value.Key)
	}
	*f = WorkflowField(value)
	return nil
}

func (s *GraphState) SelectedFields() map[string]any {
	if s == nil || len(s.TicketFields) == 0 {
		return nil
	}
	out := make(map[string]any, len(s.TicketFields))
	for alias, field := range s.TicketFields {
		if field.Value != nil {
			out[alias] = field.Value
		}
	}
	return out
}
