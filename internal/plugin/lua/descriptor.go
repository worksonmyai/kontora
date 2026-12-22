package lua

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

func (v *vm) describe(t *glua.LTable) (pluginwire.Descriptor, error) {
	ctx := v.L.Context()
	d := declaration{ctx: ctx, table: t}
	keys := []string{"name", "version", "api_version", "settings", "waits", "channels", "actions", "web_views", "on", "doctor"}
	api2 := t.RawGetString("api_version") == glua.LNumber(2)
	if api2 {
		keys = append(keys, "min_host_version", "required_features", "state_version", "permissions", "commands", "jobs", "tools", "telegram_handlers", "views", "hooks", "schedules", "topics", "subscriptions", "ticket_fields", "collections", "collection_reads")
	}
	d.checkKeys(keys...)
	desc := pluginwire.Descriptor{
		Name: d.text("name"), Version: d.text("version"),
		Settings: []pluginwire.Field{}, ChannelTypes: []pluginwire.ChannelTypeDescriptor{},
		WaitModes: []pluginwire.WaitModeDescriptor{}, Actions: []pluginwire.ActionDescriptor{}, Capabilities: []string{},
	}
	if version := d.bound("state_version"); version != nil {
		desc.StateVersion = *version
	}
	waits := arrayOf[*glua.LTable](&d, "waits")
	channels := arrayOf[*glua.LTable](&d, "channels")
	actions := arrayOf[*glua.LTable](&d, "actions")
	views := arrayOf[*glua.LTable](&d, "web_views")
	on := field[*glua.LTable](&d, "on")
	v.doctor = field[*glua.LFunction](&d, "doctor")
	if d.err != nil {
		return desc, d.err
	}
	if desc.Name == "" {
		return desc, errors.New("plugin name is required")
	}
	if version := t.RawGetString("api_version"); version != glua.LNil {
		if !api2 && version != glua.LNumber(1) {
			return desc, errors.New("api_version must be the Lua number 1 or nil for a script, or 2 for a package")
		}
		desc.APIVersion = int(version.(glua.LNumber))
	}
	var err error
	desc.Settings, err = d.settings()
	if err != nil {
		return desc, err
	}
	desc.WebViews, err = describeWebViews(ctx, views)
	if err != nil {
		return desc, err
	}
	if v.doctor != nil {
		desc.Capabilities = append(desc.Capabilities, "doctor")
	}
	names := make(map[string]bool)
	for _, t := range waits {
		w, fn, err := describeWait(ctx, t, api2)
		if err != nil {
			return desc, fmt.Errorf("wait mode %q: %w", w.Mode, err)
		}
		if err := addTypeName(names, w.Mode); err != nil {
			return desc, err
		}
		v.waits[w.Mode] = portHandler{fn: fn, ports: slices.Clone(w.Ports), produces: w.Produces, accepts: w.Accepts}
		desc.WaitModes = append(desc.WaitModes, w)
	}
	for _, t := range channels {
		c, fn, err := describeChannel(ctx, t)
		if err != nil {
			return desc, fmt.Errorf("channel type %q: %w", c.Type, err)
		}
		if err := addTypeName(names, c.Type); err != nil {
			return desc, err
		}
		v.channels[c.Type] = fn
		desc.ChannelTypes = append(desc.ChannelTypes, c)
	}
	for _, t := range actions {
		a, fn, err := describeAction(ctx, t, api2)
		if err != nil {
			return desc, fmt.Errorf("action %q: %w", a.Name, err)
		}
		if err := addTypeName(names, a.Name); err != nil {
			return desc, err
		}
		v.actions[a.Name] = portHandler{fn: fn, ports: slices.Clone(a.Ports), produces: a.Produces, accepts: a.Accepts}
		desc.Actions = append(desc.Actions, a)
	}
	if on != nil {
		desc.Events, err = v.describeEvents(ctx, on)
	}
	if api2 && err == nil {
		err = v.describePackage(&d, &desc, names)
	}
	if err != nil {
		return desc, err
	}
	return desc, desc.ValidateStateVersion()
}

func describeWebViews(ctx context.Context, tables []*glua.LTable) ([]pluginwire.WebViewDescriptor, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	views := make([]pluginwire.WebViewDescriptor, len(tables))
	for i, t := range tables {
		d := declaration{ctx: ctx, table: t}
		d.checkKeys("id", "kind", "label")
		views[i] = pluginwire.WebViewDescriptor{ID: d.text("id"), Kind: d.text("kind"), Label: d.text("label")}
		if d.err != nil {
			return nil, fmt.Errorf("web_views[%d]: %w", i+1, d.err)
		}
	}
	return views, pluginwire.ValidateWebViews(views)
}

func (v *vm) describeEvents(ctx context.Context, on *glua.LTable) ([]string, error) {
	d := declaration{ctx: ctx, table: on}
	d.checkKeys(string(event.TicketCreated), string(event.StatusChanged), string(event.WorktreeRemoved))
	v.events = make(map[event.Kind]*glua.LFunction)
	var kinds []string
	for _, kind := range []event.Kind{event.StatusChanged, event.TicketCreated, event.WorktreeRemoved} {
		if fn := field[*glua.LFunction](&d, string(kind)); fn != nil {
			v.events[kind] = fn
			kinds = append(kinds, string(kind))
		}
	}
	if d.err != nil {
		return nil, fmt.Errorf("on: %w", d.err)
	}
	return kinds, nil
}

func describeWait(ctx context.Context, t *glua.LTable, api2 bool) (pluginwire.WaitModeDescriptor, *glua.LFunction, error) {
	d := declaration{ctx: ctx, table: t}
	w := pluginwire.WaitModeDescriptor{
		Mode: d.text("mode"), Doc: d.text("doc"),
		Inputs: d.workflowInputs(api2, "mode", "doc", "ports", "needs", "default_poll", "min_poll", "settings", "probe"),
		Ports:  stringList(&d, "ports"), Needs: stringList(&d, "needs"),
		Produces: d.contracts("produces"), Accepts: d.contracts("accepts"),
		DefaultPoll: d.text("default_poll"), MinPoll: d.text("min_poll"),
	}
	probe := field[*glua.LFunction](&d, "probe")
	if d.err != nil {
		return w, nil, d.err
	}
	if err := validatePorts(w.Ports); err != nil {
		return w, nil, err
	}
	if probe == nil {
		return w, nil, errors.New("requires a probe function")
	}
	if w.MinPoll == "" {
		w.MinPoll = "0s"
	}
	if err := validatePoll(w.DefaultPoll, w.MinPoll); err != nil {
		return w, nil, err
	}
	fields, err := d.settings()
	w.Fields = fields
	return w, probe, err
}

func describeChannel(ctx context.Context, t *glua.LTable) (pluginwire.ChannelTypeDescriptor, *glua.LFunction, error) {
	d := declaration{ctx: ctx, table: t}
	d.checkKeys("type", "doc", "secret", "settings", "deliver")
	c := pluginwire.ChannelTypeDescriptor{
		Type: d.text("type"), Doc: d.text("doc"), Secret: d.flag("secret"),
	}
	deliver := field[*glua.LFunction](&d, "deliver")
	if d.err != nil {
		return c, nil, d.err
	}
	if deliver == nil {
		return c, nil, errors.New("requires a deliver function")
	}
	fields, err := d.settings()
	c.Fields = fields
	return c, deliver, err
}

func describeAction(ctx context.Context, t *glua.LTable, api2 bool) (pluginwire.ActionDescriptor, *glua.LFunction, error) {
	d := declaration{ctx: ctx, table: t}
	a := pluginwire.ActionDescriptor{
		Name: d.text("name"), Doc: d.text("doc"),
		Inputs:   d.workflowInputs(api2, "name", "doc", "ports", "settings", "run"),
		Ports:    stringList(&d, "ports"),
		Produces: d.contracts("produces"), Accepts: d.contracts("accepts"),
	}
	run := field[*glua.LFunction](&d, "run")
	if d.err != nil {
		return a, nil, d.err
	}
	if len(a.Ports) == 0 {
		return a, nil, errors.New("requires at least one port")
	}
	if err := validatePorts(a.Ports); err != nil {
		return a, nil, err
	}
	if run == nil {
		return a, nil, errors.New("requires a run function")
	}
	fields, err := d.settings()
	a.Fields = fields
	return a, run, err
}

func addTypeName(names map[string]bool, name string) error {
	if name == "" || strings.Contains(name, "/") {
		return fmt.Errorf("invalid plugin type %q: declare a non-empty name without a slash", name)
	}
	if names[name] {
		return fmt.Errorf("duplicate plugin type %q", name)
	}
	names[name] = true
	return nil
}

func validatePorts(ports []string) error {
	seen := make(map[string]bool, len(ports))
	for _, port := range ports {
		switch {
		case port == "":
			return errors.New("port name is empty")
		case port == "timeout" || port == "released":
			return fmt.Errorf("port %q is reserved", port)
		case seen[port]:
			return fmt.Errorf("duplicate port %q", port)
		}
		seen[port] = true
	}
	return nil
}

func validatePoll(def, minPoll string) error {
	defDuration, err := time.ParseDuration(def)
	if err != nil || defDuration <= 0 {
		return fmt.Errorf(`default_poll must be a positive duration string such as "30s"; got %q`, def)
	}
	minDuration, err := time.ParseDuration(minPoll)
	if err != nil || minDuration < 0 {
		return fmt.Errorf(`min_poll must be a nonnegative duration string such as "30s"; got %q`, minPoll)
	}
	if defDuration < minDuration {
		return errors.New("default_poll must be at least min_poll")
	}
	return nil
}

type declaration struct {
	ctx   context.Context
	table *glua.LTable
	err   error
}

func (d *declaration) checkKeys(allowed ...string) {
	d.table.ForEach(func(key, _ glua.LValue) {
		if d.err != nil {
			return
		}
		if d.err = d.ctx.Err(); d.err != nil {
			return
		}
		name, ok := key.(glua.LString)
		if !ok {
			d.err = fmt.Errorf("descriptor keys must be strings; got %s", key.Type())
		} else if !slices.Contains(allowed, string(name)) {
			d.err = fmt.Errorf("unknown key %q", name)
		}
	})
}

func field[T glua.LValue](d *declaration, key string) T {
	var zero T
	if d.err != nil {
		return zero
	}
	value := d.table.RawGetString(key)
	if value == glua.LNil {
		return zero
	}
	if typed, ok := value.(T); ok {
		return typed
	}
	d.err = fmt.Errorf("%s must be a %s; got %s", key, zero.Type(), value.Type())
	return zero
}

func (d *declaration) text(key string) string { return string(field[glua.LString](d, key)) }
func (d *declaration) flag(key string) bool   { return bool(field[glua.LBool](d, key)) }

func arrayOf[T glua.LValue](d *declaration, key string) []T {
	t := field[*glua.LTable](d, key)
	if t == nil {
		return nil
	}
	items, err := tableArray[T](d.ctx, t, key)
	d.err = err
	return items
}

func tableArray[T glua.LValue](ctx context.Context, t *glua.LTable, name string) ([]T, error) {
	n := t.Len()
	if err := checkArray(t, n); err != nil {
		return nil, fmt.Errorf("%s %w", name, err)
	}
	items := make([]T, n)
	for i := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		value := t.RawGetInt(i + 1)
		item, ok := value.(T)
		if !ok {
			return nil, fmt.Errorf("%s[%d] must be a %s; got %s", name, i+1, item.Type(), value.Type())
		}
		items[i] = item
	}
	return items, nil
}

func stringList(d *declaration, key string) []string {
	values := arrayOf[glua.LString](d, key)
	out := make([]string, len(values))
	for i, s := range values {
		out[i] = string(s)
	}
	return out
}

func (d *declaration) settings() ([]pluginwire.Field, error) {
	return d.fields("settings", 1)
}

func (d *declaration) fields(key string, depth int) ([]pluginwire.Field, error) {
	items := arrayOf[*glua.LTable](d, key)
	if d.err != nil {
		return nil, d.err
	}
	fields := make([]pluginwire.Field, 0, len(items))
	for _, t := range items {
		f, err := describeField(d.ctx, t, depth, false)
		if err != nil {
			return nil, fmt.Errorf("setting %q: %w", f.Name, err)
		}
		fields = append(fields, f)
	}
	return fields, nil
}

func describeField(ctx context.Context, t *glua.LTable, depth int, item bool, extraKeys ...string) (pluginwire.Field, error) {
	if depth > pluginwire.MaxFieldDepth {
		return pluginwire.Field{}, fmt.Errorf("field nesting exceeds %d levels", pluginwire.MaxFieldDepth)
	}
	d := declaration{ctx: ctx, table: t}
	keys := []string{"type", "enum", "sensitive", "doc", "fields", "items", "min", "max", "min_length", "max_length", "min_items", "max_items", "pattern"}
	if !item {
		keys = append(keys, "name", "required", "default")
	}
	d.checkKeys(append(keys, extraKeys...)...)
	f := pluginwire.Field{
		Name: d.text("name"), Type: d.text("type"), Required: d.flag("required"), Sensitive: d.flag("sensitive"), Doc: d.text("doc"),
		Min: d.bound("min"), Max: d.bound("max"), Pattern: d.text("pattern"),
		MinLength: d.bound("min_length"), MaxLength: d.bound("max_length"),
		MinItems: d.bound("min_items"), MaxItems: d.bound("max_items"),
	}
	if d.err != nil {
		return f, d.err
	}
	if !item && f.Name == "" {
		return f, errors.New("setting name is required")
	}
	if t.RawGetString("pattern") != glua.LNil && f.Pattern == "" {
		return f, errors.New("pattern must not be empty")
	}
	if t.RawGetString("fields") != glua.LNil {
		var err error
		f.Fields, err = d.fields("fields", depth+1)
		if err != nil {
			return f, err
		}
	}
	if elem := field[*glua.LTable](&d, "items"); elem != nil {
		child, err := describeField(ctx, elem, depth+1, true)
		if err != nil {
			return f, fmt.Errorf("items: %w", err)
		}
		f.Items = &child
	}
	if d.err != nil {
		return f, d.err
	}
	if t.RawGetString("enum") != glua.LNil {
		if f.Type != "string" {
			return f, errors.New("enum is only allowed for a string setting")
		}
		f.Enum = stringList(&d, "enum")
		if d.err != nil {
			return f, d.err
		}
		if len(f.Enum) == 0 {
			return f, errors.New("enum must contain at least one string")
		}
	}
	f.Default, d.err = settingDefault(&d, f)
	if d.err != nil {
		if f.Sensitive || f.Type == "credential" {
			return f, errors.New("invalid sensitive field default")
		}
		if depth > 1 && (f.Type == "duration" || f.Type == "int") {
			return f, fmt.Errorf("default must have type %s", f.Type)
		}
		return f, d.err
	}
	if value, ok := f.Default.(string); ok && f.Enum != nil && !slices.Contains(f.Enum, value) {
		return f, errors.New("default is not in the enum")
	}
	return f, nil
}

func (d *declaration) bound(key string) *int {
	if d.err != nil || d.table.RawGetString(key) == glua.LNil {
		return nil
	}
	n := float64(field[glua.LNumber](d, key))
	if n != math.Trunc(n) || math.Abs(n) > maxLuaInteger {
		d.err = fmt.Errorf("%s must be an integer in [%d, %d]", key, -maxLuaInteger, maxLuaInteger)
	}
	return new(int(n))
}

func settingDefault(d *declaration, f pluginwire.Field) (any, error) {
	raw := d.table.RawGetString("default")
	var value any
	switch f.Type {
	case "object", "list":
		if raw != glua.LNil {
			return nestedDefault(d.ctx, f, raw)
		}
	case "string", "credential":
		value = d.text("default")
	case "bool":
		value = d.flag("default")
	case "int":
		n := float64(field[glua.LNumber](d, "default"))
		if d.err != nil {
			return nil, d.err
		}
		if n != math.Trunc(n) || math.Abs(n) > maxLuaInteger {
			return nil, fmt.Errorf("default must be an integer in [%d, %d]; got %s",
				-maxLuaInteger, maxLuaInteger, strconv.FormatFloat(n, 'f', -1, 64))
		}
		value = int64(n)
	case "duration":
		s := d.text("default")
		if d.err != nil {
			return nil, d.err
		}
		if _, err := time.ParseDuration(s); raw != glua.LNil && err != nil {
			return nil, fmt.Errorf(`default must be a duration string such as "30s"; got %q`, s)
		}
		value = s
	case "string_list":
		value = stringList(d, "default")
	default:
		return nil, fmt.Errorf("unsupported field type %q; use string, bool, int, duration, or string_list. API 2 also supports object, list and credential", f.Type)
	}
	if raw == glua.LNil {
		return nil, nil
	}
	return value, d.err
}
