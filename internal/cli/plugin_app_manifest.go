package cli

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/prompt"
)

// Keep the manifest allowlist separate from Config. In particular, never
// splice arbitrary top-level package keys into an operator's configuration.
type appManifest struct {
	Version   int                                  `yaml:"version"`
	Templates map[string]config.TicketTemplate     `yaml:"templates"`
	Pipelines map[string]config.PipelineDefinition `yaml:"pipelines"`
	Stages    map[string]struct {
		config.Stage `yaml:",inline"`
		PromptFile   string `yaml:"prompt_file"`
	} `yaml:"stages"`
	Automations map[string]struct {
		automation.Spec `yaml:",inline"`
		PromptFile      string `yaml:"prompt_file"`
	} `yaml:"automations"`
}

type appAdditions struct {
	Templates   map[string]config.TicketTemplate     `yaml:"templates,omitempty"`
	Pipelines   map[string]config.PipelineDefinition `yaml:"pipelines,omitempty"`
	Stages      map[string]config.Stage              `yaml:"stages,omitempty"`
	Automations map[string]automation.Spec           `yaml:"automations,omitempty"`
}

func (o PluginAppOptions) contributions(snapshot packagefs.Snapshot, cfg *config.Config) ([]byte, error) {
	data, ok := snapshot.Files["app.yaml"]
	if !ok {
		return nil, fmt.Errorf("package has no app.yaml")
	}
	doc, err := appDocument(data)
	if err != nil {
		return nil, err
	}
	version := appField(doc.Content[0], "version")
	if version == nil || version.ShortTag() != "!!int" || version.Value != "1" {
		return nil, fmt.Errorf("expected version: 1")
	}
	var manifest appManifest
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&manifest); err != nil {
		return nil, err
	}
	if !o.Automations {
		manifest.Automations = nil
	}
	if len(manifest.Templates)+len(manifest.Pipelines)+len(manifest.Stages)+len(manifest.Automations) == 0 {
		return nil, fmt.Errorf("no contributions selected")
	}
	out := appAdditions{
		Templates: make(map[string]config.TicketTemplate), Pipelines: make(map[string]config.PipelineDefinition),
		Stages: make(map[string]config.Stage), Automations: make(map[string]automation.Spec),
	}
	// Repeated file references must not amplify a small archive without bound.
	prompts := appPrompts{files: snapshot.Files, remaining: 4 << 20}
	prefix := o.Prefix + "-"
	for _, key := range slices.Sorted(maps.Keys(manifest.Stages)) {
		s := manifest.Stages[key]
		if err := checkAppName(cfg.Stages, "stages", prefix, key); err != nil {
			return nil, err
		}
		s.Prompt, err = prompts.resolve(s.Prompt, s.PromptFile)
		if err == nil {
			err = prompt.Validate(s.Prompt)
		}
		if err != nil {
			return nil, fmt.Errorf("stages.%s.prompt: %w", key, err)
		}
		for alias, tool := range s.PluginTools {
			s.PluginTools[alias], err = o.pluginRef(tool)
			if err != nil {
				return nil, fmt.Errorf("stages.%s.plugin_tools.%s: %w", key, alias, err)
			}
		}
		out.Stages[prefix+key] = s.Stage
	}
	for _, key := range slices.Sorted(maps.Keys(manifest.Pipelines)) {
		p := manifest.Pipelines[key]
		if err := checkAppName(cfg.Pipelines, "pipelines", prefix, key); err != nil {
			return nil, err
		}
		if err := o.bindGraph(p.Graph, out.Stages); err != nil {
			return nil, fmt.Errorf("pipelines.%s: %w", key, err)
		}
		out.Pipelines[prefix+key] = p
	}
	for _, key := range slices.Sorted(maps.Keys(manifest.Templates)) {
		t := manifest.Templates[key]
		if err := checkAppName(cfg.Templates, "templates", prefix, key); err != nil {
			return nil, err
		}
		if len(t.Projects) != 0 {
			return nil, fmt.Errorf("templates.%s: projects are operator-bound", key)
		}
		if _, ok := manifest.Pipelines[t.Pipeline]; !ok {
			return nil, fmt.Errorf("templates.%s: unknown local pipeline %q", key, t.Pipeline)
		}
		t.Pipeline, t.Projects = prefix+t.Pipeline, []string{o.Project}
		out.Templates[prefix+key] = t
	}
	for _, key := range slices.Sorted(maps.Keys(manifest.Automations)) {
		a := manifest.Automations[key]
		if err := checkAppName(cfg.Automations, "automations", prefix, key); err != nil {
			return nil, err
		}
		if err := o.bindAutomation(&a.Spec, cfg.Projects[o.Project]); err != nil {
			return nil, fmt.Errorf("automations.%s: %w", key, err)
		}
		a.Prompt, err = prompts.resolve(a.Prompt, a.PromptFile)
		if err != nil {
			return nil, fmt.Errorf("automations.%s.prompt: %w", key, err)
		}
		out.Automations[prefix+key] = a.Spec
	}
	return yaml.Marshal(out)
}

type appPrompts struct {
	files     map[string][]byte
	remaining int
}

func (p *appPrompts) resolve(text, file string) (string, error) {
	if file != "" {
		name, underPrompts := strings.CutPrefix(file, "prompts/")
		content, ok := p.files[file]
		if !ok || !underPrompts || !strings.HasSuffix(name, ".md") || strings.ContainsAny(name, `/\`) {
			return "", fmt.Errorf("expected a verified prompts/*.md file, got %q", file)
		}
		if text != "" {
			return "", fmt.Errorf("use only one of prompt or prompt_file")
		}
		text = string(content)
	}
	p.remaining -= len(text)
	if p.remaining < 0 || !utf8.ValidString(text) || strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) {
		return "", fmt.Errorf("invalid or oversized prompt")
	}
	return text, nil
}

func (o PluginAppOptions) bindGraph(g *config.WorkflowGraph, stages map[string]config.Stage) error {
	if g == nil {
		return fmt.Errorf("expected a graph pipeline")
	}
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.RunsAgent() {
			if n.Agent != "" || n.AgentSource != "" {
				return fmt.Errorf("%s: agent is operator-bound", n.ID)
			}
			n.Agent = o.Agent
		}
		switch n.Type {
		case "agent":
			stage := o.Prefix + "-" + n.Stage
			if _, ok := stages[stage]; !ok {
				return fmt.Errorf("%s: unknown local stage %q", n.ID, n.Stage)
			}
			n.Stage = stage
		case "action", "wait":
			if n.Type == "wait" && (n.Mode == "human" || n.Mode == "deployment") {
				continue
			}
			mode, err := o.pluginRef(n.Mode)
			if err != nil {
				return fmt.Errorf("%s: %w", n.ID, err)
			}
			n.Mode = mode
		}
	}
	return nil
}

func (o PluginAppOptions) bindAutomation(a *automation.Spec, project config.Project) error {
	if a.Path != "" || a.Agent != "" || a.BotID != "" || a.Unattended {
		return fmt.Errorf("package cannot bind path, agent, bot or unattended access")
	}
	for i := range a.On {
		if a.On[i].Project != "" {
			return fmt.Errorf("trigger project is operator-bound")
		}
		a.On[i].Project = o.Project
	}
	a.Path, a.Agent, a.Enabled = project.Path, o.Agent, false
	return nil
}

func checkAppName[T any](existing map[string]T, section, prefix, key string) error {
	if !appName.MatchString(key) {
		return fmt.Errorf("invalid %s name %q", section, key)
	}
	if _, ok := existing[prefix+key]; ok {
		return fmt.Errorf("%s.%s already exists", section, prefix+key)
	}
	return nil
}

func (o PluginAppOptions) pluginRef(ref string) (string, error) {
	local, ok := strings.CutPrefix(ref, "self/")
	if !ok || local == "" || strings.Contains(local, "/") {
		return "", fmt.Errorf("expected self/<name>, got %q", ref)
	}
	return o.Instance + "/" + local, nil
}
