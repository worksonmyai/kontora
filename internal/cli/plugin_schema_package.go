package cli

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func (s *pluginSchema) addPackage(d pluginwire.Descriptor) {
	defs := s.Defs
	defs["PluginContext"].Properties["settings"] = schemaRef("Settings")
	d = publicPluginDescriptor(d, defs)
	s.Descriptor = &d
	s.packageEvents(d)
	defs.packageControls(d)
	if len(d.TicketFields) > 0 {
		fields := make([]pluginwire.Field, len(d.TicketFields))
		for i, f := range d.TicketFields {
			fields[i] = f.Field
		}
		defs.settings("TicketFieldValues", fields)
	}
	for _, c := range d.Collections {
		defs.settings("RecordData"+packageTypeSuffix(c.ID), c.Fields)
	}
	for alias, contract := range d.CollectionReads {
		defs.settings("RecordData"+packageTypeSuffix(alias), contract.Fields)
	}
	for _, c := range d.ChannelTypes {
		decl, suffix := defs.packageCallback("channels", "type", c.Type)
		defs.specialize("Channel", suffix)["settings"] = schemaRef("ChannelSettings" + suffix)
		decl["deliver"] = &pluginType{Lua: "fun(channel: Kontora.Channel" + suffix + ", event: Kontora.Event)"}
	}
	for _, w := range d.WaitModes {
		decl, suffix := defs.packageCallback("waits", "mode", w.Mode)
		decl["probe"] = defs.workflowCallback("Probe", "WaitSettings", suffix, w.Ports, w.Accepts, w.Produces)
	}
	for _, a := range d.Actions {
		decl, suffix := defs.packageCallback("actions", "name", a.Name)
		decl["run"] = defs.workflowCallback("Action", "ActionSettings", suffix, a.Ports, a.Accepts, a.Produces)
	}
	for _, tool := range d.Tools {
		decl, suffix := defs.packageCallback("tools", "id", tool.ID)
		defs.settings("ToolArgs"+suffix, tool.Fields)
		defs.settings("ToolSnapshot"+suffix, tool.Snapshot.Fields)
		input := defs.specialize("ToolInput", suffix)
		input["args"] = schemaRef("ToolArgs" + suffix)
		input["snapshot"] = schemaRef("ToolSnapshot" + suffix)
		decl["run"] = &pluginType{Lua: "fun(input: Kontora.ToolInput" + suffix + "): string"}
	}
	jobArgs := make(map[string][]*pluginType)
	for _, c := range d.Commands {
		if c.Job != "" {
			jobArgs[c.Job] = append(jobArgs[c.Job], schemaRef("CommandArgs"+packageTypeSuffix(c.ID)))
		}
	}
	for _, job := range d.Jobs {
		decl, suffix := defs.packageCallback("jobs", "name", job.Name)
		args := jobArgs[job.Name]
		input := defs.specialize("JobInput", suffix)
		if len(args) == 1 {
			input["args"] = args[0]
		} else if len(args) > 1 {
			// Launchers can have overlapping argument shapes.
			input["args"] = &pluginType{AnyOf: args}
		}
		decl["step"] = &pluginType{Lua: "fun(input: Kontora.JobInput" + suffix + "): Kontora.JobStep"}
	}
	for _, c := range d.Commands {
		decl, suffix := defs.packageCallback("commands", "id", c.ID)
		variant := defs["CommandDescriptor"+suffix]
		variant.OneOf = nil
		if c.Job != "" {
			delete(decl, "run")
			decl["job"] = &pluginType{Type: "string", Enum: []string{c.Job}}
			decl["scope"] = &pluginType{Type: "string", Enum: []string{"board"}}
			variant.Required = append(slices.Clone(variant.Required), "job", "confirmation")
			continue
		}
		delete(decl, "job")
		variant.Required = append(slices.Clone(variant.Required), "run")
		defs.specialize("CommandInput", suffix)["args"] = schemaRef("CommandArgs" + suffix)
		result := "Kontora.CommandResult" + suffix
		if len(c.Refusals) > 0 {
			result += "|userdata"
		}
		decl["run"] = &pluginType{Lua: "fun(input: Kontora.CommandInput" + suffix + "): " + result}
	}
}

func (defs pluginDefs) packageControls(d pluginwire.Descriptor) {
	controls := make(map[string]bool)
	for _, view := range d.Views {
		enabled := slices.Contains(view.Features, "view_controls")
		for _, id := range view.Commands {
			controls[id] = controls[id] || enabled
		}
	}
	component := defs["Component"]
	component.Properties["command"].Enum = slices.Sorted(maps.Keys(controls))
	actions := component.Properties["actions"]
	commands := defs["ViewDescriptor"].Properties["commands"].Items
	for _, command := range d.Commands {
		commands.Enum = append(commands.Enum, command.ID)
		if !controls[command.ID] {
			continue
		}
		suffix := packageTypeSuffix(command.ID)
		preset, choices := schemaObject(), schemaObject()
		for _, field := range command.Fields {
			if field.Sensitive || !slices.Contains([]string{"string", "int", "bool", "duration"}, field.Type) {
				continue
			}
			// Presets constrain only the supplied fields. The form collects other required arguments.
			value := *defs["CommandArgs"+suffix].Properties[field.Name]
			value.Default = nil
			preset.Properties[field.Name] = &value
			if field.Type == "string" {
				choices.Properties[field.Name] = &pluginType{Type: "array", Items: &value, MinItems: new(1), UniqueItems: true}
			}
		}
		defs["ControlPreset"+suffix], defs["ControlChoices"+suffix] = preset, choices
		options := pluginDefs{"preset": schemaRef("ControlPreset" + suffix), "choices": schemaRef("ControlChoices" + suffix)}
		id := &pluginType{Type: "string", Enum: []string{command.ID}}
		component.AllOf = append(component.AllOf, &pluginType{If: schemaProperty("command", id), Then: &pluginType{Properties: options}})
		if command.Scope == "ticket" {
			row := defs.specialize("RowAction", suffix)
			row["command"] = id
			maps.Copy(row, options)
			actions.Items.OneOf = append(actions.Items.OneOf, schemaRef("RowAction"+suffix))
		}
	}
	if len(actions.Items.OneOf) == 0 {
		actions.MaxItems = new(0)
	}
}

func (s *pluginSchema) packageEvents(d pluginwire.Descriptor) {
	defs := s.Defs
	var requests []*pluginType
	for _, name := range slices.Sorted(maps.Keys(d.Topics)) {
		suffix := packageTypeSuffix(name)
		contract := d.Topics[name]
		defs.settings("TopicData"+suffix, contract.Fields)
		topic := &pluginType{Type: "string", Enum: []string{name}}
		data := schemaRef("TopicData" + suffix)
		e := defs.specialize("TopicEvent", suffix)
		e["kind"], e["data"] = topic, data
		e["version"] = &pluginType{Type: "integer", Const: contract.Version}
		if slices.Contains(d.Permissions, "events.publish:"+name) {
			req := defs.specialize("EmitRequest", suffix)
			req["topic"], req["data"] = topic, data
			requests = append(requests, schemaRef("EmitRequest"+suffix))
		}
	}
	if len(requests) > 0 {
		call := s.Host["events.emit"]
		call.Request = &pluginType{OneOf: requests}
		call.Signature = "fun(options: " + call.Request.luaType() + "): " + call.Response.luaType()
		s.Host["events.emit"] = call
	}
	for _, sub := range d.Subscriptions {
		decl, suffix := defs.packageCallback("subscriptions", "id", sub.ID)
		variant := defs["SubscriptionDescriptor"+suffix]
		variant.OneOf = nil
		input := defs.specialize("SubscriptionInput", suffix)
		decl["handle"] = &pluginType{Lua: "fun(input: Kontora.SubscriptionInput" + suffix + ")"}
		if sub.Topic == "" {
			delete(decl, "topic")
			decl["event"] = &pluginType{Type: "string", Enum: []string{sub.Event}}
			variant.Required = append(slices.Clone(variant.Required), "event")
			input["event"] = schemaRef("LifecycleEvent")
		} else {
			delete(decl, "event")
			decl["topic"] = &pluginType{Type: "string", Enum: []string{sub.Topic}}
			decl["durable"] = &pluginType{Type: "boolean", Not: map[string]bool{"const": false}, Lua: "true"}
			variant.Required = append(slices.Clone(variant.Required), "topic", "durable")
			input["event"] = schemaRef("TopicEvent" + packageTypeSuffix(sub.Topic))
		}
	}
}

func (defs pluginDefs) workflowCallback(kind, settings, suffix string, ports []string, accepts, produces map[string]pluginwire.Contract) *pluginType {
	input := kind + "Input"
	props := defs.specialize(input, suffix)
	props["settings"] = schemaRef(settings + suffix)
	if len(accepts) == 0 {
		delete(props, "bindings")
	} else {
		name := kind + "Bindings" + suffix
		bindings := schemaObject(slices.Sorted(maps.Keys(accepts))...)
		for i, key := range bindings.Required {
			typ := name + "___" + strconv.Itoa(i+1)
			defs.settings(typ, accepts[key].Fields)
			bindings.Properties[key] = schemaRef(typ)
		}
		defs[name] = bindings
		props["bindings"] = schemaRef(name)
		d := defs[input+suffix]
		d.Required = append(slices.Clone(d.Required), "bindings")
	}

	// Each port has its own data type. A pending probe has neither a port nor data.
	result := kind + "Result"
	var variants []string
	for i, port := range ports {
		variant := suffix + "___" + strconv.Itoa(i+1)
		fields := defs.specialize(result, variant)
		defs[result+variant].Required = []string{"port"}
		fields["port"] = &pluginType{Type: "string", Enum: []string{port}}
		delete(fields, "data")
		if contract, ok := produces[port]; ok {
			name := kind + "Data" + variant
			defs.settings(name, contract.Fields)
			fields["data"] = schemaRef(name)
		}
		variants = append(variants, "Kontora."+result+variant)
	}
	if kind == "Probe" {
		pending := defs.specialize(result, suffix)
		for _, key := range []string{"port", "outputs", "data"} {
			delete(pending, key)
		}
		variants = append(variants, "Kontora."+result+suffix, "nil")
	}
	return &pluginType{Lua: "fun(input: Kontora." + input + suffix + "): " + strings.Join(variants, "|")}
}

// Local IDs cannot contain adjacent separators, so __ distinguishes - from _.
func packageTypeSuffix(id string) string {
	return "_" + strings.ReplaceAll(id, "-", "__")
}

// Keep each callback paired with its declaration ID. A union of arguments and
// a separate union of results would let one command return another's result.
func (defs pluginDefs) packageCallback(group, key, id string) (pluginDefs, string) {
	items := defs["Descriptor"].Properties[group].Items
	base := strings.TrimPrefix(items.Ref, "#/$defs/")
	suffix := packageTypeSuffix(id)
	items.OneOf = append(items.OneOf, schemaRef(base+suffix))
	props := defs.specialize(base, suffix)
	props[key] = &pluginType{Type: "string", Enum: []string{id}}
	return props, suffix
}

func (defs pluginDefs) specialize(name, suffix string) pluginDefs {
	d := *defs[name]
	d.Properties = maps.Clone(d.Properties)
	defs[name+suffix] = &d
	return d.Properties
}

func publicPluginDescriptor(d pluginwire.Descriptor, defs pluginDefs) pluginwire.Descriptor {
	fields := func(kind, id string, fields []pluginwire.Field) []pluginwire.Field {
		public := pluginwire.PublicFields(fields)
		if defs != nil {
			if id != "" {
				kind += packageTypeSuffix(id)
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
