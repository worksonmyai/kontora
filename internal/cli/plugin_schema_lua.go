package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type pluginCall struct {
	Signature        string      `json:"signature"`
	Description      string      `json:"description,omitempty"`
	Permission       string      `json:"permission,omitempty"`
	NarrowPermission string      `json:"narrow_permission,omitempty"`
	Mutation         bool        `json:"mutation,omitempty"`
	Request          *pluginType `json:"request,omitempty"`
	Response         *pluginType `json:"response,omitempty"`
}

func (defs pluginDefs) hostCalls() map[string]pluginCall {
	defs["JSONNull"] = &pluginType{Type: "null", Description: "JSON null is the userdata value k.json.null. A missing field is nil instead."}
	const jsonValue = "boolean|number|string|table|Kontora.JSONNull"
	const httpOptions = "method?: string, headers?: table<string,string>, body?: string, timeout?: string"
	entry := schemaObject("key", "value")
	entry.Properties["key"] = &pluginType{Type: "string", MinLength: new(1), MaxLength: new(256), Description: "State keys can contain up to 256 UTF-8 bytes."}
	entry.Properties["value"] = &pluginType{Lua: jsonValue}
	defs["StateEntry"] = entry
	set := schemaObject("op", "key", "value")
	set.Properties["op"].Enum = []string{"set"}
	set.Properties["key"], set.Properties["value"] = entry.Properties["key"], entry.Properties["value"]
	set.Properties["ttl"] = &pluginType{Type: "integer", Min: new(1), Max: new(365 * 24 * 60 * 60), Description: "Seconds until expiry. Omit to keep the value until the next write or delete."}
	defs["StateSet"] = set
	remove := schemaObject("op", "key")
	remove.Properties["op"].Enum = []string{"delete"}
	remove.Properties["key"] = entry.Properties["key"]
	defs["StateDelete"] = remove
	batch := &pluginType{Type: "array", MaxItems: new(256), Items: &pluginType{OneOf: []*pluginType{schemaRef("StateSet"), schemaRef("StateDelete")}}}
	entries := &pluginType{Type: "array", Items: schemaRef("StateEntry")}
	calls := map[string]pluginCall{
		"plugin": {Signature: "fun(declaration: Kontora.Descriptor): Kontora.Descriptor"},
		"refuse": {
			Signature:   "fun(id: string): userdata",
			Description: "API 2 commands only. Return this opaque refusal instead of a result table, before any possible effect. The ID must be declared in the command's refusals.",
		},
		"telegram.review": {
			Signature:   "fun(layout: {heading?: string, done?: boolean}): userdata",
			Description: "Telegram handler render callbacks only. heading is one line of up to 200 plain-text characters. done = true asks for the Done button. Go adds the Final Outcome.",
		},
		"telegram.complete_review": {
			Signature:   "fun(): userdata",
			Description: "Telegram handler on_click callbacks only. Return it to complete the review that was tapped. Go checks the user, the message and the displayed revision again.",
		},
		"permanent":       {Signature: "fun(message: string): userdata"},
		"retry_after":     {Signature: "fun(delay: string, message: string): userdata"},
		"duration":        {Signature: "fun(duration: string): number"},
		"remaining_time":  {Signature: "fun(): number?"},
		"json.array":      {Signature: "fun(values: table): table"},
		"json.encode":     {Signature: "fun(value: any): string"},
		"json.decode":     {Signature: "fun(data: string): " + jsonValue},
		"json.null":       {Signature: "Kontora.JSONNull"},
		"credentials.get": {Signature: "fun(name: string): string", Permission: "credential:NAME"},
		"events.emit": {
			Signature:   "fun(options: Kontora.EmitRequest): Kontora.EventAcceptance",
			Description: "Publish from an action, command or schedule. Retry with the same request_id and data. Acceptance does not mean delivery.",
			Permission:  "events.publish:TOPIC", Mutation: true,
			Request: schemaRef("EmitRequest"), Response: schemaRef("EventAcceptance"),
		},
		"http.request": {
			Signature:   "fun(options: {provider: string, path: string, " + httpOptions + "}|{url: string, " + httpOptions + "}): {status: integer, headers: table<string,string|string[]>, body: string, body_error?: string}",
			Description: "Use provider and path for an operator-defined origin and credentials. Named requests allow only Accept, Content-Type, User-Agent, Idempotency-Key, If-Match, If-None-Match, If-Modified-Since and If-Unmodified-Since. They reject 1xx and 3xx except 304. Direct URL requests return redirects. Neither follows them.",
			Permission:  "provider.http:NAME or http:ORIGIN",
		},
		"exec": {
			Signature:   "fun(options: {profile: string, args: string[], timeout?: string}|{cmd: string[], dir?: string, env?: table<string,string>, stdin?: string, timeout?: string, stdout_tail?: integer}): Kontora.ExecResult",
			Description: "For a named profile, pass only the arguments. The operator sets the executable and environment.",
			Permission:  "provider.exec:NAME or exec:/absolute/path or exec:*",
		},
		"state.scan": {
			Signature:   "fun(prefix: string): " + entries.luaType(),
			Description: "List unexpired entries in key order. Use an empty prefix for all keys. Set a positive state_version and request state_store.",
			Permission:  "state.read", Request: &pluginType{Type: "string", MaxLength: new(256)}, Response: entries,
		},
		"state.batch": {
			Signature:   "fun(changes: " + batch.luaType() + ")",
			Description: "Apply up to 256 changes in order as one transaction. The batch limit is 1 MiB. Set a positive state_version and request state_store.",
			Permission:  "state.write", Mutation: true, Request: batch,
		},
		"state.get":    {Signature: "fun(key: string): " + jsonValue + "|nil", Permission: "state.read"},
		"state.set":    {Signature: "fun(key: string, value: any)", Permission: "state.write", Mutation: true},
		"state.delete": {Signature: "fun(key: string)", Permission: "state.write", Mutation: true},
		"state.update": {Signature: "fun(key: string, update: fun(previous: any): any)", Permission: "state.read and state.write", Mutation: true},
	}
	for _, level := range []string{"debug", "info", "warn", "error"} {
		calls["log."+level] = pluginCall{Signature: "fun(message: string, fields?: table)"}
	}
	for _, op := range pluginwire.ResourceDefinitions() {
		request, response := defs.wire(op.Request), defs.wire(op.Response)
		if op.Nullable {
			response = nullableSchema(response)
		}
		if source := defs[op.Request.Name()].Properties["source"]; op.Mutation && source != nil {
			source.Enum = []string{"primary"}
		}
		arg := "options: " + request.luaType()
		switch op.Name {
		case "tickets.query":
			// The wire request embeds the shared field query inline.
			defs.wire(reflect.TypeFor[pluginwire.TicketFieldQuery]())
			maps.Copy(defs[op.Request.Name()].Properties, defs["TicketFieldQuery"].Properties)
		case "tickets.get":
			arg = "id: string|" + request.luaType()
		case "tickets.list":
			arg = "options?: " + request.luaType()
		}
		permission := op.Grant
		if op.Records() {
			permission += ":COLLECTION"
		}
		calls[op.Name] = pluginCall{
			Signature: "fun(" + arg + "): " + response.luaType(), Request: request, Response: response,
			Permission: permission, NarrowPermission: op.NarrowGrant, Mutation: op.Mutation,
		}
	}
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
			permission := call.Permission
			if call.NarrowPermission != "" {
				permission = call.NarrowPermission + " or " + permission
			}
			field.Description = strings.TrimSpace(field.Description + " Requires " + permission)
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
	case len(t.OneOf) > 0 || len(t.AnyOf) > 0:
		variants := t.OneOf
		if len(variants) == 0 {
			variants = t.AnyOf
		}
		types := make([]string, len(variants))
		for i, variant := range variants {
			types[i] = variant.luaType()
		}
		return strings.Join(types, "|")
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
		if value, ok := t.Additional.(*pluginType); ok {
			return "table<string," + value.luaType() + ">"
		}
		return "table"
	case t.Type == "":
		return "any"
	default:
		return t.Type
	}
}
