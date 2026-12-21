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

func (defs pluginDefs) pageDeclarations() {
	view := defs["ViewDescriptor"]
	view.Properties["toolbar"].Description = "Offer a shortcut to this page on the board toolbar."
	view.Properties["query"].Description = "Request view_queries and tickets.read to receive a page of primary tickets."
	page := schemaProperty("kind", &pluginType{Enum: []string{"page"}})
	query := &pluginType{Required: []string{"query"}}
	view.AllOf = append(view.AllOf,
		&pluginType{If: query, Then: page},
		&pluginType{If: schemaProperty("toolbar", &pluginType{Not: map[string]bool{"const": false}}), Then: page},
		&pluginType{If: viewFeature("view_queries"), Then: query},
		&pluginType{If: viewFeature("rich_views"), Then: schemaProperty("kind", &pluginType{Enum: []string{"page", "ticket_tab"}})},
	)
	paged := schemaProperty("views", &pluginType{Contains: query})
	root := defs["Descriptor"]
	root.AllOf = append(root.AllOf, requireSchemaFeature(paged, "view_queries"),
		&pluginType{If: paged, Then: schemaProperty("permissions", &pluginType{Contains: &pluginType{Enum: []string{"tickets.read"}}})})
	q := defs["ViewQuery"].Properties
	q["filters"].UniqueItems, q["sort"].UniqueItems = true, true
	q["filters"].Items.Enum = []string{"text", "project", "status"}
	q["sort"].Items.Enum = []string{"title", "created_at"}
	q["page_size"].Min, q["page_size"].Max = new(1), new(pluginwire.MaxViewPageSize)
	defs["PageQuery"].Properties["sort"].Enum = q["sort"].Items.Enum
	defs["ViewPage"].Properties["total"].Min = new(0)
	defs["ViewPage"].Properties["snapshot"].MinLength = new(1)
}

func (defs pluginDefs) viewDeclarations() {
	view := defs["ViewDescriptor"]
	view.Properties["kind"].Enum = []string{"page", "board_filter", "queue", "card_badge", "ticket_panel", "ticket_tab", "workflow_evidence", "today_widget", "settings", "command_menu"}
	features := view.Properties["features"]
	features.Items.Enum = []string{"view_controls", "review_report", "view_queries", "rich_views"}
	features.UniqueItems = true
	features.Description = "List each feature here and in required_features. Use view_controls for interactive controls or charts. Add review_report on workflow_evidence for the selected report, view_queries for paging or rich_views for structured content."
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
	p["type"].Enum = []string{"text", "badge", "stat", "table", "ticket_list", "key_value", "progress", "link", "button", "form", "chart", "section", "tabs", "tab", "timeline", "event", "code", "diff"}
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
	restrict([]string{"diff"}, "lines")
	defs.richComponents()
}

func (defs pluginDefs) richComponents() {
	component := defs["Component"]
	p := component.Properties
	p["lines"].MinItems, p["lines"].MaxItems = new(1), new(200)
	defs["DiffLine"].Properties["kind"].Enum = []string{"context", "add", "remove"}
	defs["DiffLine"].Properties["text"].Not = &pluginType{Pattern: pluginwire.DisplayMarkupPattern()}
	component.Description = "Use rich_views for section, tabs, tab, timeline, event, code and diff. Supply plain text, never markup or file paths."
	when := func(kinds []string, rule *pluginType) {
		component.AllOf = append(component.AllOf, &pluginType{If: schemaProperty("type", &pluginType{Enum: kinds}), Then: rule})
	}
	when([]string{"code"}, schemaProperty("text", &pluginType{Pattern: `\S`, Not: &pluginType{Pattern: pluginwire.DisplayMarkupPattern()}}))
	when([]string{"diff"}, &pluginType{Required: []string{"lines"}})
	when([]string{"code", "diff"}, &pluginType{Not: &pluginType{Required: []string{"children"}}})
	when([]string{"section", "tab", "event"}, schemaProperty("label", &pluginType{Pattern: `\S`}))
	when([]string{"section", "tabs", "tab", "timeline", "event"}, schemaProperty("children", &pluginType{MinItems: new(1)}))
	// A tab or event must be directly inside its matching container.
	defs["ViewModel"].Properties["components"].Items.Not = schemaProperty("type", &pluginType{Enum: []string{"tab", "event"}})
	for _, pair := range [][2]string{{"tabs", "tab"}, {"timeline", "event"}} {
		parent, child := pair[0], schemaProperty("type", &pluginType{Enum: []string{pair[1]}})
		when([]string{parent}, schemaProperty("children", &pluginType{Items: child}))
		component.AllOf = append(component.AllOf, &pluginType{
			If: schemaProperty("children", &pluginType{Contains: child}), Then: schemaProperty("type", &pluginType{Enum: []string{parent}}),
		})
	}
}
