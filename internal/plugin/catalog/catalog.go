package catalog

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type DescribeFunc func(ctx context.Context, name, path string) (pluginwire.Descriptor, error)

type ScriptError struct {
	Name string
	Path string
	Err  error
}

func (e *ScriptError) Error() string {
	if diagnostic, ok := errors.AsType[interface {
		error
		SourceDiagnostic() string
	}](e.Err); ok {
		return fmt.Sprintf("loading plugin %q: %s", e.Name, diagnostic.SourceDiagnostic())
	}
	source := e.Path
	if source == "" {
		source = "bundled"
	}
	return fmt.Sprintf("plugin %q (%s): %v", e.Name, source, e.Err)
}

func (e *ScriptError) Unwrap() error { return e.Err }

type entry struct {
	settings     config.PluginSettings
	channels     map[string]config.PluginChannelType
	waits        map[string]config.PluginWaitMode
	actions      map[string]config.PluginActionMode
	tools        map[string]config.PluginTool
	telegram     map[string]pluginwire.TelegramHandlerDescriptor
	webViews     map[string]pluginwire.WebViewDescriptor
	ticketFields pluginwire.TicketFieldCatalog
}

type catalog map[string]entry

func Resolver(ctx context.Context, describe DescribeFunc) config.CatalogResolver {
	return func(cfg *config.Config) (config.Catalog, error) {
		scripts, err := DiscoverScripts(cfg)
		if err != nil {
			return nil, err
		}
		return scripts.Describe(ctx, describe)
	}
}

type script struct{ name, path string }
type Scripts []script

// DiscoverScripts returns every resolvable path even if some paths are invalid.
func DiscoverScripts(cfg *config.Config) (Scripts, error) {
	scripts := make(Scripts, 0, len(cfg.Plugins))
	var firstErr error
	for _, key := range slices.Sorted(maps.Keys(cfg.Plugins)) {
		path, err := ConfiguredScriptPath(cfg, key)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		scripts = append(scripts, script{name: key, path: path})
	}
	return scripts, firstErr
}

func (s Scripts) DiskPaths() []string {
	paths := make([]string, 0, len(s))
	for _, script := range s {
		if script.path != "" {
			paths = append(paths, script.path)
		}
	}
	return paths
}

func (s Scripts) Describe(ctx context.Context, describe DescribeFunc) (config.Catalog, error) {
	result := make(catalog, len(s))
	for _, script := range s {
		descriptor, err := describe(ctx, script.name, script.path)
		if err != nil {
			return nil, &ScriptError{Name: script.name, Path: script.path, Err: err}
		}
		if len(descriptor.TicketFields) > 0 && len(script.name) > pluginwire.MaxLocalIDLength {
			return nil, &ScriptError{Name: script.name, Path: script.path, Err: fmt.Errorf("ticket_fields instance key cannot exceed %d bytes", pluginwire.MaxLocalIDLength)}
		}
		plugin, err := describeEntry(descriptor)
		if err != nil {
			return nil, &ScriptError{Name: script.name, Path: script.path, Err: err}
		}
		result[script.name] = plugin
	}
	return result, nil
}

func ConfiguredScriptPath(cfg *config.Config, key string) (string, error) {
	plugin := cfg.Plugins[key]
	dir, path := cfg.PluginsDir, plugin.SourcePath()
	if err := plugin.ValidateSource(); err != nil {
		return "", &config.PluginCandidateError{Name: key, Path: path, Err: fmt.Errorf("plugin %q: %w", key, err)}
	}
	if dir == "" {
		dir = config.DefaultPluginsDir
	}
	resolved, err := scriptPath(dir, path)
	if err != nil {
		return "", &config.PluginCandidateError{Name: key, Path: path, Err: fmt.Errorf("plugin %q (%s): %w", key, path, err)}
	}
	return resolved, nil
}

func scriptPath(dir, path string) (string, error) {
	resolved := config.ExpandTilde(path)
	if resolved == "" || filepath.IsAbs(resolved) {
		return resolved, nil
	}
	if strings.HasPrefix(path, "~/") {
		return "", fmt.Errorf("cannot expand ~/ in path: home directory is not set to an absolute path")
	}
	resolved = config.ExpandTilde(dir)
	if !filepath.IsAbs(resolved) {
		if strings.HasPrefix(dir, "~/") {
			return "", fmt.Errorf("cannot expand ~/ in plugins_dir: home directory is not set to an absolute path")
		}
		return "", fmt.Errorf("plugins_dir must be absolute for relative script paths")
	}
	dir = resolved
	// Cleaning '..' before the OS follows symlinks can select a different script.
	if !strings.HasSuffix(dir, string(filepath.Separator)) {
		dir += string(filepath.Separator)
	}
	return dir + path, nil
}

func describeEntry(d pluginwire.Descriptor) (entry, error) {
	if err := d.ValidateFieldSchemas(); err != nil {
		return entry{}, err
	}
	if err := d.ValidateWorkflowDeclarations(); err != nil {
		return entry{}, err
	}
	if err := pluginwire.ValidateWebViews(d.WebViews); err != nil {
		return entry{}, err
	}
	p := entry{
		settings: config.PluginSettings{Fields: Fields(d.Settings)},
		channels: make(map[string]config.PluginChannelType, len(d.ChannelTypes)),
		waits:    make(map[string]config.PluginWaitMode, len(d.WaitModes)),
		actions:  make(map[string]config.PluginActionMode, len(d.Actions)),
	}
	for _, ch := range d.ChannelTypes {
		p.channels[ch.Type] = config.PluginChannelType{Fields: Fields(ch.Fields), Secret: ch.Secret}
	}
	for _, mode := range d.WaitModes {
		minPoll, err := time.ParseDuration(mode.MinPoll)
		if err != nil || minPoll < 0 {
			return entry{}, fmt.Errorf("wait mode %q: min_poll must be a nonnegative duration", mode.Mode)
		}
		defaultPoll, err := time.ParseDuration(mode.DefaultPoll)
		if err != nil || defaultPoll <= 0 {
			return entry{}, fmt.Errorf("wait mode %q: default_poll must be a positive duration", mode.Mode)
		}
		if defaultPoll < minPoll {
			return entry{}, fmt.Errorf("wait mode %q: default_poll must be at least min_poll", mode.Mode)
		}
		p.waits[mode.Mode] = config.PluginWaitMode{
			Fields: Fields(mode.Fields), Ports: slices.Clone(mode.Ports), Needs: slices.Clone(mode.Needs),
			Inputs: slices.Clone(mode.Inputs), DefaultPoll: defaultPoll, MinPoll: minPoll,
			Produces: contracts(mode.Produces), Accepts: contracts(mode.Accepts), PackageIdentity: d.PackageIdentity,
		}
	}
	for _, action := range d.Actions {
		p.actions[action.Name] = config.PluginActionMode{
			Fields: Fields(action.Fields), Ports: slices.Clone(action.Ports), Inputs: slices.Clone(action.Inputs),
			Produces: contracts(action.Produces), Accepts: contracts(action.Accepts), PackageIdentity: d.PackageIdentity,
		}
	}
	if len(d.TicketFields) > 0 {
		// Stored namespaces follow the declared package name across upgrades,
		// not the installation digest or the package's release version.
		if strings.TrimSpace(d.Name) == "" {
			return entry{}, errors.New("ticket_fields require a package name")
		}
		p.ticketFields = make(pluginwire.TicketFieldCatalog, len(d.TicketFields))
		for _, field := range d.TicketFields {
			p.ticketFields[field.Name] = pluginwire.TicketFieldSchema{
				TicketField: field.Clone(), Identity: d.Name, Version: pluginwire.TicketFieldVersion,
			}
		}
	}
	if len(d.Tools) > 0 {
		p.tools = make(map[string]config.PluginTool, len(d.Tools))
		for _, tool := range d.Tools {
			if _, ok := p.tools[tool.ID]; ok {
				return entry{}, fmt.Errorf("duplicate tool %q", tool.ID)
			}
			p.tools[tool.ID] = config.PluginTool{ToolDescriptor: copyTool(tool), PackageIdentity: d.PackageIdentity}
		}
	}
	if len(d.TelegramHandlers) > 0 {
		p.telegram = make(map[string]pluginwire.TelegramHandlerDescriptor, len(d.TelegramHandlers))
		for _, handler := range d.TelegramHandlers {
			p.telegram[handler.ID] = handler
		}
	}
	if len(d.WebViews) > 0 {
		p.webViews = make(map[string]pluginwire.WebViewDescriptor, len(d.WebViews))
		for _, view := range d.WebViews {
			p.webViews[view.ID] = view
		}
	}
	return p, nil
}

func Fields(in []pluginwire.Field) []config.PluginField {
	return pluginwire.PublicFields(in)
}

func contracts(in map[string]pluginwire.Contract) map[string]pluginwire.Contract {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]pluginwire.Contract, len(in))
	for name, contract := range in {
		contract.Fields = Fields(contract.Fields)
		out[name] = contract
	}
	return out
}

func (c catalog) PluginSettings(key string) (*config.PluginSettings, error) {
	p, ok := c[key]
	if !ok {
		return nil, fmt.Errorf("plugin %q is not configured", key)
	}
	return &p.settings, nil
}

func (c catalog) ChannelType(name string) (*config.PluginChannelType, error) {
	key, kind, _ := strings.Cut(name, "/")
	p, ok := c[key]
	if !ok {
		return nil, fmt.Errorf("%q: plugin %q is not configured", name, key)
	}
	if ch, ok := p.channels[kind]; ok {
		return &ch, nil
	}
	return nil, unknownType(name, key, "channel type", slices.Sorted(maps.Keys(p.channels)))
}

func (c catalog) ChannelTypes() []config.PluginChannelTypeInfo {
	out := []config.PluginChannelTypeInfo{}
	for _, key := range slices.Sorted(maps.Keys(c)) {
		channels := c[key].channels
		for _, kind := range slices.Sorted(maps.Keys(channels)) {
			ch := channels[kind]
			out = append(out, config.PluginChannelTypeInfo{Type: key + "/" + kind, Plugin: key, Secret: ch.Secret, Fields: ch.Fields})
		}
	}
	return out
}

func (c catalog) WaitModes() []config.PluginWaitModeInfo {
	var result []config.PluginWaitModeInfo
	for _, key := range slices.Sorted(maps.Keys(c)) {
		waits := c[key].waits
		for _, name := range slices.Sorted(maps.Keys(waits)) {
			mode := waits[name]
			result = append(result, config.PluginWaitModeInfo{
				Mode: key + "/" + name, Plugin: key, Fields: mode.Fields, Ports: mode.Ports, Needs: mode.Needs,
				Inputs: slices.Clone(mode.Inputs), DefaultPoll: mode.DefaultPoll.String(), MinPoll: mode.MinPoll.String(),
				Produces: contracts(mode.Produces), Accepts: contracts(mode.Accepts),
			})
		}
	}
	return result
}

func (c catalog) WaitMode(name string) (*config.PluginWaitMode, error) {
	key, kind, _ := strings.Cut(name, "/")
	p, ok := c[key]
	if !ok {
		return nil, fmt.Errorf("%q: plugin %q is not configured", name, key)
	}
	if mode, ok := p.waits[kind]; ok {
		mode.Inputs = slices.Clone(mode.Inputs)
		mode.Produces, mode.Accepts = contracts(mode.Produces), contracts(mode.Accepts)
		return &mode, nil
	}
	return nil, unknownType(name, key, "wait mode", slices.Sorted(maps.Keys(p.waits)))
}

func (c catalog) ActionModes() []config.PluginActionModeInfo {
	var result []config.PluginActionModeInfo
	for _, key := range slices.Sorted(maps.Keys(c)) {
		actions := c[key].actions
		for _, name := range slices.Sorted(maps.Keys(actions)) {
			action := actions[name]
			result = append(result, config.PluginActionModeInfo{
				Mode: key + "/" + name, Plugin: key, Fields: action.Fields, Ports: action.Ports, Inputs: slices.Clone(action.Inputs),
				Produces: contracts(action.Produces), Accepts: contracts(action.Accepts),
			})
		}
	}
	return result
}

func (c catalog) ActionMode(name string) (*config.PluginActionMode, error) {
	key, kind, _ := strings.Cut(name, "/")
	p, ok := c[key]
	if !ok {
		return nil, fmt.Errorf("%q: plugin %q is not configured", name, key)
	}
	if mode, ok := p.actions[kind]; ok {
		mode.Inputs = slices.Clone(mode.Inputs)
		mode.Produces, mode.Accepts = contracts(mode.Produces), contracts(mode.Accepts)
		return &mode, nil
	}
	return nil, unknownType(name, key, "action mode", slices.Sorted(maps.Keys(p.actions)))
}

func copyTool(tool pluginwire.ToolDescriptor) pluginwire.ToolDescriptor {
	tool.Fields = Fields(tool.Fields)
	tool.Snapshot.Fields = Fields(tool.Snapshot.Fields)
	return tool
}

func (c catalog) Tool(name string) (*config.PluginTool, error) {
	key, id, _ := strings.Cut(name, "/")
	p, ok := c[key]
	if !ok {
		return nil, fmt.Errorf("%q: plugin %q is not configured", name, key)
	}
	if tool, ok := p.tools[id]; ok {
		tool.ToolDescriptor = copyTool(tool.ToolDescriptor)
		return &tool, nil
	}
	return nil, unknownType(name, key, "tool", slices.Sorted(maps.Keys(p.tools)))
}

func (c catalog) TelegramHandler(name string) (*pluginwire.TelegramHandlerDescriptor, error) {
	key, id, _ := strings.Cut(name, "/")
	p, ok := c[key]
	if !ok {
		return nil, fmt.Errorf("%q: plugin %q is not configured", name, key)
	}
	if handler, ok := p.telegram[id]; ok {
		return &handler, nil
	}
	return nil, unknownType(name, key, "Telegram handler", slices.Sorted(maps.Keys(p.telegram)))
}

func (c catalog) TicketFields() pluginwire.TicketFieldCatalog {
	out := make(pluginwire.TicketFieldCatalog)
	for instance, p := range c {
		for name, schema := range p.ticketFields {
			schema.TicketField = schema.Clone()
			out[instance+"/"+name] = schema
		}
	}
	return out
}

func (c catalog) WebViews() []config.PluginWebViewInfo {
	out := []config.PluginWebViewInfo{}
	for _, key := range slices.Sorted(maps.Keys(c)) {
		views := c[key].webViews
		for _, id := range slices.Sorted(maps.Keys(views)) {
			view := views[id]
			out = append(out, config.PluginWebViewInfo{Plugin: key, ID: id, Kind: view.Kind, Label: view.Label})
		}
	}
	return out
}

func unknownType(name, key, kind string, available []string) error {
	if len(available) == 0 {
		return fmt.Errorf("unknown %s %q: plugin %q declares none", kind, name, key)
	}
	for i := range available {
		available[i] = key + "/" + available[i]
	}
	return fmt.Errorf("unknown %s %q (available: %s)", kind, name, strings.Join(available, ", "))
}
