package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/prompt"
)

type PipelineDefinition struct {
	Legacy Pipeline
	Graph  *WorkflowGraph
	Inputs []InputDefinition
	Pushes bool
}

type pipelineSettings struct {
	Inputs []InputDefinition `yaml:"inputs,omitempty"`
	Pushes bool              `yaml:"pushes,omitempty"`
}

type legacyPipelineYAML struct {
	pipelineSettings `yaml:",inline"`
	Stages           Pipeline `yaml:"stages"`
}

type workflowGraphYAML WorkflowGraph

type graphPipelineYAML struct {
	pipelineSettings  `yaml:",inline"`
	workflowGraphYAML `yaml:",inline"`
}

func (p PipelineDefinition) IsGraph() bool { return p.Graph != nil }

func (p *PipelineDefinition) UnmarshalYAML(value *yaml.Node) error {
	*p = PipelineDefinition{}
	switch value.Kind {
	case yaml.SequenceNode:
		if err := validateLegacyFields(value); err != nil {
			return err
		}
		return value.Decode(&p.Legacy)
	case yaml.MappingNode:
		if err := validateGraphYAML(value); err != nil {
			return err
		}
		for i := 0; i < len(value.Content); i += 2 {
			if value.Content[i].Value == "stages" {
				if err := validateLegacyFields(value.Content[i+1]); err != nil {
					return err
				}
				var legacy legacyPipelineYAML
				if err := decodeWorkflowYAML(value, &legacy, "stages", "inputs", "pushes"); err != nil {
					return err
				}
				*p = PipelineDefinition{Legacy: legacy.Stages, Inputs: legacy.Inputs, Pushes: legacy.Pushes}
				return nil
			}
		}
		var graph graphPipelineYAML
		if err := decodeWorkflowYAML(value, &graph, "version", "entry", "nodes", "edges", "summary_prompt", "ticket_fields", "inputs", "pushes"); err != nil {
			return err
		}
		*p = PipelineDefinition{Graph: (*WorkflowGraph)(&graph.workflowGraphYAML), Inputs: graph.Inputs, Pushes: graph.Pushes}
		return nil
	case yaml.DocumentNode, yaml.ScalarNode, yaml.AliasNode:
	}
	return fmt.Errorf("pipeline on line %d: expected a stage list or workflow mapping", value.Line)
}

func (p PipelineDefinition) MarshalYAML() (any, error) {
	settings := pipelineSettings{Inputs: p.Inputs, Pushes: p.Pushes}
	if p.IsGraph() {
		if p.Legacy != nil {
			return nil, fmt.Errorf("pipeline cannot contain both legacy stages and a graph")
		}
		return graphPipelineYAML{pipelineSettings: settings, workflowGraphYAML: workflowGraphYAML(*p.Graph)}, nil
	}
	if len(p.Inputs) != 0 || p.Pushes {
		return legacyPipelineYAML{pipelineSettings: settings, Stages: p.Legacy}, nil
	}
	return p.Legacy, nil
}

// Node.Decode does not inherit KnownFields from the configuration decoder.
func validateLegacyFields(node *yaml.Node) error {
	return validateLegacyNodeFields(node, make(map[*yaml.Node]bool))
}

func validateLegacyNodeFields(node *yaml.Node, seen map[*yaml.Node]bool) error {
	if seen[node] {
		return nil
	}
	seen[node] = true
	if node.Kind == yaml.AliasNode {
		return validateLegacyNodeFields(node.Alias, seen)
	}
	if node.Kind == yaml.SequenceNode {
		for _, child := range node.Content {
			if err := validateLegacyNodeFields(child, seen); err != nil {
				return err
			}
		}
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			if key.Tag == "!!merge" {
				if err := validateLegacyNodeFields(value, seen); err != nil {
					return err
				}
				continue
			}
			switch key.Value {
			case "stage", "agent", "on_success", "on_failure", "max_retries", "running_status", "final_outcome":
			default:
				return fmt.Errorf("line %d: field %s not found in type config.PipelineStep", key.Line, key.Value)
			}
		}
	}
	return nil
}

type WorkflowGraph struct {
	Version       int               `yaml:"version"`
	Entry         string            `yaml:"entry"`
	Nodes         []WorkflowNode    `yaml:"nodes"`
	Edges         []WorkflowEdge    `yaml:"edges"`
	SummaryPrompt string            `yaml:"summary_prompt,omitempty" json:",omitempty"`
	TicketFields  map[string]string `yaml:"ticket_fields,omitempty" json:"ticket_fields,omitempty"`
	// Selected schemas are compiled by alias, never supplied by the graph author.
	FieldSchemas pluginwire.TicketFieldCatalog `yaml:"-" json:"-"`
}

type WorkflowNode struct {
	ID           string             `yaml:"id"`
	Type         string             `yaml:"type"`
	Stage        string             `yaml:"stage,omitempty"`
	Agent        string             `yaml:"agent,omitempty"`
	AgentSource  string             `yaml:"agent_source,omitempty" json:",omitempty"`
	Title        string             `yaml:"title,omitempty" json:",omitempty"`
	Template     string             `yaml:"template,omitempty" json:",omitempty"`
	Format       string             `yaml:"format,omitempty" json:",omitempty"`
	Style        string             `yaml:"style,omitempty" json:",omitempty"`
	Runtime      string             `yaml:"runtime,omitempty" json:",omitempty"`
	Prompt       string             `yaml:"prompt,omitempty" json:",omitempty"`
	Verdicts     []string           `yaml:"verdicts,omitempty"`
	Command      string             `yaml:"command,omitempty"`
	Timeout      Duration           `yaml:"timeout,omitempty"`
	When         *WorkflowCondition `yaml:"when,omitempty"`
	Max          int                `yaml:"max,omitempty"`
	Status       string             `yaml:"status,omitempty"`
	Wake         *WorkflowWake      `yaml:"wake,omitempty" json:"wake,omitempty"`
	Handoff      string             `yaml:"handoff,omitempty" json:"handoff,omitempty"`
	Mode         string             `yaml:"mode,omitempty" json:"mode,omitempty"`
	Environment  string             `yaml:"environment,omitempty" json:"environment,omitempty"`
	Poll         *Duration          `yaml:"poll,omitempty" json:"poll,omitempty"`
	Inputs       []string           `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	With         json.RawMessage    `yaml:"-" json:"with,omitempty"`
	FinalOutcome bool               `yaml:"final_outcome,omitempty" json:",omitempty"`
	Completion   string             `yaml:"completion,omitempty" json:"completion,omitempty"` // empty requires an agent report

	Bindings map[string]WorkflowBinding `yaml:"bindings,omitempty" json:"bindings,omitempty"`
	// Only the configured plugin catalog can supply contracts and package identities.
	Produces        map[string]pluginwire.Contract `yaml:"-" json:"-"`
	Accepts         map[string]pluginwire.Contract `yaml:"-" json:"-"`
	PackageIdentity string                         `yaml:"-" json:"-"`
}

type WorkflowBinding struct {
	Node string `yaml:"node" json:"node"`
	Port string `yaml:"port" json:"port"`
}

func (b *WorkflowBinding) UnmarshalYAML(value *yaml.Node) error {
	type plain WorkflowBinding
	if err := decodeWorkflowYAML(value, (*plain)(b), "node", "port"); err != nil {
		return err
	}
	for i := 1; i < len(value.Content); i += 2 {
		if value.Content[i].ShortTag() != "!!str" {
			return fmt.Errorf("workflow binding on line %d: node and port must be strings", value.Line)
		}
	}
	return nil
}

func (n WorkflowNode) RunsAgent() bool {
	return n.Type == "agent" || n.Type == "artifact"
}

func (n WorkflowNode) Executable() bool {
	return n.RunsAgent() || n.Type == "check" || n.Type == "action"
}

// Artifact visits have their own invocation, but do not replace the work result.
func (n WorkflowNode) producesWorkResult() bool {
	return n.Executable() && n.Type != "artifact"
}

func (n WorkflowNode) CommandCondition() bool {
	return n.Type == "condition" && n.Command != ""
}

// WorkflowWake opts an agent visit into durable suspension.
type WorkflowWake struct {
	Max          int      `yaml:"max" json:"max"`
	CheckTimeout Duration `yaml:"check_timeout,omitempty" json:"check_timeout,omitzero"`
}

const (
	WorkflowHandoffPrevious    = "previous"
	WorkflowCompletionExitCode = "exit_code"
)

func (g *WorkflowGraph) UsesPreviousHandoff() bool {
	for _, node := range g.Nodes {
		if node.Type == "agent" && node.Handoff == WorkflowHandoffPrevious {
			return true
		}
	}
	return false
}

type WorkflowCondition struct {
	Field     string `yaml:"field"`
	Equals    any    `yaml:"equals,omitempty"`
	NotEquals any    `yaml:"not_equals,omitempty" json:",omitempty"`
	In        []any  `yaml:"in,omitempty" json:",omitempty"`
}

// Comparison returns an empty operator unless exactly one is set.
func (w WorkflowCondition) Comparison() (string, []any) {
	switch {
	case w.Equals != nil && w.NotEquals == nil && w.In == nil:
		return "equals", []any{w.Equals}
	case w.NotEquals != nil && w.Equals == nil && w.In == nil:
		return "not_equals", []any{w.NotEquals}
	case w.In != nil && w.Equals == nil && w.NotEquals == nil:
		return "in", w.In
	default:
		return "", nil
	}
}

type WorkflowEdge struct {
	From WorkflowPort `yaml:"from"`
	To   string       `yaml:"to"`
}

type WorkflowPort struct {
	Node string `yaml:"node"`
	Port string `yaml:"port"`
}

func (g *WorkflowGraph) UnmarshalYAML(value *yaml.Node) error {
	if err := validateGraphYAML(value); err != nil {
		return err
	}
	type plain WorkflowGraph
	return decodeWorkflowYAML(value, (*plain)(g), "version", "entry", "nodes", "edges", "summary_prompt", "ticket_fields")
}

func (e *WorkflowEdge) UnmarshalYAML(value *yaml.Node) error {
	type plain WorkflowEdge
	return decodeWorkflowYAML(value, (*plain)(e), "from", "to")
}

func (p *WorkflowPort) UnmarshalYAML(value *yaml.Node) error {
	type plain WorkflowPort
	return decodeWorkflowYAML(value, (*plain)(p), "node", "port")
}

type workflowNodeYAML struct {
	workflowNodePlain `yaml:",inline"`
	With              yaml.Node `yaml:"with,omitempty"`
}

type workflowNodePlain WorkflowNode

var workflowNodeFields = map[string][]string{
	"agent":     {"stage", "agent", "verdicts", "wake", "handoff", "final_outcome", "completion", "bindings"},
	"artifact":  {"title", "template", "format", "style", "runtime", "prompt", "agent", "agent_source", "timeout"},
	"wait":      {"mode", "timeout", "environment", "poll", "inputs", "bindings", "with"},
	"check":     {"command", "timeout"},
	"action":    {"mode", "timeout", "inputs", "bindings", "with"},
	"condition": {"when", "command", "timeout"},
	"loop":      {"max"},
	"end":       {"status"},
}

func (n WorkflowNode) MarshalYAML() (any, error) {
	with, err := settingsYAML(n.With)
	return workflowNodeYAML{workflowNodePlain: workflowNodePlain(n), With: with}, err
}

func (n *WorkflowNode) UnmarshalYAML(value *yaml.Node) error {
	var input workflowNodeYAML
	if err := value.Decode(&input); err != nil {
		return err
	}
	*n = WorkflowNode(input.workflowNodePlain)
	if err := n.validateYAMLFields(value); err != nil {
		return err
	}
	for i := 0; i < len(value.Content); i += 2 {
		key := value.Content[i].Value
		if err := n.validateInputYAMLField(key, value.Content[i+1]); err != nil {
			return fmt.Errorf("node %q: %w", n.ID, err)
		}
		if key == "poll" && n.Poll == nil {
			return fmt.Errorf("node %q: poll must be a duration", n.ID)
		}
		if key == "timeout" && n.Type == "wait" && IsPluginType(n.Mode) && n.Timeout.Duration == 0 {
			return fmt.Errorf("node %q: timeout must be positive for plugin wait modes", n.ID)
		}
		if n.Type == "artifact" && !slices.Contains([]string{"id", "type", "timeout"}, key) {
			field := value.Content[i+1]
			if field.ShortTag() != "!!str" || strings.TrimSpace(field.Value) == "" {
				return fmt.Errorf("node %q: %s must be a nonempty string", n.ID, key)
			}
		}
		if key == "timeout" && (n.Type == "action" || n.Type == "artifact") && n.Timeout.Duration <= 0 {
			return fmt.Errorf("node %q: timeout must be positive", n.ID)
		}
		if key == "handoff" && n.Handoff != WorkflowHandoffPrevious {
			return fmt.Errorf("node %q: handoff must be previous when configured", n.ID)
		}
		if key == "completion" && n.Completion == "" {
			return fmt.Errorf("node %q: completion must be %s when configured", n.ID, WorkflowCompletionExitCode)
		}
		if n.Completion == WorkflowCompletionExitCode && (key == "verdicts" || key == "wake") {
			return fmt.Errorf("node %q: completion: %s cannot be combined with verdicts or wake", n.ID, WorkflowCompletionExitCode)
		}
		if n.Type == "condition" {
			if err := n.validateConditionYAMLField(key); err != nil {
				return fmt.Errorf("node %q: %w", n.ID, err)
			}
		}
	}
	with, err := decodeSettings(input.With)
	if err != nil {
		return fmt.Errorf("node %q: %w", n.ID, err)
	}
	n.With = with
	return nil
}

func (n WorkflowNode) validateYAMLFields(value *yaml.Node) error {
	fields, knownType := workflowNodeFields[n.Type]
	var issues []string
	typeLocation := value
	for i := 0; i < len(value.Content); i += 2 {
		key := value.Content[i]
		switch key.Value {
		case "id":
			continue
		case "type":
			typeLocation = value.Content[i+1]
			continue
		}
		if !knownType {
			if !isWorkflowNodeField(key.Value) {
				issues = append(issues, fmt.Sprintf("line %d, column %d: field %q not found", key.Line, key.Column, key.Value))
			}
			continue
		}
		allowed := slices.Contains(fields, key.Value)
		if n.Type == "wait" {
			switch key.Value {
			case "environment":
				allowed = !IsPluginType(n.Mode)
			case "poll", "inputs", "bindings", "with":
				allowed = IsPluginType(n.Mode)
			}
			if !allowed {
				issues = append(issues, fmt.Sprintf("node %q: line %d, column %d: field %q is not supported for wait mode %q", n.ID, key.Line, key.Column, key.Value, n.Mode))
			}
		} else if !allowed {
			issues = append(issues, fmt.Sprintf("node %q: line %d, column %d: field %q is not supported for type %q", n.ID, key.Line, key.Column, key.Value, n.Type))
		}
	}
	if !knownType {
		issues = append(issues, fmt.Sprintf("line %d, column %d: node %q: unknown type %q", typeLocation.Line, typeLocation.Column, n.ID, n.Type))
	}
	return workflowYAMLTypeErrors(issues, nil)
}

func isWorkflowNodeField(key string) bool {
	for _, fields := range workflowNodeFields {
		if slices.Contains(fields, key) {
			return true
		}
	}
	return false
}

func (n WorkflowNode) validateInputYAMLField(key string, value *yaml.Node) error {
	switch key {
	case "bindings":
		if value.ShortTag() != "!!map" || len(n.Bindings) == 0 {
			return fmt.Errorf("bindings must be a nonempty mapping of names to node and port")
		}
	case "inputs":
		if value.ShortTag() != "!!seq" || len(value.Content) == 0 {
			return fmt.Errorf("inputs must be a nonempty list of binding names")
		}
		for _, input := range value.Content {
			if input.Kind != yaml.ScalarNode || input.ShortTag() != "!!str" {
				return fmt.Errorf("inputs must contain only strings")
			}
		}
	}
	return nil
}

func (n WorkflowNode) validateConditionYAMLField(key string) error {
	switch key {
	case "when":
		if n.When == nil && n.CommandCondition() {
			return fmt.Errorf("condition requires exactly one of when or command")
		}
	case "command":
		if strings.TrimSpace(n.Command) == "" {
			return fmt.Errorf("command must not be blank")
		}
	case "timeout":
		if !n.CommandCondition() {
			return fmt.Errorf("timeout requires command")
		}
		if n.Timeout.Duration <= 0 {
			return fmt.Errorf("timeout must be positive")
		}
	}
	return nil
}

func (w *WorkflowWake) UnmarshalYAML(value *yaml.Node) error {
	type plain WorkflowWake
	return decodeWorkflowYAML(value, (*plain)(w), "max", "check_timeout")
}

func (w *WorkflowCondition) UnmarshalYAML(value *yaml.Node) error {
	type plain WorkflowCondition
	if err := decodeWorkflowYAML(value, (*plain)(w), "field", "equals", "not_equals", "in"); err != nil {
		return err
	}
	if strings.HasPrefix(w.Field, "ticket_fields.") {
		return validateFieldOperandsYAML(value)
	}
	return nil
}

// Check fields on the original node because Node.Decode does not support KnownFields.
func decodeWorkflowYAML(node *yaml.Node, out any, fields ...string) error {
	var issues []string
	if node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if !slices.Contains(fields, key.Value) {
				issues = append(issues, fmt.Sprintf("line %d, column %d: field %q not found", key.Line, key.Column, key.Value))
			} else if key.Value == "ticket_fields" {
				if err := validateFieldSelectionsYAML(node.Content[i+1]); err != nil {
					return err
				}
			}
		}
	}
	return workflowYAMLTypeErrors(issues, node.Decode(out))
}

func workflowYAMLTypeErrors(issues []string, err error) error {
	if err != nil {
		if typeErr, ok := errors.AsType[*yaml.TypeError](err); ok {
			issues = append(issues, typeErr.Errors...)
		} else {
			return err
		}
	}
	if len(issues) != 0 {
		return &yaml.TypeError{Errors: issues}
	}
	return nil
}

func validateGraphYAML(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode {
		return fmt.Errorf("workflow graph on line %d: aliases are not supported", node.Line)
	}
	if node.Kind == yaml.MappingNode {
		// The decoder skips UnmarshalYAML for null tags, even on mappings.
		if node.ShortTag() == "!!null" {
			return fmt.Errorf("workflow graph on line %d, column %d: a mapping cannot use the null tag", node.Line, node.Column)
		}
		seen := make(map[string]bool)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Tag == "!!merge" {
				return fmt.Errorf("workflow graph on line %d: merge keys are not supported", key.Line)
			}
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return fmt.Errorf("workflow graph on line %d: field names must be strings", key.Line)
			}
			if seen[key.Value] {
				return fmt.Errorf("workflow graph on line %d: duplicate field %q", key.Line, key.Value)
			}
			seen[key.Value] = true
		}
	}
	for _, child := range node.Content {
		if err := validateGraphYAML(child); err != nil {
			return err
		}
	}
	return nil
}

// YAML resolves aliases before calling UnmarshalYAML, including aliases of whole graphs.
func validateGraphAliases(document *yaml.Node) error {
	type location struct {
		node      *yaml.Node
		pipelines bool
		inherited bool
	}
	seen := make(map[location]bool)
	var visit func(location) error
	visit = func(at location) error {
		if seen[at] {
			return nil
		}
		seen[at] = true
		node := at.node
		switch node.Kind {
		case yaml.ScalarNode:
		case yaml.AliasNode:
			return visit(location{node.Alias, at.pipelines, true})
		case yaml.DocumentNode, yaml.SequenceNode:
			for _, child := range node.Content {
				if err := visit(location{child, at.pipelines, at.inherited}); err != nil {
					return err
				}
			}
		case yaml.MappingNode:
			for i := 0; i < len(node.Content); i += 2 {
				key, value := node.Content[i], node.Content[i+1]
				if key.Tag == "!!merge" {
					if err := visit(location{value, at.pipelines, true}); err != nil {
						return err
					}
				} else if !at.pipelines && key.Value == "pipelines" {
					if err := visit(location{value, true, at.inherited}); err != nil {
						return err
					}
				} else if at.pipelines {
					aliased := at.inherited
					aliases := make(map[*yaml.Node]bool)
					for value.Kind == yaml.AliasNode {
						if aliases[value] {
							return fmt.Errorf("pipeline on line %d: recursive alias", value.Line)
						}
						aliases[value], aliased = true, true
						value = value.Alias
					}
					if value.Kind == yaml.MappingNode {
						if aliased {
							return fmt.Errorf("workflow graph on line %d: aliases and merge keys are not supported", value.Line)
						}
						if err := validateGraphYAML(value); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	}
	return visit(location{node: document})
}

func (g WorkflowGraph) Node(id string) (WorkflowNode, bool) {
	for _, node := range g.Nodes {
		if node.ID == id {
			return node, true
		}
	}
	return WorkflowNode{}, false
}

func (g WorkflowGraph) Target(id, port string) (string, bool) {
	for _, edge := range g.Edges {
		if edge.From.Node == id && edge.From.Port == port {
			return edge.To, true
		}
	}
	return "", false
}

type ResolvedNode struct {
	ID           string
	Kind         string
	Template     string
	Agent        string
	FinalOutcome bool
}

func (p PipelineDefinition) Resolve(nodeID, override string) (ResolvedNode, error) {
	return p.ResolveFor(nil, "", nodeID, override)
}

func (p PipelineDefinition) ResolveFor(cfg *Config, path, nodeID, override string) (ResolvedNode, error) {
	if p.IsGraph() {
		node, ok := p.Graph.Node(nodeID)
		if !ok {
			return ResolvedNode{}, fmt.Errorf("unknown workflow node %q", nodeID)
		}
		resolved := ResolvedNode{ID: node.ID, Kind: node.Type}
		switch node.Type {
		case "artifact":
			name, err := node.ArtifactAgent(cfg, path, override)
			if err != nil {
				return ResolvedNode{}, err
			}
			resolved.Template, resolved.Agent = node.Template, name
		case "agent":
			resolved.Template, resolved.Agent = node.Stage, node.Agent
			resolved.FinalOutcome = node.FinalOutcome
			if override != "" {
				resolved.Agent = override
			}
		}
		return resolved, nil
	}
	for _, step := range p.Legacy {
		if step.Stage == nodeID {
			agent := step.Agent
			if override != "" {
				agent = override
			}
			return ResolvedNode{ID: nodeID, Kind: "agent", Template: step.Stage, Agent: agent, FinalOutcome: step.FinalOutcome}, nil
		}
	}
	return ResolvedNode{}, fmt.Errorf("unknown pipeline stage %q", nodeID)
}

var workflowIDPattern = regexp.MustCompile(`^[a-z0-9_-]+$`)

func (c *Config) validateWorkflow(g *WorkflowGraph) error {
	if g.Version != 2 {
		return fmt.Errorf("unsupported workflow version %d (must be 2)", g.Version)
	}
	if err := validateSummaryPrompt(g.SummaryPrompt); err != nil {
		return err
	}
	if len(g.Nodes) == 0 {
		return fmt.Errorf("workflow must have at least one node")
	}
	for i := range g.Nodes {
		node := &g.Nodes[i]
		// Saved visits compare bindings as lists. Reordering the same inputs must not disarm a wait.
		if !slices.IsSorted(node.Inputs) {
			node.Inputs = slices.Clone(node.Inputs)
			slices.Sort(node.Inputs)
		}
		if node.Wake != nil && node.Wake.CheckTimeout.Duration == 0 {
			node.Wake.CheckTimeout.Duration = time.Minute
		}
		if (node.CommandCondition() || node.Type == "action") && node.Timeout.Duration == 0 {
			node.Timeout.Duration = time.Minute
		}
	}
	// Doctor validates the same graph with descriptors, then without them.
	// Keep partial resolutions out of the fallback and retain valid ones for preflight.
	resolved := *g
	resolved.Nodes = slices.Clone(g.Nodes)
	if err := c.resolveWorkflowFields(&resolved); err != nil {
		return err
	}
	ports := make(map[string]workflowPortPolicy, len(g.Nodes))
	nodes, err := c.validateWorkflowNodes(&resolved, ports)
	if err != nil {
		return err
	}
	if _, ok := nodes[g.Entry]; !ok {
		return fmt.Errorf("entry %q: unknown node", g.Entry)
	}
	adjacent, err := validateWorkflowEdges(&resolved, nodes, ports)
	if err != nil {
		return err
	}
	if err := validateWorkflowReachability(&resolved, adjacent); err != nil {
		return err
	}
	if err := validateWorkflowCycles(&resolved, nodes, adjacent); err != nil {
		return err
	}
	if err := validateWorkflowFinalOutcomes(&resolved, nodes, adjacent); err != nil {
		return err
	}
	if err := validateWorkflowBindings(&resolved, nodes, ports, adjacent); err != nil {
		return err
	}
	if err := validateWorkflowProducers(&resolved, nodes, adjacent); err != nil {
		return err
	}
	if len(g.TicketFields) == 0 || resolved.FieldSchemas != nil {
		g.FieldSchemas = resolved.FieldSchemas
	}
	for i, node := range resolved.Nodes {
		// Agents have fixed ports even when their tool descriptors are deferred.
		if ports[node.ID].descriptorDeferred || (node.Type == "agent" && len(node.Accepts) < len(node.Bindings)) {
			continue
		}
		g.Nodes[i] = node
	}
	return nil
}

func (n WorkflowNode) requiresProducer() bool {
	if n.Type == "condition" {
		return n.When == nil || !strings.HasPrefix(n.When.Field, "ticket_fields.")
	}
	return n.PreviousInput() != ""
}

func validateWorkflowProducers(g *WorkflowGraph, nodes map[string]WorkflowNode, adjacent map[string][]WorkflowEdge) error {
	if !slices.ContainsFunc(g.Nodes, WorkflowNode.requiresProducer) {
		return nil
	}
	declared := make(map[string]map[string]bool)
	err := walkWorkflowResultPaths(g.Entry, nodes, adjacent, func(node WorkflowNode, from WorkflowPort) error {
		if err := checkWorkflowProducer(nodes, node, from); err != nil {
			return err
		}
		if node.When != nil && node.When.Field == "verdict" {
			if declared[node.ID] == nil {
				declared[node.ID] = make(map[string]bool)
			}
			for _, verdict := range nodes[from.Node].Verdicts {
				declared[node.ID][verdict] = true
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, node := range g.Nodes {
		if node.When != nil && node.When.Field == "verdict" && declared[node.ID] != nil {
			_, values := node.When.Comparison()
			for _, value := range values {
				if !declared[node.ID][value.(string)] {
					return fmt.Errorf("node %q: no reaching agent declares verdict %q", node.ID, value)
				}
			}
		}
	}
	return nil
}

func checkWorkflowProducer(nodes map[string]WorkflowNode, node WorkflowNode, from WorkflowPort) error {
	if from.Node == "" {
		if input := node.PreviousInput(); input != "" {
			return fmt.Errorf("node %q: input %q requires a preceding executable", node.ID, input)
		}
		return fmt.Errorf("node %q: condition requires an executable node before it", node.ID)
	}
	if node.When == nil {
		return nil
	}
	producer := nodes[from.Node]
	switch node.When.Field {
	case "exit_code":
		if producer.Type != "check" {
			return fmt.Errorf("node %q: exit_code requires a check, reached from %s %q", node.ID, producer.Type, producer.ID)
		}
	case "verdict":
		if producer.Type != "agent" || len(producer.Verdicts) == 0 || from.Port != "complete" {
			return fmt.Errorf("node %q: verdict requires a successful agent with declared verdicts, reached from %s %q port %q", node.ID, producer.Type, producer.ID, from.Port)
		}
	}
	return nil
}

// ValidateStart checks that a fresh execution can start at id under this
// definition. It checks producers for conditions and plugin inputs on every path from id.
// Verdict coverage stays a definition-wide check: a producer reached from id
// may still take a condition's false branch.
func (g *WorkflowGraph) ValidateStart(id string) error {
	nodes, adjacent := g.index()
	node, ok := nodes[id]
	if !ok {
		return fmt.Errorf("unknown workflow node %q", id)
	}
	switch node.Type {
	case "end":
		return fmt.Errorf("node %q: an end node cannot start an execution", id)
	case "condition":
		return fmt.Errorf("node %q: a condition needs a predecessor result and cannot start an execution", id)
	}
	if err := g.validateBindingPaths(id, nodes, adjacent); err != nil {
		return err
	}
	return walkWorkflowResultPaths(id, nodes, adjacent, func(node WorkflowNode, from WorkflowPort) error {
		return checkWorkflowProducer(nodes, node, from)
	})
}

func (g *WorkflowGraph) index() (map[string]WorkflowNode, map[string][]WorkflowEdge) {
	nodes := make(map[string]WorkflowNode, len(g.Nodes))
	adjacent := make(map[string][]WorkflowEdge)
	for _, node := range g.Nodes {
		nodes[node.ID] = node
	}
	for _, edge := range g.Edges {
		adjacent[edge.From.Node] = append(adjacent[edge.From.Node], edge)
	}
	return nodes, adjacent
}

func walkWorkflowResultPaths(entry string, nodes map[string]WorkflowNode, adjacent map[string][]WorkflowEdge, visit func(WorkflowNode, WorkflowPort) error) error {
	return walkProducerPaths(entry, nodes, adjacent, WorkflowNode.producesWorkResult, WorkflowNode.requiresProducer, visit)
}

func walkProducerPaths(entry string, nodes map[string]WorkflowNode, adjacent map[string][]WorkflowEdge, produces, consumes func(WorkflowNode) bool, visit func(WorkflowNode, WorkflowPort) error) error {
	type point struct {
		node string
		from WorkflowPort
	}
	// Track which loops may have repeated for each producer. Counting visits
	// would make config load depend on the loop allowances.
	reached := make(map[point]map[string]bool)
	var pending []point
	enqueue := func(p point, prior map[string]bool, repeat string) {
		if node := nodes[p.node]; produces(node) && !consumes(node) {
			p.from = WorkflowPort{}
		}
		loops, seen := reached[p]
		changed := !seen
		add := func(id string) {
			if !loops[id] {
				if loops == nil {
					loops = make(map[string]bool)
				}
				loops[id] = true
				changed = true
			}
		}
		for id := range prior {
			add(id)
		}
		if repeat != "" {
			add(repeat)
		}
		if changed {
			reached[p] = loops
			pending = append(pending, p)
		}
	}
	enqueue(point{node: entry}, nil, "")
	for len(pending) > 0 {
		p := pending[0]
		pending = pending[1:]
		node := nodes[p.node]
		if consumes(node) {
			if err := visit(node, p.from); err != nil {
				return err
			}
		}
		loops := reached[p]
		for _, edge := range adjacent[p.node] {
			next := point{edge.To, p.from}
			if produces(node) {
				next.from = edge.From
			}
			var repeat string
			if node.Type == "loop" {
				if edge.From.Port == "repeat" {
					repeat = node.ID
				} else if !loops[node.ID] {
					continue
				}
			}
			enqueue(next, loops, repeat)
		}
	}
	return nil
}

func (c *Config) validateWorkflowNodes(g *WorkflowGraph, ports map[string]workflowPortPolicy) (map[string]WorkflowNode, error) {
	nodes := make(map[string]WorkflowNode, len(g.Nodes))
	hasAgent := false
	for i, node := range g.Nodes {
		if !workflowIDPattern.MatchString(node.ID) || reservedStageKey(node.ID) || node.ID == ReworkStageName {
			return nil, fmt.Errorf("invalid or reserved workflow node ID %q", node.ID)
		}
		if _, exists := nodes[node.ID]; exists {
			return nil, fmt.Errorf("duplicate workflow node ID %q", node.ID)
		}
		if node.Type == "artifact" {
			node.resolveArtifact(c.DefaultAgent)
		}
		if err := c.validateWorkflowNode(g, node); err != nil {
			return nil, fmt.Errorf("node %q: %w", node.ID, err)
		}
		var policy workflowPortPolicy
		var err error
		hasAgent = hasAgent || node.RunsAgent()
		switch {
		case node.Type == "agent":
			policy, err = c.agentToolPorts(node)
		case node.Type == "action":
			policy, err = c.pluginActionPorts(node)
		case node.Type == "wait" && IsPluginType(node.Mode):
			policy, err = c.pluginWaitPorts(node)
		default:
			policy = workflowNodePorts(node)
		}
		if err != nil {
			return nil, fmt.Errorf("node %q: %w", node.ID, err)
		}
		node.Produces, node.Accepts, node.PackageIdentity = nil, nil, ""
		if len(policy.produces) != 0 || len(policy.accepts) != 0 {
			node.Produces, node.Accepts, node.PackageIdentity = policy.produces, policy.accepts, policy.packageIdentity
		}
		g.Nodes[i] = node
		nodes[node.ID] = node
		ports[node.ID] = policy
	}
	if hasAgent {
		if err := prompt.ValidateTicketFields(c.ResumePrompt, g.TicketFields); err != nil {
			return nil, fmt.Errorf("resume_prompt: %w", err)
		}
	}
	return nodes, nil
}

type workflowPortPolicy struct {
	required           []string
	optional           []string
	descriptorDeferred bool
	excluded           []string
	produces           map[string]pluginwire.Contract
	accepts            map[string]pluginwire.Contract
	packageIdentity    string
}

func (p workflowPortPolicy) allows(port string) bool {
	if p.descriptorDeferred {
		return port != "" && !slices.Contains(p.excluded, port)
	}
	return slices.Contains(p.required, port) || slices.Contains(p.optional, port)
}

func validateWorkflowEdges(g *WorkflowGraph, nodes map[string]WorkflowNode, ports map[string]workflowPortPolicy) (map[string][]WorkflowEdge, error) {
	edges := make(map[WorkflowPort]string, len(g.Edges))
	adjacent := make(map[string][]WorkflowEdge)
	for _, edge := range g.Edges {
		from, ok := nodes[edge.From.Node]
		if !ok {
			return nil, fmt.Errorf("edge source %q: unknown node", edge.From.Node)
		}
		if !ports[from.ID].allows(edge.From.Port) {
			return nil, fmt.Errorf("node %q: unknown port %q", from.ID, edge.From.Port)
		}
		if _, ok := nodes[edge.To]; !ok {
			return nil, fmt.Errorf("edge target %q: unknown node", edge.To)
		}
		if _, exists := edges[edge.From]; exists {
			return nil, fmt.Errorf("node %q port %q: duplicate edge", from.ID, edge.From.Port)
		}
		edges[edge.From] = edge.To
		adjacent[from.ID] = append(adjacent[from.ID], edge)
	}
	for _, node := range g.Nodes {
		for _, port := range ports[node.ID].required {
			if _, ok := edges[WorkflowPort{Node: node.ID, Port: port}]; !ok {
				return nil, fmt.Errorf("node %q port %q: missing destination", node.ID, port)
			}
		}
		if node.Type == "action" && len(adjacent[node.ID]) == 0 {
			return nil, fmt.Errorf("node %q: action requires at least one outgoing edge", node.ID)
		}
	}
	return adjacent, nil
}

func workflowNodePorts(node WorkflowNode) workflowPortPolicy {
	switch node.Type {
	case "agent":
		return workflowPortPolicy{required: []string{"complete"}, optional: []string{"failed", "blocked"}}
	case "artifact":
		return workflowPortPolicy{required: []string{"complete"}, optional: []string{"failed"}}
	case "wait":
		if node.Timeout.Duration == 0 {
			return workflowPortPolicy{required: []string{"released"}}
		}
		return workflowPortPolicy{required: []string{"released", "timeout"}}
	case "check":
		return workflowPortPolicy{required: []string{"pass"}, optional: []string{"fail"}}
	case "condition":
		return workflowPortPolicy{required: []string{"true", "false"}}
	case "loop":
		return workflowPortPolicy{required: []string{"repeat", "exhausted"}}
	default:
		return workflowPortPolicy{}
	}
}

func validateWorkflowReachability(g *WorkflowGraph, adjacent map[string][]WorkflowEdge) error {
	visited := make(map[string]bool)
	var visit func(string)
	visit = func(id string) {
		if visited[id] {
			return
		}
		visited[id] = true
		for _, edge := range adjacent[id] {
			visit(edge.To)
		}
	}
	visit(g.Entry)
	for _, node := range g.Nodes {
		if !visited[node.ID] {
			return fmt.Errorf("unreachable node %q", node.ID)
		}
	}
	return nil
}

func validateWorkflowCycles(g *WorkflowGraph, nodes map[string]WorkflowNode, adjacent map[string][]WorkflowEdge) error {
	for _, controlOnly := range []bool{false, true} {
		colors := make(map[string]int)
		var cyclic func(string) bool
		cyclic = func(id string) bool {
			if colors[id] == 1 {
				return true
			}
			if colors[id] == 2 {
				return false
			}
			colors[id] = 1
			for _, edge := range adjacent[id] {
				if controlOnly {
					if nodes[id].Executable() || nodes[edge.To].Executable() {
						continue
					}
				} else if nodes[id].Type == "loop" && edge.From.Port == "repeat" {
					continue
				}
				if cyclic(edge.To) {
					return true
				}
			}
			colors[id] = 2
			return false
		}
		for _, node := range g.Nodes {
			if cyclic(node.ID) {
				if controlOnly {
					return fmt.Errorf("control-only workflow cycle at node %q", node.ID)
				}
				return fmt.Errorf("workflow cycle bypasses loop.repeat at node %q", node.ID)
			}
		}
	}
	return nil
}

func (n WorkflowNode) hasUnsupportedAgentFields() bool {
	return !n.RunsAgent() && n.Agent != "" ||
		n.Type != "artifact" && (n.AgentSource != "" || n.Title != "" || n.Template != "" || n.Format != "" || n.Style != "" || n.Runtime != "" || n.Prompt != "") ||
		n.Type != "agent" && (n.Stage != "" || len(n.Verdicts) != 0 || n.Wake != nil || n.Handoff != "")
}

func validateWorkflowNodeFields(node WorkflowNode) error {
	// In-memory definitions need the same kind restrictions as decoded YAML.
	if node.FinalOutcome && node.Type != "agent" {
		return fmt.Errorf("field final_outcome is not supported for type %q", node.Type)
	}
	if node.hasUnsupportedAgentFields() ||
		node.Type != "check" && node.Type != "condition" && node.Command != "" ||
		node.Timeout.Duration != 0 && !slices.Contains(workflowNodeFields[node.Type], "timeout") ||
		node.Type != "wait" && node.Type != "action" && (node.Mode != "" || len(node.With) != 0) ||
		node.Type != "wait" && (node.Environment != "" || node.Poll != nil) ||
		node.Type != "condition" && node.When != nil || node.Type != "loop" && node.Max != 0 ||
		node.Type != "end" && node.Status != "" {
		return fmt.Errorf("fields are not supported for type %q", node.Type)
	}
	return nil
}

func validateWorkflowCompletion(node WorkflowNode) error {
	if node.Completion == "" {
		return nil
	}
	if node.Type != "agent" {
		return fmt.Errorf("field completion is not supported for type %q", node.Type)
	}
	if node.Completion != WorkflowCompletionExitCode {
		return fmt.Errorf("completion must be %s when configured", WorkflowCompletionExitCode)
	}
	if node.Verdicts != nil || node.Wake != nil {
		return fmt.Errorf("completion: %s cannot be combined with verdicts or wake", WorkflowCompletionExitCode)
	}
	return nil
}

func (c *Config) validateWorkflowNode(g *WorkflowGraph, node WorkflowNode) error {
	if err := validateWorkflowNodeFields(node); err != nil {
		return err
	}
	if err := node.validateInputs(); err != nil {
		return err
	}
	if err := validateWorkflowCompletion(node); err != nil {
		return err
	}
	switch node.Type {
	case "agent":
		if node.Wake != nil {
			if node.Wake.Max <= 0 {
				return fmt.Errorf("wake.max must be positive")
			}
			if node.Wake.CheckTimeout.Duration < 0 {
				return fmt.Errorf("wake.check_timeout must be positive")
			}
		}
		if node.Handoff != "" && node.Handoff != WorkflowHandoffPrevious {
			return fmt.Errorf("handoff must be previous when configured")
		}
		return c.validateWorkflowAgent(g, node)
	case "artifact":
		return c.validateWorkflowArtifact(node)
	case "wait":
		return c.validateWorkflowWait(node)
	case "check":
		if strings.TrimSpace(node.Command) == "" {
			return fmt.Errorf("command is required")
		}
		if node.Timeout.Duration <= 0 {
			return fmt.Errorf("timeout must be positive")
		}
	case "action":
		if !IsPluginType(node.Mode) {
			return fmt.Errorf("action mode must be <plugin-key>/<mode>")
		}
		if node.Timeout.Duration <= 0 {
			return fmt.Errorf("timeout must be positive")
		}
		return c.checkPluginType(node.Mode)
	case "condition":
		return g.validateWorkflowCondition(node)
	case "loop":
		if node.Max <= 0 {
			return fmt.Errorf("max must be positive")
		}
	case "end":
		return c.validateWorkflowEndStatus(node.Status)
	default:
		return fmt.Errorf("unknown type %q", node.Type)
	}
	return nil
}

func (c *Config) validateWorkflowWait(node WorkflowNode) error {
	if IsPluginType(node.Mode) {
		switch {
		case node.Environment != "":
			return fmt.Errorf("environment is not supported for wait mode %q", node.Mode)
		case node.Timeout.Duration == 0:
			return fmt.Errorf("timeout is required for plugin wait modes")
		case node.Timeout.Duration < 0:
			return fmt.Errorf("timeout must be positive for plugin wait modes")
		case node.Poll != nil && node.Poll.Duration < 0:
			return fmt.Errorf("poll must be nonnegative")
		}
		return c.checkPluginType(node.Mode)
	}
	if node.Poll != nil || len(node.With) != 0 {
		return fmt.Errorf("poll and with require a plugin wait mode")
	}
	if node.Mode != "human" && node.Mode != "deployment" {
		return fmt.Errorf("wait mode must be human, deployment or <plugin-key>/<mode>")
	}
	if node.Mode == "deployment" && strings.TrimSpace(node.Environment) == "" {
		return fmt.Errorf("deployment wait requires environment")
	}
	if node.Mode == "human" && node.Environment != "" {
		return fmt.Errorf("human wait cannot specify environment")
	}
	if strings.ContainsRune(node.Environment, '\x00') {
		return fmt.Errorf("environment contains NUL")
	}
	if node.Timeout.Duration < 0 {
		return fmt.Errorf("wait timeout must be positive when configured")
	}
	return nil
}

func (c *Config) validateWorkflowAgent(g *WorkflowGraph, node WorkflowNode) error {
	stage, ok := c.Stages[node.Stage]
	if !ok {
		return fmt.Errorf("unknown stage %q", node.Stage)
	}
	agent, ok := c.Agents[node.Agent]
	if !ok {
		return fmt.Errorf("unknown agent %q", node.Agent)
	}
	if err := prompt.ValidateTicketFields(stage.Prompt, g.TicketFields); err != nil {
		return fmt.Errorf("stage %q prompt: %w", node.Stage, err)
	}
	if err := c.ValidateStageTools(stage, agent); err != nil {
		return fmt.Errorf("stage %q agent %q: %w", node.Stage, node.Agent, err)
	}
	model, effort := stage.Model.For(node.Agent, agent), stage.Effort.For(node.Agent, agent)
	if agent.Kind() == "" && (model != "" || effort != "") {
		return fmt.Errorf("stage %q sets model or effort unsupported by agent %q", node.Stage, node.Agent)
	}
	if err := agent.CheckEffort(model, effort); err != nil {
		return err
	}
	seen := make(map[string]bool)
	for _, verdict := range node.Verdicts {
		if strings.ContainsRune(verdict, '\x00') {
			return fmt.Errorf("verdict %q contains NUL", verdict)
		}
		if strings.TrimSpace(verdict) == "" || seen[verdict] {
			return fmt.Errorf("empty or duplicate verdict %q", verdict)
		}
		seen[verdict] = true
	}
	return nil
}

func (g *WorkflowGraph) validateWorkflowCondition(node WorkflowNode) error {
	when := node.When
	if (when != nil) == node.CommandCondition() {
		return fmt.Errorf("condition requires exactly one of when or command")
	}
	if node.CommandCondition() {
		switch {
		case strings.TrimSpace(node.Command) == "":
			return fmt.Errorf("command must not be blank")
		case strings.ContainsRune(node.Command, '\x00'):
			return fmt.Errorf("command contains NUL")
		case node.Timeout.Duration <= 0:
			return fmt.Errorf("timeout must be positive")
		}
		return nil
	}
	if node.Timeout.Duration != 0 {
		return fmt.Errorf("timeout requires command")
	}
	if when == nil {
		return fmt.Errorf("when is required")
	}
	return g.validateWorkflowComparison(when)
}

func (g *WorkflowGraph) validateWorkflowComparison(when *WorkflowCondition) error {
	alias, ticketField := strings.CutPrefix(when.Field, "ticket_fields.")
	if when.Field != "verdict" && when.Field != "exit_code" && !ticketField {
		return fmt.Errorf("unknown condition field %q", when.Field)
	}
	operator, values := when.Comparison()
	if operator == "" {
		return fmt.Errorf("when must set exactly one of equals, not_equals, or in")
	}
	if len(values) == 0 {
		return fmt.Errorf("in must not be empty")
	}
	if ticketField {
		if err := g.validateFieldOperands(alias, values); err != nil {
			return fmt.Errorf("%s %s: %w", when.Field, operator, err)
		}
		return nil
	}
	var seen map[any]bool
	if operator == "in" {
		seen = make(map[any]bool, len(values))
	}
	for _, value := range values {
		switch when.Field {
		case "verdict":
			verdict, ok := value.(string)
			if !ok || strings.TrimSpace(verdict) == "" {
				switch operator {
				case "in":
					return fmt.Errorf("verdict in must contain nonblank strings")
				case "not_equals":
					return fmt.Errorf("verdict not_equals must be a nonblank string")
				default:
					return fmt.Errorf("verdict equals must be a nonempty string")
				}
			}
			if strings.ContainsRune(verdict, '\x00') {
				return fmt.Errorf("verdict %s contains NUL", operator)
			}
		case "exit_code":
			code, ok := value.(int)
			if !ok {
				if operator == "in" {
					return fmt.Errorf("exit_code in must contain integers")
				}
				return fmt.Errorf("exit_code %s must be an integer", operator)
			}
			if code < 0 || code > 255 {
				return fmt.Errorf("exit_code %s value %d is outside 0..255", operator, code)
			}
		}
		if seen != nil {
			if seen[value] {
				if verdict, ok := value.(string); ok {
					return fmt.Errorf("verdict in contains duplicate value %q", verdict)
				}
				return fmt.Errorf("exit_code in contains duplicate value %d", value)
			}
			seen[value] = true
		}
	}
	return nil
}

func (c *Config) validateWorkflowEndStatus(status string) error {
	if status == "done" || status == "human_review" || status == "paused" {
		return nil
	}
	if !c.IsCustomStatus(status) || status == "closed" {
		return fmt.Errorf("invalid end status %q: use done, human_review, paused, or a custom parked status", status)
	}
	for _, definition := range c.Pipelines {
		for _, step := range definition.Legacy {
			if step.EffectiveRunningStatus() == status {
				return fmt.Errorf("end status %q is an active running_status, not a parked status", status)
			}
		}
	}
	return nil
}
