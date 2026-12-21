package cli

import "github.com/worksonmyai/kontora/internal/pluginwire"

func schemaProperty(key string, value *pluginType) *pluginType {
	return &pluginType{Required: []string{key}, Properties: pluginDefs{key: value}}
}

func requireSchemaFeature(condition *pluginType, feature string) *pluginType {
	return &pluginType{If: condition, Then: schemaProperty("required_features", &pluginType{Contains: &pluginType{Enum: []string{feature}}})}
}

func viewFeature(name string) *pluginType {
	return schemaProperty("features", &pluginType{Contains: &pluginType{Enum: []string{name}}})
}

func (defs pluginDefs) viewDeclarations() {
	view := defs["ViewDescriptor"]
	view.Properties["kind"].Enum = []string{"page", "board_filter", "queue", "card_badge", "ticket_panel", "ticket_tab", "workflow_evidence", "today_widget", "settings", "command_menu"}
	features := view.Properties["features"]
	features.Items.Enum = []string{"view_controls", "review_report"}
	features.UniqueItems = true
	features.Description = "List each feature here and in required_features. Use view_controls for interactive controls or charts. Add review_report on workflow_evidence for the selected report."
	view.AllOf = []*pluginType{{If: viewFeature("review_report"), Then: &pluginType{AllOf: []*pluginType{
		schemaProperty("kind", &pluginType{Enum: []string{"workflow_evidence"}}), viewFeature("view_controls"),
	}}}}
	view.If = schemaProperty("features", &pluginType{MinItems: new(1)})
	view.Then = schemaProperty("kind", &pluginType{Enum: []string{"page", "queue", "ticket_panel", "ticket_tab", "workflow_evidence"}})
	commands := view.Properties["commands"]
	commands.Items.Pattern, commands.Items.MaxLength = pluginwire.LocalIDPattern, new(pluginwire.MaxLocalIDLength)
	commands.UniqueItems = true
	commands.Description = "List the local IDs of all commands used by this view. Row actions require ticket commands."

	expires := defs["ViewModel"].Properties["expires_at"]
	expires.Min = new(1)
	expires.Description = "Review report views only. Unix timestamp in seconds when the snapshot becomes stale."
	component := defs["Component"]
	p := component.Properties
	delete(p, "report_binding") // Only the host can bind a rendered control.
	p["type"].Enum = []string{"text", "badge", "stat", "table", "ticket_list", "key_value", "progress", "link", "button", "form", "chart"}
	p["tone"].Enum = []string{"ok", "warn", "error", "neutral"}
	p["columns"].MinItems, p["columns"].MaxItems = new(1), new(16)
	p["columns"].Items.Pattern = `\S`
	p["rows"].MaxItems = new(200)
	p["rows"].Description = "Use one string per column. Clients can display the same rows as a table instead of a chart."
	p["searchable"].Description = "Search the rows in this snapshot."
	p["sortable"].Description = "Sort locally without changing the row numbers of actions."
	p["page_size"].Min, p["page_size"].Max = new(0), new(200)
	p["page_size"].Description = "Rows per page in this snapshot. Zero disables paging."
	p["preset"].Description = "Lock public scalar arguments to these values. Each value must satisfy its command field."
	p["preset"].Additional = &pluginType{OneOf: []*pluginType{{Type: "string"}, {Type: "integer", Min: new(1 - 1<<53), Max: new(1<<53 - 1)}, {Type: "boolean"}}}
	p["choices"].Description = "Restrict public string arguments to choices from this snapshot. Do not list a field in both choices and preset."
	p["choices"].Additional = &pluginType{Type: "array", Items: &pluginType{Type: "string", Pattern: `\S`}, MinItems: new(1), UniqueItems: true}
	p["disabled_reason"].Description = "Explain why the client must disable this control."
	p["disabled_reason"].Pattern = `^$|\S`
	p["disabled_reason"].Not = &pluginType{Pattern: pluginwire.DisplayMarkupPattern()}
	p["row"].Min, p["row"].Max = new(1), new(200)
	p["row"].Description = "Original row number, starting at 1 before filtering, sorting or paging."
	action := schemaObject("type", "row", "ticket", "command")
	action.Properties["type"].Enum = []string{"button", "form"}
	action.Properties["command"].Pattern = pluginwire.LocalIDPattern
	action.Properties["command"].MaxLength = new(pluginwire.MaxLocalIDLength)
	action.Properties["ticket"].MinLength = new(1)
	for _, key := range []string{"row", "label", "tone", "text", "value", "preset", "choices", "disabled_reason"} {
		action.Properties[key] = p[key]
	}
	defs["RowAction"] = action
	delete(p, "row")
	p["actions"].Items = schemaRef("RowAction")
	p["actions"].Description = "Bind a ticket command to a row in this table."
	component.AllOf = []*pluginType{
		{If: schemaProperty("type", action.Properties["type"]), Then: &pluginType{Required: []string{"command"}}},
		{If: schemaProperty("type", &pluginType{Enum: []string{"table", "chart"}}), Then: &pluginType{Required: []string{"columns"}}},
	}
	restrict := func(kinds []string, keys ...string) {
		for _, key := range keys {
			component.AllOf = append(component.AllOf, &pluginType{If: &pluginType{Required: []string{key}}, Then: schemaProperty("type", &pluginType{Enum: kinds})})
		}
	}
	restrict([]string{"table"}, "actions", "searchable", "sortable", "page_size")
	restrict([]string{"table", "chart"}, "columns", "rows")
	restrict(action.Properties["type"].Enum, "command", "preset", "choices", "disabled_reason")
}
