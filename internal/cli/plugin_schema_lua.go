package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type pluginCall struct {
	Signature   string `json:"signature"`
	Description string `json:"description,omitempty"`
	Permission  string `json:"permission,omitempty"`
	Mutation    bool   `json:"mutation,omitempty"`
}

func pluginHostCalls() map[string]pluginCall {
	calls := map[string]pluginCall{
		"plugin": {Signature: "fun(declaration: Kontora.Descriptor): Kontora.Descriptor"},
		"refuse": {
			Signature:   "fun(id: string): userdata",
			Description: "API 2 commands only. Return this opaque refusal instead of a result table, before any possible effect. The ID must be declared in the command's refusals.",
		},
		"permanent":       {Signature: "fun(message: string): userdata"},
		"retry_after":     {Signature: "fun(delay: string, message: string): userdata"},
		"duration":        {Signature: "fun(duration: string): number"},
		"remaining_time":  {Signature: "fun(): number?"},
		"json.array":      {Signature: "fun(values: table): table"},
		"json.encode":     {Signature: "fun(value: any): string"},
		"json.decode":     {Signature: "fun(data: string): any"},
		"json.null":       {Signature: "userdata"},
		"credentials.get": {Signature: "fun(name: string): string", Permission: "credential:NAME"},
		"http.request":    {Signature: "fun(options: {url: string, method?: string, headers?: table<string,string>, body?: string, timeout?: string}): {status: integer, headers: table, body: string, body_error?: string}", Permission: "http:ORIGIN"},
		"exec":            {Signature: "fun(options: {cmd: string[], dir?: string, env?: table<string,string>, stdin?: string, timeout?: string, stdout_tail?: integer}): Kontora.ExecResult", Permission: "exec:/absolute/path or exec:*"},
		"state.get":       {Signature: "fun(key: string): any", Permission: "state.read"},
		"state.set":       {Signature: "fun(key: string, value: any)", Permission: "state.write", Mutation: true},
		"state.delete":    {Signature: "fun(key: string)", Permission: "state.write", Mutation: true},
		"state.update":    {Signature: "fun(key: string, update: fun(previous: any): any)", Permission: "state.read and state.write", Mutation: true},
	}
	for _, level := range []string{"debug", "info", "warn", "error"} {
		calls["log."+level] = pluginCall{Signature: "fun(message: string, fields?: table)"}
	}
	// The worker owns the grant and mutation policy. Only the Lua calling
	// conventions differ here (notably tickets.get and tickets.list).
	resource := func(signature string, ops ...string) {
		for _, op := range ops {
			grant, mutation := pluginwire.ResourcePermissions(op)
			calls[op] = pluginCall{Signature: signature, Permission: grant, Mutation: mutation}
		}
	}
	resource("fun(id: string): table", "tickets.get")
	resource("fun(options?: {include_hidden?: boolean}): table[]", "tickets.list")
	resource("fun(options: {source?: string, text?: string, column?: string, project?: string, agent?: string, epic?: string, flags?: string[], limit?: integer, cursor?: string}): {tickets: table[], total: integer, cursor?: string}", "tickets.query")
	resource("fun(options: Kontora.CreateTicketRequest): table", "tickets.create")
	resource("fun(options: Kontora.UpdateTicketRequest): table", "tickets.update")
	resource("fun(options: Kontora.RelationRequest): table", "tickets.depend", "tickets.undepend", "tickets.link", "tickets.unlink")
	resource("fun(options: Kontora.ParentRequest): table", "tickets.parent")
	resource("fun(options: Kontora.ScheduleTicketRequest): table", "tickets.schedule")
	resource("fun(options: Kontora.NoteRequest): table", "tickets.note")
	resource("fun(options: Kontora.WriteRequest): table", "tickets.pause", "tickets.retry", "tickets.complete_review", "tickets.run")
	resource("fun(options: Kontora.ReleaseRequest): table", "workflows.release")
	resource("fun(options: Kontora.RunAutomationRequest): table", "automations.run")
	resource("fun(options: Kontora.StopAutomationRequest): table", "automations.stop")
	resource("fun(options: {id: string, source?: string}): table", "runs.list", "runs.cost", "workflows.get", "workflows.waits", "workflows.history", "automations.get", "automations.history")
	resource("fun(options: Kontora.RunRequest): table", "runs.get", "runs.activity")
	resource("fun(options: Kontora.RunRequest): Kontora.Outputs?", "runs.outputs")
	resource("fun(options: {source?: string}): table", "automations.list", "projects.list", "pipelines.list", "agents.list")
	return calls
}

func (s pluginSchema) writeLua(w io.Writer) error {
	var b strings.Builder
	b.WriteString("---@meta\n---Kontora API 2. Save as kontora.lua in the language server library, outside the package.\n")
	b.WriteString("---Host calls run inside callbacks. os.getenv(name) requires env:NAME.\n\n")
	classes := s.luaClasses()
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		d := classes[name]
		if d.Description != "" {
			fmt.Fprintf(&b, "---%s\n", d.Description)
		}
		fmt.Fprintf(&b, "---@class %s\n", name)
		required := make(map[string]bool, len(d.Required))
		for _, key := range d.Required {
			required[key] = true
		}
		for _, key := range slices.Sorted(maps.Keys(d.Properties)) {
			field := d.Properties[key]
			label := key
			if !luaSchemaIdentifier.MatchString(label) {
				label = "[" + strconv.Quote(key) + "]"
			}
			if !required[key] {
				label += "?"
			}
			fmt.Fprintf(&b, "---@field %s %s", label, field.luaType())
			if field.Description != "" || field.Default != nil {
				b.WriteString(" #")
			}
			if field.Description != "" {
				// Package documentation must stay on the annotation line.
				words := strings.FieldsFunc(field.Description, func(r rune) bool { return !unicode.IsPrint(r) })
				fmt.Fprintf(&b, " %s", strings.Join(words, " "))
			}
			if field.Default != nil {
				data, _ := json.Marshal(field.Default)
				fmt.Fprintf(&b, " (default: %s)", data)
			}
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	b.WriteString("---@type Kontora\nlocal k = {}\nreturn k\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func (s pluginSchema) luaClasses() pluginDefs {
	root, features := schemaObject("features"), schemaObject(s.Features...)
	root.Properties["features"] = schemaRef("Features")
	for _, f := range features.Properties {
		f.Type = "boolean"
	}
	classes := pluginDefs{"Kontora": root, "Kontora.Features": features}
	for name, d := range s.Defs {
		classes["Kontora."+name] = d
	}
	for name, call := range s.Host {
		class := root
		if module, method, nested := strings.Cut(name, "."); nested {
			if root.Properties[module] == nil {
				root.Properties[module] = schemaRef(module)
				root.Required = append(root.Required, module)
				classes["Kontora."+module] = schemaObject()
			}
			class, name = classes["Kontora."+module], method
		}
		field := &pluginType{Lua: call.Signature, Description: call.Description}
		if call.Permission != "" {
			field.Description = strings.TrimSpace(field.Description + " Requires " + call.Permission)
		}
		class.Properties[name] = field
		class.Required = append(class.Required, name)
	}
	return classes
}

var luaSchemaIdentifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func (t *pluginType) luaType() string {
	switch {
	case t.Lua != "":
		return t.Lua
	case t.Ref != "":
		return "Kontora." + strings.TrimPrefix(t.Ref, "#/$defs/")
	case t.Const != 0:
		return strconv.Itoa(t.Const)
	case len(t.Enum) > 0:
		values := make([]string, len(t.Enum))
		for i, v := range t.Enum {
			values[i] = strconv.Quote(v)
		}
		return strings.Join(values, "|")
	case t.Type == "array":
		item := t.Items.luaType()
		if strings.Contains(item, "|") {
			item = "(" + item + ")"
		}
		return item + "[]"
	case t.Type == "object":
		return "table"
	case t.Type == "":
		return "any"
	default:
		return t.Type
	}
}
