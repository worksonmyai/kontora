package ticket

import (
	"encoding/json"
	"fmt"
	"maps"

	"gopkg.in/yaml.v3"
)

// GitHubPRInput records the pull request as checked by the daemon. Head is the
// full commit SHA. Branch is the name of the pull request's head branch.
type GitHubPRInput struct {
	URL    string `yaml:"url" json:"url"`
	Head   string `yaml:"head" json:"head"`
	Repo   string `yaml:"repo" json:"repo"`
	Number int    `yaml:"number" json:"number"`
	Title  string `yaml:"title" json:"title"`
	Branch string `yaml:"branch" json:"branch"`
	Base   string `yaml:"base" json:"base"`
}

// Branch sources record which ref supplied a GitBranchInput's starting commit.
const (
	BranchSourceLocal  = "local"
	BranchSourceOrigin = "origin"
)

// InputTypeGitBranch is the discriminator stored with every GitBranchInput.
// Mappings without a type are pull requests, which keeps older tickets readable.
const InputTypeGitBranch = "git_branch"

// GitBranchInput records an existing branch as checked by the daemon. SHA is
// the starting commit. OriginSHA is the origin tip seen at lookup, if origin
// had the branch. BaseSHA is the origin base tip to merge from.
type GitBranchInput struct {
	Project   string
	Branch    string
	Source    string
	SHA       string
	OriginSHA string
	Base      string
	BaseSHA   string
}

type gitBranchWire struct {
	Type      string `yaml:"type" json:"type"`
	Project   string `yaml:"project" json:"project"`
	Branch    string `yaml:"branch" json:"branch"`
	Source    string `yaml:"source" json:"source"`
	SHA       string `yaml:"sha" json:"sha"`
	OriginSHA string `yaml:"origin_sha,omitempty" json:"origin_sha,omitempty"`
	Base      string `yaml:"base" json:"base"`
	BaseSHA   string `yaml:"base_sha" json:"base_sha"`
}

func (b GitBranchInput) wire() gitBranchWire {
	return gitBranchWire{Type: InputTypeGitBranch, Project: b.Project, Branch: b.Branch, Source: b.Source,
		SHA: b.SHA, OriginSHA: b.OriginSHA, Base: b.Base, BaseSHA: b.BaseSHA}
}

func (w gitBranchWire) value() GitBranchInput {
	return GitBranchInput{Project: w.Project, Branch: w.Branch, Source: w.Source, SHA: w.SHA,
		OriginSHA: w.OriginSHA, Base: w.Base, BaseSHA: w.BaseSHA}
}

func (b GitBranchInput) MarshalYAML() (any, error) { return b.wire(), nil }

func (b GitBranchInput) MarshalJSON() ([]byte, error) { return json.Marshal(b.wire()) }

// InputValues maps input IDs to text, a GitHubPRInput or a GitBranchInput.
// A ticket holds at most one checkout input: a pull request or a branch.
type InputValues map[string]any

var errTwoCheckouts = fmt.Errorf("inputs: a ticket can hold only one pull request or branch")

func (values *InputValues) UnmarshalYAML(node *yaml.Node) error {
	var fields map[string]yaml.Node
	if err := node.Decode(&fields); err != nil {
		return err
	}
	out := make(InputValues, len(fields))
	hasCheckout := false
	for id, value := range fields {
		if value.Kind == yaml.AliasNode {
			value = *value.Alias
		}
		switch {
		case value.Kind == yaml.ScalarNode && value.ShortTag() == "!!str":
			out[id] = value.Value
		case value.Kind == yaml.MappingNode && value.ShortTag() == "!!map":
			if hasCheckout {
				return errTwoCheckouts
			}
			var probe struct {
				Type *string `yaml:"type"`
			}
			if err := value.Decode(&probe); err != nil {
				return fmt.Errorf("input %q: %w", id, err)
			}
			decoded, err := decodeCheckoutInput(id, probe.Type, value.Decode)
			if err != nil {
				return err
			}
			out[id], hasCheckout = decoded, true
		default:
			return fmt.Errorf("input %q: expected text, a pull request or a branch", id)
		}
	}
	*values = out
	return nil
}

func (values *InputValues) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if fields == nil {
		*values = nil
		return nil
	}
	out := make(InputValues, len(fields))
	hasCheckout := false
	for id, value := range fields {
		if len(value) > 0 && value[0] == '"' {
			var text string
			if err := json.Unmarshal(value, &text); err != nil {
				return fmt.Errorf("input %q: %w", id, err)
			}
			out[id] = text
			continue
		}
		if len(value) == 0 || value[0] != '{' {
			return fmt.Errorf("input %q: expected text, a pull request or a branch", id)
		}
		if hasCheckout {
			return errTwoCheckouts
		}
		var probe struct {
			Type *string `json:"type"`
		}
		if err := json.Unmarshal(value, &probe); err != nil {
			return fmt.Errorf("input %q: %w", id, err)
		}
		decoded, err := decodeCheckoutInput(id, probe.Type, func(v any) error { return json.Unmarshal(value, v) })
		if err != nil {
			return err
		}
		out[id], hasCheckout = decoded, true
	}
	*values = out
	return nil
}

func decodeCheckoutInput(id string, kind *string, decode func(any) error) (any, error) {
	switch {
	case kind == nil:
		var pr GitHubPRInput
		if err := decode(&pr); err != nil {
			return nil, fmt.Errorf("input %q: %w", id, err)
		}
		return pr, nil
	case *kind == InputTypeGitBranch:
		var branch gitBranchWire
		if err := decode(&branch); err != nil {
			return nil, fmt.Errorf("input %q: %w", id, err)
		}
		return branch.value(), nil
	default:
		return nil, fmt.Errorf("input %q: unknown input type %q; upgrade Kontora to read this ticket", id, *kind)
	}
}

func (values InputValues) Clone() InputValues {
	out := maps.Clone(values)
	for id, value := range out {
		switch v := value.(type) {
		case *GitHubPRInput:
			if v != nil {
				cloned := *v
				out[id] = &cloned
			}
		case *GitBranchInput:
			if v != nil {
				cloned := *v
				out[id] = &cloned
			}
		}
	}
	return out
}

func (t *Ticket) PullRequest() *GitHubPRInput {
	return t.Inputs.PullRequest()
}

func (values InputValues) PullRequest() *GitHubPRInput {
	for _, value := range values {
		switch pr := value.(type) {
		case GitHubPRInput:
			return &pr
		case *GitHubPRInput:
			if pr != nil {
				cloned := *pr
				return &cloned
			}
		}
	}
	return nil
}

func (t *Ticket) GitBranch() *GitBranchInput {
	return t.Inputs.GitBranch()
}

func (values InputValues) GitBranch() *GitBranchInput {
	for _, value := range values {
		switch b := value.(type) {
		case GitBranchInput:
			return &b
		case *GitBranchInput:
			if b != nil {
				cloned := *b
				return &cloned
			}
		}
	}
	return nil
}

// HasCheckoutInput reports whether an input fixes the ticket's path and branch.
func (t *Ticket) HasCheckoutInput() bool {
	return t.Inputs.HasCheckoutInput()
}

func (values InputValues) HasCheckoutInput() bool {
	return values.PullRequest() != nil || values.GitBranch() != nil
}

// CheckoutInputID returns the ID of the pull request or branch input, if any.
func (values InputValues) CheckoutInputID() string {
	for id, value := range values {
		switch value.(type) {
		case GitHubPRInput, *GitHubPRInput, GitBranchInput, *GitBranchInput:
			return id
		}
	}
	return ""
}
