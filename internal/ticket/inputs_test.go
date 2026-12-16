package ticket

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTicketInputsRoundTrip(t *testing.T) {
	source := `---
id: tst-inputs
status: open
template: review
other: {keep: yes}
inputs:
  range: '22'
  request:
    url: https://github.com/example/repo/pull/42
    head: ffffffffffffffffffffffffffffffffffffffff
    repo: example/repo
    number: 42
    title: Pull request title
    branch: feature/trace
    base: main
---
# Review PR #42
`
	tkt, err := ParseBytes([]byte(source))
	require.NoError(t, err)
	require.Equal(t, "review", tkt.Template)
	require.Equal(t, "22", tkt.Inputs["range"])
	pr := tkt.PullRequest()
	require.NotNil(t, pr)
	require.Equal(t, GitHubPRInput{
		URL: "https://github.com/example/repo/pull/42", Head: "ffffffffffffffffffffffffffffffffffffffff",
		Repo: "example/repo", Number: 42, Title: "Pull request title", Branch: "feature/trace", Base: "main",
	}, *pr)
	pr.Base = "changed"
	require.Equal(t, "main", tkt.PullRequest().Base)
	wire, err := json.Marshal(tkt.Inputs)
	require.NoError(t, err)
	var decoded InputValues
	require.NoError(t, json.Unmarshal(wire, &decoded))
	require.Equal(t, tkt.Inputs, decoded)
	clone := tkt.Clone()
	clone.Inputs["range"] = "different"
	require.Equal(t, "22", tkt.Inputs["range"])
	require.NoError(t, tkt.SetField("status", StatusTodo))
	raw, err := tkt.Marshal()
	require.NoError(t, err)
	require.Contains(t, string(raw), "other: {keep: yes}")
	restored, err := ParseBytes(raw)
	require.NoError(t, err)
	require.Equal(t, tkt.Inputs, restored.Inputs)
	require.Equal(t, StatusTodo, restored.Status)
	require.Equal(t, tkt.Body, restored.Body)
}

func TestTicketBranchInputRoundTrip(t *testing.T) {
	source := `---
id: tst-branch
status: open
path: ~/projects/repo
branch: feature/merge
base_branch: main
inputs:
  note: keep
  target:
    type: git_branch
    project: repo
    branch: feature/merge
    source: local
    sha: 1111111111111111111111111111111111111111
    origin_sha: 2222222222222222222222222222222222222222
    base: main
    base_sha: 3333333333333333333333333333333333333333
---
# Merge
`
	want := GitBranchInput{Project: "repo", Branch: "feature/merge", Source: BranchSourceLocal,
		SHA: "1111111111111111111111111111111111111111", OriginSHA: "2222222222222222222222222222222222222222",
		Base: "main", BaseSHA: "3333333333333333333333333333333333333333"}
	tkt, err := ParseBytes([]byte(source))
	require.NoError(t, err)
	require.Nil(t, tkt.PullRequest())
	require.True(t, tkt.HasCheckoutInput())
	require.Equal(t, "target", tkt.Inputs.CheckoutInputID())
	require.Equal(t, want, *tkt.GitBranch())

	wire, err := json.Marshal(tkt.Inputs)
	require.NoError(t, err)
	require.Contains(t, string(wire), `"type":"git_branch"`)
	var decoded InputValues
	require.NoError(t, json.Unmarshal(wire, &decoded))
	require.Equal(t, tkt.Inputs, decoded)

	require.NoError(t, tkt.SetField("inputs", decoded))
	raw, err := tkt.Marshal()
	require.NoError(t, err)
	restored, err := ParseBytes(raw)
	require.NoError(t, err)
	require.Equal(t, want, *restored.GitBranch())
	require.Equal(t, "feature/merge", restored.Branch)
	require.Equal(t, "main", restored.BaseBranch)
	require.Contains(t, string(raw), "type: git_branch")
}

func TestTicketInputsRejectAmbiguousCheckout(t *testing.T) {
	for _, tc := range []struct{ name, yaml, json, want string }{
		{"two pull requests", "{one: {url: first}, two: {url: second}}", `{"one":{"url":"first"},"two":{"url":"second"}}`, "only one pull request or branch"},
		{"pull request and branch", "{one: {url: first}, two: {type: git_branch, branch: b}}", `{"one":{"url":"first"},"two":{"type":"git_branch","branch":"b"}}`, "only one pull request or branch"},
		{"two branches", "{one: {type: git_branch, branch: a}, two: {type: git_branch, branch: b}}", `{"one":{"type":"git_branch"},"two":{"type":"git_branch"}}`, "only one pull request or branch"},
		{"unknown type", "{one: {type: svn_branch}}", `{"one":{"type":"svn_branch"}}`, "unknown input type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseBytes([]byte("---\nid: tst-inputs\ninputs: " + tc.yaml + "\n---\n"))
			require.ErrorContains(t, err, tc.want)
			var values InputValues
			require.ErrorContains(t, json.Unmarshal([]byte(tc.json), &values), tc.want)
		})
	}
}
