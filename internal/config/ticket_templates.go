package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/githubrepo"
	"gopkg.in/yaml.v3"
)

const (
	InputText      = "text"
	InputGitHubPR  = "github_pr"
	InputGitBranch = "git_branch"
)

// IsCheckoutInput reports whether an input type selects the ticket's checkout.
func IsCheckoutInput(inputType string) bool {
	return inputType == InputGitHubPR || inputType == InputGitBranch
}

type InputDefinition struct {
	ID          string `yaml:"id" json:"id"`
	Label       string `yaml:"label" json:"label"`
	Type        string `yaml:"type" json:"type"`
	Required    bool   `yaml:"required,omitempty" json:"required"`
	Placeholder string `yaml:"placeholder,omitempty" json:"placeholder,omitempty"`
}

func (i *InputDefinition) UnmarshalYAML(value *yaml.Node) error {
	type plain InputDefinition
	return decodeWorkflowYAML(value, (*plain)(i), "id", "label", "type", "required", "placeholder")
}

type TicketTemplate struct {
	Name        string            `yaml:"name" json:"name"`
	Pipeline    string            `yaml:"pipeline" json:"pipeline"`
	Description string            `yaml:"description,omitempty" json:"description"`
	Title       string            `yaml:"title" json:"title"`
	Body        string            `yaml:"body" json:"body"`
	Inputs      []InputDefinition `yaml:"inputs,omitempty" json:"inputs"`
}

var inputIDPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*$`)

func validateInputDefinitions(defs []InputDefinition, templateOnly bool) error {
	seen := make(map[string]bool, len(defs))
	hasCheckout := false
	for _, def := range defs {
		if !inputIDPattern.MatchString(def.ID) {
			return fmt.Errorf("input ID %q must use letters, numbers, underscores, or hyphens and must not start with a hyphen", def.ID)
		}
		if seen[def.ID] {
			return fmt.Errorf("duplicate input %q", def.ID)
		}
		seen[def.ID] = true
		if strings.TrimSpace(def.Label) == "" {
			return fmt.Errorf("input %q: label is required", def.ID)
		}
		switch def.Type {
		case InputText:
		case InputGitHubPR, InputGitBranch:
			if templateOnly {
				return fmt.Errorf("input %q: templates can only add text inputs", def.ID)
			}
			if hasCheckout {
				return fmt.Errorf("input %q: a workflow can declare only one pull request or branch input", def.ID)
			}
			hasCheckout = true
		default:
			return fmt.Errorf("input %q: unknown type %q", def.ID, def.Type)
		}
	}
	return nil
}

func (c *Config) validateTicketTemplates() error {
	for _, id := range slices.Sorted(maps.Keys(c.Templates)) {
		tmpl := c.Templates[id]
		if !inputIDPattern.MatchString(id) {
			return fmt.Errorf("invalid ticket template ID %q", id)
		}
		if strings.TrimSpace(tmpl.Name) == "" || strings.TrimSpace(tmpl.Title) == "" || strings.ContainsAny(tmpl.Title, "\r\n") {
			return fmt.Errorf("template %q: name and single-line title are required", id)
		}
		pipeline, ok := c.Pipelines[tmpl.Pipeline]
		if !ok {
			return fmt.Errorf("template %q: unknown pipeline %q", id, tmpl.Pipeline)
		}
		if err := validateInputDefinitions(tmpl.Inputs, true); err != nil {
			return fmt.Errorf("template %q: %w", id, err)
		}
		defs := append(slices.Clone(pipeline.Inputs), tmpl.Inputs...)
		if err := validateInputDefinitions(defs, false); err != nil {
			return fmt.Errorf("template %q: %w", id, err)
		}
		if _, _, err := tmpl.Render(defs, nil); err != nil {
			return fmt.Errorf("template %q: %w", id, err)
		}
	}
	return nil
}

// Render replaces input references without evaluating code or expanding values a second time.
func (t TicketTemplate) Render(defs []InputDefinition, values map[string]map[string]string) (title, body string, err error) {
	types := make(map[string]string, len(defs))
	for _, def := range defs {
		types[def.ID] = def.Type
	}
	title, err = renderTicketPattern(t.Title, types, values)
	if err != nil {
		return "", "", fmt.Errorf("title: %w", err)
	}
	body, err = renderTicketPattern(t.Body, types, values)
	if err != nil {
		return "", "", fmt.Errorf("body: %w", err)
	}
	return title, body, nil
}

func renderTicketPattern(source string, types map[string]string, values map[string]map[string]string) (string, error) {
	var result strings.Builder
	for {
		literal, tail, found := strings.Cut(source, "{{")
		result.WriteString(literal)
		if !found {
			return result.String(), nil
		}
		expr, rest, closed := strings.Cut(tail, "}}")
		if !closed {
			return "", fmt.Errorf("unclosed input reference")
		}
		expr = strings.TrimSpace(expr)
		ref, ok := strings.CutPrefix(expr, "inputs.")
		id, field, nested := strings.Cut(ref, ".")
		if !ok || !validInputReference(types[id], field, nested) {
			return "", fmt.Errorf("unsupported input reference %q", expr)
		}
		result.WriteString(values[id][field])
		source = rest
	}
}

func validInputReference(inputType, field string, nested bool) bool {
	switch inputType {
	case InputText:
		return !nested
	case InputGitHubPR:
		switch field {
		case "number", "url", "repo", "head", "branch", "base", "sha":
			return true
		}
	case InputGitBranch:
		switch field {
		case "project", "branch", "source", "sha", "origin_sha", "base", "base_sha":
			return true
		}
	}
	return false
}

func (p Project) GitHubRepository(projectKey string) string {
	repo := p.GitHubRepo
	if repo == "" {
		repo = projectKey
	}
	if !githubrepo.ValidSlug(repo) {
		return ""
	}
	return strings.ToLower(repo)
}

func (c *Config) ProjectForGitHubRepo(repo string) (string, Project, bool) {
	if githubrepo.ValidSlug(repo) {
		for id, project := range c.Projects {
			if strings.EqualFold(project.GitHubRepository(id), repo) {
				return id, project, true
			}
		}
	}
	return "", Project{}, false
}
