package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/githubrepo"
)

// Keep settings within the integer range accepted by Lua's JSON decoder.
const maxPluginInteger = 1<<53 - 1

func (c *Config) validatePluginSettings() error {
	if len(c.Plugins) > 0 && c.catalog == nil {
		return errPluginCatalogRequired
	}
	for _, key := range slices.Sorted(maps.Keys(c.Plugins)) {
		plugin := c.Plugins[key]
		settings, err := c.catalog.PluginSettings(key)
		if err != nil {
			return &PluginCandidateError{Name: key, Path: plugin.Path, Err: err}
		}
		if settings != nil {
			if err := settings.Validate(plugin.With); err != nil {
				return &PluginCandidateError{Name: key, Path: plugin.Path, Err: fmt.Errorf("plugin %q: %w", key, err)}
			}
		}
	}
	return nil
}

// Validate checks with settings before the registry applies descriptor defaults.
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
		return workflowPortPolicy{required: []string{"timeout"}, descriptorDeferred: true, excluded: []string{"released"}}, nil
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
	if _, err := node.GitHubDeliveryRepo(); err != nil {
		return workflowPortPolicy{}, err
	}
	ports := append(slices.Clone(mode.Ports), "timeout")
	return workflowPortPolicy{required: ports}, nil
}

var hostnamePattern = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)

// GitHubDeliveryRepo returns the explicit repository for a delivery-mode wait.
// An empty repository without an error means the wait does not use delivery mode.
func (n WorkflowNode) GitHubDeliveryRepo() (string, error) {
	if n.Mode != "github/checks" {
		return "", nil
	}
	values, err := decodeJSONSettings(n.With)
	if err != nil || values["commit_source"] != "delivery" {
		return "", err
	}
	repo, _ := values["repo"].(string)
	host, name, ok := strings.Cut(repo, "/")
	if !ok || len(host) > 253 || !hostnamePattern.MatchString(host) || !githubrepo.ValidSlug(name) {
		return "", fmt.Errorf("with.commit_source: delivery requires with.repo in HOST/OWNER/REPO format")
	}
	return repo, nil
}

func (c *Config) pluginActionPorts(node WorkflowNode) (workflowPortPolicy, error) {
	mode, err := c.catalog.ActionMode(node.Mode)
	if err != nil {
		return workflowPortPolicy{}, err
	}
	if mode == nil {
		_, err := decodeJSONSettings(node.With)
		return workflowPortPolicy{descriptorDeferred: true, excluded: []string{"timeout", "released"}}, err
	}
	if err := validateSettings(node.With, mode.Fields); err != nil {
		return workflowPortPolicy{}, err
	}
	return workflowPortPolicy{required: mode.Ports}, nil
}

// PluginFields reports the descriptor fields for a plugin node, when available.
func (n WorkflowNode) PluginFields(c Catalog) ([]PluginField, bool) {
	if c == nil {
		return nil, false
	}
	switch {
	case n.Type == "action":
		if mode, err := c.ActionMode(n.Mode); err == nil && mode != nil {
			return mode.Fields, true
		}
	case n.Type == "wait" && IsPluginType(n.Mode):
		if mode, err := c.WaitMode(n.Mode); err == nil && mode != nil {
			return mode.Fields, true
		}
	}
	return nil, false
}

func decodeJSONSettings(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var values map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if !json.Valid(raw) || dec.Decode(&values) != nil || values == nil {
		return nil, errSettingsMapping
	}
	return values, nil
}

func validateSettings(raw json.RawMessage, fields []PluginField) error {
	values, err := decodeJSONSettings(raw)
	if err != nil {
		return err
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
