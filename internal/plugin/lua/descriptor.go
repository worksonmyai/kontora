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
	d.checkKeys("name", "version", "api_version", "settings", "waits", "channels", "actions", "web_views", "on", "doctor")
	desc := pluginwire.Descriptor{
		Name: d.text("name"), Version: d.text("version"),
		Settings: []pluginwire.Field{}, ChannelTypes: []pluginwire.ChannelTypeDescriptor{},
		WaitModes: []pluginwire.WaitModeDescriptor{}, Actions: []pluginwire.ActionDescriptor{}, Capabilities: []string{},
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
		if version != glua.LNumber(1) {
			return desc, errors.New("api_version must be the Lua number 1 or nil")
		}
		desc.APIVersion = 1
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
		w, fn, err := describeWait(ctx, t)
		if err != nil {
			return desc, fmt.Errorf("wait mode %q: %w", w.Mode, err)
		}
		if err := addTypeName(names, w.Mode); err != nil {
			return desc, err
		}
		v.waits[w.Mode] = portHandler{fn: fn, ports: slices.Clone(w.Ports)}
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
		a, fn, err := describeAction(ctx, t)
		if err != nil {
			return desc, fmt.Errorf("action %q: %w", a.Name, err)
		}
		if err := addTypeName(names, a.Name); err != nil {
			return desc, err
		}
		v.actions[a.Name] = portHandler{fn: fn, ports: slices.Clone(a.Ports)}
		desc.Actions = append(desc.Actions, a)
	}
	if on != nil {
		desc.Events, err = v.describeEvents(ctx, on)
	}
	return desc, err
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

func describeWait(ctx context.Context, t *glua.LTable) (pluginwire.WaitModeDescriptor, *glua.LFunction, error) {
	d := declaration{ctx: ctx, table: t}
	d.checkKeys("mode", "doc", "ports", "needs", "default_poll", "min_poll", "settings", "probe")
	w := pluginwire.WaitModeDescriptor{
		Mode: d.text("mode"), Doc: d.text("doc"),
		Ports: stringList(&d, "ports"), Needs: stringList(&d, "needs"),
		DefaultPoll: d.text("default_poll"), MinPoll: d.text("min_poll"),
	}
	probe := field[*glua.LFunction](&d, "probe")
	if d.err != nil {
		return w, nil, d.err
	}
	if err := validatePorts(w.Ports); err != nil {
		return w, nil, err
	}
	for _, need := range w.Needs {
		if need != "worktree" && need != "commit" {
			return w, nil, fmt.Errorf("unknown need %q: use worktree or commit", need)
		}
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

func describeAction(ctx context.Context, t *glua.LTable) (pluginwire.ActionDescriptor, *glua.LFunction, error) {
	d := declaration{ctx: ctx, table: t}
	d.checkKeys("name", "doc", "ports", "settings", "run")
	a := pluginwire.ActionDescriptor{Name: d.text("name"), Doc: d.text("doc"), Ports: stringList(&d, "ports")}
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
	items := arrayOf[*glua.LTable](d, "settings")
	if d.err != nil {
		return nil, d.err
	}
	fields := make([]pluginwire.Field, 0, len(items))
	names := make(map[string]bool, len(items))
	for _, t := range items {
		f, err := describeField(d.ctx, t)
		if err != nil {
			return nil, fmt.Errorf("setting %q: %w", f.Name, err)
		}
		if names[f.Name] {
			return nil, fmt.Errorf("duplicate setting %q", f.Name)
		}
		names[f.Name] = true
		fields = append(fields, f)
	}
	return fields, nil
}

func describeField(ctx context.Context, t *glua.LTable) (pluginwire.Field, error) {
	d := declaration{ctx: ctx, table: t}
	d.checkKeys("name", "type", "required", "default", "enum", "sensitive", "doc")
	f := pluginwire.Field{
		Name: d.text("name"), Type: d.text("type"), Required: d.flag("required"), Sensitive: d.flag("sensitive"), Doc: d.text("doc"),
	}
	if d.err != nil {
		return f, d.err
	}
	if f.Name == "" {
		return f, errors.New("setting name is required")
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
	f.Default, d.err = settingDefault(&d, f.Type)
	if d.err != nil {
		return f, d.err
	}
	if value, ok := f.Default.(string); ok && f.Enum != nil && !slices.Contains(f.Enum, value) {
		return f, errors.New("default is not in the enum")
	}
	return f, nil
}

func settingDefault(d *declaration, typ string) (any, error) {
	raw := d.table.RawGetString("default")
	var value any
	switch typ {
	case "string":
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
		return nil, fmt.Errorf("unsupported field type %q; use string, bool, int, duration, or string_list", typ)
	}
	if raw == glua.LNil {
		return nil, nil
	}
	return value, d.err
}
