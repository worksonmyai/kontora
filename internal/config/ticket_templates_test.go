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

func TestTicketTemplateConfigTypedInputs(t *testing.T) {
	raw := strings.Replace(inputWorkflowConfig, "      - {id: scope, label: Scope, type: text}", `      - {id: scope, label: Scope, type: textarea}
      - {id: urgency, label: Urgency, type: choice, options: [low, high], required: true}
      - {id: dry_run, label: Dry run, type: boolean}
      - {id: design, label: Design, type: url}
      - {id: source, label: Source ticket, type: ticket}
      - {id: handoff, label: Handoff, type: file}
      - {id: upstream, label: Upstream, type: github_pr, mode: reference}`, 1)
	raw = strings.Replace(raw, "Scope: {{ inputs.scope }}.", "Scope: {{ inputs.scope }}. {{ inputs.urgency }} {{ inputs.dry_run }} {{ inputs.design }} {{ inputs.source }} {{ inputs.handoff.name }} {{ inputs.handoff.size }} {{ inputs.upstream.head_repo }}:{{ inputs.upstream.head }} {{ inputs.upstream.state }}", 1)
	cfg, err := LoadReader(strings.NewReader(raw))
	require.NoError(t, err)
	tmpl := cfg.Templates["review"]
	require.Equal(t, []string{"low", "high"}, tmpl.Inputs[1].Options)
	require.True(t, tmpl.Inputs[1].HasOption("high"))
	require.False(t, tmpl.Inputs[1].HasOption("High"))
	defs := append(slices.Clone(cfg.Pipelines["graph"].Inputs), tmpl.Inputs...)
	_, body, err := tmpl.Render(defs, map[string]map[string]string{
		"scope": {"": "a\n  b"}, "urgency": {"": "high"}, "dry_run": {"": "false"}, "design": {"": "https://example.com/d"}, "source": {"": "kon-abcd"},
		"handoff": {"name": "chat.zip", "size": "3"}, "upstream": {"head_repo": "someone/repo", "head": "main", "state": "merged"},
	})
	require.NoError(t, err)
	require.Contains(t, body, "Scope: a\n  b. high false https://example.com/d kon-abcd chat.zip 3 someone/repo:main merged")
	upstream := tmpl.Inputs[len(tmpl.Inputs)-1]
	require.Equal(t, InputGitHubPRRef, upstream.Type, "a reference is not a checkout input")
	require.Equal(t, InputModeReference, upstream.Mode)
	require.False(t, IsCheckoutInput(upstream.Type))
}

func TestTicketTemplateFollowUpModes(t *testing.T) {
	raw := strings.Replace(inputWorkflowConfig, "    pipeline: merge\n", "    pipeline: merge\n    sources: [ticket, pull_request]\n", 1)
	raw = strings.Replace(raw, "  review:\n", `  fixup:
    name: Fix up
    pipeline: legacy
    title: Fix up
    body: '{{ inputs.details }}'
    sources: [commit]
    modes: [linked, in_place]
  review:
`, 1)
	cfg, err := LoadReader(strings.NewReader(raw))
	require.NoError(t, err)
	resolve, fixup, review := cfg.Templates["resolve"], cfg.Templates["fixup"], cfg.Templates["review"]
	require.Equal(t, []string{FollowUpLinked}, resolve.FollowUpModes(), "sources without modes default to linked")
	require.True(t, resolve.AllowsFollowUp(FollowUpSourcePullRequest, FollowUpLinked))
	require.False(t, resolve.AllowsFollowUp(FollowUpSourcePullRequest, FollowUpInPlace))
	require.False(t, resolve.AllowsFollowUp(FollowUpSourceCommit, FollowUpLinked))
	require.True(t, fixup.AllowsFollowUp(FollowUpSourceCommit, FollowUpInPlace))
	require.Nil(t, review.FollowUpModes(), "a template without sources is not a follow-up")
}

func TestTicketTemplateScopeAndDefaults(t *testing.T) {
	raw := strings.Replace(inputWorkflowConfig, "    description: Fix review findings.\n", `    description: Fix review findings.
    group: Review
    projects: [named-project]
    defaults: {scope: 'docs only'}
`, 1)
	cfg, err := LoadReader(strings.NewReader(raw))
	require.NoError(t, err)
	review, resolve := cfg.Templates["review"], cfg.Templates["resolve"]
	require.Equal(t, "Review", review.Group)
	require.True(t, review.AllowsProject("named-project"))
	require.False(t, review.AllowsProject("example/other"))
	require.False(t, review.AllowsProject(""), "a scoped template refuses a path outside every project")
	require.True(t, resolve.AllowsProject(""), "an unscoped template stays global")
	v, ok := review.DefaultValue("scope")
	require.True(t, ok)
	require.Equal(t, "docs only", v)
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
		{"choice without options", "label: Scope, type: text", "label: Scope, type: choice", "needs options"},
		{"duplicate choice option", "label: Scope, type: text", "label: Scope, type: choice, options: [a, a]", "duplicate choice option"},
		{"blank choice option", "label: Scope, type: text", "label: Scope, type: choice, options: [' ']", "non-empty single lines"},
		{"options on text", "label: Scope, type: text", "label: Scope, type: text, options: [a]", "only choice inputs take options"},
		{"unknown type", "label: Scope, type: text", "label: Scope, type: number", `unknown type "number"`},
		{"textarea in title", "title: 'Review PR #{{ inputs.pull_request.number }}'\n    body: 'Review {{ inputs.pull_request.url }}. Scope: {{ inputs.scope }}.'\n    inputs:\n      - {id: scope, label: Scope, type: text}",
			"title: 'Review {{inputs.scope}}'\n    body: x\n    inputs:\n      - {id: scope, label: Scope, type: textarea}", `title cannot use multiline input "scope"`},
		{"boolean field reference", "inputs.scope }}.", "inputs.scope.value }}.", "unsupported input reference"},
		{"bare file reference", "label: Scope, type: text", "label: Scope, type: file", "unsupported input reference"},
		{"options on file", "label: Scope, type: text", "label: Scope, type: file, options: [a]", "only choice inputs take options"},
		{"mode on text", "label: Scope, type: text", "label: Scope, type: text, mode: reference", "only pull request inputs take a mode"},
		{"unknown mode", "label: Scope, type: text", "label: Scope, type: github_pr, mode: read", "mode must be checkout or reference"},
		{"modes without sources", "    pipeline: merge\n", "    pipeline: merge\n    modes: [linked]\n", "modes need sources"},
		{"unknown source", "    pipeline: merge\n", "    pipeline: merge\n    sources: [issue]\n", `unknown follow-up source "issue"`},
		{"duplicate source", "    pipeline: merge\n", "    pipeline: merge\n    sources: [ticket, ticket]\n", "duplicate follow-up source"},
		{"unknown follow-up mode", "    pipeline: merge\n", "    pipeline: merge\n    sources: [ticket]\n    modes: [fork]\n", `unknown follow-up mode "fork"`},
		{"unknown project", "    pipeline: merge\n", "    pipeline: merge\n    projects: [missing]\n", `unknown project "missing"`},
		{"duplicate project", "    pipeline: merge\n", "    pipeline: merge\n    projects: [named-project, named-project]\n", `duplicate project "named-project"`},
		{"multiline group", "    pipeline: merge\n", "    pipeline: merge\n    group: \"a\\nb\"\n", "group must be one line"},
		{"default for unknown input", "    pipeline: merge\n", "    pipeline: merge\n    defaults: {nope: x}\n", `unknown input "nope"`},
		{"default for a branch", "    pipeline: merge\n", "    pipeline: merge\n    defaults: {target: main}\n", `git_branch input "target" cannot have a default`},
		{"default with the wrong type", "label: Scope, type: text}", "label: Scope, type: text}\n    defaults: {scope: 3}", `needs a string`},
		{"default boolean as a string", "label: Scope, type: text}", "label: Scope, type: boolean}\n    defaults: {scope: 'yes'}", `needs true or false`},
		{"default outside the choices", "label: Scope, type: text}", "label: Scope, type: choice, options: [a, b]}\n    defaults: {scope: c}", `"c" is not an option`},
		{"in place with branch input", "    pipeline: merge\n", "    pipeline: merge\n    sources: [ticket]\n    modes: [in_place]\n", `in_place cannot be used with git_branch input "target"`},
		{"in place with file input", "pipeline: graph\n    title: 'Review PR #{{ inputs.pull_request.number }}'\n    body: 'Review {{ inputs.pull_request.url }}. Scope: {{ inputs.scope }}.'\n    inputs:\n      - {id: scope, label: Scope, type: text}",
			"pipeline: legacy\n    title: Review\n    body: '{{ inputs.scope.name }}'\n    sources: [commit]\n    modes: [in_place]\n    inputs:\n      - {id: scope, label: Scope, type: file}", `in_place cannot be used with file input "scope"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(inputWorkflowConfig, tc.old, tc.replacement, 1)
			require.NotEqual(t, inputWorkflowConfig, raw)
			_, err := LoadReader(strings.NewReader(raw))
			require.ErrorContains(t, err, tc.want)
		})
	}
}
