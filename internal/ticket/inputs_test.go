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

func TestTicketInputsRejectAmbiguousPullRequest(t *testing.T) {
	_, err := ParseBytes([]byte("---\nid: tst-inputs\ninputs: {one: {url: first}, two: {url: second}}\n---\n"))
	require.ErrorContains(t, err, "only one pull request")
}
