package pluginwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
)

func (c Component) isControl() bool {
	return c.Type == "button" || c.Type == "form"
}

func (v viewValidator) controlOptions(c *Component) error {
	if c.Type == "chart" && !v.controls {
		return errors.New("chart requires view_controls")
	}
	if c.Actions != nil || c.Searchable || c.Sortable || c.PageSize != 0 {
		if !v.controls || c.Type != "table" {
			return errors.New("table options require a table and view_controls")
		}
	}
	if c.Preset != nil || c.Choices != nil || c.DisabledReason != "" {
		if !v.controls || !c.isControl() {
			return errors.New("control options require a button or form and view_controls")
		}
		return validateControlOptions(c)
	}
	return nil
}

func (v viewValidator) rowAction(action *Component, rows int) error {
	switch {
	case !action.isControl() || action.Children != nil:
		return errors.New("table action must be a button or form without children")
	case action.Row < 1 || action.Row > rows:
		return errors.New("row must identify a table row starting at 1")
	case action.Ticket == "":
		return errors.New("table action requires a ticket")
	}
	return v.component(action)
}

// Presets travel through JSON and Lua. Use the same exact integer range as command fields.
func controlScalar(value any) (any, error) {
	switch value.(type) {
	case string, bool:
		return value, nil
	}
	raw, err := json.Marshal(value)
	if err == nil {
		n := json.Number(raw)
		if i, err := n.Int64(); err == nil && i >= -maxFieldInteger && i <= maxFieldInteger {
			return n, nil
		}
	}
	return nil, errors.New("preset values must be strings, booleans or safe integers")
}

func validateControlOptions(c *Component) error {
	if c.DisabledReason != "" && strings.TrimSpace(c.DisabledReason) == "" {
		return errors.New("disabled_reason must not be blank")
	}
	for name, value := range c.Preset {
		if _, ok := c.Choices[name]; ok {
			return errors.New("a preset field cannot also have choices")
		}
		if _, err := controlScalar(value); err != nil {
			return err
		}
	}
	for _, options := range c.Choices {
		if len(options) == 0 {
			return errors.New("each field in choices requires at least one option")
		}
		if err := CheckList("choices", options, func(s string) bool { return strings.TrimSpace(s) != "" }); err != nil {
			return err
		}
	}
	return nil
}

// WalkControls visits each control, including disabled controls, in the original model order.
func WalkControls(components []Component, visit func(Component)) {
	walkView(components, "", 1, func(c *Component, _ string) {
		if c.isControl() {
			visit(*c)
		}
	})
}

// Matches checks the complete bound control and the separately selected target.
// A row action can keep a revision alive after a ticket leaves the queue, so
// standalone queue actions must also find their target in a ticket_list.
func (i ControlInspection) Matches(components []Component, kind, ticket string) bool {
	selection := kind == "queue" && i.Control.Row == 0 && ticket != ""
	target := i.Control.Ticket
	if selection && target == "" {
		target = ticket
	}
	if i.Control.DisabledReason != "" || target != ticket {
		return false
	}
	matched, listed := false, false
	walkView(components, "", 1, func(c *Component, _ string) {
		if c.isControl() && reflect.DeepEqual(*c, i.Control) {
			matched = true
		}
		if selection && c.Type == "ticket_list" && slices.Contains(c.Tickets, ticket) {
			listed = true
		}
	})
	return matched && (!selection || listed)
}

// ValidateViewControls checks a decoded model against the command catalog before BindView resolves its targets.
func ValidateViewControls(model ViewModel, desc ViewDescriptor, commands []CommandDescriptor) error {
	byID := make(map[string]*controlCommand)
	for i := range commands {
		command := &commands[i]
		if !slices.Contains(desc.Commands, command.ID) {
			continue
		}
		if _, ok := byID[command.ID]; ok {
			return errors.New("duplicate view command in catalog")
		}
		byID[command.ID] = &controlCommand{CommandDescriptor: command}
	}
	var err error
	WalkControls(model.Components, func(c Component) {
		if err != nil {
			return
		}
		command := byID[c.Command]
		switch {
		case command == nil:
			err = errors.New("unknown view command")
		case command.Scope != "ticket" && command.Scope != "board":
			err = errors.New("unknown view command scope")
		case c.Row != 0 && command.Scope != "ticket":
			err = errors.New("table actions require ticket commands")
		case len(c.Preset)+len(c.Choices) > 0:
			err = command.validateFields(c)
		}
	})
	return err
}

// Rows can share a command. Compile its field patterns once per view.
type controlCommand struct {
	*CommandDescriptor
	validator *fieldValidator
	public    map[string]*Field
}

func (cmd *controlCommand) validateFields(c Component) error {
	if cmd.validator == nil {
		fields := cmd.Fields
		cmd.validator = newFieldValidator()
		if err := cmd.validator.schema(fields, 2, 1); err != nil {
			return err
		}
		cmd.public = make(map[string]*Field)
		for i := range fields {
			f := &fields[i]
			if !f.Sensitive && f.Type != "credential" {
				cmd.public[f.Name] = f
			}
		}
	}
	// Other required arguments can come from the form. Do not apply defaults to the preset.
	for name, value := range c.Preset {
		f := cmd.public[name]
		if f == nil {
			return errors.New("preset requires a public command field")
		}
		scalar, err := controlScalar(value)
		if err != nil {
			return err
		}
		if err := cmd.validator.value(f, scalar, "preset."+name, false); err != nil {
			return err
		}
	}
	for name, options := range c.Choices {
		f := cmd.public[name]
		if f == nil || f.Type != "string" {
			return errors.New("choices require a public string field")
		}
		for _, option := range options {
			if err := cmd.validator.value(f, option, "choices."+name, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidateControlArgs checks command arguments after ValidateFields has applied defaults.
// The caller must also match the full control against a fresh view.
func ValidateControlArgs(control Component, args json.RawMessage) error {
	owner, id, _ := strings.Cut(control.Command, "/")
	if !control.isControl() || owner == "" || !ValidLocalID(id) || control.DisabledReason != "" {
		return errors.New("invalid or disabled control")
	}
	if err := validateControlOptions(&control); err != nil {
		return err
	}
	var values map[string]any
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	if !args.IsValid() || dec.Decode(&values) != nil || values == nil {
		return errors.New("command arguments must be a JSON object")
	}
	for name, preset := range control.Preset {
		want, err := controlScalar(preset)
		if err != nil || values[name] != want {
			return errors.New("command arguments do not match the preset")
		}
	}
	for name, options := range control.Choices {
		value, ok := values[name].(string)
		if !ok || !slices.Contains(options, value) {
			return errors.New("command arguments do not match the choices")
		}
	}
	return nil
}
