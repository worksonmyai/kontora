package cli

import (
	"slices"
	"strconv"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func (s *pluginSchema) addPackage(d pluginwire.Descriptor) {
	s.Defs["PluginContext"].Properties["settings"] = schemaRef("Settings")
	s.Descriptor = new(publicPluginDescriptor(d, s.Defs))
}

func publicPluginDescriptor(d pluginwire.Descriptor, defs pluginDefs) pluginwire.Descriptor {
	fields := func(kind, id string, fields []pluginwire.Field) []pluginwire.Field {
		public := pluginwire.PublicFields(fields)
		if defs != nil {
			// Local IDs cannot contain adjacent separators, so __ distinguishes - from _.
			if id != "" {
				kind += "_" + strings.ReplaceAll(id, "-", "__")
			}
			defs.settings(kind, public)
		}
		return public
	}
	d.Settings = fields("Settings", "", d.Settings)
	d.ChannelTypes = slices.Clone(d.ChannelTypes)
	d.WaitModes = slices.Clone(d.WaitModes)
	d.Actions = slices.Clone(d.Actions)
	d.Commands = slices.Clone(d.Commands)
	for i := range d.ChannelTypes {
		c := &d.ChannelTypes[i]
		c.Fields = fields("ChannelSettings", c.Type, c.Fields)
	}
	for i := range d.WaitModes {
		w := &d.WaitModes[i]
		w.Fields = fields("WaitSettings", w.Mode, w.Fields)
	}
	for i := range d.Actions {
		a := &d.Actions[i]
		a.Fields = fields("ActionSettings", a.Name, a.Fields)
	}
	for i := range d.Commands {
		c := &d.Commands[i]
		c.Fields = fields("CommandArgs", c.ID, c.Fields)
		c.Result = fields("CommandResult", c.ID, c.Result)
	}
	return d
}

func (defs pluginDefs) settings(name string, fields []pluginwire.Field) {
	d := schemaObject()
	defs[name] = d
	for i, f := range fields {
		if f.Required {
			d.Required = append(d.Required, f.Name)
		}
		// Field names are arbitrary strings, not necessarily Lua identifiers.
		d.Properties[f.Name] = defs.setting(name+"___"+strconv.Itoa(i+1), f)
	}
}

func (defs pluginDefs) setting(name string, f pluginwire.Field) *pluginType {
	t := &pluginType{
		Description: f.Doc, Enum: f.Enum, Default: f.Default, Sensitive: f.Sensitive,
		Min: f.Min, Max: f.Max, MinLength: f.MinLength, MaxLength: f.MaxLength,
		MinItems: f.MinItems, MaxItems: f.MaxItems, Pattern: f.Pattern,
	}
	switch f.Type {
	case "object":
		defs.settings(name, f.Fields)
		t.Ref = schemaRef(name).Ref
	case "list":
		t.Type, t.Items = "array", defs.setting(name, *f.Items)
	case "string_list":
		t.Type, t.Items = "array", &pluginType{Type: "string"}
	case "int":
		t.Type = "integer"
	case "bool":
		t.Type = "boolean"
	default: // Strings, durations and credential names are strings in Lua.
		t.Type = "string"
	}
	return t
}
