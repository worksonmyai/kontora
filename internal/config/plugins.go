package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const DefaultPluginsDir = "~/.kontora/plugins"

type Plugin struct {
	Path        string                    `yaml:"path,omitempty"`
	Package     string                    `yaml:"package,omitempty" json:"package,omitempty"`
	Grants      []string                  `yaml:"grants,omitempty" json:"grants,omitempty"`
	Providers   pluginwire.ProviderPolicy `yaml:"providers,omitempty" json:"providers,omitzero"`
	EventRoutes map[string][]string       `yaml:"event_routes,omitempty" json:"event_routes,omitempty"`
	Webhooks    map[string]PluginWebhook  `yaml:"webhooks,omitempty" json:"webhooks,omitempty"`
	// Datasets names the storage namespace for each collection the package owns.
	Datasets map[string]string `yaml:"datasets,omitempty" json:"datasets,omitempty"`
	// CollectionReads binds an import alias to the owner as instance/collection.
	CollectionReads map[string]string `yaml:"collection_reads,omitempty" json:"collection_reads,omitempty"`
	With            json.RawMessage   `yaml:"-" json:"with,omitempty"`
}

type PluginWebhook struct {
	Subscription string `yaml:"subscription" json:"subscription"`
	SecretEnv    string `yaml:"secret_env" json:"secret_env"`
	WakeMode     string `yaml:"wake_mode,omitempty" json:"wake_mode,omitempty"`
}

type pluginYAML struct {
	Path        yaml.Node `yaml:"path,omitempty"`
	Package     yaml.Node `yaml:"package,omitempty"`
	Grants      yaml.Node `yaml:"grants,omitempty"`
	Providers   yaml.Node `yaml:"providers,omitempty"`
	EventRoutes yaml.Node `yaml:"event_routes,omitempty"`
	Webhooks    yaml.Node `yaml:"webhooks,omitempty"`
	Datasets    yaml.Node `yaml:"datasets,omitempty"`
	Reads       yaml.Node `yaml:"collection_reads,omitempty"`
	With        yaml.Node `yaml:"with,omitempty"`
}

func (p *Plugin) UnmarshalYAML(node *yaml.Node) error {
	var input pluginYAML
	if err := node.Decode(&input); err != nil {
		return err
	}
	if err := checkYAMLFields(node, "config.Plugin", pluginFields); err != nil {
		return err
	}
	var plugin Plugin
	for _, field := range []struct {
		name string
		node yaml.Node
		dest *string
	}{
		{"path", input.Path, &plugin.Path},
		{"package", input.Package, &plugin.Package},
	} {
		if field.node.IsZero() {
			continue
		}
		value := yamlTarget(&field.node)
		if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!str" || strings.TrimSpace(value.Value) == "" {
			return fmt.Errorf("line %d: %s must be a non-empty string", field.node.Line, field.name)
		}
		*field.dest = value.Value
	}
	if !input.Grants.IsZero() {
		grants := yamlTarget(&input.Grants)
		if grants.Kind != yaml.SequenceNode || grants.ShortTag() != "!!seq" {
			return fmt.Errorf("line %d: grants must be a list of strings", input.Grants.Line)
		}
		plugin.Grants = make([]string, len(grants.Content))
		for i, item := range grants.Content {
			value := yamlTarget(item)
			if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!str" {
				return fmt.Errorf("line %d: grants must be a list of strings", item.Line)
			}
			plugin.Grants[i] = value.Value
		}
	}
	if !input.Providers.IsZero() {
		if plugin.Package == "" {
			return fmt.Errorf("line %d: providers require package", input.Providers.Line)
		}
		if err := decodeProviders(&input.Providers, &plugin.Providers); err != nil {
			return fmt.Errorf("line %d: %w", input.Providers.Line, err)
		}
	}
	if !input.EventRoutes.IsZero() {
		routes := yamlTarget(&input.EventRoutes)
		if !yamlStrings(routes, make(map[*yaml.Node]bool)) || routes.Decode(&plugin.EventRoutes) != nil {
			return fmt.Errorf("line %d: event_routes must map topics to lists of subscriptions", input.EventRoutes.Line)
		}
	}
	if !input.Webhooks.IsZero() {
		hooks := yamlTarget(&input.Webhooks)
		if !yamlStrings(hooks, make(map[*yaml.Node]bool)) || hooks.Decode(&plugin.Webhooks) != nil {
			return fmt.Errorf("line %d: webhooks must map endpoints to bindings with string values", input.Webhooks.Line)
		}
		for i := 1; i < len(hooks.Content); i += 2 {
			if err := checkYAMLFields(hooks.Content[i], "config.PluginWebhook", webhookFields); err != nil {
				return err
			}
		}
	}
	if err := decodeCollections(input, &plugin); err != nil {
		return err
	}
	if err := plugin.NormalizeSource(); err != nil {
		return fmt.Errorf("line %d: %w", node.Line, err)
	}
	with, err := decodeSettings(input.With)
	if err != nil {
		return fmt.Errorf("line %d: %w", input.With.Line, err)
	}
	plugin.With = with
	*p = plugin
	return nil
}

func decodeCollections(input pluginYAML, plugin *Plugin) error {
	for _, field := range []struct {
		name string
		node yaml.Node
		dest *map[string]string
	}{
		{"datasets", input.Datasets, &plugin.Datasets},
		{"collection_reads", input.Reads, &plugin.CollectionReads},
	} {
		if field.node.IsZero() {
			continue
		}
		names := yamlTarget(&field.node)
		if !yamlStrings(names, make(map[*yaml.Node]bool)) || names.Decode(field.dest) != nil {
			return fmt.Errorf("line %d: %s must map collection names to strings", field.node.Line, field.name)
		}
	}
	return nil
}

func (p Plugin) SourcePath() string {
	if p.Package != "" {
		return p.Package
	}
	return p.Path
}

func (p Plugin) ValidateSource() error { return p.NormalizeSource() }

func (p *Plugin) NormalizeSource() error {
	if p.Package == "" {
		if p.EventRoutes != nil || p.Webhooks != nil {
			return errors.New("event_routes and webhooks require package")
		}
		if p.Datasets != nil || p.CollectionReads != nil {
			return errors.New("datasets and collection_reads require package")
		}
		if !p.Providers.Empty() {
			return errors.New("providers require package")
		}
		if p.Grants != nil {
			return errors.New("grants require package")
		}
		return nil
	}
	if p.Path != "" {
		return errors.New("path and package are mutually exclusive")
	}
	if strings.TrimSpace(p.Package) == "" || strings.ContainsRune(p.Package, '\x00') || slices.Contains(strings.Split(p.Package, "/"), "..") {
		return errors.New("package must name a file or directory without parent traversal")
	}
	for _, grant := range p.Grants {
		if strings.HasPrefix(grant, "provider.") {
			return errors.New("grants: bind named providers under providers instead")
		}
	}
	if err := pluginwire.CheckList("grants", p.Grants, pluginwire.ValidPermission); err != nil {
		return err
	}
	if err := p.validateEventSettings(); err != nil {
		return err
	}
	if err := p.validateCollectionSettings(); err != nil {
		return err
	}
	normalized, err := p.Providers.Normalize()
	if err != nil {
		return err
	}
	p.Providers = normalized
	return nil
}

// RuntimeGrants includes the permissions that the operator grants by binding a provider.
func (p Plugin) RuntimeGrants() []string {
	grants := slices.Clone(p.Grants)
	for _, name := range slices.Sorted(maps.Keys(p.Providers.HTTP)) {
		grants = append(grants, "provider.http:"+name)
	}
	for _, name := range slices.Sorted(maps.Keys(p.Providers.Exec)) {
		grants = append(grants, "provider.exec:"+name)
	}
	return grants
}

func (c *Config) validatePluginSources() error {
	for _, key := range slices.Sorted(maps.Keys(c.Plugins)) {
		plugin := c.Plugins[key]
		if err := plugin.ValidateSource(); err != nil {
			return &PluginCandidateError{Name: key, Path: plugin.SourcePath(), Err: fmt.Errorf("plugin %q: %w", key, err)}
		}
	}
	return nil
}

func (p Plugin) MarshalYAML() (any, error) {
	var out pluginYAML
	if p.Path != "" {
		out.Path = settingsStringYAML(p.Path)
	}
	if p.Package != "" {
		out.Package = settingsStringYAML(p.Package)
	}
	if p.Grants != nil {
		if err := out.Grants.Encode(p.Grants); err != nil {
			return nil, err
		}
	}
	if !p.Providers.Empty() {
		if err := out.Providers.Encode(p.Providers); err != nil {
			return nil, err
		}
	}
	if p.EventRoutes != nil {
		if err := out.EventRoutes.Encode(p.EventRoutes); err != nil {
			return nil, err
		}
	}
	if p.Webhooks != nil {
		if err := out.Webhooks.Encode(p.Webhooks); err != nil {
			return nil, err
		}
	}
	if p.Datasets != nil {
		if err := out.Datasets.Encode(p.Datasets); err != nil {
			return nil, err
		}
	}
	if p.CollectionReads != nil {
		if err := out.Reads.Encode(p.CollectionReads); err != nil {
			return nil, err
		}
	}
	with, err := settingsYAML(p.With)
	out.With = with
	return out, err
}

var pluginFields = map[string]bool{
	"path": true, "package": true, "grants": true, "providers": true, "with": true,
	"event_routes": true, "webhooks": true, "datasets": true, "collection_reads": true,
}

var webhookFields = map[string]bool{"subscription": true, "secret_env": true, "wake_mode": true}

var providerFields = map[string]map[string]bool{
	"http": {"origin": true, "methods": true, "credential": true},
	"exec": {"binary": true, "args": true, "env": true},
}

func decodeProviders(node *yaml.Node, policy *pluginwire.ProviderPolicy) error {
	root := yamlTarget(node)
	var groups map[string]map[string]yaml.Node
	if !yamlStrings(root, make(map[*yaml.Node]bool)) || root.Decode(&groups) != nil {
		return errors.New("providers must map http or exec names to bindings with string values")
	}
	for kind, group := range groups {
		fields, ok := providerFields[kind]
		if !ok {
			return fmt.Errorf("field %s not found in providers", kind)
		}
		for _, binding := range group {
			if err := checkYAMLFields(&binding, "providers."+kind, fields); err != nil {
				return err
			}
		}
	}
	if root.Decode(policy) != nil {
		// YAML type errors can include credentials or environment values.
		return errors.New("providers: invalid HTTP binding or executable profile")
	}
	return nil
}

// The YAML decoder converts numbers and booleans to strings and skips nulls.
// A skipped argument can authorize a different command.
func yamlStrings(node *yaml.Node, seen map[*yaml.Node]bool) bool {
	node = yamlTarget(node)
	if seen[node] {
		return true
	}
	seen[node] = true
	switch node.ShortTag() {
	case "!!str":
		return node.Kind == yaml.ScalarNode
	case "!!map", "!!seq":
		for _, child := range node.Content {
			if !yamlStrings(child, seen) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func checkYAMLFields(node *yaml.Node, typeName string, allowed map[string]bool) error {
	return checkYAMLFieldKeys(node, typeName, allowed, make(map[*yaml.Node]bool))
}

func checkYAMLFieldKeys(node *yaml.Node, typeName string, allowed map[string]bool, seen map[*yaml.Node]bool) error {
	node = yamlTarget(node)
	if seen[node] {
		return nil
	}
	seen[node] = true
	switch node.Kind {
	case yaml.SequenceNode:
		for _, child := range node.Content {
			if err := checkYAMLFieldKeys(child, typeName, allowed, seen); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.ShortTag() == "!!merge" {
				if err := checkYAMLFieldKeys(node.Content[i+1], typeName, allowed, seen); err != nil {
					return err
				}
			} else if name := yamlTarget(key).Value; !allowed[name] {
				return fmt.Errorf("line %d: field %s not found in type %s", key.Line, name, typeName)
			}
		}
	case yaml.DocumentNode, yaml.ScalarNode, yaml.AliasNode:
	}
	return nil
}

func yamlTarget(node *yaml.Node) *yaml.Node {
	if node.Kind == yaml.AliasNode {
		return node.Alias
	}
	return node
}

var errSettingsMapping = errors.New("with must be a mapping with string keys")

func decodeSettings(node yaml.Node) (json.RawMessage, error) {
	if node.IsZero() {
		return nil, nil
	}
	root := yamlTarget(&node)
	if root.Kind != yaml.MappingNode {
		return nil, errSettingsMapping
	}
	if err := validateSettingsYAML(root, make(map[*yaml.Node]bool)); err != nil {
		return nil, err
	}
	var value map[string]any
	if err := root.Decode(&value); err != nil {
		return nil, errors.New("with must contain valid YAML settings")
	}
	normalized, err := normalizeSetting(value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(normalized)
}

func validateSettingsYAML(node *yaml.Node, seen map[*yaml.Node]bool) error {
	node = yamlTarget(node)
	if seen[node] {
		return nil
	}
	seen[node] = true
	switch node.Kind {
	case yaml.MappingNode:
		keys := make(map[string]int, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			target := yamlTarget(key)
			switch {
			case key.ShortTag() == "!!merge":
				return fmt.Errorf("line %d: with does not support YAML merge keys", key.Line)
			case target.Kind != yaml.ScalarNode || target.ShortTag() != "!!str":
				return errSettingsMapping
			}
			if first, ok := keys[target.Value]; ok {
				return fmt.Errorf("line %d: duplicate with key %q (first defined on line %d)", key.Line, target.Value, first)
			}
			keys[target.Value] = key.Line
			if err := validateSettingsYAML(node.Content[i+1], seen); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, child := range node.Content {
			if err := validateSettingsYAML(child, seen); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		switch node.ShortTag() {
		case "!!str", "!!int", "!!float", "!!bool", "!!null":
			return nil
		default:
			return errors.New("with must use JSON-compatible values. To use a date or binary value as text, remove any explicit YAML tag and quote the value")
		}
	case yaml.DocumentNode, yaml.AliasNode:
		return errors.New("with must contain valid YAML settings")
	}
	return nil
}

func normalizeSetting(value any) (any, error) {
	switch v := value.(type) {
	case map[string]any:
		for k, child := range v {
			normalized, err := normalizeSetting(child)
			if err != nil {
				return nil, err
			}
			v[k] = normalized
		}
	case []any:
		for i, child := range v {
			normalized, err := normalizeSetting(child)
			if err != nil {
				return nil, err
			}
			v[i] = normalized
		}
	case float64:
		// Keep an integral YAML float distinct from an integer after JSON encoding.
		text := strconv.FormatFloat(v, 'g', -1, 64)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
		if !json.Valid([]byte(text)) {
			return nil, errors.New("with numbers must be finite")
		}
		return json.Number(text), nil
	case nil, string, bool, int, int64, uint64:
	case map[any]any:
		return nil, errSettingsMapping
	default:
		return nil, errors.New("with must use JSON-compatible values")
	}
	return value, nil
}

func settingsYAML(raw json.RawMessage) (yaml.Node, error) {
	if len(raw) == 0 {
		return yaml.Node{}, nil
	}
	if !json.Valid(raw) {
		return yaml.Node{}, errors.New("with must use valid JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return yaml.Node{}, err
	}
	if _, ok := value.(map[string]any); !ok {
		return yaml.Node{}, errSettingsMapping
	}
	return settingsValueYAML(value), nil
}

func settingsValueYAML(value any) yaml.Node {
	switch v := value.(type) {
	case map[string]any:
		node := yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, key := range slices.Sorted(maps.Keys(v)) {
			k, child := settingsStringYAML(key), settingsValueYAML(v[key])
			node.Content = append(node.Content, &k, &child)
		}
		return node
	case []any:
		node := yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, item := range v {
			child := settingsValueYAML(item)
			node.Content = append(node.Content, &child)
		}
		return node
	case string:
		return settingsStringYAML(v)
	case json.Number:
		tag := "!!int"
		if strings.ContainsAny(v.String(), ".eE") {
			tag = "!!float"
		}
		return yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: v.String()}
	case bool:
		return yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(v)}
	default: // json.Decoder also returns nil for null.
		return yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
	}
}

func settingsStringYAML(value string) yaml.Node {
	return yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: yaml.DoubleQuotedStyle}
}

type notifyChannelYAML struct {
	Type       string    `yaml:"type"`
	SecretEnv  string    `yaml:"secret_env,omitempty"`
	SecretFile string    `yaml:"secret_file,omitempty"`
	With       yaml.Node `yaml:"with,omitempty"`
}

var notifyPluginFields = map[string]bool{"type": true, "secret_env": true, "secret_file": true, "with": true}
var notifyBuiltinFields = map[string]bool{
	"type": true, "secret_env": true, "secret_file": true, "url": true,
	"method": true, "headers": true, "chat_id": true, "channel": true, "secret": true, "review": true,
}

func (c *NotifyChannel) UnmarshalYAML(node *yaml.Node) error {
	type plain NotifyChannel
	var input struct {
		plain `yaml:",inline"`
		With  yaml.Node `yaml:"with"`
	}
	if err := node.Decode(&input); err != nil {
		return err
	}
	*c = NotifyChannel(input.plain)
	if !IsPluginType(c.Type) {
		return checkYAMLFields(node, "config.NotifyChannel", notifyBuiltinFields)
	}
	if err := checkYAMLFields(node, "plugin channel "+strconv.Quote(c.Type), notifyPluginFields); err != nil {
		return err
	}
	with, err := decodeSettings(input.With)
	if err != nil {
		return fmt.Errorf("plugin channel %q on line %d: %w", c.Type, input.With.Line, err)
	}
	c.With = with
	return nil
}

func (c NotifyChannel) MarshalYAML() (any, error) {
	if !IsPluginType(c.Type) {
		type plain NotifyChannel
		return plain(c), nil
	}
	with, err := settingsYAML(c.With)
	return notifyChannelYAML{Type: c.Type, SecretEnv: c.SecretEnv, SecretFile: c.SecretFile, With: with}, err
}

func IsPluginType(name string) bool { return strings.Contains(name, "/") }
