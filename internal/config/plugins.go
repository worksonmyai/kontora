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
)

const DefaultPluginsDir = "~/.kontora/plugins"

type Plugin struct {
	Path string          `yaml:"path,omitempty"`
	With json.RawMessage `yaml:"-" json:"with,omitempty"`
}

type pluginYAML struct {
	Path yaml.Node `yaml:"path,omitempty"`
	With yaml.Node `yaml:"with,omitempty"`
}

func (p *Plugin) UnmarshalYAML(node *yaml.Node) error {
	var input pluginYAML
	if err := node.Decode(&input); err != nil {
		return err
	}
	if err := checkYAMLFields(node, "config.Plugin", pluginFields); err != nil {
		return err
	}
	var path string
	if !input.Path.IsZero() {
		value := yamlTarget(&input.Path)
		if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!str" || value.Value == "" {
			return fmt.Errorf("line %d: path must be a non-empty string; omit path to use a bundled plugin", input.Path.Line)
		}
		path = value.Value
	}
	with, err := decodeSettings(input.With)
	if err != nil {
		return fmt.Errorf("line %d: %w", input.With.Line, err)
	}
	*p = Plugin{Path: path, With: with}
	return nil
}

func (p Plugin) MarshalYAML() (any, error) {
	var path yaml.Node
	if p.Path != "" {
		path = settingsStringYAML(p.Path)
	}
	with, err := settingsYAML(p.With)
	return pluginYAML{Path: path, With: with}, err
}

var pluginFields = map[string]bool{"path": true, "with": true}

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
	"method": true, "headers": true, "chat_id": true, "channel": true, "secret": true,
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
