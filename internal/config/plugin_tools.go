package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

var toolAlias = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// ValidateStageTools checks the agent again after a ticket overrides the graph's agent.
func (c *Config) ValidateStageTools(stage Stage, agent Agent) error {
	if len(stage.PluginTools) == 0 {
		return nil
	}
	if !agent.IsPi() {
		return fmt.Errorf("plugin_tools require a Pi agent")
	}
	return c.Web.validateToolTransport()
}

func (w Web) validateToolTransport() error {
	if w.Enabled == nil || !*w.Enabled {
		return fmt.Errorf("plugin_tools require web.enabled: true")
	}
	host := w.LocalClientHost()
	if host == "" || strings.EqualFold(host, "localhost") {
		return nil
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") && strings.Contains(host, ":") {
		host = host[1 : len(host)-1]
	}
	// The daemon connects to a wildcard listener through its loopback address.
	ip := net.ParseIP(host)
	if !ip.IsLoopback() && !ip.IsUnspecified() {
		return fmt.Errorf("plugin_tools require a web listener reachable over loopback")
	}
	return nil
}

func (c *Config) validateToolSelections(stage Stage) error {
	if len(stage.PluginTools) == 0 {
		return nil
	}
	if len(stage.PluginTools) > 8 {
		return fmt.Errorf("plugin_tools: select at most 8 tools")
	}
	if err := c.Web.validateToolTransport(); err != nil {
		return err
	}
	for _, alias := range slices.Sorted(maps.Keys(stage.PluginTools)) {
		if !toolAlias.MatchString(alias) {
			return fmt.Errorf("plugin_tools: invalid alias %q (start with a lowercase letter and use up to 40 lowercase ASCII letters, digits or underscores)", alias)
		}
		target := stage.PluginTools[alias]
		instance, id, _ := strings.Cut(target, "/")
		if instance == "" || !pluginwire.ValidLocalID(id) {
			return fmt.Errorf("plugin_tools[%q]: expected plugin/tool, got %q", alias, target)
		}
		if err := c.checkPluginType(target); err != nil {
			return fmt.Errorf("plugin_tools[%q]: %w", alias, err)
		}
		if c.Plugins[instance].Package == "" {
			return fmt.Errorf("plugin_tools[%q]: plugin %q requires an API 2 package", alias, instance)
		}
		if _, err := c.catalog.Tool(target); err != nil {
			return fmt.Errorf("plugin_tools[%q]: %w", alias, err)
		}
	}
	return nil
}

func (c *Config) agentToolPorts(node WorkflowNode) (workflowPortPolicy, error) {
	policy := workflowNodePorts(node)
	tools := c.Stages[node.Stage].PluginTools
	for _, alias := range slices.Sorted(maps.Keys(node.Bindings)) {
		if _, ok := tools[alias]; !ok {
			return policy, fmt.Errorf("binding %q has no matching plugin_tools alias on stage %q", alias, node.Stage)
		}
	}
	if len(tools) == 0 {
		return policy, nil
	}
	identity := sha256.New()
	policy.accepts = make(map[string]pluginwire.Contract, len(tools))
	for _, alias := range slices.Sorted(maps.Keys(tools)) {
		if _, ok := node.Bindings[alias]; !ok {
			return policy, fmt.Errorf("plugin tool %q requires binding %q", tools[alias], alias)
		}
		tool, err := c.catalog.Tool(tools[alias])
		if err != nil {
			return policy, err
		}
		if tool == nil {
			continue // Remote drafts defer descriptor checks, but still check binding paths.
		}
		if tool.PackageIdentity == "" {
			return policy, fmt.Errorf("plugin tool %q has no package identity", tools[alias])
		}
		policy.accepts[alias] = tool.Snapshot
		fmt.Fprintf(identity, "%q %q %q\n", alias, tools[alias], tool.PackageIdentity)
	}
	if len(policy.accepts) == len(tools) {
		policy.packageIdentity = hex.EncodeToString(identity.Sum(nil))
	}
	return policy, nil
}
