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
	InputTextarea  = "textarea"
	InputChoice    = "choice"
	InputBoolean   = "boolean"
	InputURL       = "url"
	InputTicket    = "ticket"
	InputFile      = "file"
	InputGitHubPR  = "github_pr"
	InputGitBranch = "git_branch"
	// InputGitHubPRRef is a pull request the workflow reads about. It never
	// selects the checkout. Config writes it as a github_pr with mode: reference.
	InputGitHubPRRef = "github_pr_ref"
)

// Pull request input modes.
const (
	InputModeCheckout  = "checkout"
	InputModeReference = "reference"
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
	// Options lists the accepted values of a choice input.
	Options []string `yaml:"options,omitempty" json:"options,omitempty"`
	// Mode is checkout (the default) or reference for a pull request input.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
}

func (i *InputDefinition) UnmarshalYAML(value *yaml.Node) error {
	type plain InputDefinition
	if err := decodeWorkflowYAML(value, (*plain)(i), "id", "label", "type", "required", "placeholder", "options", "mode"); err != nil {
		return err
	}
	switch {
	case i.Type == InputGitHubPR && i.Mode == InputModeReference:
		i.Type = InputGitHubPRRef
	case i.Type == InputGitHubPRRef && i.Mode == "":
		i.Mode = InputModeReference
	}
	return nil
}

type TicketTemplate struct {
	Name        string            `yaml:"name" json:"name"`
	Pipeline    string            `yaml:"pipeline" json:"pipeline"`
	Description string            `yaml:"description,omitempty" json:"description"`
	Title       string            `yaml:"title" json:"title"`
	Body        string            `yaml:"body" json:"body"`
	Inputs      []InputDefinition `yaml:"inputs,omitempty" json:"inputs"`
	// Sources lists what a follow-up from this template can start from:
	// ticket, commit or pull_request. Empty means it is not offered as a
	// follow-up.
	Sources []string `yaml:"sources,omitempty" json:"sources,omitempty"`
	// Modes lists how a follow-up runs: linked creates a new draft, in_place
	// runs one agent in the source ticket's checkout. Defaults to linked.
	Modes []string `yaml:"modes,omitempty" json:"modes,omitempty"`
	// Projects limits the template to tickets whose resolved path is in one
	// of these configured projects. Empty means every path.
	Projects []string `yaml:"projects,omitempty" json:"projects,omitempty"`
	// Group is a heading that lists the template with others of its group.
	Group string `yaml:"group,omitempty" json:"group,omitempty"`
	// Defaults fill inputs a new ticket omits. A string for text, textarea,
	// choice, url and ticket inputs; true or false for a boolean.
	Defaults map[string]any `yaml:"defaults,omitempty" json:"defaults,omitempty"`
}

// AllowsProject reports whether the template may create a ticket in the
// configured project with this key. An empty key is a path outside every
// project.
func (t TicketTemplate) AllowsProject(project string) bool {
	return len(t.Projects) == 0 || (project != "" && slices.Contains(t.Projects, project))
}

// DefaultValue returns the default of input id in its JSON form.
func (t TicketTemplate) DefaultValue(id string) (any, bool) {
	v, ok := t.Defaults[id]
	return v, ok
}

func (t TicketTemplate) validateScope(c *Config, defs []InputDefinition) error {
	seen := map[string]bool{}
	for _, p := range t.Projects {
		if _, ok := c.Projects[p]; !ok {
			return fmt.Errorf("projects: unknown project %q", p)
		}
		if seen[p] {
			return fmt.Errorf("projects: duplicate project %q", p)
		}
		seen[p] = true
	}
	if strings.TrimSpace(t.Group) != t.Group || strings.ContainsAny(t.Group, "\r\n") || len(t.Group) > 80 {
		return fmt.Errorf("group must be one line of at most 80 bytes without surrounding spaces")
	}
	for _, id := range slices.Sorted(maps.Keys(t.Defaults)) {
		i := slices.IndexFunc(defs, func(d InputDefinition) bool { return d.ID == id })
		if i < 0 {
			return fmt.Errorf("defaults: unknown input %q", id)
		}
		def, value := defs[i], t.Defaults[id]
		switch def.Type {
		case InputBoolean:
			if _, ok := value.(bool); !ok {
				return fmt.Errorf("defaults: input %q needs true or false", id)
			}
		case InputText, InputTextarea, InputChoice, InputURL, InputTicket:
			s, ok := value.(string)
			if !ok {
				return fmt.Errorf("defaults: input %q needs a string; quote the value", id)
			}
			if def.Type == InputChoice && !def.HasOption(s) {
				return fmt.Errorf("defaults: %q is not an option of input %q", s, id)
			}
			if def.Type != InputTextarea && strings.ContainsAny(s, "\r\n") {
				return fmt.Errorf("defaults: input %q needs a single line", id)
			}
		default:
			return fmt.Errorf("defaults: a %s input %q cannot have a default", def.Type, id)
		}
	}
	return nil
}

// Follow-up sources and modes.
const (
	FollowUpSourceTicket      = "ticket"
	FollowUpSourceCommit      = "commit"
	FollowUpSourcePullRequest = "pull_request"
	FollowUpLinked            = "linked"
	FollowUpInPlace           = "in_place"
)

// FollowUpModes returns the declared modes, or linked when a template with
// sources names none.
func (t TicketTemplate) FollowUpModes() []string {
	if len(t.Sources) == 0 {
		return nil
	}
	if len(t.Modes) == 0 {
		return []string{FollowUpLinked}
	}
	return t.Modes
}

// AllowsFollowUp reports whether the template can start from source in mode.
func (t TicketTemplate) AllowsFollowUp(source, mode string) bool {
	return slices.Contains(t.Sources, source) && slices.Contains(t.FollowUpModes(), mode)
}

func (t TicketTemplate) validateFollowUp(defs []InputDefinition) error {
	if len(t.Modes) > 0 && len(t.Sources) == 0 {
		return fmt.Errorf("modes need sources")
	}
	seen := map[string]bool{}
	for _, source := range t.Sources {
		switch source {
		case FollowUpSourceTicket, FollowUpSourceCommit, FollowUpSourcePullRequest:
		default:
			return fmt.Errorf("unknown follow-up source %q; use ticket, commit or pull_request", source)
		}
		if seen[source] {
			return fmt.Errorf("duplicate follow-up source %q", source)
		}
		seen[source] = true
	}
	for _, mode := range t.Modes {
		switch mode {
		case FollowUpLinked, FollowUpInPlace:
		default:
			return fmt.Errorf("unknown follow-up mode %q; use linked or in_place", mode)
		}
		if seen["mode:"+mode] {
			return fmt.Errorf("duplicate follow-up mode %q", mode)
		}
		seen["mode:"+mode] = true
	}
	if !slices.Contains(t.Modes, FollowUpInPlace) {
		return nil
	}
	// An in-place action runs in the source checkout and receives no uploads.
	for _, def := range defs {
		if IsCheckoutInput(def.Type) || def.Type == InputFile {
			return fmt.Errorf("in_place cannot be used with %s input %q", def.Type, def.ID)
		}
	}
	return nil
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
		if def.Type != InputChoice && len(def.Options) > 0 {
			return fmt.Errorf("input %q: only choice inputs take options", def.ID)
		}
		switch {
		case def.Type == InputGitHubPR && def.Mode != "" && def.Mode != InputModeCheckout,
			def.Type == InputGitHubPRRef && def.Mode != "" && def.Mode != InputModeReference:
			return fmt.Errorf("input %q: mode must be checkout or reference", def.ID)
		case def.Type != InputGitHubPR && def.Type != InputGitHubPRRef && def.Mode != "":
			return fmt.Errorf("input %q: only pull request inputs take a mode", def.ID)
		}
		switch def.Type {
		case InputText, InputTextarea, InputBoolean, InputURL, InputTicket, InputFile, InputGitHubPRRef:
		case InputChoice:
			if err := validateChoiceOptions(def); err != nil {
				return err
			}
		case InputGitHubPR, InputGitBranch:
			if templateOnly {
				return fmt.Errorf("input %q: templates can only add text, choice, boolean, URL, ticket, file and pull request reference inputs", def.ID)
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

func validateChoiceOptions(def InputDefinition) error {
	if len(def.Options) == 0 {
		return fmt.Errorf("input %q: a choice input needs options", def.ID)
	}
	seen := make(map[string]bool, len(def.Options))
	for _, option := range def.Options {
		if strings.TrimSpace(option) == "" || strings.ContainsAny(option, "\r\n") {
			return fmt.Errorf("input %q: choice options must be non-empty single lines", def.ID)
		}
		if seen[option] {
			return fmt.Errorf("input %q: duplicate choice option %q", def.ID, option)
		}
		seen[option] = true
	}
	return nil
}

// HasOption reports whether value is one of a choice input's options.
func (i InputDefinition) HasOption(value string) bool {
	return slices.Contains(i.Options, value)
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
		if ref := multilineTitleReference(tmpl.Title, defs); ref != "" {
			return fmt.Errorf("template %q: title cannot use multiline input %q", id, ref)
		}
		if err := tmpl.validateFollowUp(defs); err != nil {
			return fmt.Errorf("template %q: %w", id, err)
		}
		if err := tmpl.validateScope(c, defs); err != nil {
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

// multilineTitleReference returns a textarea input the title refers to. The
// pattern itself has already been checked by Render.
func multilineTitleReference(title string, defs []InputDefinition) string {
	for _, def := range defs {
		if def.Type != InputTextarea {
			continue
		}
		rest := title
		for {
			_, tail, found := strings.Cut(rest, "{{")
			if !found {
				break
			}
			expr, after, _ := strings.Cut(tail, "}}")
			if strings.TrimSpace(expr) == "inputs."+def.ID {
				return def.ID
			}
			rest = after
		}
	}
	return ""
}

func validInputReference(inputType, field string, nested bool) bool {
	switch inputType {
	case InputText, InputTextarea, InputChoice, InputBoolean, InputURL, InputTicket:
		return !nested
	case InputGitHubPR:
		switch field {
		case "number", "url", "repo", "head", "branch", "base", "sha":
			return true
		}
	case InputGitHubPRRef:
		switch field {
		case "number", "url", "repo", "head_repo", "head", "base", "sha", "state":
			return true
		}
	case InputGitBranch:
		switch field {
		case "project", "branch", "source", "sha", "origin_sha", "base", "base_sha":
			return true
		}
	case InputFile:
		switch field {
		case "name", "size", "sha256":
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
