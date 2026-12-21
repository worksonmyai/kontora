package tui

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type pluginInput struct {
	field    pluginwire.Field
	path     string
	input    textinput.Model
	children []*pluginInput
	list     bool
	choices  []string
}

func newPluginInput(field pluginwire.Field, path string, structured bool) *pluginInput {
	p := &pluginInput{field: field, path: path}
	if structured {
		switch field.Type {
		case "object":
			for _, child := range field.Fields {
				p.children = append(p.children, newPluginInput(child, path+"."+child.Name, true))
			}
			return p
		case "list", "string_list":
			p.list = true
			return p
		case "bool":
			p.choices = []string{"true", "false"}
		case "string":
			if !field.Sensitive {
				p.choices = field.Enum
			}
		}
	}
	p.input = textinput.New()
	p.input.Cursor.SetMode(cursor.CursorStatic)
	p.input.Prompt = "  "
	p.input.KeyMap.Paste.SetEnabled(false)
	if field.Sensitive {
		p.input.EchoMode = textinput.EchoPassword
	}
	return p
}

func (f *pluginForm) indexInputs() {
	f.inputs = nil
	var add func(*pluginInput)
	add = func(p *pluginInput) {
		if p.list || len(p.children) == 0 {
			f.inputs = append(f.inputs, p)
		}
		for _, child := range p.children {
			add(child)
		}
	}
	for _, root := range f.roots {
		add(root)
	}
	f.setWidth(f.width)
}

func (p *pluginInput) update(f *pluginForm, key tea.KeyMsg) tea.Cmd {
	switch {
	case p.list:
		n := len(p.children)
		switch {
		case isKey(key, "+") && (p.field.MaxItems == nil || n < *p.field.MaxItems):
			item := pluginwire.Field{Type: "string", Sensitive: p.field.Sensitive}
			if p.field.Items != nil {
				item = *p.field.Items
			}
			p.children = append(p.children, newPluginInput(item, fmt.Sprintf("%s[%d]", p.path, n+1), true))
		case isKey(key, "-") && n > 0:
			p.children = slices.Delete(p.children, n-1, n)
		default:
			return nil
		}
		f.indexInputs()
	case len(p.choices) > 0 && isKey(key, "left", "right"):
		i := slices.Index(p.choices, p.input.Value())
		if isKey(key, "left") {
			i = (i + len(p.choices)) % (len(p.choices) + 1)
		} else {
			i++
		}
		if i == len(p.choices) {
			p.input.Reset()
		} else {
			p.input.SetValue(p.choices[i])
			p.input.CursorEnd()
		}
	default:
		if key.Type == tea.KeyRunes {
			key.Runes = []rune(pluginText(string(key.Runes)))
		}
		var cmd tea.Cmd
		p.input, cmd = p.input.Update(key)
		return cmd
	}
	return nil
}

func (p *pluginInput) hasInput() bool {
	if p.list {
		return p.children != nil // Removing the last item explicitly supplies an empty list.
	}
	if len(p.children) > 0 {
		return slices.ContainsFunc(p.children, (*pluginInput).hasInput)
	}
	return p.input.Value() != ""
}

func (p *pluginInput) value() (json.RawMessage, error) {
	if p.list {
		if p.children == nil && !p.field.Required {
			return nil, nil
		}
		items := make([]json.RawMessage, len(p.children))
		for i, child := range p.children {
			value, err := child.value()
			if err != nil {
				return nil, err
			}
			if value == nil {
				return nil, fmt.Errorf("%s is empty", child.path)
			}
			items[i] = value
		}
		return json.Marshal(items)
	}
	if len(p.children) > 0 {
		if !p.field.Required && !p.hasInput() {
			return nil, nil
		}
		values, err := pluginValues(p.children)
		if err != nil {
			return nil, err
		}
		return json.Marshal(values)
	}
	value := p.input.Value()
	if len(p.choices) > 0 && (value != "" || p.field.Required) && !slices.Contains(p.choices, value) {
		return nil, fmt.Errorf("choose a value for %s", p.path)
	}
	if value == "" {
		return nil, nil
	}
	switch p.field.Type {
	case "string", "duration", "credential":
		return json.Marshal(value)
	default:
		raw := json.RawMessage(value)
		if !raw.IsValid() {
			return nil, fmt.Errorf("%s: enter a valid %s value as JSON", p.path, p.field.Type)
		}
		return raw, nil
	}
}

func pluginValues(inputs []*pluginInput) (map[string]json.RawMessage, error) {
	values := make(map[string]json.RawMessage)
	for _, p := range inputs {
		value, err := p.value()
		if err != nil {
			return nil, err
		}
		if value != nil {
			values[p.field.Name] = value
		}
	}
	return values, nil
}
