package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const inputWorkflowConfig = `
tickets_dir: ~/tickets
agents:
  claude: {binary: claude}
stages:
  fix: {prompt: Fix the issue.}
projects:
  named-project: {path: ~/first, github_repo: Example/Repo}
  example/other: {path: ~/second}
pipelines:
  original:
    - {stage: fix, agent: claude, on_success: done, on_failure: pause}
  legacy:
    stages:
      - {stage: fix, agent: claude, on_success: done, on_failure: pause}
    pushes: true
    inputs:
      - {id: details, label: Details, type: text, placeholder: 'What should change?'}
  merge:
    stages:
      - {stage: fix, agent: claude, on_success: done, on_failure: pause}
    inputs:
      - {id: target, label: Branch, type: git_branch, required: true}
  graph:
    version: 2
    entry: inspect
    nodes:
      - {id: inspect, type: agent, stage: fix, agent: claude}
      - {id: review, type: end, status: human_review}
    edges:
      - {from: {node: inspect, port: complete}, to: review}
    inputs:
      - {id: pull_request, label: Pull request, type: github_pr, required: true}
templates:
  review:
    name: Address review
    description: Fix review findings.
    pipeline: graph
    title: 'Review PR #{{ inputs.pull_request.number }}'
    body: 'Review {{ inputs.pull_request.url }}. Scope: {{ inputs.scope }}.'
    inputs:
      - {id: scope, label: Scope, type: text}
  resolve:
    name: Resolve conflicts
    pipeline: merge
    title: 'Merge {{ inputs.target.base }} into {{ inputs.target.branch }}'
    body: '{{ inputs.target.project }} {{ inputs.target.source }} {{ inputs.target.sha }} {{ inputs.target.origin_sha }} {{ inputs.target.base_sha }}'
`

func TestTicketTemplateConfig(t *testing.T) {
	cfg, err := LoadReader(strings.NewReader(inputWorkflowConfig))
	require.NoError(t, err)
	require.Empty(t, cfg.Pipelines["original"].Inputs)
	legacy := cfg.Pipelines["legacy"]
	require.True(t, legacy.Pushes)
	require.Equal(t, cfg.Pipelines["original"].Legacy, legacy.Legacy)
	require.Equal(t, "What should change?", legacy.Inputs[0].Placeholder)
	graph := cfg.Pipelines["graph"]
	require.True(t, graph.IsGraph())
	require.Equal(t, "inspect", graph.Graph.Entry)
	require.Equal(t, []InputDefinition{{ID: "pull_request", Label: "Pull request", Type: InputGitHubPR, Required: true}}, graph.Inputs)
	for _, p := range cfg.Pipelines {
		raw, err := yaml.Marshal(p)
		require.NoError(t, err)
		var decoded PipelineDefinition
		require.NoError(t, yaml.Unmarshal(raw, &decoded))
		require.Equal(t, p, decoded)
	}

	name, project, ok := cfg.ProjectForGitHubRepo("EXAMPLE/REPO")
	require.True(t, ok)
	require.Equal(t, "named-project", name)
	require.Equal(t, "~/first", project.Path)
	name, project, ok = cfg.ProjectForGitHubRepo("Example/Other")
	require.True(t, ok)
	require.Equal(t, "example/other", name)
	require.Equal(t, "~/second", project.Path)

	tmpl := cfg.Templates["review"]
	defs := append(slices.Clone(graph.Inputs), tmpl.Inputs...)
	title, body, err := tmpl.Render(defs, map[string]map[string]string{
		"pull_request": {"number": "12", "url": "https://github.com/example/repo/pull/12", "title": "Unsafe author title"},
		"scope":        {"": "{{ inputs.pull_request.title }}"},
	})
	require.NoError(t, err)
	require.Equal(t, "Review PR #12", title)
	require.Equal(t, "Review https://github.com/example/repo/pull/12. Scope: {{ inputs.pull_request.title }}.", body)

	resolve := cfg.Templates["resolve"]
	title, body, err = resolve.Render(cfg.Pipelines["merge"].Inputs, map[string]map[string]string{
		"target": {"project": "named-project", "branch": "feature", "source": "local", "sha": "aaa", "origin_sha": "bbb", "base": "main", "base_sha": "ccc"},
	})
	require.NoError(t, err)
	require.Equal(t, "Merge main into feature", title)
	require.Equal(t, "named-project local aaa bbb ccc", body)
}

func TestTicketTemplateConfigRejectsInvalidMetadata(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"PR title in title", "inputs.pull_request.number", "inputs.pull_request.title", "unsupported input reference"},
		{"PR title in body", "inputs.pull_request.url", "inputs.pull_request.title", "unsupported input reference"},
		{"unclosed placeholder", "scope }}", "scope }", "unclosed input reference"},
		{"template pipeline", "pipeline: graph", "pipeline: missing", "unknown pipeline"},
		{"template input collision", "id: scope", "id: pull_request", "duplicate input"},
		{"template adds PR", "label: Scope, type: text", "label: Scope, type: github_pr", "only add text"},
		{"template adds branch", "label: Scope, type: text", "label: Scope, type: git_branch", "only add text"},
		{"PR and branch", "type: git_branch, required: true}", "type: git_branch, required: true}\n      - {id: pr, label: PR, type: github_pr}", "only one pull request or branch"},
		{"two branches", "type: git_branch, required: true}", "type: git_branch, required: true}\n      - {id: other, label: Other, type: git_branch}", "only one pull request or branch"},
		{"branch URL field", "inputs.target.sha", "inputs.target.url", "unsupported input reference"},
		{"unknown input field", "required: true", "mandatory: true", `field "mandatory" not found`},
		{"unknown step field", "on_failure: pause}\n    pushes", "on_failure: pause, retries: 2}\n    pushes", "field retries not found"},
		{"both stages and graph", "version: 2", "stages: []\n    version: 2", `field "version" not found`},
		{"duplicate project repo", "github_repo: Example/Repo", "github_repo: Example/Other", "duplicates project"},
		{"invalid explicit repo", "github_repo: Example/Repo", "github_repo: github.com/Example/Repo", "github_repo must be"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(inputWorkflowConfig, tc.old, tc.replacement, 1)
			require.NotEqual(t, inputWorkflowConfig, raw)
			_, err := LoadReader(strings.NewReader(raw))
			require.ErrorContains(t, err, tc.want)
		})
	}
}
