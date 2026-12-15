package runoutput

type Outputs struct {
	Commit      Commit      `yaml:"commit,omitempty" json:"commit,omitzero"`
	PullRequest PullRequest `yaml:"pull_request,omitempty" json:"pull_request,omitzero"`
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

func (o *Outputs) Clone() *Outputs {
	if o == nil {
		return nil
	}
	return new(*o)
}

func (o *Outputs) Equal(other *Outputs) bool {
	if o == nil || other == nil {
		return o == other
	}
	return *o == *other
}
