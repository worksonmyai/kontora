package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/githubrepo"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func (p Plugin) validateEventSettings() error {
	for _, topic := range slices.Sorted(maps.Keys(p.EventRoutes)) {
		targets := p.EventRoutes[topic]
		if !pluginwire.ValidTopic(topic) || len(targets) == 0 {
			return fmt.Errorf("event_routes[%q] requires a valid topic and at least one subscription", topic)
		}
		if !slices.Contains(p.Grants, "events.publish:"+topic) {
			return fmt.Errorf("event_routes[%q] requires grant events.publish:%s", topic, topic)
		}
		if err := pluginwire.CheckList("subscriptions", targets, func(target string) bool {
			name, id, _ := strings.Cut(target, "/")
			return name != "" && strings.TrimSpace(name) == name && pluginwire.ValidLocalID(id)
		}); err != nil {
			return fmt.Errorf("event_routes[%q] expects plugin/subscription IDs: %w", topic, err)
		}
	}
	for _, grant := range p.Grants {
		if topic, ok := strings.CutPrefix(grant, "events.publish:"); ok && len(p.EventRoutes[topic]) == 0 {
			return fmt.Errorf("no event_routes entry for %s", grant)
		}
	}
	for _, endpoint := range slices.Sorted(maps.Keys(p.Webhooks)) {
		w := p.Webhooks[endpoint]
		switch {
		case !pluginwire.ValidLocalID(endpoint):
			return fmt.Errorf("webhooks: invalid endpoint ID %q", endpoint)
		case !pluginwire.ValidLocalID(w.Subscription):
			return fmt.Errorf("webhooks[%q].subscription must be a local subscription ID", endpoint)
		case !pluginwire.ValidPermission("env:" + w.SecretEnv):
			return fmt.Errorf("webhooks[%q].secret_env must name an environment variable", endpoint)
		case w.WakeMode != "" && !pluginwire.ValidLocalID(w.WakeMode):
			return fmt.Errorf("webhooks[%q].wake_mode must be a local wait mode", endpoint)
		}
	}
	return nil
}

func (p Plugin) validateCollectionSettings() error {
	for _, id := range slices.Sorted(maps.Keys(p.Datasets)) {
		if !pluginwire.ValidLocalID(id) || !pluginwire.ValidLocalID(p.Datasets[id]) {
			return fmt.Errorf("datasets[%q] must map a collection ID to a dataset name in the same format", id)
		}
	}
	for _, alias := range slices.Sorted(maps.Keys(p.CollectionReads)) {
		owner, id, _ := strings.Cut(p.CollectionReads[alias], "/")
		switch {
		case !pluginwire.ValidLocalID(alias) || owner == "" || strings.TrimSpace(owner) != owner || !pluginwire.ValidLocalID(id):
			return fmt.Errorf("collection_reads[%q] must map an alias to an exact plugin/collection", alias)
		case p.Datasets[alias] != "":
			return fmt.Errorf("collection_reads[%q]: the same name is bound under datasets", alias)
		case !slices.Contains(p.Grants, "records.read:"+alias):
			return fmt.Errorf("collection_reads[%q] requires grant records.read:%s", alias, alias)
		}
	}
	for _, grant := range p.Grants {
		if id, ok := strings.CutPrefix(grant, "records.write:"); ok && p.Datasets[id] == "" {
			return fmt.Errorf("%s requires a datasets entry for %q", grant, id)
		}
		if name, ok := strings.CutPrefix(grant, "records.read:"); ok && p.Datasets[name] == "" && p.CollectionReads[name] == "" {
			return fmt.Errorf("%s requires a datasets or collection_reads entry for %q", grant, name)
		}
	}
	return nil
}

func (c *Config) validateCollectionTargets(name string) error {
	reads := c.Plugins[name].CollectionReads
	for _, alias := range slices.Sorted(maps.Keys(reads)) {
		instance, id, _ := strings.Cut(reads[alias], "/")
		owner, ok := c.Plugins[instance]
		switch {
		case instance == name:
			return fmt.Errorf("collection_reads[%q]: a plugin cannot import its own collection", alias)
		case !ok:
			return fmt.Errorf("collection_reads[%q]: plugin %q is not configured", alias, instance)
		case owner.Datasets[id] == "":
			return fmt.Errorf("collection_reads[%q]: plugin %q has no datasets entry for %q", alias, instance, id)
		}
	}
	return nil
}

// Drafts can check instance names and grants without loading either package.
func (c *Config) validateEventTargets(name string) error {
	routes := c.Plugins[name].EventRoutes
	for _, topic := range slices.Sorted(maps.Keys(routes)) {
		for _, target := range routes[topic] {
			instance, _, _ := strings.Cut(target, "/")
			subscriber, ok := c.Plugins[instance]
			switch {
			case instance == name:
				return fmt.Errorf("event_routes[%q]: a plugin cannot route events to itself", topic)
			case !ok:
				return fmt.Errorf("event_routes[%q]: plugin %q is not configured", topic, instance)
			case !slices.Contains(subscriber.Grants, "events.subscribe:"+topic):
				return fmt.Errorf("event_routes[%q] to %q: missing grant for events.subscribe:%s", topic, target, topic)
			}
		}
	}
	return nil
}

func (c *Config) validatePluginSettings() error {
	if len(c.Plugins) > 0 && c.catalog == nil {
		return errPluginCatalogRequired
	}
	for _, key := range slices.Sorted(maps.Keys(c.Plugins)) {
		plugin := c.Plugins[key]
		settings, err := c.catalog.PluginSettings(key)
		if err != nil {
			return &PluginCandidateError{Name: key, Path: plugin.SourcePath(), Err: err}
		}
		if settings != nil {
			if err := settings.Validate(plugin.With); err != nil {
				return &PluginCandidateError{Name: key, Path: plugin.SourcePath(), Err: fmt.Errorf("plugin %q: %w", key, err)}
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
	if ch.URL != "" || ch.Method != "" || ch.Headers != nil || ch.ChatID != "" || ch.Channel != "" || ch.Review != nil {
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

// PreviousInput returns the binding that needs the preceding executable's report.
// A delivery commit requires more evidence than the report alone.
func (n WorkflowNode) PreviousInput() string {
	if slices.Contains(n.Inputs, "delivery.commit") {
		return "delivery.commit"
	}
	if slices.Contains(n.Inputs, "previous.outputs") {
		return "previous.outputs"
	}
	return ""
}

func (n WorkflowNode) validateInputs() error {
	if n.Bindings != nil {
		if !n.pluginResultMode() && n.Type != "agent" {
			return fmt.Errorf("bindings require a plugin action or wait, or an agent with plugin_tools")
		}
		if len(n.Bindings) == 0 {
			return fmt.Errorf("bindings must be a nonempty mapping")
		}
	}
	if n.Inputs == nil {
		return nil
	}
	if !n.pluginResultMode() {
		return fmt.Errorf("inputs require a plugin action or wait")
	}
	if err := pluginwire.CheckList("inputs", n.Inputs, pluginwire.ValidWorkflowInput); err != nil {
		return err
	}
	if slices.Contains(n.Inputs, "commit") && slices.Contains(n.Inputs, "delivery.commit") {
		return fmt.Errorf("inputs cannot bind both commit and delivery.commit")
	}
	return nil
}

func (n WorkflowNode) validateSupportedInputs(supported []string) error {
	for _, input := range n.Inputs {
		if !slices.Contains(supported, input) {
			return fmt.Errorf("inputs: mode %q does not declare input %q", n.Mode, input)
		}
	}
	return nil
}

func (c *Config) pluginWaitPorts(node WorkflowNode) (workflowPortPolicy, error) {
	mode, err := c.catalog.WaitMode(node.Mode)
	if err != nil {
		return workflowPortPolicy{}, err
	}
	if mode == nil {
		return workflowPortPolicy{required: []string{"timeout"}, descriptorDeferred: true, excluded: []string{"released"}}, nil
	}
	if err := node.validateSupportedInputs(mode.Inputs); err != nil {
		return workflowPortPolicy{}, err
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
	return workflowPortPolicy{
		required: ports, produces: mode.Produces, accepts: mode.Accepts, packageIdentity: mode.PackageIdentity,
	}, nil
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
	if err := node.validateSupportedInputs(mode.Inputs); err != nil {
		return workflowPortPolicy{}, err
	}
	if err := validateSettings(node.With, mode.Fields); err != nil {
		return workflowPortPolicy{}, err
	}
	return workflowPortPolicy{
		required: mode.Ports, produces: mode.Produces, accepts: mode.Accepts, packageIdentity: mode.PackageIdentity,
	}, nil
}

func validateWorkflowBindings(g *WorkflowGraph, nodes map[string]WorkflowNode, ports map[string]workflowPortPolicy, adjacent map[string][]WorkflowEdge) error {
	for _, node := range g.Nodes {
		for _, name := range slices.Sorted(maps.Keys(node.Bindings)) {
			if err := node.validateBinding(name, nodes, ports, adjacent); err != nil {
				return fmt.Errorf("node %q binding %q: %w", node.ID, name, err)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(node.Accepts)) {
			if _, ok := node.Bindings[name]; !ok {
				return fmt.Errorf("node %q: mode %q requires binding %q", node.ID, node.Mode, name)
			}
		}
	}
	return g.validateBindingPaths(g.Entry, nodes, adjacent)
}

func (n WorkflowNode) pluginResultMode() bool {
	return (n.Type == "action" || n.Type == "wait") && IsPluginType(n.Mode)
}

func (n WorkflowNode) validateBinding(name string, nodes map[string]WorkflowNode, ports map[string]workflowPortPolicy, adjacent map[string][]WorkflowEdge) error {
	accepted, declared := n.Accepts[name]
	// Agent bindings use the aliases selected on the stage, even in a draft without descriptors.
	if n.Type != "agent" {
		if !pluginwire.ValidLocalID(name) {
			return fmt.Errorf("invalid binding name")
		}
		if !declared && !ports[n.ID].descriptorDeferred {
			return fmt.Errorf("mode %q does not declare this binding", n.Mode)
		}
	}
	binding := n.Bindings[name]
	if binding.Node == "" || binding.Port == "" {
		return fmt.Errorf("both node and port are required")
	}
	producer, ok := nodes[binding.Node]
	if !ok {
		return fmt.Errorf("unknown producer node %q", binding.Node)
	}
	if producer.ID == n.ID || !producer.pluginResultMode() {
		return fmt.Errorf("producer %q must be another plugin action or wait", producer.ID)
	}
	if !pluginwire.ValidLocalID(binding.Port) || binding.Port == "timeout" || binding.Port == "released" ||
		!slices.ContainsFunc(adjacent[producer.ID], func(edge WorkflowEdge) bool { return edge.From.Port == binding.Port }) {
		return fmt.Errorf("producer %q has no result port %q", producer.ID, binding.Port)
	}
	if ports[producer.ID].descriptorDeferred {
		return nil
	}
	produced, ok := producer.Produces[binding.Port]
	if !ok {
		return fmt.Errorf("producer %q does not declare data on port %q", producer.ID, binding.Port)
	}
	if declared && !accepted.Equal(produced) {
		return fmt.Errorf("contract mismatch with producer %q port %q", producer.ID, binding.Port)
	}
	return nil
}

func (g *WorkflowGraph) validateBindingPaths(entry string, nodes map[string]WorkflowNode, adjacent map[string][]WorkflowEdge) error {
	// Track each binding separately. Other executables do not replace a named
	// result, but every new exit from its producer replaces the previous port.
	for _, consumer := range g.Nodes {
		for _, name := range slices.Sorted(maps.Keys(consumer.Bindings)) {
			binding := consumer.Bindings[name]
			produces := func(n WorkflowNode) bool { return n.ID == binding.Node }
			consumes := func(n WorkflowNode) bool { return n.ID == consumer.ID }
			err := walkProducerPaths(entry, nodes, adjacent, produces, consumes, func(_ WorkflowNode, from WorkflowPort) error {
				if from.Node == "" || from.Node != binding.Node || from.Port != binding.Port {
					return fmt.Errorf("node %q binding %q requires producer %q port %q on every path from %q", consumer.ID, name, binding.Node, binding.Port, entry)
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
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
	_, err := pluginwire.ValidateFields(fields, raw)
	return err
}
