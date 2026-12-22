package runoutput

import "slices"

type Outputs struct {
	Commit      Commit       `yaml:"commit,omitempty" json:"commit,omitzero"`
	PullRequest PullRequest  `yaml:"pull_request,omitempty" json:"pull_request,omitzero"`
	CI          []CIRun      `yaml:"ci,omitempty" json:"ci,omitempty"`
	Artifacts   []Artifact   `yaml:"artifacts,omitempty" json:"artifacts,omitempty"`
	Documents   []Document   `yaml:"documents,omitempty" json:"documents,omitempty"`
	Issues      []Issue      `yaml:"issues,omitempty" json:"issues,omitempty"`
	Pushes      []Push       `yaml:"pushes,omitempty" json:"pushes,omitempty"`
	Previews    []Preview    `yaml:"previews,omitempty" json:"previews,omitempty"`
	Deployments []Deployment `yaml:"deployments,omitempty" json:"deployments,omitempty"`
	Releases    []Release    `yaml:"releases,omitempty" json:"releases,omitempty"`
}

type Commit struct {
	SHA     string `yaml:"sha" json:"sha"`
	Subject string `yaml:"subject" json:"subject"`
}

type PullRequest struct {
	URL        string `yaml:"url" json:"url"`
	BaseBranch string `yaml:"base_branch" json:"base_branch"`
	HeadBranch string `yaml:"head_branch" json:"head_branch"`
	HeadSHA    string `yaml:"head_sha" json:"head_sha"`
}

type CIRun struct {
	Name   string `yaml:"name" json:"name"`
	URL    string `yaml:"url" json:"url"`
	SHA    string `yaml:"sha" json:"sha"`
	Status string `yaml:"status" json:"status"`
}

type Artifact struct {
	Name      string `yaml:"name" json:"name"`
	URL       string `yaml:"url,omitempty" json:"url,omitempty"`
	Path      string `yaml:"path,omitempty" json:"path,omitempty"`
	MediaType string `yaml:"media_type,omitempty" json:"media_type,omitempty"`
	SHA256    string `yaml:"sha256,omitempty" json:"sha256,omitempty"`
}

type Document struct {
	Title  string `yaml:"title" json:"title"`
	URL    string `yaml:"url,omitempty" json:"url,omitempty"`
	Path   string `yaml:"path,omitempty" json:"path,omitempty"`
	Kind   string `yaml:"kind,omitempty" json:"kind,omitempty"`
	SHA256 string `yaml:"sha256,omitempty" json:"sha256,omitempty"`
}

type Issue struct {
	Title string `yaml:"title" json:"title"`
	URL   string `yaml:"url" json:"url"`
}

type Push struct {
	Repository string `yaml:"repository" json:"repository"`
	Branch     string `yaml:"branch" json:"branch"`
	SHA        string `yaml:"sha" json:"sha"`
}

type Preview struct {
	URL         string `yaml:"url" json:"url"`
	SHA         string `yaml:"sha" json:"sha"`
	Environment string `yaml:"environment,omitempty" json:"environment,omitempty"`
	ExpiresAt   string `yaml:"expires_at,omitempty" json:"expires_at,omitempty"`
}

type Deployment struct {
	Environment string `yaml:"environment" json:"environment"`
	SHA         string `yaml:"sha" json:"sha"`
	URL         string `yaml:"url" json:"url"`
	DeployedAt  string `yaml:"deployed_at,omitempty" json:"deployed_at,omitempty"`
}

type Release struct {
	Tag     string `yaml:"tag" json:"tag"`
	SHA     string `yaml:"sha" json:"sha"`
	URL     string `yaml:"url" json:"url"`
	Version string `yaml:"version,omitempty" json:"version,omitempty"`
}

func (o *Outputs) Empty() bool {
	return o == nil || (o.Commit == (Commit{}) && o.PullRequest == (PullRequest{}) &&
		len(o.CI)+len(o.Artifacts)+len(o.Documents)+len(o.Issues)+len(o.Pushes)+len(o.Previews)+len(o.Deployments)+len(o.Releases) == 0)
}

func (o *Outputs) Clone() *Outputs {
	if o == nil {
		return nil
	}
	clone := *o
	clone.CI = slices.Clone(o.CI)
	clone.Artifacts = slices.Clone(o.Artifacts)
	clone.Documents = slices.Clone(o.Documents)
	clone.Issues = slices.Clone(o.Issues)
	clone.Pushes = slices.Clone(o.Pushes)
	clone.Previews = slices.Clone(o.Previews)
	clone.Deployments = slices.Clone(o.Deployments)
	clone.Releases = slices.Clone(o.Releases)
	return &clone
}

func (o *Outputs) Equal(other *Outputs) bool {
	if o == nil || other == nil {
		return o == other
	}
	return o.Commit == other.Commit && o.PullRequest == other.PullRequest &&
		slices.Equal(o.CI, other.CI) && slices.Equal(o.Artifacts, other.Artifacts) &&
		slices.Equal(o.Documents, other.Documents) && slices.Equal(o.Issues, other.Issues) &&
		slices.Equal(o.Pushes, other.Pushes) && slices.Equal(o.Previews, other.Previews) &&
		slices.Equal(o.Deployments, other.Deployments) && slices.Equal(o.Releases, other.Releases)
}

// Capture is a copy of a file an agent reported by path. `kontora result`
// writes it next to the result file before the worktree can disappear, and
// the daemon binds it to the run's history entry.
type Capture struct {
	// ID names the capture within its invocation, for example "artifacts-0".
	ID        string `yaml:"id" json:"id"`
	Output    string `yaml:"output" json:"output"`
	Index     int    `yaml:"index" json:"index"`
	Path      string `yaml:"path" json:"path"`
	Size      int64  `yaml:"size" json:"size"`
	SHA256    string `yaml:"sha256" json:"sha256"`
	MediaType string `yaml:"media_type,omitempty" json:"media_type,omitempty"`
}
