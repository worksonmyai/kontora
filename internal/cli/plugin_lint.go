package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const offlinePluginLimits = "Not checked without configuration: settings, grants, provider bindings, stored state, workflow routes, stage tool bindings, event routes and webhooks."

func offlineDescriptor(ctx context.Context, path string) (pluginwire.Descriptor, error) {
	// A bare directory name must never resolve to an alias in the operator's config.
	return schemaPackage(ctx, "", "package:"+strings.TrimPrefix(path, "package:"))
}

func LintPlugin(ctx context.Context, w io.Writer, path string) error {
	d, err := offlineDescriptor(ctx, path)
	if err != nil {
		return err
	}
	if slices.Contains(d.Permissions, "exec:*") {
		if _, err := fmt.Fprintln(w, "Warning: exec:* allows arbitrary commands and environment variables. Consider a named executable profile."); err != nil {
			return err
		}
	}
	if err := writePluginCheck(w, path, d); err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, offlinePluginLimits)
	return err
}

func DiffPlugins(ctx context.Context, w io.Writer, oldPath, newPath string) error {
	old, err := offlineDescriptor(ctx, oldPath)
	if err != nil {
		return fmt.Errorf("%q: %w", oldPath, err)
	}
	next, err := offlineDescriptor(ctx, newPath)
	if err != nil {
		return fmt.Errorf("%q: %w", newPath, err)
	}
	var changes pluginChanges
	changes.topics(old.Topics, next.Topics)
	// The graph compares snapshot contracts without field order or documentation.
	snapshots := make(map[string]pluginwire.Contract, len(old.Tools))
	for _, tool := range old.Tools {
		snapshots[tool.ID] = tool.Snapshot
	}
	next.Tools = slices.Clone(next.Tools)
	for i, tool := range next.Tools {
		if prior, ok := snapshots[tool.ID]; ok && prior.Equal(tool.Snapshot) {
			next.Tools[i].Snapshot = prior
		}
	}
	a, err := pluginDeclarationFields(old)
	if err != nil {
		return err
	}
	b, err := pluginDeclarationFields(next)
	if err != nil {
		return err
	}
	changes.compare("", a, b)
	if changes.Len() == 0 {
		changes.WriteString("No declaration changes.\n")
	}
	if _, err := fmt.Fprintln(w, changes.String()+offlinePluginLimits); err != nil {
		return err
	}
	if changes.incompatible {
		return errors.New("potentially incompatible plugin declarations")
	}
	return nil
}

func pluginDeclarationFields(d pluginwire.Descriptor) (map[string]any, error) {
	d.Topics = nil // Topic routes require equal contracts, even for optional fields.
	// A sensitive child hides the whole result field. Keep raw defaults for comparison.
	d.Commands = slices.Clone(d.Commands)
	for i, command := range d.Commands {
		result := slices.Clone(command.Result)
		for j, field := range pluginwire.PublicFields(result) {
			result[j].Sensitive = field.Sensitive
		}
		d.Commands[i].Result = result
	}
	data, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	err = dec.Decode(&fields)
	return fields, err
}

type pluginChanges struct {
	strings.Builder
	incompatible bool
}

func (c *pluginChanges) report(what, path string, incompatible bool) {
	if incompatible {
		c.incompatible = true
		c.WriteString("incompatible: ")
	}
	fmt.Fprintf(&c.Builder, "%s %s\n", what, path)
}

func pluginKeys[T any](a, b map[string]T) []string {
	keys := slices.AppendSeq(slices.Collect(maps.Keys(a)), maps.Keys(b))
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (c *pluginChanges) topics(old, next map[string]pluginwire.Contract) {
	for _, name := range pluginKeys(old, next) {
		path := fmt.Sprintf("topics[%q]", name)
		a, existed := old[name]
		b, remains := next[name]
		switch {
		case !existed:
			c.report("added", path, false)
		case !remains:
			c.report("removed", path, true)
		case !a.Equal(b):
			c.report("changed", path, true)
		}
	}
}

// Compare every wire field, including contracts that this CLI does not need
// to interpret. Report paths, never defaults, patterns or enum values.
func (c *pluginChanges) compare(prefix string, old, next map[string]any) {
	for _, key := range pluginKeys(old, next) {
		a, b := old[key], next[key]
		if reflect.DeepEqual(a, b) {
			continue
		}
		path := prefix + key
		switch path {
		case "version":
			c.report("changed", path, false)
			continue
		case "commands", "tools", "telegram_handlers", "views", "hooks", "schedules", "subscriptions", "web_views":
			c.declarations(path, "id", a, b)
			continue
		case "actions", "jobs":
			c.declarations(path, "name", a, b)
			continue
		case "wait_modes":
			c.declarations(path, "mode", a, b)
			continue
		case "channel_types":
			c.declarations(path, "type", a, b)
			continue
		}
		switch key {
		case "query":
			before, _ := a.(map[string]any)
			after, _ := b.(map[string]any)
			if before == nil || after == nil {
				c.report("changed", path, true)
			} else {
				c.compare(path+".", before, after)
			}
		case "settings", "fields", "result":
			c.declarations(path, "name", a, b)
		case "permissions", "required_features", "features", "capabilities", "events", "inputs", "ports", "commands", "filters":
			c.members(path, key, a, b)
		case "doc", "label", "description":
			c.report("changed", path, false)
		case "required":
			c.report("changed", path, b == true)
		default:
			c.report("changed", path, true)
		}
	}
}

func (c *pluginChanges) declarations(path, key string, old, next any) {
	index := func(value any) map[string]map[string]any {
		items, _ := value.([]any)
		byName := make(map[string]map[string]any, len(items))
		for _, item := range items {
			decl := item.(map[string]any)
			byName[decl[key].(string)] = decl
		}
		return byName
	}
	a, b := index(old), index(next)
	for _, name := range pluginKeys(a, b) {
		p := fmt.Sprintf("%s[%q]", path, name)
		switch {
		case b[name] == nil:
			c.report("removed", p, true)
		case a[name] == nil:
			c.report("added", p, b[name]["required"] == true)
		default:
			c.compare(p+".", a[name], b[name])
		}
	}
}

func (c *pluginChanges) members(path, key string, old, next any) {
	set := func(value any) map[string]bool {
		items, _ := value.([]any)
		members := make(map[string]bool, len(items))
		for _, item := range items {
			members[item.(string)] = true
		}
		return members
	}
	a, b := set(old), set(next)
	feature := key == "required_features" || key == "features"
	for _, name := range pluginKeys(a, b) {
		p := fmt.Sprintf("%s[%q]", path, name)
		switch {
		case !b[name]:
			// Removing a provider, topic or record permission can invalidate operator bindings.
			bound := strings.HasPrefix(name, "provider.") || strings.HasPrefix(name, "events.") || strings.HasPrefix(name, "records.")
			c.report("removed", p, !feature && (key != "permissions" || bound))
		case !a[name]:
			c.report("added", p, feature || key == "permissions" || key == "ports")
		}
	}
}
