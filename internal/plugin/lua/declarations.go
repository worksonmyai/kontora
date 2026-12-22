package lua

import (
	"errors"
	"fmt"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

func (v *vm) admit(k *glua.LTable, desc pluginwire.Descriptor, packaged bool) error {
	if err := desc.ValidateFieldSchemas(); err != nil {
		return err
	}
	if err := desc.ValidateWorkflowDeclarations(); err != nil {
		return err
	}
	if !packaged {
		if desc.APIVersion == 2 {
			return errors.New("api_version must be the Lua number 1 or nil for path; API 2 requires package")
		}
		return nil
	}
	if desc.APIVersion != 2 {
		return errors.New("package requires api_version = 2")
	}
	if err := desc.ValidateEventDeclarations(); err != nil {
		return err
	}
	if err := desc.ValidateRequirements(); err != nil {
		return err
	}
	features := v.L.NewTable()
	for _, name := range pluginwire.HostFeatures() {
		features.RawSetString(name, glua.LTrue)
	}
	k.RawSetString("features", features)
	return nil
}

func (d *declaration) workflowInputs(api2 bool, keys ...string) []string {
	if !api2 {
		d.checkKeys(keys...)
		return nil
	}
	// The wire descriptor cannot distinguish needs = {} from an omitted key.
	if d.err == nil && d.table.RawGetString("needs") != glua.LNil {
		d.err = pluginwire.ErrLegacyNeeds
		return nil
	}
	d.checkKeys(append(keys, "inputs", "produces", "accepts")...)
	return stringList(d, "inputs")
}

func (d *declaration) contracts(key string) map[string]pluginwire.Contract {
	t := field[*glua.LTable](d, key)
	if t == nil {
		return nil
	}
	out := make(map[string]pluginwire.Contract)
	t.ForEach(func(k, v glua.LValue) {
		if d.err != nil {
			return
		}
		if d.err = d.ctx.Err(); d.err != nil {
			return
		}
		name, keyOK := k.(glua.LString)
		table, valueOK := v.(*glua.LTable)
		if !keyOK || !valueOK {
			d.err = fmt.Errorf("%s must map string keys to contract tables", key)
			return
		}
		contract, err := d.contract(table)
		if err != nil {
			d.err = fmt.Errorf("%s[%q]: %w", key, name, err)
			return
		}
		out[string(name)] = contract
	})
	return out
}

func (d *declaration) collection(table *glua.LTable) (pluginwire.CollectionDescriptor, error) {
	item := declaration{ctx: d.ctx, table: table}
	c := pluginwire.CollectionDescriptor{ID: item.text("id")}
	exports := arrayOf[*glua.LTable](&item, "exports")
	if item.err != nil {
		return c, item.err
	}
	stored, err := d.contract(table, "id", "exports")
	if err != nil {
		return c, err
	}
	c.Version, c.Fields = stored.Version, stored.Fields
	for i, t := range exports {
		export, err := d.contract(t)
		if err != nil {
			return c, fmt.Errorf("exports[%d]: %w", i+1, err)
		}
		c.Exports = append(c.Exports, export)
	}
	return c, nil
}

func (d *declaration) contract(table *glua.LTable, extraKeys ...string) (pluginwire.Contract, error) {
	item := declaration{ctx: d.ctx, table: table}
	item.checkKeys(append(extraKeys, "version", "fields")...)
	version := item.bound("version")
	fields, err := item.fields("fields", 1)
	if err != nil {
		return pluginwire.Contract{}, err
	}
	if version == nil {
		return pluginwire.Contract{}, errors.New("version is required")
	}
	return pluginwire.Contract{Version: *version, Fields: fields}, nil
}

func (d *declaration) collections() []pluginwire.CollectionDescriptor {
	var out []pluginwire.CollectionDescriptor
	for i, t := range arrayOf[*glua.LTable](d, "collections") {
		c, err := d.collection(t)
		if err != nil {
			d.err = fmt.Errorf("collections[%d]: %w", i+1, err)
			return nil
		}
		out = append(out, c)
	}
	return out
}

func (v *vm) describePackage(d *declaration, desc *pluginwire.Descriptor, names map[string]bool) error {
	desc.MinHostVersion = d.text("min_host_version")
	desc.RequiredFeatures = stringList(d, "required_features")
	desc.Permissions = stringList(d, "permissions")
	desc.Topics = d.contracts("topics")
	desc.CollectionReads = d.contracts("collection_reads")
	desc.Collections = d.collections()
	ticketFields := arrayOf[*glua.LTable](d, "ticket_fields")
	if d.err != nil {
		return d.err
	}
	for i, t := range ticketFields {
		item := declaration{ctx: d.ctx, table: t}
		f, err := describeField(d.ctx, t, 1, false, "label", "filterable", "sortable")
		if err != nil {
			return fmt.Errorf("ticket_fields[%d]: %w", i+1, err)
		}
		field := pluginwire.TicketField{
			Field: f, Label: item.text("label"), Filterable: item.flag("filterable"), Sortable: item.flag("sortable"),
		}
		if item.err != nil {
			return fmt.Errorf("ticket_fields[%d]: %w", i+1, item.err)
		}
		desc.TicketFields = append(desc.TicketFields, field)
	}
	if d.table.RawGetString("min_host_version") != glua.LNil && desc.MinHostVersion == "" {
		return errors.New("min_host_version must not be empty")
	}
	if err := pluginwire.CheckList("permissions", desc.Permissions, pluginwire.ValidPermission); err != nil {
		return err
	}
	for name := range names {
		if !pluginwire.ValidLocalID(name) {
			return fmt.Errorf("invalid plugin type %q", name)
		}
	}
	for _, view := range desc.WebViews {
		if names[view.ID] {
			return fmt.Errorf("duplicate id %q", view.ID)
		}
		names[view.ID] = true
	}
	v.callbacks = make(map[callbackKey]callback)
	commands := make(map[string]bool)
	for _, group := range []struct{ field, kind, handler string }{
		{"jobs", "job", "step"},
		{"commands", "command", "run"},
		{"tools", "tool", "run"},
		{"views", "view", "render"},
		{"hooks", "hook", "run"},
		{"schedules", "schedule", "run"},
		{"subscriptions", "subscription", "handle"},
	} {
		tables := arrayOf[*glua.LTable](d, group.field)
		if d.err != nil {
			return d.err
		}
		for i, t := range tables {
			item := declaration{ctx: d.ctx, table: t}
			key := "id"
			if group.kind == "job" {
				key = "name"
			}
			id := item.text(key)
			fn := field[*glua.LFunction](&item, group.handler)
			launch := group.kind == "command" && t.RawGetString("job") != glua.LNil
			path := fmt.Sprintf("%s[%d]", group.field, i+1)
			switch {
			case item.err != nil:
				return fmt.Errorf("%s: %w", path, item.err)
			case !pluginwire.ValidLocalID(id):
				return fmt.Errorf("%s: invalid id %q", path, id)
			case names[id]:
				return fmt.Errorf("%s: duplicate id %q", path, id)
			case launch && fn != nil:
				return fmt.Errorf("%s: cannot declare both run and job", path)
			case !launch && fn == nil:
				return fmt.Errorf("%s: requires a %s function", path, group.handler)
			}
			names[id] = true
			timeout := item.text("timeout")
			var limit time.Duration
			if t.RawGetString("timeout") != glua.LNil {
				limit, _ = time.ParseDuration(timeout)
				if limit <= 0 {
					return fmt.Errorf("%s: timeout must be a positive duration", path)
				}
			}
			if err := item.describeCallback(desc, group.kind, id, timeout, commands); err != nil {
				return fmt.Errorf("%s (%s): %w", path, id, err)
			}
			if launch {
				continue // The host admits jobs; launchers have no Lua command callback.
			}
			handler := callback{fn: fn, timeout: limit}
			switch group.kind {
			case "command":
				handler.refusals = desc.Commands[len(desc.Commands)-1].Refusals
			case "tool":
				handler.tool = &desc.Tools[len(desc.Tools)-1]
			}
			v.callbacks[callbackKey{group.kind, id}] = handler
		}
	}
	return v.describeTelegramHandlers(d, desc, names)
}

func stringMap(d *declaration, key string) map[string]string {
	t := field[*glua.LTable](d, key)
	if t == nil {
		return nil
	}
	out := make(map[string]string)
	t.ForEach(func(k, v glua.LValue) {
		if d.err != nil {
			return
		}
		if d.err = d.ctx.Err(); d.err != nil {
			return
		}
		name, keyOK := k.(glua.LString)
		value, valueOK := v.(glua.LString)
		if !keyOK || !valueOK {
			d.err = fmt.Errorf("%s must have string keys and string values; got %s and %s", key, k.Type(), v.Type())
			return
		}
		out[string(name)] = string(value)
	})
	return out
}

func (d *declaration) describeView(desc *pluginwire.Descriptor, id string, commands map[string]bool) error {
	d.checkKeys("id", "label", "kind", "commands", "features", "query", "toolbar", "render")
	view := pluginwire.ViewDescriptor{ID: id, Label: d.text("label"), Kind: d.text("kind"), Commands: stringList(d, "commands"), Toolbar: d.flag("toolbar")}
	if table := field[*glua.LTable](d, "query"); table != nil {
		query := declaration{ctx: d.ctx, table: table}
		query.checkKeys("filters", "sort", "page_size")
		view.Query = &pluginwire.ViewQuery{Filters: stringList(&query, "filters"), Sort: stringList(&query, "sort")}
		if size := query.bound("page_size"); size != nil {
			view.Query.PageSize = *size
		}
		if query.err != nil {
			return fmt.Errorf("query: %w", query.err)
		}
	}
	if d.table.RawGetString("features") != glua.LNil {
		view.Features = stringList(d, "features")
	}
	if d.err != nil {
		return d.err
	}
	if err := view.Validate(commands); err != nil {
		return err
	}
	desc.Views = append(desc.Views, view)
	return nil
}

func (d *declaration) describeCallback(desc *pluginwire.Descriptor, kind, id, timeout string, commands map[string]bool) error {
	switch kind {
	case "job":
		d.checkKeys("name", "step")
		if d.err != nil {
			return d.err
		}
		desc.Jobs = append(desc.Jobs, pluginwire.JobDescriptor{Name: id})
	case "command":
		d.checkKeys("id", "label", "scope", "confirmation", "timeout", "effects", "fields", "result", "refusals", "run", "job")
		c := pluginwire.CommandDescriptor{
			ID: id, Label: d.text("label"), Scope: d.text("scope"), Confirmation: d.text("confirmation"),
			Timeout: timeout, Effects: stringList(d, "effects"), Refusals: stringMap(d, "refusals"), Job: d.text("job"),
		}
		if d.err != nil {
			return d.err
		}
		if d.table.RawGetString("job") != glua.LNil && c.Job == "" {
			return errors.New("job must not be empty")
		}
		if c.Job != "" && d.table.RawGetString("result") != glua.LNil {
			return errors.New("job command result is reserved for the host")
		}
		if err := c.Validate(); err != nil {
			return err
		}
		var err error
		c.Fields, err = d.fields("fields", 1)
		if err != nil {
			return fmt.Errorf("fields: %w", err)
		}
		c.Result, err = d.fields("result", 1)
		if err != nil {
			return fmt.Errorf("result: %w", err)
		}
		desc.Commands = append(desc.Commands, c)
		commands[id] = true
	case "tool":
		tool, err := d.describeTool(id)
		if err != nil {
			return err
		}
		desc.Tools = append(desc.Tools, tool)
	case "view":
		return d.describeView(desc, id, commands)
	case "hook":
		d.checkKeys("id", "event", "on_failure", "timeout", "run")
		h := pluginwire.HookDescriptor{ID: id, Event: d.text("event"), OnFailure: d.text("on_failure"), Timeout: timeout}
		if d.err != nil {
			return d.err
		}
		switch h.Event {
		case "worktree_created", "stage_start", "stage_end":
		default:
			return fmt.Errorf("unknown hook event %q", h.Event)
		}
		if h.OnFailure == "" {
			h.OnFailure = "pause"
			if h.Event == "stage_end" {
				h.OnFailure = "warn"
			}
		}
		if h.OnFailure != "warn" && h.OnFailure != "pause" {
			return errors.New("on_failure must be warn or pause")
		}
		desc.Hooks = append(desc.Hooks, h)
	case "schedule":
		d.checkKeys("id", "schedule", "timezone", "timeout", "run")
		s := pluginwire.ScheduleDescriptor{ID: id, Schedule: d.text("schedule"), Timezone: d.text("timezone"), Timeout: timeout}
		if d.err != nil {
			return d.err
		}
		if s.Schedule == "" {
			return errors.New("schedule is required")
		}
		if _, err := automation.Compile(s.Schedule, s.Timezone); err != nil {
			return err
		}
		desc.Schedules = append(desc.Schedules, s)
	case "subscription":
		d.checkKeys("id", "event", "topic", "durable", "timeout", "handle")
		s := pluginwire.SubscriptionDescriptor{ID: id, Event: d.text("event"), Topic: d.text("topic"), Durable: d.flag("durable"), Timeout: timeout}
		if d.err != nil {
			return d.err
		}
		if t := d.table; t.RawGetString("event") != glua.LNil && t.RawGetString("topic") != glua.LNil {
			return errors.New("subscription requires exactly one of event or topic")
		}
		desc.Subscriptions = append(desc.Subscriptions, s)
	}
	return nil
}
