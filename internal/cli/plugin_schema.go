package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// PluginSchema describes the table passed to k.plugin. Both formats use the
// same definitions, including the public fields of an optional API 2 package.
func PluginSchema(ctx context.Context, w io.Writer, configPath, target string, lua bool) error {
	s := newPluginSchema()
	if target != "" {
		d, err := schemaPackage(ctx, configPath, target)
		if err != nil {
			return err
		}
		s.addPackage(d)
	}
	if lua {
		return s.writeLua(w)
	}
	return writePluginJSON(w, s)
}

// Use a configured alias only to find the package. The worker must describe
// the same declarations without installation settings, grants or providers.
func schemaPackage(ctx context.Context, configPath, target string) (pluginwire.Descriptor, error) {
	path, explicit := strings.CutPrefix(target, "package:")
	if !explicit && !strings.ContainsAny(path, `/\`) && path != "." && path != ".." && !strings.HasSuffix(path, ".lua") {
		cfg, err := configload.LoadPluginConfig(configPath)
		if err != nil && !errors.Is(err, config.ErrNotFound) {
			return pluginwire.Descriptor{}, err
		}
		if cfg != nil {
			if entry, ok := cfg.Plugins[target]; ok {
				if entry.Package == "" {
					return pluginwire.Descriptor{}, fmt.Errorf("plugin %q is not an API 2 package", target)
				}
				path, err = catalog.ConfiguredScriptPath(cfg, target)
				if err != nil {
					return pluginwire.Descriptor{}, err
				}
			}
		}
	}
	if path == "" {
		return pluginwire.Descriptor{}, errors.New("missing package path")
	}
	p, err := configload.LoadConfigured(ctx, "", config.ExpandTilde(path), config.Plugin{Package: path}, lua.Options{})
	if err != nil {
		return pluginwire.Descriptor{}, err
	}
	return p.Descriptor, p.Runtime.Close(context.Background())
}

type pluginSchema struct {
	Schema      string                 `json:"$schema"`
	Ref         string                 `json:"$ref"`
	Description string                 `json:"description"`
	API         int                    `json:"api_version"`
	Features    []string               `json:"features"`
	Host        map[string]pluginCall  `json:"host"`
	Defs        pluginDefs             `json:"$defs"`
	Descriptor  *pluginwire.Descriptor `json:"descriptor,omitempty"`
}

type pluginDefs map[string]*pluginType

type pluginType struct {
	Ref           string        `json:"$ref,omitempty"`
	Type          string        `json:"type,omitempty"`
	Description   string        `json:"description,omitempty"`
	Properties    pluginDefs    `json:"properties,omitempty"`
	PropertyNames *pluginType   `json:"propertyNames,omitempty"`
	Additional    any           `json:"additionalProperties,omitempty"` // bool or *pluginType
	Required      []string      `json:"required,omitempty"`
	Items         *pluginType   `json:"items,omitempty"`
	OneOf         []*pluginType `json:"oneOf,omitempty"`
	AnyOf         []*pluginType `json:"anyOf,omitempty"`
	AllOf         []*pluginType `json:"allOf,omitempty"`
	If            *pluginType   `json:"if,omitempty"`
	Then          *pluginType   `json:"then,omitempty"`
	Contains      *pluginType   `json:"contains,omitempty"`
	UniqueItems   bool          `json:"uniqueItems,omitempty"`
	Enum          []string      `json:"enum,omitempty"`
	Const         int           `json:"const,omitempty"`
	Lua           string        `json:"x-lua,omitempty"`
	Default       any           `json:"default,omitempty"`
	Sensitive     bool          `json:"writeOnly,omitempty"`
	Min           *int          `json:"minimum,omitempty"`
	Max           *int          `json:"maximum,omitempty"`
	MinLength     *int          `json:"minLength,omitempty"`
	MaxLength     *int          `json:"maxLength,omitempty"`
	MinItems      *int          `json:"minItems,omitempty"`
	MaxItems      *int          `json:"maxItems,omitempty"`
	Pattern       string        `json:"pattern,omitempty"`
	Not           any           `json:"not,omitempty"`
}

func schemaRef(name string) *pluginType { return &pluginType{Ref: "#/$defs/" + name} }

func schemaObject(required ...string) *pluginType {
	d := &pluginType{Type: "object", Properties: make(pluginDefs), Additional: false, Required: required}
	for _, key := range required {
		d.Properties[key] = &pluginType{Type: "string"}
	}
	return d
}

// The wire types own field names and nesting. Register a definition before
// visiting children because Field and Component are recursive.
func (defs pluginDefs) wire(t reflect.Type) *pluginType {
	switch t {
	case reflect.TypeFor[json.RawMessage]():
		return &pluginType{}
	case reflect.TypeFor[time.Time](), reflect.TypeFor[time.Duration]():
		return &pluginType{Type: "string"}
	}
	switch t.Kind() { //nolint:exhaustive // Only types used by the public JSON payloads need a specific schema.
	case reflect.Pointer:
		return defs.wire(t.Elem())
	case reflect.Slice:
		return &pluginType{Type: "array", Items: defs.wire(t.Elem())}
	case reflect.String:
		return &pluginType{Type: "string"}
	case reflect.Bool:
		return &pluginType{Type: "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return &pluginType{Type: "integer"}
	case reflect.Float32, reflect.Float64:
		return &pluginType{Type: "number"}
	case reflect.Map:
		return &pluginType{Type: "object", Additional: defs.wire(t.Elem())}
	case reflect.Struct:
		return defs.wireObject(t)
	default:
		return &pluginType{}
	}
}

func (defs pluginDefs) wireObject(t reflect.Type) *pluginType {
	name := t.Name()
	if t == reflect.TypeFor[event.Event]() {
		name = "LifecycleEvent"
	}
	if defs[name] == nil {
		obj := schemaObject()
		defs[name] = obj
		for f := range t.Fields() {
			key, options, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || key == "-" || key == "" {
				continue
			}
			field := defs.wire(f.Type)
			if key == "settings" && f.Type == reflect.TypeFor[json.RawMessage]() {
				field.Type = "object"
			}
			if !strings.Contains(options, "omitempty") && !strings.Contains(options, "omitzero") {
				obj.Required = append(obj.Required, key)
			}
			if pluginwire.NullableField(f) {
				field = nullableSchema(field)
			}
			obj.Properties[key] = field
		}
	}
	return schemaRef(name)
}

func newPluginSchema() pluginSchema {
	defs := make(pluginDefs)
	root := defs.wire(reflect.TypeFor[pluginwire.Descriptor]())
	for _, v := range []any{pluginwire.ProbeInput{}, pluginwire.ActionInput{}, pluginwire.ActionResult{}, pluginwire.Channel{},
		pluginwire.Event{}, event.Event{}, pluginwire.EmitRequest{}, pluginwire.EventAcceptance{},
		pluginwire.ToolInput{}, pluginwire.ToolResult{}, pluginwire.JobInput{}, pluginwire.JobStep{},
		pluginwire.TelegramRenderInput{}, pluginwire.TelegramRenderResult{}, pluginwire.TelegramClickInput{}, pluginwire.TelegramClickResult{},
		pluginwire.DoctorRow{}, pluginwire.ViewModel{}, pluginwire.ResourceError{}, lua.ExecResult{}} {
		defs.wire(reflect.TypeOf(v))
	}
	defs.declarations()
	defs.callbacks()
	calls := defs.hostCalls()
	defs.resourceHelp()
	return pluginSchema{
		Schema: "https://json-schema.org/draft/2020-12/schema", Ref: root.Ref, API: 2,
		Description: "Kontora Lua API 2. Return require('kontora').plugin{...}. See $defs for declarations and callback types, x-lua for signatures and host for functions. The package must request a permission and the operator must grant it. A narrow_permission can replace the broader permission. Bind named providers under providers.",
		Features:    pluginwire.HostFeatures(), Defs: defs, Host: calls,
	}
}

// Lua declarations use settings, waits and channels. The wire descriptor
// records callback capabilities instead of serializing functions.
func (defs pluginDefs) declarations() {
	root := defs["Descriptor"]
	root.Required = []string{"name", "api_version"}
	p := root.Properties
	p["api_version"].Const = 2
	p["required_features"].Items.Enum = pluginwire.HostFeatures()
	p["required_features"].UniqueItems = true
	p["state_version"].Min, p["state_version"].Max = new(0), new(1<<53-1)
	p["state_version"].Description = "Zero keeps the original flat state file. For a positive version, request state_store. Migrate existing state offline before activation."
	p["permissions"].Description = "See host for per-call grants. Request named providers with provider.http:ci or provider.exec:checks. os.getenv(name) requires env:NAME."
	p["waits"], p["channels"] = p["wait_modes"], p["channel_types"]
	p["channels"].Description = "Deliver a routed notification. Return no values on success, not even nil."
	p["waits"].Description = "Return nil to keep polling. To finish, return a table with a declared port."
	p["actions"].Description = "Return a table with one declared port. A retry can repeat an effect."
	p["commands"].Description = "Supply run or name a job. A run callback returns declared result fields or k.refuse(id) before any possible effect."
	p["jobs"].Description = "Request jobs and jobs.run. Steps may repeat. Only read-only GET and HEAD requests to named providers are allowed."
	p["tools"].Description = "Request plugin_tools. A tool gets only the frozen snapshot and arguments. Host calls are forbidden. Return up to 8 KiB of plain text."
	p["telegram_handlers"].Description = "Request telegram_handlers. Name a handler in notifications.channels.KEY.review.handler. Host calls are forbidden. Go inserts the Final Outcome and completes the review."
	p["views"].Description = "Render components from a ticket snapshot and granted state. No live requests or writes."
	p["hooks"].Description = "Make a synchronous decision. Return true or nil to allow, false to refuse."
	p["topics"].Description = "Map topic names to versioned public data contracts. Request plugin_events and events.publish:TOPIC or events.subscribe:TOPIC."
	p["subscriptions"].Description = "Set event for lifecycle events or topic for a declared topic. Topics require durable = true. A topic handler cannot emit events or release waits. Deduplicate effects by subscription and event ID."
	p["schedules"].Description = "Run periodic callbacks without starting an agent."
	for _, name := range []string{"wait_modes", "channel_types", "capabilities", "events"} {
		delete(p, name)
	}
	p["doctor"] = &pluginType{Lua: "fun(plugin: Kontora.PluginContext): Kontora.DoctorRow[]"}
	on := schemaObject()
	for _, kind := range []event.Kind{event.TicketCreated, event.StatusChanged, event.WorktreeRemoved} {
		on.Properties[string(kind)] = &pluginType{Lua: "fun(event: Kontora.OnEvent)"}
	}
	defs["On"], p["on"] = on, schemaRef("On")
	for _, name := range []string{"WaitModeDescriptor", "ActionDescriptor", "ChannelTypeDescriptor"} {
		props := defs[name].Properties
		props["settings"] = props["fields"]
		delete(props, "fields")
		if inputs := props["inputs"]; inputs != nil {
			inputs.Description = "Supported bindings. Select inputs on the graph node to pass them to the callback."
			inputs.Items.Enum = []string{"worktree", "commit", "delivery.commit", "previous.outputs"}
			for _, key := range []string{"produces", "accepts"} {
				props[key].PropertyNames = &pluginType{Pattern: pluginwire.LocalIDPattern, MaxLength: new(pluginwire.MaxLocalIDLength)}
			}
			props["produces"].Description = "Map declared ports to public result contracts. Return the matching object in data."
			props["accepts"].Description = "Map required binding names to public contracts. Bind each name to a producer node and port."
		}
	}
	delete(defs["WaitModeDescriptor"].Properties, "needs")
	contract := defs["Contract"].Properties
	contract["version"].Min = new(1)
	contract["fields"].MinItems = new(1)
	contract["fields"].Description = "Public fields only. Sensitive fields and credentials are not allowed, including in objects and lists."
	contract["fields"].Items = schemaRef("ContractField")
	publicTypes := []string{"string", "int", "bool", "duration", "string_list", "object", "list"}
	defs["Field"].Properties["type"].Enum = append(slices.Clone(publicTypes), "credential")
	field := *defs["Field"]
	field.Properties = maps.Clone(field.Properties)
	field.Properties["type"] = &pluginType{Type: "string", Enum: publicTypes}
	field.Properties["sensitive"] = &pluginType{Type: "boolean", Not: map[string]bool{"const": true}, Lua: "false"}
	field.Properties["fields"] = &pluginType{Type: "array", Items: schemaRef("ContractField")}
	field.Properties["items"] = schemaRef("ContractField")
	defs["ContractField"] = &field
	command := defs["CommandDescriptor"].Properties
	command["scope"].Enum = []string{"ticket", "board"}
	refusals := command["refusals"]
	refusals.Lua = "table<string,string>"
	refusals.Description = "Map local refusal IDs to public plain-text messages without surrounding whitespace. Return k.refuse(id) to select a message."
	refusals.PropertyNames = &pluginType{Pattern: pluginwire.LocalIDPattern, MaxLength: new(pluginwire.MaxLocalIDLength)}
	refusals.Additional = schemaPlainText(pluginwire.MaxCommandTextRunes)
	defs["WebViewDescriptor"].Properties["kind"].Enum = []string{pluginwire.WebViewKindHumanReviewQueue}
	defs.viewDeclarations()
	root.AllOf = []*pluginType{
		requireSchemaFeature(schemaProperty("tools", &pluginType{MinItems: new(1)}), "plugin_tools"),
		requireSchemaFeature(schemaProperty("telegram_handlers", &pluginType{MinItems: new(1)}), "telegram_handlers"),
		requireSchemaFeature(schemaProperty("ticket_fields", &pluginType{MinItems: new(1)}), "ticket_fields"),
		requireSchemaFeature(schemaProperty("collections", &pluginType{MinItems: new(1)}), "collections"),
		requireSchemaFeature(schemaProperty("collection_reads", &pluginType{Type: "object"}), "collections"),
		requireSchemaFeature(schemaProperty("jobs", &pluginType{MinItems: new(1)}), "jobs"),
		requireSchemaFeature(schemaProperty("state_version", &pluginType{Min: new(1)}), "state_store"),
	}
	for _, feature := range defs["ViewDescriptor"].Properties["features"].Items.Enum {
		root.AllOf = append(root.AllOf, requireSchemaFeature(schemaProperty("views", &pluginType{Contains: viewFeature(feature)}), feature))
	}
	defs["HookDescriptor"].Properties["event"].Enum = []string{"worktree_created", "stage_start", "stage_end"}
	defs["HookDescriptor"].Properties["on_failure"].Enum = []string{"warn", "pause"}
	defs.toolDeclarations()
	defs.telegramDeclarations()
	defs.ticketFieldDeclarations()
	defs.collectionDeclarations()
	defs.eventDeclarations()
}

func schemaPlainText(maxRunes int) *pluginType {
	const nonSpace = `[\p{L}\p{M}\p{N}\p{P}\p{S}]`
	return &pluginType{
		Type: "string", MinLength: new(1), MaxLength: new(maxRunes),
		Pattern: `^` + nonSpace + `(?:[\p{L}\p{M}\p{N}\p{P}\p{S}\p{Zs}]*` + nonSpace + `)?$`,
		Not:     &pluginType{Pattern: pluginwire.DisplayMarkupPattern()},
	}
}

func (defs pluginDefs) scalarField() *pluginType {
	field := *defs["ContractField"]
	field.Required = []string{"name", "type"}
	field.Properties = maps.Clone(field.Properties)
	field.Properties["name"] = &pluginType{Type: "string", MinLength: new(1)}
	field.Properties["type"] = &pluginType{Type: "string", Enum: []string{"string", "int", "bool"}}
	field.Properties["enum"] = &pluginType{Type: "array", MinItems: new(1), Items: &pluginType{Type: "string"}}
	for _, key := range []string{"default", "fields", "items", "min_items", "max_items"} {
		delete(field.Properties, key)
	}
	return &field
}

func (defs pluginDefs) ticketFieldDeclarations() {
	fields := defs["Descriptor"].Properties["ticket_fields"]
	fields.MaxItems = new(pluginwire.MaxTicketFields)
	fields.Description = "Request ticket_fields. Declare optional public scalars without defaults. String enums sort in declaration order."
	// The wire type embeds Field, so its scalar properties are inline alongside the display options.
	field := defs["TicketField"]
	scalar := defs.scalarField()
	maps.Copy(field.Properties, scalar.Properties)
	field.Required = append(scalar.Required, field.Required...)
	field.Properties["name"].Pattern = pluginwire.LocalIDPattern
	field.Properties["name"].MaxLength = new(pluginwire.MaxLocalIDLength)
	field.Properties["required"] = &pluginType{Type: "boolean", Not: map[string]bool{"const": true}, Lua: "false"}
	field.Properties["label"] = schemaPlainText(64)
	field.Properties["enum"].UniqueItems = true
	field.If = &pluginType{Required: []string{"enum"}}
	field.Then = schemaProperty("type", &pluginType{Enum: []string{"string"}})
}

func (defs pluginDefs) collectionDeclarations() {
	localID := &pluginType{Type: "string", Pattern: pluginwire.LocalIDPattern, MaxLength: new(pluginwire.MaxLocalIDLength)}
	root := defs["Descriptor"].Properties
	root["collections"].MaxItems = new(pluginwire.MaxCollections)
	root["collections"].Description = "Request collections. The operator selects a dataset for each collection and grants records.read:ID or records.write:ID."
	root["collection_reads"].PropertyNames = localID
	root["collection_reads"].Description = "Map import aliases to read contracts. The operator binds each alias to instance/collection and grants records.read:ALIAS."
	c, contract := defs["CollectionDescriptor"].Properties, defs["Contract"].Properties
	c["id"] = localID
	c["version"], c["fields"] = contract["version"], contract["fields"]
	c["exports"].MaxItems = new(pluginwire.MaxCollectionExports)
	c["exports"].Description = "Read contracts for other packages. Each selects top-level fields of this collection. Versions must differ."
}

func (defs pluginDefs) toolDeclarations() {
	defs["ToolField"] = defs.scalarField()
	tool := defs["ToolDescriptor"].Properties
	tool["id"].Pattern = pluginwire.LocalIDPattern
	tool["id"].MaxLength = new(pluginwire.MaxLocalIDLength)
	tool["label"] = schemaPlainText(64)
	tool["description"] = schemaPlainText(pluginwire.MaxCommandTextRunes)
	tool["fields"].Items = schemaRef("ToolField")
	tool["fields"].Description = "Public scalar arguments only. Do not set defaults. The arguments must fit in 8 KiB."
	tool["snapshot"].Description = "Use the same contract as the producer port bound to this tool."
	input := defs["ToolInput"].Properties
	input["snapshot"].Type, input["args"].Type = "object", "object"
	defs["ToolResult"].Description = "Expected result in a tool fixture. The Lua callback returns the text string."
}

func (defs pluginDefs) telegramDeclarations() {
	id := defs["TelegramHandlerDescriptor"].Properties["id"]
	id.Pattern, id.MaxLength = pluginwire.LocalIDPattern, new(pluginwire.MaxLocalIDLength)
	defs["TelegramRenderInput"].Properties["can_complete"].Description = "False if the review cannot be completed from Telegram. Go then omits Done, whatever the layout requests."
	defs["TelegramRenderResult"].Description = "Expected result in a telegram_render fixture. The Lua callback returns k.telegram.review{...}, or nil to decline."
	defs["TelegramClickResult"].Description = "Expected result in a telegram_click fixture. The Lua callback returns k.telegram.complete_review(), or nil to decline."
}

func (defs pluginDefs) eventDeclarations() {
	sub := defs["SubscriptionDescriptor"]
	lifecycle := []string{
		string(event.TicketCreated), string(event.StatusChanged), string(event.TicketUpdated), string(event.NoteAdded),
		string(event.WorktreeCreated), string(event.WorktreeRemoved), string(event.StageStarted), string(event.StageCompleted),
		string(event.StageFailed), string(event.WaitEntered), string(event.WaitReleased), string(event.WorkflowCompleted),
		string(event.OutputsPublished), string(event.AutomationCompleted),
	}
	topic := &pluginType{
		Type: "string", Pattern: pluginwire.LocalIDPattern, MaxLength: new(pluginwire.MaxLocalIDLength),
		Not: &pluginType{Enum: append(slices.Clone(lifecycle), "stage_start", "stage_end")},
	}
	defs["Descriptor"].Properties["topics"].PropertyNames = topic
	sub.Properties["event"].Enum = lifecycle
	sub.Properties["topic"] = topic
	sub.OneOf = []*pluginType{
		{Required: []string{"event"}, Not: &pluginType{Required: []string{"topic"}}},
		{Required: []string{"topic", "durable"}, Not: &pluginType{Required: []string{"event"}},
			Properties: pluginDefs{"durable": {Type: "boolean", Not: map[string]bool{"const": false}}}},
	}
	emit := defs["EmitRequest"].Properties
	emit["topic"] = topic
	emit["request_id"].Pattern = `^[A-Za-z0-9:._-]{1,128}$`
	emit["data"] = &pluginType{Type: "object", Description: "Data must match the topic contract. The limit is 32 KiB."}
	defs["EventAcceptance"].Properties["event_id"].MinLength = new(1)

	// Only topic subscriptions receive a version and public data.
	e := *defs["LifecycleEvent"]
	e.Properties = maps.Clone(e.Properties)
	e.Required = append(slices.Clone(e.Required), "version", "data")
	e.Properties["kind"] = topic
	e.Properties["version"] = &pluginType{Type: "integer", Min: new(1)}
	e.Properties["data"] = &pluginType{Type: "object"}
	defs["TopicEvent"] = &e
	defs["LifecycleEvent"].Properties["kind"].Enum = lifecycle
	delete(defs["LifecycleEvent"].Properties, "version")
	delete(defs["LifecycleEvent"].Properties, "data")
}

func (defs pluginDefs) callbacks() {
	callback := func(name, fn, signature string, required ...string) {
		d := defs[name+"Descriptor"]
		d.Properties[fn] = &pluginType{Lua: signature}
		required = append(required, fn)
		d.Required = required
	}
	callback("WaitMode", "probe", "fun(input: Kontora.ProbeInput): Kontora.ProbeResult?", "mode", "default_poll")
	callback("Action", "run", "fun(input: Kontora.ActionInput): Kontora.ActionResult", "name", "ports")
	callback("ChannelType", "deliver", "fun(channel: Kontora.Channel, event: Kontora.Event)", "type")
	callback("Job", "step", "fun(input: Kontora.JobInput): Kontora.JobStep", "name")
	defs.jobDeclarations()
	callback("Tool", "run", "fun(input: Kontora.ToolInput): string", "id", "label", "description", "snapshot")
	callback("TelegramHandler", "render", "fun(input: Kontora.TelegramRenderInput): userdata?", "id")
	callback("TelegramHandler", "on_click", "fun(input: Kontora.TelegramClickInput): userdata?", "id", "render")
	callback("View", "render", "fun(input: Kontora.ViewInput): Kontora.ViewModel", "id", "label", "kind")
	callback("Hook", "run", "fun(input: Kontora.HookInput): boolean?", "id", "event")
	callback("Schedule", "run", "fun(input: Kontora.ScheduleInput)", "id", "schedule")
	callback("Subscription", "handle", "fun(input: Kontora.SubscriptionInput)", "id")

	for _, name := range []string{"ProbeInput", "ActionInput"} {
		props := defs[name].Properties
		props["commit"].Description = "Bind commit for checkout HEAD or delivery.commit for the reported pull request head or commit SHA."
		props["previous_outputs"].Description = "The preceding executable's accepted report. Bind previous.outputs on the graph node."
		props["bindings"].Additional = &pluginType{Type: "object"}
		props["bindings"].Description = "Frozen producer data keyed by binding name. The combined limit is 64 KiB."
	}
	result := defs["ActionResult"].Properties
	result["output"].Description = "Diagnostic text."
	result["outputs"].Description = "Structured delivery report. Requires a declared port."
	result["data"].Type = "object"
	result["data"].Description = "Public result for a port declared in produces. The limit is 32 KiB."

	// A pending probe may omit port and supply a duration for retry_after.
	probe := schemaObject()
	maps.Copy(probe.Properties, defs["ActionResult"].Properties)
	probe.Properties["retry_after"] = &pluginType{Type: "string"}
	defs["ProbeResult"] = probe
	on := schemaObject("plugin")
	maps.Copy(on.Properties, defs["LifecycleEvent"].Properties)
	on.Required = append(on.Required, defs["LifecycleEvent"].Required...)
	on.Properties["plugin"] = schemaRef("PluginContext")
	defs["OnEvent"] = on

	// These inputs are assembled by the daemon, not public wire requests.
	input := func(name string, fields ...string) pluginDefs {
		d := schemaObject(append(fields, "plugin")...)
		d.Properties["plugin"] = schemaRef("PluginContext")
		defs[name+"Input"] = d
		return d.Properties
	}
	command := input("Command", "board", "source", "ticket_id", "revision", "request_id", "args")
	command["args"] = &pluginType{Type: "object"}
	command["review"] = defs.wire(reflect.TypeFor[pluginwire.ReviewReport]())
	command["review"].Description = "Selected report from the inspected workflow_evidence ticket, not a command argument."
	run := defs["ReviewReport"].Properties["run"]
	run.Min, run.Description = new(0), "Zero-based run index within the recorded stage."
	input("Schedule", "source", "id", "scheduled_for", "request_id")
	sub := input("Subscription", "event", "attempt")
	sub["event"] = &pluginType{OneOf: []*pluginType{schemaRef("LifecycleEvent"), schemaRef("TopicEvent")}}
	sub["attempt"] = &pluginType{Type: "integer"}
	hook := input("Hook", "id", "event", "source", "ticket_id", "ticket_file", "worktree", "repo_path", "branch", "stage", "agent", "project", "run_outcome")
	hook["automation_id"] = &pluginType{Type: "string"}
	hook["run_number"], hook["exit_code"] = &pluginType{Type: "integer"}, &pluginType{Type: "integer"}
	defs["ViewInput"] = schemaObject("tickets")
	defs["ViewInput"].Properties["page"] = defs.wire(reflect.TypeFor[pluginwire.ViewPage]())
	defs.pageDeclarations()
	defs["ViewInput"].Properties["tickets"] = &pluginType{Type: "array", Items: schemaRef("ViewTicket")}
	row := schemaObject("id", "source", "title", "status", "stage", "pipeline")
	row.Properties["branch"], row.Properties["revision"] = &pluginType{Type: "string"}, &pluginType{Type: "string"}
	row.Properties["history"] = &pluginType{Type: "array", Items: &pluginType{Type: "object"}}
	row.Properties["graph_execution"] = &pluginType{Type: "object"}
	row.Properties["review"] = schemaRef("ReviewReport")
	row.Properties["review"].Description = "Selected report metadata only, for workflow_evidence with review_report."
	defs["ViewTicket"] = row
}

func nullableSchema(value *pluginType) *pluginType {
	return &pluginType{OneOf: []*pluginType{value, schemaRef("JSONNull")}}
}

func (defs pluginDefs) resourceHelp() {
	defs["GetRecordRequest"].Description = "Set collection to a local collection ID or import alias."
	query := defs["QueryRecordsRequest"].Properties
	query["filters"].Description = "Every filter must match. Each key is a top-level string, int or bool field. Set one of equals, in or present."
	query["sort"].Description = "Records without the field sort last. The external ID breaks ties."
	query["ticket"].Description = "Return only records that reference this primary ticket. Requires tickets.read."
	query["limit"].Min, query["limit"].Max = new(1), new(pluginwire.MaxRecordPage)
	query["cursor"].Description = "Repeat the same query. Any change to the collection invalidates the cursor."
	put := defs["PutRecordRequest"]
	put.Description = "Replace the record's data. Set create = true for a new record or revision for an inspected one. References change only through link and unlink, which require tickets.read."
	put.OneOf = []*pluginType{
		{Required: []string{"create"}, Not: &pluginType{Required: []string{"revision"}}},
		{Required: []string{"revision"}, Not: &pluginType{Required: []string{"create"}}},
	}
	put.Properties["create"] = &pluginType{Type: "boolean", Not: map[string]bool{"const": false}, Lua: "true"}
	put.Properties["data"].Type, defs["RecordInfo"].Properties["data"].Type = "object", "object"
	put.Properties["link"].MaxItems = new(pluginwire.MaxRecordTickets)
	defs["RecordLink"].Properties["source"].Enum = []string{"primary"}
	defs["RecordInfo"].Properties["tickets"].Description = "Omitted without tickets.read. A reference is unresolved if the ticket left the board or another ticket reuses its ID."
	defs["RunRequest"].Description = "Select by invocation_id or by stage and run."
	defs["CreateTicketRequest"].Description = "Defaults to an open draft. Starting work also requires tickets.run."
	defs["NoteRequest"].Description = "Supply text or body, never both. Set parent to the note ID for a reply."
	defs["ReleaseRequest"].Description = "Use the ticket revision, execution_id and wait.id from workflows.waits."
	defs["ReleaseRequest"].Properties["port"].Description = "Required for a plugin wait. Omit for a human wait."
	defs["RunAutomationRequest"].Description = "Use the automation ID and definition revision from automations.get."
	defs["StopAutomationRequest"].Description = "Use the automation ID, run number n and run revision, not the definition revision."
}
