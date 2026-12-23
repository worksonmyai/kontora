package config

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/artifact"
)

const artifactWorkflowConfig = `
agents:
  claude: {binary: claude}
  pi: {binary: pi}
default_agent: pi
pipelines:
  work:
    version: 2
    entry: feature-tour
    nodes:
      - {id: feature-tour, type: artifact}
      - {id: finish, type: end, status: done}
    edges:
      - {from: {node: feature-tour, port: complete}, to: finish}
`

func TestWorkflowArtifactResolution(t *testing.T) {
	cfg, err := LoadReader(strings.NewReader(artifactWorkflowConfig))
	require.NoError(t, err)
	def := cfg.Pipelines["work"]
	n, ok := def.Graph.Node("feature-tour")
	require.True(t, ok)
	require.True(t, n.Executable())
	require.True(t, n.RunsAgent())
	require.Equal(t, "Feature Tour", n.Title)
	require.Equal(t, "auto", n.Runtime)
	require.Equal(t, "native", n.Style)
	require.Equal(t, "page", n.Format)
	require.Contains(t, n.ArtifactPrompt(), artifact.StyleDirection("native"))
	require.Contains(t, n.ArtifactPrompt(), "design your own")
	require.Equal(t, "pi", n.Agent)
	require.NoError(t, def.Graph.ValidateStart(n.ID))

	const brief = "Compare {{ticket_fields.foo}} at 50% progress."
	input := strings.Replace(artifactWorkflowConfig, "type: artifact", `type: artifact, title: Tour, template: change-review, format: presentation-deck, style: blueprint, runtime: react, agent: claude, timeout: 5m, prompt: '`+brief+`'`, 1)
	cfg, err = LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	def = cfg.Pipelines["work"]
	n, _ = def.Graph.Node("feature-tour")
	require.Equal(t, 5*time.Minute, n.Timeout.Duration)
	require.Equal(t, "Tour", n.ArtifactTitle())
	for override, agent := range map[string]string{"": "claude", "pi": "pi"} {
		resolved, err := def.Resolve(n.ID, override)
		require.NoError(t, err)
		require.Equal(t, ResolvedNode{ID: n.ID, Kind: "artifact", Agent: agent, Template: "change-review"}, resolved)
	}
	prompt := n.ArtifactPrompt()
	require.NotContains(t, prompt, artifact.StyleDirection("native"))
	require.NotContains(t, prompt, "design your own")
	for _, part := range []string{
		brief, "Tour", "change-review", "blueprint", "react", "plan-studio", "newsprint",
		artifact.StyleDirection("blueprint"), artifact.Recipes["change-review"].Use,
		artifact.Recipes[artifact.Deck].Use, "Combine techniques", "feature-overview",
		"compare three ideas", "Compare the opening", "desktop and phone", "kontora artifact list library",
		"KONTORA_ARTIFACT_DIR", "do not write to the checkout", "kontora artifact init",
		"kontora artifact build", "kontora artifact check", "--title", "--runtime", "--style",
		"outputs.documents", "kontora-page-v1", "page.html", "sha256",
	} {
		require.Contains(t, prompt, part)
	}
	data, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	reloaded, err := LoadReader(strings.NewReader(string(data)))
	require.NoError(t, err)
	require.Equal(t, def, reloaded.Pipelines["work"])

	for _, tc := range []struct{ field, path, want string }{
		{"agent: claude, agent_source: node", "/repo", "claude"},
		{"agent_source: project", "/repo", "claude"},
		{"agent_source: project", "/other", "pi"},
		{"agent_source: project", "/repo/subdir", ""},
		{"agent_source: project", "/unassigned", ""},
	} {
		t.Run(tc.field+tc.path, func(t *testing.T) {
			input := strings.Replace(artifactWorkflowConfig, "type: artifact", "type: artifact, "+tc.field, 1) + `
projects:
  repo: {path: /repo, agent: pi, artifact_agent: claude}
  other: {path: /other, artifact_agent: pi}
  unassigned: {path: /unassigned, agent: claude}
`
			cfg, err := LoadReader(strings.NewReader(input))
			require.NoError(t, err)
			data, err := yaml.Marshal(cfg)
			require.NoError(t, err)
			reloaded, err := LoadReader(strings.NewReader(string(data)))
			require.NoError(t, err)
			for _, override := range []string{"", "pi", "claude"} {
				got, err := reloaded.Pipelines["work"].ResolveFor(reloaded, tc.path, "feature-tour", override)
				if tc.want == "" {
					require.ErrorContains(t, err, "artifact_agent")
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, tc.want, got.Agent)
			}
		})
	}
}

func TestWorkflowArtifactValidation(t *testing.T) {
	for _, name := range append(artifact.ExampleNames(), "feature-review", "decision-simulator") {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadReader(strings.NewReader(strings.Replace(artifactWorkflowConfig, "type: artifact", "type: artifact, template: "+name, 1)))
			require.NoError(t, err)
			n, _ := cfg.Pipelines["work"].Graph.Node("feature-tour")
			require.Contains(t, n.ArtifactPrompt(), artifact.Recipes[artifact.RecipeName(name)].Use)
			if name == artifact.Deck {
				require.Equal(t, artifact.Deck, n.Format)
			} else {
				require.NotContains(t, n.ArtifactPrompt(), artifact.Recipes[artifact.Deck].Use)
			}
		})
	}
	for _, tc := range []struct{ field, want string }{
		{"agent_source: node", "requires agent"}, {"agent_source: node, agent: missing", "unknown agent"},
		{"agent_source: project, agent: pi", "cannot be combined"}, {"agent_source: unknown", "agent_source must be"},
		{"agent_source: null", "nonempty string"}, {"agent_source: true", "nonempty string"},
		{"agent: missing", "unknown agent"}, {"runtime: tsx", "unknown artifact runtime"},
		{"format: pdf", "unknown artifact format"}, {"format: null", "format must be"},
		{"template: presentation-deck, format: page", "requires format"},
		{"template: dashboard", "unknown artifact template"}, {"style: neon", "unknown artifact style"},
		{"title: ' '", "title must be"}, {"prompt: null", "prompt must be"}, {"style: true", "style must be"},
		{"timeout: 0s", "timeout must be positive"}, {"timeout: -1s", "timeout must be positive"},
		{"stage: foo", "not supported"}, {"bindings: {}", "not supported"}, {"verdicts: []", "not supported"},
		{"handoff: previous", "not supported"}, {"final_outcome: true", "not supported"}, {"completion: exit_code", "not supported"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			_, err := LoadReader(strings.NewReader(strings.Replace(artifactWorkflowConfig, "type: artifact", "type: artifact, "+tc.field, 1)))
			require.ErrorContains(t, err, tc.want)
		})
	}
	for port, want := range map[string]string{"failed": `port "complete": missing destination`, "blocked": `unknown port "blocked"`} {
		_, err := LoadReader(strings.NewReader(strings.Replace(artifactWorkflowConfig, "port: complete", "port: "+port, 1)))
		require.ErrorContains(t, err, want)
	}
	_, err := LoadReader(strings.NewReader(strings.Replace(workflowConfig, "type: agent", "type: agent, title: Tour", 1)))
	require.ErrorContains(t, err, `field "title" is not supported`)
	_, err = LoadReader(strings.NewReader(strings.Replace(workflowConfig, "type: agent", "type: agent, agent_source: node", 1)))
	require.ErrorContains(t, err, `field "agent_source" is not supported`)
	_, err = LoadReader(strings.NewReader(artifactWorkflowConfig + "projects: {repo: {path: /repo, artifact_agent: missing}}\n"))
	require.ErrorContains(t, err, `unknown artifact_agent "missing"`)
}

func TestWorkflowArtifactProducerAndFinalOutcome(t *testing.T) {
	const input = `
agents: {claude: {binary: claude}}
stages: {review: {prompt: review}}
pipelines:
  work:
    version: 2
    entry: review
    nodes:
      - {id: review, type: agent, stage: review, agent: claude, verdicts: [approve, changes], final_outcome: true}
      - {id: tour, type: artifact}
      - {id: replay, type: artifact}
      - {id: approved, type: condition, when: {field: verdict, equals: approve}}
      - {id: finish, type: end, status: done}
      - {id: stop, type: end, status: paused}
    edges:
      - {from: {node: review, port: complete}, to: tour}
      - {from: {node: tour, port: complete}, to: replay}
      - {from: {node: replay, port: complete}, to: approved}
      - {from: {node: replay, port: failed}, to: stop}
      - {from: {node: approved, port: "true"}, to: finish}
      - {from: {node: approved, port: "false"}, to: stop}
`
	cfg, err := LoadReader(strings.NewReader(input))
	require.NoError(t, err)
	g := cfg.Pipelines["work"].Graph
	require.NoError(t, g.ValidateStart("review"))
	for _, id := range []string{"tour", "replay"} {
		require.ErrorContains(t, g.ValidateStart(id), `node "approved": condition requires`)
	}
	// The only non-paused exit now requires a failed artifact.
	g.Edges[2].To, g.Edges[3].To = "stop", "approved"
	require.ErrorContains(t, cfg.Validate(), "final_outcome requires a path")
	g.Nodes[0].FinalOutcome = false
	require.NoError(t, cfg.Validate()) // failure still does not replace the verdict

	g.Nodes[0] = WorkflowNode{ID: "review", Type: "check", Command: "test", Timeout: Duration{Duration: time.Minute}}
	g.Edges[0].From.Port = "pass"
	g.Nodes[3].When = &WorkflowCondition{Field: "exit_code", Equals: 0}
	require.NoError(t, cfg.Validate())
	require.ErrorContains(t, g.ValidateStart("tour"), `node "approved": condition requires`)
	g.Nodes[3].When, g.Nodes[3].Command = nil, "test"
	require.NoError(t, cfg.Validate())
	require.ErrorContains(t, g.ValidateStart("tour"), `node "approved": condition requires`)
}

func TestWorkflowArtifactPluginInputs(t *testing.T) {
	for _, input := range []string{"inputs: [previous.outputs]", "inputs: [delivery.commit]", "bindings: {package: {node: package, port: uploaded}}"} {
		text := strings.NewReplacer("    nodes:", `    nodes:
      - {id: tour, type: artifact}
      - {id: deploy, type: action, mode: ci/deploy, `+input+`}`,
			"port: uploaded}, to: finish}", `port: uploaded}, to: tour}
      - {from: {node: tour, port: complete}, to: deploy}
      - {from: {node: deploy, port: ok}, to: finish}`,
		).Replace(actionWorkflowConfig)
		cfg, err := loadActionWorkflow(text, true)
		require.NoError(t, err)
		g := cfg.Pipelines["work"].Graph
		require.NoError(t, g.ValidateStart("package"))
		require.ErrorContains(t, g.ValidateStart("tour"), `node "deploy"`)
	}
}
