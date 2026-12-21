package tui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type pluginForm struct {
	command    pluginwire.CommandDescriptor
	revision   string
	host       string
	inspection *pluginwire.ControlInspection
	roots      []*pluginInput
	inputs     []*pluginInput
	width      int
	focus      int
	args       json.RawMessage
	err        error
}

func newPluginForm(prev *pluginScreen, c pluginwire.CommandDescriptor, target, host string, width int, inspection *pluginwire.ControlInspection) *pluginScreen {
	c.Fields = pluginwire.PublicFields(c.Fields)
	f := &pluginForm{command: c, host: host, width: width, inspection: inspection}
	s := &pluginScreen{prev: prev, title: c.Label, catalog: prev.catalog, form: f}
	if c.Scope == "ticket" {
		s.ticket = target
		f.revision = prev.revisions[target]
	}
	for _, field := range c.Fields {
		if inspection != nil {
			if _, locked := inspection.Control.Preset[field.Name]; locked {
				continue
			}
			if choices := inspection.Control.Choices[field.Name]; len(choices) > 0 {
				field.Enum = choices
				if value, ok := field.Default.(string); !ok || !slices.Contains(choices, value) {
					field.Required, field.Default = true, nil
				}
			}
		}
		f.roots = append(f.roots, newPluginInput(field, field.Name, inspection != nil))
	}
	f.indexInputs()
	if len(f.inputs) == 0 {
		s.reviewArguments()
	} else if !f.inputs[0].list {
		f.inputs[0].input.Focus()
	}
	return s
}

func (f *pluginForm) setWidth(width int) {
	f.width = width
	for _, p := range f.inputs {
		if p.list {
			continue
		}
		input := &p.input
		input.Width = max(width-6, 1)
		input.SetCursor(input.Position())
	}
}

func (s *pluginScreen) editArguments(key tea.KeyMsg) tea.Cmd {
	f := s.form
	if len(f.inputs) == 0 {
		return nil
	}
	f.err = nil
	current := f.inputs[f.focus]
	switch {
	case isKey(key, "enter"):
		s.reviewArguments()
	case isKey(key, "tab", "shift+tab", "down", "up"):
		if !current.list {
			current.input.Blur()
		}
		step := 1
		if isKey(key, "shift+tab", "up") {
			step = -1
		}
		f.focus = (f.focus + step + len(f.inputs)) % len(f.inputs)
		if next := f.inputs[f.focus]; !next.list {
			return next.input.Focus()
		}
	default:
		return current.update(f, key)
	}
	return nil
}

func (s *pluginScreen) reviewArguments() {
	f := s.form
	c := f.command
	values, err := pluginValues(f.roots)
	if err != nil {
		f.err = err
		return
	}
	if f.inspection != nil {
		for name, value := range f.inspection.Control.Preset {
			values[name], _ = json.Marshal(value)
		}
	}
	// The daemon applies private defaults. Include only explicit input in the request.
	args, err := json.Marshal(values)
	if len(args) > 32<<10 {
		f.err = fmt.Errorf("command arguments exceed 32 KiB")
		return
	}
	if err == nil {
		var expanded json.RawMessage
		expanded, err = pluginwire.ValidateFields(c.Fields, args)
		if err == nil && f.inspection != nil {
			err = pluginwire.ValidateControlArgs(f.inspection.Control, expanded)
		}
	}
	if err != nil {
		f.err = err
		return
	}
	f.args = args
	s.confirm = true
	s.cursor = 0
	s.confirmationRows(values)
}

func (s *pluginScreen) confirmationRows(values map[string]json.RawMessage) {
	f := s.form
	c := f.command
	s.rows = []pluginRow{{text: "Run " + c.ID + " on " + joinPluginText(c.Scope, s.ticket, f.host) + "?"}}
	if f.inspection != nil {
		control := f.inspection.Control
		label := joinPluginText(f.inspection.View, control.Label)
		if control.Row > 0 {
			label += fmt.Sprintf(" · original row %d", control.Row)
		}
		s.rows = append(s.rows, pluginRow{text: label})
	}
	if c.Confirmation != "" {
		s.rows = append(s.rows, pluginRow{text: c.Confirmation})
	}
	if s.ticket != "" {
		s.rows = append(s.rows, pluginRow{text: "Ticket revision: " + f.revision})
	}
	for _, effect := range c.Effects {
		s.rows = append(s.rows, pluginRow{text: "Effect: " + effect})
	}
	for _, field := range c.Fields {
		value, ok := values[field.Name]
		if !ok && field.Default == nil {
			continue
		}
		if !ok {
			value, _ = json.Marshal(field.Default)
		}
		text := string(value)
		if field.Sensitive {
			text = "[hidden]"
		}
		s.rows = append(s.rows, pluginRow{text: field.Name + ": " + text})
	}
}

func pluginFieldType(f pluginwire.Field) string {
	switch f.Type {
	case "bool":
		return "true or false"
	case "credential":
		return "credential name"
	case "object":
		names := make([]string, 0, len(f.Fields))
		for _, child := range f.Fields {
			names = append(names, child.Name+": "+pluginFieldType(child))
		}
		return "{" + strings.Join(names, ", ") + "}"
	case "string_list":
		return "[string]"
	case "list":
		if f.Items != nil {
			return "[" + pluginFieldType(*f.Items) + "]"
		}
	}
	if len(f.Enum) > 0 && !f.Sensitive {
		return strings.Join(f.Enum, " | ")
	}
	return f.Type
}

func pluginFieldHint(f pluginwire.Field) string {
	kind := pluginFieldType(f)
	switch f.Type {
	case "object", "list", "string_list":
		kind = "JSON " + kind
	}
	if f.Required {
		kind += ", required"
	} else if f.Default != nil {
		data, _ := json.Marshal(f.Default)
		kind += ", default: " + string(data)
	}
	return pluginText(joinPluginText(f.Name, kind, f.Doc))
}

func (f *pluginForm) render(width, height int) []string {
	size := max(1, (height-6)/2)
	start := max(0, f.focus-size+1)
	var rows []string
	for i := start; i < min(len(f.inputs), start+size); i++ {
		p := f.inputs[i]
		field := p.field
		field.Name = p.path
		hint := pluginFieldHint(field)
		var value string
		if p.list {
			hint = fmt.Sprintf("%s · %d items", pluginText(p.path), len(p.children))
			value = truncateStr("  + add item · - remove last", width)
		} else {
			if len(p.choices) > 0 {
				hint = "left/right · " + hint
			}
			value = p.input.View()
		}
		label := truncateStr("  "+hint, width)
		if i == f.focus {
			label = styleColHeaderActive.Render(label)
		}
		rows = append(rows, label, value)
	}
	if f.inspection != nil && len(f.inspection.Control.Preset) > 0 {
		preset, _ := json.Marshal(f.inspection.Control.Preset)
		rows = append(rows, truncateStr("  Locked: "+pluginText(string(preset)), width))
	}
	if f.err != nil {
		rows = append(rows, styleError.Render(truncateStr("  "+pluginText(f.err.Error()), width)))
	}
	return rows
}
