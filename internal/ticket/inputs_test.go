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

func TestTicketScalarInputsSurviveEdits(t *testing.T) {
	example := "  indented example\n\tsecond: line\n\nlast line  \n"
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"indented textarea", example},
		{"leading blank line", "\n  starts blank"},
		{"explicit false", false},
		{"true", true},
		{"text that looks boolean", "false"},
		{"ticket reference", "kon-abcd"},
		{"choice", "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tkt, err := ParseBytes([]byte("---\nid: tst-scalar\nstatus: open\n---\n# Scalar\n"))
			require.NoError(t, err)
			require.NoError(t, tkt.SetField("inputs", InputValues{"value": tc.value, "pr": GitHubPRInput{URL: "https://github.com/example/repo/pull/1", Number: 1}}))
			raw, err := tkt.Marshal()
			require.NoError(t, err)
			restored, err := ParseBytes(raw)
			require.NoError(t, err)
			require.Equal(t, tc.value, restored.Inputs["value"])
			require.Equal(t, "pr", restored.Inputs.CheckoutInputID())

			wire, err := json.Marshal(restored.Inputs)
			require.NoError(t, err)
			var decoded InputValues
			require.NoError(t, json.Unmarshal(wire, &decoded))
			require.Equal(t, restored.Inputs, decoded)
		})
	}
}

func TestTicketTextareaKeepsItsFinalNewlineAsTheLastField(t *testing.T) {
	for _, value := range []string{"one line\n", "first\nsecond\n", "ends blank\n\n"} {
		tkt, err := ParseBytes([]byte("---\nid: tst-text\nstatus: open\n---\n# Text\n"))
		require.NoError(t, err)
		require.NoError(t, tkt.SetField("inputs", InputValues{"notes": value}))
		raw, err := tkt.Marshal()
		require.NoError(t, err)
		require.Contains(t, string(raw), "notes: \"", "inputs is the last frontmatter key")
		restored, err := ParseBytes(raw)
		require.NoError(t, err)
		require.Equal(t, value, restored.Inputs["notes"], string(raw))
	}
}

func TestTicketInputsRejectUnknownScalars(t *testing.T) {
	for _, source := range []string{"inputs:\n  count: 3\n", "inputs:\n  list: [a]\n"} {
		_, err := ParseBytes([]byte("---\nid: tst-bad\nstatus: open\n" + source + "---\n# Bad\n"))
		require.ErrorContains(t, err, "expected text, a boolean")
	}
	var values InputValues
	require.ErrorContains(t, json.Unmarshal([]byte(`{"count":3}`), &values), "expected text, a boolean")
}

func TestTicketFileInputRoundTrip(t *testing.T) {
	file := FileInput{ID: "0123456789abcdef0123456789abcdef", Name: "chat settings.zip", Size: 1234,
		SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", MediaType: "application/zip"}
	tkt, err := ParseBytes([]byte("---\nid: tst-file\nstatus: open\n---\n# File\n"))
	require.NoError(t, err)
	require.NoError(t, tkt.SetField("inputs", InputValues{"handoff": file, "design": FileInput{Name: "b.png", Size: 1, SHA256: file.SHA256},
		"pr": GitHubPRInput{URL: "https://github.com/example/repo/pull/1", Number: 1}}))
	raw, err := tkt.Marshal()
	require.NoError(t, err)
	require.Contains(t, string(raw), "type: file")
	restored, err := ParseBytes(raw)
	require.NoError(t, err)
	require.Equal(t, file, restored.Inputs["handoff"])
	require.Len(t, restored.Inputs.Files(), 2)
	require.Equal(t, "pr", restored.Inputs.CheckoutInputID(), "files are not checkout inputs")
	wire, err := json.Marshal(restored.Inputs)
	require.NoError(t, err)
	var decoded InputValues
	require.NoError(t, json.Unmarshal(wire, &decoded))
	require.Equal(t, restored.Inputs, decoded)
}

func TestTicketPRReferenceRoundTrip(t *testing.T) {
	ref := GitHubPRRefInput{URL: "https://github.com/example/repo/pull/7", Repo: "example/repo", Number: 7, Title: "Upstream fix",
		State: "merged", HeadRepo: "someone/repo", HeadBranch: "main", HeadSHA: "0123456789abcdef0123456789abcdef01234567", BaseBranch: "main"}
	tkt, err := ParseBytes([]byte("---\nid: tst-ref\nstatus: open\n---\n# Ref\n"))
	require.NoError(t, err)
	pr := GitHubPRInput{URL: "https://github.com/example/repo/pull/1", Number: 1, Branch: "feature"}
	require.NoError(t, tkt.SetField("inputs", InputValues{"upstream": ref, "other": ref, "pr": pr}))
	raw, err := tkt.Marshal()
	require.NoError(t, err)
	require.Contains(t, string(raw), "type: github_pr_ref")
	restored, err := ParseBytes(raw)
	require.NoError(t, err)
	require.Equal(t, ref, restored.Inputs["upstream"])
	require.Len(t, restored.Inputs.PullRequestRefs(), 2, "references do not count toward the one-checkout limit")
	require.Equal(t, "pr", restored.Inputs.CheckoutInputID())
	require.Equal(t, pr, *restored.PullRequest(), "a reference never becomes the checkout pull request")
	wire, err := json.Marshal(restored.Inputs)
	require.NoError(t, err)
	require.Contains(t, string(wire), `"type":"github_pr_ref"`)
	var decoded InputValues
	require.NoError(t, json.Unmarshal(wire, &decoded))
	require.Equal(t, restored.Inputs, decoded)

	onlyRef := InputValues{"upstream": ref}
	require.False(t, onlyRef.HasCheckoutInput())
	require.Nil(t, onlyRef.PullRequest())
}
