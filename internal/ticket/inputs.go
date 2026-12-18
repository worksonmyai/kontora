package ticket

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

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

// InputTypeGitHubPRRef is the discriminator stored with every GitHubPRRefInput.
const InputTypeGitHubPRRef = "github_pr_ref"

// GitHubPRRefInput records a pull request the workflow reads about, as
// checked by the daemon. It never selects the checkout, so it may name a
// fork, a closed or a merged pull request. HeadSHA is the full commit SHA.
type GitHubPRRefInput struct {
	URL        string `yaml:"url" json:"url"`
	Repo       string `yaml:"repo" json:"repo"`
	Number     int    `yaml:"number" json:"number"`
	Title      string `yaml:"title" json:"title"`
	State      string `yaml:"state" json:"state"`
	HeadRepo   string `yaml:"head_repo" json:"head_repo"`
	HeadBranch string `yaml:"head_branch" json:"head_branch"`
	HeadSHA    string `yaml:"head_sha" json:"head_sha"`
	BaseBranch string `yaml:"base_branch" json:"base_branch"`
}

type prRefWire struct {
	Type       string `yaml:"type" json:"type"`
	URL        string `yaml:"url" json:"url"`
	Repo       string `yaml:"repo" json:"repo"`
	Number     int    `yaml:"number" json:"number"`
	Title      string `yaml:"title" json:"title"`
	State      string `yaml:"state" json:"state"`
	HeadRepo   string `yaml:"head_repo" json:"head_repo"`
	HeadBranch string `yaml:"head_branch" json:"head_branch"`
	HeadSHA    string `yaml:"head_sha" json:"head_sha"`
	BaseBranch string `yaml:"base_branch" json:"base_branch"`
}

func (r GitHubPRRefInput) wire() prRefWire {
	return prRefWire{Type: InputTypeGitHubPRRef, URL: r.URL, Repo: r.Repo, Number: r.Number, Title: r.Title, State: r.State,
		HeadRepo: r.HeadRepo, HeadBranch: r.HeadBranch, HeadSHA: r.HeadSHA, BaseBranch: r.BaseBranch}
}

func (w prRefWire) value() GitHubPRRefInput {
	return GitHubPRRefInput{URL: w.URL, Repo: w.Repo, Number: w.Number, Title: w.Title, State: w.State,
		HeadRepo: w.HeadRepo, HeadBranch: w.HeadBranch, HeadSHA: w.HeadSHA, BaseBranch: w.BaseBranch}
}

func (r GitHubPRRefInput) MarshalYAML() (any, error) { return r.wire(), nil }

func (r GitHubPRRefInput) MarshalJSON() ([]byte, error) { return json.Marshal(r.wire()) }

// InputTypeFile is the discriminator stored with every FileInput.
const InputTypeFile = "file"

// FileInput names a file the daemon keeps for the ticket. ID is the
// attachment the ticket's generation published; it is empty in a preview.
type FileInput struct {
	ID        string `yaml:"id,omitempty" json:"id,omitempty"`
	Name      string `yaml:"name" json:"name"`
	Size      int64  `yaml:"size" json:"size"`
	SHA256    string `yaml:"sha256" json:"sha256"`
	MediaType string `yaml:"media_type,omitempty" json:"media_type,omitempty"`
}

type fileWire struct {
	Type      string `yaml:"type" json:"type"`
	ID        string `yaml:"id,omitempty" json:"id,omitempty"`
	Name      string `yaml:"name" json:"name"`
	Size      int64  `yaml:"size" json:"size"`
	SHA256    string `yaml:"sha256" json:"sha256"`
	MediaType string `yaml:"media_type,omitempty" json:"media_type,omitempty"`
}

func (f FileInput) MarshalYAML() (any, error) {
	return fileWire{Type: InputTypeFile, ID: f.ID, Name: f.Name, Size: f.Size, SHA256: f.SHA256, MediaType: f.MediaType}, nil
}

func (f FileInput) MarshalJSON() ([]byte, error) {
	return json.Marshal(fileWire{Type: InputTypeFile, ID: f.ID, Name: f.Name, Size: f.Size, SHA256: f.SHA256, MediaType: f.MediaType})
}

// InputValues maps input IDs to text, a boolean, a FileInput, a
// GitHubPRRefInput, a GitHubPRInput or a GitBranchInput. A ticket holds at most one checkout input: a pull request or
// a branch. Text keeps its newlines and indentation, and a boolean keeps an
// explicit false, which differs from an omitted input.
type InputValues map[string]any

// MarshalYAML writes text in a style that decodes to the same string. The
// encoder's literal block style drops a leading blank line.
func (values InputValues) MarshalYAML() (any, error) {
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, id := range slices.Sorted(maps.Keys(values)) {
		key := yamlText(id)
		if text, ok := values[id].(string); ok {
			node.Content = append(node.Content, key, yamlText(text))
			continue
		}
		var value yaml.Node
		if err := value.Encode(values[id]); err != nil {
			return nil, fmt.Errorf("input %q: %w", id, err)
		}
		node.Content = append(node.Content, key, &value)
	}
	return node, nil
}

// Node.Encode cannot be used for text: it parses its own output, which loses
// the leading blank line before the style can be changed. A final newline
// is quoted because a literal block at the end of the frontmatter loses it:
// frontmatter.Split drops the newline before the closing ---.
func yamlText(text string) *yaml.Node {
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text}
	data, err := yaml.Marshal(node)
	var decoded string
	if strings.HasSuffix(text, "\n") || err != nil || yaml.Unmarshal(data, &decoded) != nil || decoded != text {
		node.Style = yaml.DoubleQuotedStyle
	}
	return node
}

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
		case value.Kind == yaml.ScalarNode && value.ShortTag() == "!!bool":
			var b bool
			if err := value.Decode(&b); err != nil {
				return fmt.Errorf("input %q: %w", id, err)
			}
			out[id] = b
		case value.Kind == yaml.MappingNode && value.ShortTag() == "!!map":
			var probe struct {
				Type *string `yaml:"type"`
			}
			if err := value.Decode(&probe); err != nil {
				return fmt.Errorf("input %q: %w", id, err)
			}
			if probe.Type != nil && *probe.Type == InputTypeFile {
				file, err := decodeFileInput(id, value.Decode)
				if err != nil {
					return err
				}
				out[id] = file
				continue
			}
			if probe.Type != nil && *probe.Type == InputTypeGitHubPRRef {
				ref, err := decodePRRefInput(id, value.Decode)
				if err != nil {
					return err
				}
				out[id] = ref
				continue
			}
			if hasCheckout {
				return errTwoCheckouts
			}
			decoded, err := decodeCheckoutInput(id, probe.Type, value.Decode)
			if err != nil {
				return err
			}
			out[id], hasCheckout = decoded, true
		default:
			return fmt.Errorf("input %q: expected text, a boolean, a pull request or a branch", id)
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
		if string(value) == "true" || string(value) == "false" {
			out[id] = string(value) == "true"
			continue
		}
		if len(value) == 0 || value[0] != '{' {
			return fmt.Errorf("input %q: expected text, a boolean, a pull request or a branch", id)
		}
		var probe struct {
			Type *string `json:"type"`
		}
		if err := json.Unmarshal(value, &probe); err != nil {
			return fmt.Errorf("input %q: %w", id, err)
		}
		if probe.Type != nil && *probe.Type == InputTypeFile {
			file, err := decodeFileInput(id, func(v any) error { return json.Unmarshal(value, v) })
			if err != nil {
				return err
			}
			out[id] = file
			continue
		}
		if probe.Type != nil && *probe.Type == InputTypeGitHubPRRef {
			ref, err := decodePRRefInput(id, func(v any) error { return json.Unmarshal(value, v) })
			if err != nil {
				return err
			}
			out[id] = ref
			continue
		}
		if hasCheckout {
			return errTwoCheckouts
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

func decodeFileInput(id string, decode func(any) error) (FileInput, error) {
	var w fileWire
	if err := decode(&w); err != nil {
		return FileInput{}, fmt.Errorf("input %q: %w", id, err)
	}
	return FileInput{ID: w.ID, Name: w.Name, Size: w.Size, SHA256: w.SHA256, MediaType: w.MediaType}, nil
}

func decodePRRefInput(id string, decode func(any) error) (GitHubPRRefInput, error) {
	var w prRefWire
	if err := decode(&w); err != nil {
		return GitHubPRRefInput{}, fmt.Errorf("input %q: %w", id, err)
	}
	return w.value(), nil
}

// PullRequestRefs returns the pull request references by input ID.
func (values InputValues) PullRequestRefs() map[string]GitHubPRRefInput {
	var out map[string]GitHubPRRefInput
	for id, value := range values {
		if r, ok := value.(GitHubPRRefInput); ok {
			if out == nil {
				out = map[string]GitHubPRRefInput{}
			}
			out[id] = r
		}
	}
	return out
}

// Files returns the file inputs by input ID.
func (values InputValues) Files() map[string]FileInput {
	var out map[string]FileInput
	for id, value := range values {
		if f, ok := value.(FileInput); ok {
			if out == nil {
				out = map[string]FileInput{}
			}
			out[id] = f
		}
	}
	return out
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
