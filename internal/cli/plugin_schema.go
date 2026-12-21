package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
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

// Even a single .lua file must go through the package worker. Never evaluate
// a legacy path in the CLI or pass configured settings to the generator.
func schemaPackage(ctx context.Context, configPath, target string) (pluginwire.Descriptor, error) {
	path, explicit := strings.CutPrefix(target, "package:")
	name := ""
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
				name = target
				path, err = catalog.ConfiguredScriptPath(cfg, name)
				if err != nil {
					return pluginwire.Descriptor{}, err
				}
			}
		}
	}
	if path == "" {
		return pluginwire.Descriptor{}, errors.New("missing package path")
	}
	p, err := configload.LoadConfigured(ctx, name, config.ExpandTilde(path), config.Plugin{Package: path}, lua.Options{})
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
	Ref           string      `json:"$ref,omitempty"`
	Type          string      `json:"type,omitempty"`
	Description   string      `json:"description,omitempty"`
	Properties    pluginDefs  `json:"properties,omitempty"`
	PropertyNames *pluginType `json:"propertyNames,omitempty"`
	Additional    any         `json:"additionalProperties,omitempty"` // bool or *pluginType
	Required      []string    `json:"required,omitempty"`
	Items         *pluginType `json:"items,omitempty"`
	Enum          []string    `json:"enum,omitempty"`
	Const         int         `json:"const,omitempty"`
	Lua           string      `json:"x-lua,omitempty"`
	Default       any         `json:"default,omitempty"`
	Sensitive     bool        `json:"writeOnly,omitempty"`
	Min           *int        `json:"minimum,omitempty"`
	Max           *int        `json:"maximum,omitempty"`
	MinLength     *int        `json:"minLength,omitempty"`
	MaxLength     *int        `json:"maxLength,omitempty"`
	MinItems      *int        `json:"minItems,omitempty"`
	MaxItems      *int        `json:"maxItems,omitempty"`
	Pattern       string      `json:"pattern,omitempty"`
	Not           *pluginType `json:"not,omitempty"`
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
		return &pluginType{Type: "object"}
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
	case reflect.Int, reflect.Uint64:
		return &pluginType{Type: "integer"}
	case reflect.Map:
		return &pluginType{Type: "object"}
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
			obj.Properties[key] = defs.wire(f.Type)
			if options == "" {
				obj.Required = append(obj.Required, key)
			}
		}
	}
	return schemaRef(name)
}

func newPluginSchema() pluginSchema {
	defs := make(pluginDefs)
	root := defs.wire(reflect.TypeFor[pluginwire.Descriptor]())
	for _, v := range []any{pluginwire.ProbeInput{}, pluginwire.ActionInput{}, pluginwire.ActionResult{}, pluginwire.Channel{},
		pluginwire.Event{}, event.Event{}, pluginwire.DoctorRow{}, pluginwire.ViewModel{}, pluginwire.ResourceError{}, lua.ExecResult{}} {
		defs.wire(reflect.TypeOf(v))
	}
	defs.declarations()
	defs.callbacks()
	defs.resources()
	return pluginSchema{
		Schema: "https://json-schema.org/draft/2020-12/schema", Ref: root.Ref, API: 2,
		Description: "Kontora Lua API 2. Return require('kontora').plugin{...}. See $defs for declarations and callback types, x-lua for signatures and host for functions. Each listed permission requires both a package request and an operator grant.",
		Features:    pluginwire.HostFeatures(), Defs: defs, Host: pluginHostCalls(),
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
	p["permissions"].Description = "See host for per-call grants. os.getenv(name) requires env:NAME."
	p["waits"], p["channels"] = p["wait_modes"], p["channel_types"]
	p["channels"].Description = "Deliver a routed notification. Return no values on success, not even nil."
	p["waits"].Description = "Return nil to keep polling. To finish, return a table with a declared port."
	p["actions"].Description = "Return a table with one declared port. A retry can repeat an effect."
	p["commands"].Description = "Run on request from a client. Return an object matching the command's result fields or return k.refuse(id) before any possible effect."
	p["views"].Description = "Render components from a ticket snapshot and granted state. No live requests or writes."
	p["hooks"].Description = "Make a synchronous decision. Return true or nil to allow, false to refuse."
	p["subscriptions"].Description = "Observe events. For durable delivery, deduplicate effects by subscription and event ID."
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
		}
	}
	delete(defs["WaitModeDescriptor"].Properties, "needs")
	defs["Field"].Properties["type"].Enum = []string{"string", "int", "bool", "duration", "string_list", "credential", "object", "list"}
	command := defs["CommandDescriptor"].Properties
	command["scope"].Enum = []string{"ticket", "board"}
	refusals := command["refusals"]
	refusals.Lua = "table<string,string>"
	refusals.Description = "Map local refusal IDs to public plain-text messages without surrounding whitespace. Return k.refuse(id) to select a message."
	refusals.PropertyNames = &pluginType{Pattern: pluginwire.LocalIDPattern, MaxLength: new(pluginwire.MaxLocalIDLength)}
	const nonSpace = `[\p{L}\p{M}\p{N}\p{P}\p{S}]`
	refusals.Additional = &pluginType{
		Type: "string", MinLength: new(1), MaxLength: new(pluginwire.MaxCommandTextRunes),
		Pattern: `^` + nonSpace + `(?:[\p{L}\p{M}\p{N}\p{P}\p{S}\p{Zs}]*` + nonSpace + `)?$`,
		Not:     &pluginType{Pattern: pluginwire.DisplayMarkupPattern()},
	}
	defs["WebViewDescriptor"].Properties["kind"].Enum = []string{pluginwire.WebViewKindHumanReviewQueue}
	defs["ViewDescriptor"].Properties["kind"].Enum = []string{"page", "board_filter", "queue", "card_badge", "ticket_panel", "ticket_tab", "workflow_evidence", "today_widget", "settings", "command_menu"}
	defs["Component"].Properties["type"].Enum = []string{"text", "badge", "stat", "table", "ticket_list", "key_value", "progress", "link", "button", "form"}
	defs["Component"].Properties["tone"].Enum = []string{"ok", "warn", "error", "neutral"}
	defs["HookDescriptor"].Properties["event"].Enum = []string{"worktree_created", "stage_start", "stage_end"}
	defs["HookDescriptor"].Properties["on_failure"].Enum = []string{"warn", "pause"}
	defs["SubscriptionDescriptor"].Properties["event"].Enum = []string{
		string(event.TicketCreated), string(event.StatusChanged), string(event.TicketUpdated), string(event.NoteAdded),
		string(event.WorktreeCreated), string(event.WorktreeRemoved), string(event.StageStarted), string(event.StageCompleted),
		string(event.StageFailed), string(event.WaitEntered), string(event.WaitReleased), string(event.WorkflowCompleted),
		string(event.OutputsPublished), string(event.AutomationCompleted),
	}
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
	callback("Command", "run", "fun(input: Kontora.CommandInput): table|userdata", "id", "label", "scope")
	callback("View", "render", "fun(input: Kontora.ViewInput): Kontora.ViewModel", "id", "label", "kind")
	callback("Hook", "run", "fun(input: Kontora.HookInput): boolean?", "id", "event")
	callback("Schedule", "run", "fun(input: Kontora.ScheduleInput)", "id", "schedule")
	callback("Subscription", "handle", "fun(input: Kontora.SubscriptionInput)", "id", "event")

	for _, name := range []string{"ProbeInput", "ActionInput"} {
		props := defs[name].Properties
		props["commit"].Description = "Bind commit for checkout HEAD or delivery.commit for the reported pull request head or commit SHA."
		props["previous_outputs"].Description = "The preceding executable's accepted report. Bind previous.outputs on the graph node."
	}
	result := defs["ActionResult"].Properties
	result["output"].Description = "Diagnostic text."
	result["outputs"].Description = "Structured delivery report. Requires a declared port."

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
	input("Command", "board", "source", "ticket_id", "revision", "request_id", "args")["args"] = &pluginType{Type: "object"}
	input("Schedule", "source", "id", "scheduled_for", "request_id")
	sub := input("Subscription", "event", "attempt")
	sub["event"], sub["attempt"] = schemaRef("LifecycleEvent"), &pluginType{Type: "integer"}
	hook := input("Hook", "id", "event", "source", "ticket_id", "ticket_file", "worktree", "repo_path", "branch", "stage", "agent", "project", "run_outcome")
	hook["automation_id"] = &pluginType{Type: "string"}
	hook["run_number"], hook["exit_code"] = &pluginType{Type: "integer"}, &pluginType{Type: "integer"}
	defs["ViewInput"] = schemaObject("tickets")
	defs["ViewInput"].Properties["tickets"] = &pluginType{Type: "array", Items: schemaRef("ViewTicket")}
	row := schemaObject("id", "source", "title", "status", "stage", "pipeline")
	row.Properties["branch"], row.Properties["revision"] = &pluginType{Type: "string"}, &pluginType{Type: "string"}
	row.Properties["history"] = &pluginType{Type: "array", Items: &pluginType{Type: "object"}}
	row.Properties["graph_execution"] = &pluginType{Type: "object"}
	defs["ViewTicket"] = row
}

func (defs pluginDefs) resources() {
	run := schemaObject("id")
	run.Description = "Select by invocation_id or by stage and run."
	for _, key := range []string{"source", "stage", "invocation_id"} {
		run.Properties[key] = &pluginType{Type: "string"}
	}
	run.Properties["run"] = &pluginType{Type: "integer"}
	defs["RunRequest"] = run

	// Resource writes reuse the web request fields but add the plugin's
	// request identity and the revision returned by the resource read.
	defs.wire(reflect.TypeFor[web.CreateTicketRequest]())
	create := defs["CreateTicketRequest"]
	delete(create.Properties, "scheduled_at")
	create.Properties["request_id"] = &pluginType{Type: "string"}
	create.Properties["source"] = &pluginType{Type: "string"}
	create.Description = "Defaults to an open draft. Starting work also requires tickets.run."
	for _, req := range []any{web.RelationRequest{}, web.ParentRequest{}, web.UpdateTicketRequest{}, web.ScheduleTicketRequest{}} {
		defs.wire(reflect.TypeOf(req))
	}
	defs["WriteRequest"] = schemaObject()
	defs["NoteRequest"] = schemaObject()
	defs["NoteRequest"].Description = "Supply text or body, never both. Set parent to the note ID for a reply."
	for _, key := range []string{"body", "text", "parent"} {
		defs["NoteRequest"].Properties[key] = &pluginType{Type: "string"}
	}
	defs["ReleaseRequest"] = schemaObject("execution_id", "wait_id", "reason")
	defs["ReleaseRequest"].Description = "Use the ticket revision, execution_id and wait.id from workflows.waits."
	defs["ReleaseRequest"].Properties["port"] = &pluginType{Type: "string", Description: "Required for a plugin wait. Omit for a human wait."}
	defs["RunAutomationRequest"] = schemaObject()
	defs["RunAutomationRequest"].Description = "Use the automation ID and definition revision from automations.get."
	defs["RunAutomationRequest"].Properties["input"] = &pluginType{}
	defs["StopAutomationRequest"] = schemaObject("n")
	defs["StopAutomationRequest"].Description = "Use the automation ID, run number n and run revision, not the definition revision."
	defs["StopAutomationRequest"].Properties["n"] = &pluginType{Type: "integer"}
	guard := schemaObject("id", "source", "revision", "request_id")
	guard.Properties["source"].Enum = []string{"primary"}
	for _, name := range []string{"Write", "Note", "Relation", "Parent", "ScheduleTicket", "UpdateTicket", "Release", "RunAutomation", "StopAutomation"} {
		d := defs[name+"Request"]
		d.Required = append(d.Required, guard.Required...)
		maps.Copy(d.Properties, guard.Properties)
	}
}
