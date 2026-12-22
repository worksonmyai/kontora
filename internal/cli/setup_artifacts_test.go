package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/artifact"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pipeline"
)

func TestSetupArtifactRecipes(t *testing.T) {
	for _, recipe := range setupRecipes {
		require.NotContains(t, []string{"review-pages", "plan-page"}, recipe.name)
	}
	load := func(name string) *config.WorkflowGraph {
		t.Helper()
		var out bytes.Buffer
		require.NoError(t, WriteSetupRecipe(name, &out))
		require.Contains(t, SetupRecipeHelp, name)
		require.NotContains(t, out.String(), "YOUR_TEST_COMMAND")
		cfg, err := config.LoadReader(strings.NewReader("agents:\n  local: {binary: local}\ndefault_agent: local\n" + strings.ReplaceAll(out.String(), "YOUR_AGENT", "local")))
		require.NoError(t, err)
		graph := cfg.Pipelines[name].Graph
		require.NotNil(t, graph)
		preflight := pipeline.PreflightGraph(graph, nil, pipeline.GraphPreflightLimit)
		require.False(t, preflight.Inconclusive)
		for _, d := range preflight.Diagnostics {
			require.True(t, d.PausedInPlace, d.Reason)
		}
		for _, n := range graph.Nodes {
			if n.Type == "artifact" {
				source, err := artifact.Example(n.Template)
				require.NoError(t, err)
				_, err = artifact.Build(source, n.Runtime, n.Style)
				require.NoError(t, err)
			}
		}
		return graph
	}
	plan := load("plan-page")
	result := pipeline.SimulateGraph(plan, []pipeline.GraphScenarioEvent{{Node: "plan"}, {Node: "proposal"}})
	require.Equal(t, "human_review", string(result.Status), result.Reason)

	graph := load("review-pages")
	repair, ok := graph.Node("fix-review")
	require.True(t, ok)
	require.Equal(t, "previous", repair.Handoff)
	approval, ok := graph.Node("approval")
	require.True(t, ok)
	require.Equal(t, "human", approval.Mode)
	review := func(prior []pipeline.GraphScenarioEvent, verdict, target string) []pipeline.GraphScenarioEvent {
		t.Helper()
		events := append(slices.Clone(prior), pipeline.GraphScenarioEvent{Node: "review", Verdict: verdict},
			pipeline.GraphScenarioEvent{Node: "walkthrough"}, pipeline.GraphScenarioEvent{Node: "recovery"})
		result := pipeline.SimulateGraph(graph, events)
		require.Equal(t, target, result.Cursor, result.Reason)
		return events
	}
	start := []pipeline.GraphScenarioEvent{{Node: "implement"}}
	review(start, "approve", "approval")
	changes := review(start, "changes", "fix-review")
	fixed := append(slices.Clone(changes), pipeline.GraphScenarioEvent{Node: "fix-review"})
	review(fixed, "changes", "inspect")
	approved := review(fixed, "approve", "approval")
	released := append(slices.Clone(approved), pipeline.GraphScenarioEvent{Node: "approval", Wait: "released"}, pipeline.GraphScenarioEvent{Node: "commit"})
	result = pipeline.SimulateGraph(graph, released)
	require.Equal(t, "human_review", string(result.Status), result.Reason)
}

func TestArtifactSkill(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, Skills(&out, []string{"show", "artifacts"}))
	for _, name := range []string{reviewPagesName, planPageName} {
		require.Contains(t, out.String(), "kontora setup --recipe "+name)
	}
	for _, cmd := range artifactCommands() {
		require.Contains(t, out.String(), "kontora artifact "+cmd.Name)
	}
	for _, text := range []string{"KONTORA_ARTIFACT_DIR", "outputs.documents", "sha256", "kontora-page-v1", "source only"} {
		require.Contains(t, out.String(), text)
	}
}
