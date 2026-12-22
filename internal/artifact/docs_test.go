package artifact_test

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/artifact"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pipeline"
)

const guide = "../../docs/artifacts.md"

// Regenerate with UPDATE_ARTIFACT_DOCS=1 go test ./internal/artifact -run TestArtifactGuide -count=1.
func TestArtifactGuide(t *testing.T) {
	data, err := os.ReadFile(guide)
	require.NoError(t, err)
	const start = "<!-- BEGIN generated artifact catalog -->\n"
	const end = "<!-- END generated artifact catalog -->"
	before, rest, ok := strings.Cut(string(data), start)
	require.True(t, ok, "missing catalog start")
	current, after, ok := strings.Cut(rest, end)
	require.True(t, ok, "missing catalog end")

	var catalog strings.Builder
	fmt.Fprintf(&catalog, "\nVersion `%s`. Choose a template for the task and a style for its appearance.\n\n", artifact.Version)
	catalog.WriteString("| Template | Suggested style | Use it to | Try this | Expected result |\n|---|---|---|---|---|\n")
	for _, name := range artifact.Templates {
		r := artifact.Recipes[name]
		fmt.Fprintf(&catalog, "| `%s` | `%s` | %s | %s | %s |\n", name, r.Style, r.Use, r.Try, r.Expect)
	}
	catalog.WriteString("\n| Specialized example | Template | Use it to | Try this | Expected result |\n|---|---|---|---|---|\n")
	for _, name := range artifact.Specialized {
		r := artifact.Recipes[name]
		fmt.Fprintf(&catalog, "| `%s` | `%s` | %s | %s | %s |\n", name, r.Template, r.Use, r.Try, r.Expect)
	}
	deck := artifact.Recipes[artifact.Deck]
	fmt.Fprintf(&catalog, "\nSlide example (`%s`): %s %s\n", artifact.Deck, deck.Try, deck.Expect)

	require.ElementsMatch(t, artifact.ExampleNames(), slices.Collect(maps.Keys(artifact.Recipes)))
	for _, name := range artifact.ExampleNames() {
		source, err := artifact.Example(name)
		require.NoError(t, err)
		for _, style := range artifact.Styles {
			_, err := artifact.Build(source, "auto", style)
			require.NoError(t, err, "%s with %s", name, style)
		}
	}
	catalog.WriteString("\n| Style | Art direction |\n|---|---|\n")
	for _, style := range artifact.Styles {
		fmt.Fprintf(&catalog, "| `%s` | %s |\n", style, artifact.StyleDirection(style))
	}
	fmt.Fprintf(&catalog, "\nComponents in `@kontora/artifacts`: `%s`.\n", strings.Join(artifact.Components, "`, `"))
	fmt.Fprintf(&catalog, "\nMotion patterns: `%s`.\n\n", strings.Join(artifact.Motions, "`, `"))
	if os.Getenv("UPDATE_ARTIFACT_DOCS") == "1" {
		require.NoError(t, os.WriteFile(guide, []byte(before+start+catalog.String()+end+after), 0o644))
	} else {
		require.Equal(t, catalog.String(), current, "regenerate with UPDATE_ARTIFACT_DOCS=1 go test ./internal/artifact -run TestArtifactGuide -count=1")
	}
}

func TestArtifactGuideWorkflow(t *testing.T) {
	data, err := os.ReadFile(guide)
	require.NoError(t, err)
	_, block, ok := strings.Cut(string(data), "```yaml\n")
	require.True(t, ok)
	yaml, _, ok := strings.Cut(block, "\n```")
	require.True(t, ok)
	cfg, err := config.LoadReader(strings.NewReader(yaml))
	require.NoError(t, err)
	graph := cfg.Pipelines["review-pages"].Graph
	require.NotNil(t, graph)
	for _, id := range []string{"walkthrough", "recovery"} {
		node, ok := graph.Node(id)
		require.True(t, ok)
		require.Equal(t, "artifact", node.Type)
		source, err := artifact.Example(node.Template)
		require.NoError(t, err)
		_, err = artifact.Build(source, node.Runtime, node.Style)
		require.NoError(t, err)
	}
	for verdict, target := range map[string]string{"approve": "approval", "changes": "fix-review"} {
		result := pipeline.SimulateGraph(graph, []pipeline.GraphScenarioEvent{
			{Node: "implement"}, {Node: "review", Verdict: verdict}, {Node: "walkthrough"}, {Node: "recovery"},
		})
		require.NotEqual(t, "rejected", result.Stop, result.Reason)
		require.Equal(t, target, result.Cursor, result.Reason)
	}
}
