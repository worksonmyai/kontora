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
	"time"
)

// Keep settings within the integer range accepted by Lua's JSON decoder.
const maxPluginInteger = 1<<53 - 1

func (c *Config) validatePluginSettings() error {
	if len(c.Plugins) > 0 && c.catalog == nil {
		return errPluginCatalogRequired
	}
	for _, key := range slices.Sorted(maps.Keys(c.Plugins)) {
		settings, err := c.catalog.PluginSettings(key)
		if err != nil {
			return err
		}
		if settings != nil {
			if err := settings.Validate(c.Plugins[key].With); err != nil {
				return fmt.Errorf("plugin %q: %w", key, err)
			}
		}
	}
	return nil
}

// Validate checks a plugin's top-level with settings against its descriptor.
func (s PluginSettings) Validate(with json.RawMessage) error {
	return validateSettings(with, s.Fields)
}

func (c *Config) validatePluginChannel(ch NotifyChannel, hasSecret bool) error {
	if ch.URL != "" || ch.Method != "" || ch.Headers != nil || ch.ChatID != "" || ch.Channel != "" {
		return fmt.Errorf("plugin channels accept only type, secret_env, secret_file and with")
	}
	if err := c.checkPluginType(ch.Type); err != nil {
		return err
	}
	typ, err := c.catalog.ChannelType(ch.Type)
	if err != nil || typ == nil {
		return err
	}
	if typ.Secret && !hasSecret {
		return fmt.Errorf("%s needs a credential in secret_env or secret_file", ch.Type)
	}
	return validateSettings(ch.With, typ.Fields)
}

func (c *Config) pluginWaitPorts(node WorkflowNode) (workflowPortPolicy, error) {
	mode, err := c.catalog.WaitMode(node.Mode)
	if err != nil {
		return workflowPortPolicy{}, err
	}
	if mode == nil {
		return workflowPortPolicy{required: []string{"timeout"}, descriptorDeferred: true}, nil
	}
	poll := mode.DefaultPoll
	if node.Poll != nil {
		poll = node.Poll.Duration
	}
	if poll < mode.MinPoll {
		return workflowPortPolicy{}, fmt.Errorf("poll must be at least %s for %s", mode.MinPoll, node.Mode)
	}
	if err := validateSettings(node.With, mode.Fields); err != nil {
		return workflowPortPolicy{}, err
	}
	ports := append(slices.Clone(mode.Ports), "timeout")
	return workflowPortPolicy{required: ports}, nil
}

func validateSettings(raw json.RawMessage, fields []PluginField) error {
	var values map[string]any
	if len(raw) != 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if !json.Valid(raw) || dec.Decode(&values) != nil || values == nil {
			return errSettingsMapping
		}
	}
	byName := make(map[string]PluginField, len(fields))
	for _, field := range fields {
		byName[field.Name] = field
		if _, ok := values[field.Name]; !ok && field.Required {
			return fmt.Errorf("with.%s is required", field.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		field, ok := byName[name]
		if !ok {
			return fmt.Errorf("unknown with field %q", name)
		}
		value := values[name]
		if field.Type == "int" {
			n, ok := value.(json.Number)
			i, err := n.Int64()
			if !ok || errors.Is(err, strconv.ErrSyntax) {
				return fmt.Errorf("with.%s must have type int", name)
			}
			if err != nil || i < -maxPluginInteger || i > maxPluginInteger {
				return fmt.Errorf("with.%s must be an integer in [%d, %d]", name, -maxPluginInteger, maxPluginInteger)
			}
		} else if !matchesSettingType(value, field.Type) {
			return fmt.Errorf("with.%s must have type %s", name, field.Type)
		}
		if s, ok := value.(string); ok && len(field.Enum) > 0 && !slices.Contains(field.Enum, s) {
			if field.Sensitive {
				return fmt.Errorf("with.%s must match a value in the descriptor enum", name)
			}
			quoted := make([]string, len(field.Enum))
			for i, item := range field.Enum {
				quoted[i] = strconv.Quote(item)
			}
			return fmt.Errorf("with.%s must be one of %s", name, strings.Join(quoted, ", "))
		}
	}
	return nil
}

func matchesSettingType(value any, kind string) bool {
	switch kind {
	case "string":
		_, ok := value.(string)
		return ok
	case "bool":
		_, ok := value.(bool)
		return ok
	case "duration":
		s, ok := value.(string)
		if !ok {
			return false
		}
		_, err := time.ParseDuration(s)
		return err == nil
	case "string_list":
		list, ok := value.([]any)
		if !ok {
			return false
		}
		for _, item := range list {
			if _, ok := item.(string); !ok {
				return false
			}
		}
		return true
	default:
		return false
	}
}
