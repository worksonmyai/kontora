package tui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type pluginForm struct {
	command  pluginwire.CommandDescriptor
	revision string
	host     string
	inputs   []textinput.Model
	focus    int
	args     json.RawMessage
	err      error
}

func newPluginForm(prev *pluginScreen, c pluginwire.CommandDescriptor, target, host string, width int) *pluginScreen {
	c.Fields = pluginwire.PublicFields(c.Fields)
	f := &pluginForm{command: c, host: host, inputs: make([]textinput.Model, len(c.Fields))}
	s := &pluginScreen{prev: prev, title: c.Label, catalog: prev.catalog, form: f}
	if c.Scope == "ticket" {
		s.ticket = target
		f.revision = prev.revisions[target]
	}
	for i, field := range c.Fields {
		input := textinput.New()
		input.Cursor.SetMode(cursor.CursorStatic)
		input.Prompt = "  "
		input.KeyMap.Paste.SetEnabled(false)
		if field.Sensitive {
			input.EchoMode = textinput.EchoPassword
		}
		f.inputs[i] = input
	}
	f.setWidth(width)
	if len(f.inputs) == 0 {
		s.reviewArguments()
	} else {
		f.inputs[0].Focus()
	}
	return s
}

func (f *pluginForm) setWidth(width int) {
	for i := range f.inputs {
		input := &f.inputs[i]
		input.Width = max(width-6, 1)
		input.SetCursor(input.Position())
	}
}

func (s *pluginScreen) editArguments(key tea.KeyMsg) tea.Cmd {
	f := s.form
	f.err = nil
	switch {
	case isKey(key, "enter"):
		s.reviewArguments()
	case isKey(key, "tab", "shift+tab", "down", "up"):
		f.inputs[f.focus].Blur()
		step := 1
		if isKey(key, "shift+tab", "up") {
			step = -1
		}
		f.focus = (f.focus + step + len(f.inputs)) % len(f.inputs)
		return f.inputs[f.focus].Focus()
	default:
		if key.Type == tea.KeyRunes {
			key.Runes = []rune(pluginText(string(key.Runes)))
		}
		var cmd tea.Cmd
		f.inputs[f.focus], cmd = f.inputs[f.focus].Update(key)
		return cmd
	}
	return nil
}

func (s *pluginScreen) reviewArguments() {
	f := s.form
	c := f.command
	values := make(map[string]json.RawMessage)
	for i, field := range c.Fields {
		value := f.inputs[i].Value()
		if value == "" {
			continue
		}
		switch field.Type {
		case "string", "duration", "credential":
			values[field.Name], _ = json.Marshal(value)
		default:
			raw := json.RawMessage(value)
			if !raw.IsValid() {
				f.err = fmt.Errorf("%s: enter a valid %s value as JSON", field.Name, field.Type)
				return
			}
			values[field.Name] = raw
		}
	}
	// The daemon applies private defaults. Include only explicit input in the request.
	args, err := json.Marshal(values)
	if len(args) > 32<<10 {
		f.err = fmt.Errorf("command arguments exceed 32 KiB")
		return
	}
	if err == nil {
		_, err = pluginwire.ValidateFields(c.Fields, args)
	}
	if err != nil {
		f.err = err
		return
	}
	f.args = args
	s.confirm = true
	s.cursor = 0
	s.rows = []pluginRow{{text: "Run " + c.ID + " on " + joinPluginText(c.Scope, s.ticket, f.host) + "?"}}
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
		label := truncateStr("  "+pluginFieldHint(f.command.Fields[i]), width)
		if i == f.focus {
			label = styleColHeaderActive.Render(label)
		}
		rows = append(rows, label, f.inputs[i].View())
	}
	if f.err != nil {
		rows = append(rows, styleError.Render(truncateStr("  "+pluginText(f.err.Error()), width)))
	}
	return rows
}
