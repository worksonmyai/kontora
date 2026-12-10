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

// InputValues maps input IDs to text or a GitHubPRInput.
type InputValues map[string]any

func (values *InputValues) UnmarshalYAML(node *yaml.Node) error {
	var fields map[string]yaml.Node
	if err := node.Decode(&fields); err != nil {
		return err
	}
	out := make(InputValues, len(fields))
	hasPR := false
	for id, value := range fields {
		if value.Kind == yaml.AliasNode {
			value = *value.Alias
		}
		switch {
		case value.Kind == yaml.ScalarNode && value.ShortTag() == "!!str":
			out[id] = value.Value
		case value.Kind == yaml.MappingNode && value.ShortTag() == "!!map":
			if hasPR {
				return fmt.Errorf("inputs: a ticket can hold only one pull request")
			}
			var pr GitHubPRInput
			if err := value.Decode(&pr); err != nil {
				return fmt.Errorf("input %q: %w", id, err)
			}
			out[id], hasPR = pr, true
		default:
			return fmt.Errorf("input %q: expected text or a pull request", id)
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
	hasPR := false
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
			return fmt.Errorf("input %q: expected text or a pull request", id)
		}
		if hasPR {
			return fmt.Errorf("inputs: a ticket can hold only one pull request")
		}
		var pr GitHubPRInput
		if err := json.Unmarshal(value, &pr); err != nil {
			return fmt.Errorf("input %q: %w", id, err)
		}
		out[id], hasPR = pr, true
	}
	*values = out
	return nil
}

func (values InputValues) Clone() InputValues {
	out := maps.Clone(values)
	for id, value := range out {
		if pr, ok := value.(*GitHubPRInput); ok && pr != nil {
			cloned := *pr
			out[id] = &cloned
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
