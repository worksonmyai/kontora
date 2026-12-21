package pluginwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	MaxToolArgsBytes   = 8 << 10
	MaxToolResultBytes = 8 << 10
)

type ToolDescriptor struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Fields      []Field  `json:"fields"`
	Snapshot    Contract `json:"snapshot"`
}

type ToolInput struct {
	Snapshot json.RawMessage `json:"snapshot"`
	Args     json.RawMessage `json:"args"`
}

type ToolResult struct {
	Text string `json:"text"`
}

func (t ToolDescriptor) Validate() error {
	if !ValidLocalID(t.ID) {
		return errors.New("invalid tool id")
	}
	if !validWebViewLabel(t.Label) || !plainDisplayText(t.Label) {
		return fmt.Errorf("label must contain 1 to %d characters of plain text", maxWebViewLabelRunes)
	}
	if !validCallbackText(t.Description) {
		return fmt.Errorf("description must contain 1 to %d characters of plain text", MaxCommandTextRunes)
	}
	if err := t.Snapshot.Validate(); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	return newFieldValidator().toolFields(t.Fields)
}

func (v *fieldValidator) toolFields(fields []Field) error {
	v.publicOnly = true
	for _, f := range fields {
		if f.Default != nil {
			return fmt.Errorf("tool argument %q cannot have a default", f.Name)
		}
		switch f.Type {
		case "string", "bool", "int":
		default:
			return fmt.Errorf("tool argument %q must have type string, bool or int", f.Name)
		}
	}
	return v.schema(fields, 2, 1)
}

func ValidateToolArgs(tool ToolDescriptor, raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) > MaxToolArgsBytes {
		return nil, errors.New("tool args exceed 8 KiB")
	}
	if raw.Kind() != '{' {
		return nil, errors.New("tool args must be a JSON object")
	}
	v := newFieldValidator()
	if err := v.toolFields(tool.Fields); err != nil {
		return nil, err
	}
	args, err := v.validateFields(tool.Fields, raw, "args")
	if err != nil {
		return nil, err
	}
	if len(args) > MaxToolArgsBytes {
		return nil, errors.New("encoded tool args exceed 8 KiB")
	}
	return args, nil
}

func (r ToolResult) Validate() error {
	if len(r.Text) > MaxToolResultBytes {
		return errors.New("tool result exceeds 8 KiB")
	}
	if strings.TrimSpace(r.Text) == "" || !plainDisplayText(strings.ReplaceAll(r.Text, "\n", " ")) {
		return errors.New("tool result must be nonblank plain text")
	}
	return nil
}
