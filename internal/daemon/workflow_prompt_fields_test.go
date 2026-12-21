package daemon

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestWorkflowPromptFieldsSurviveEditUntilRestart(t *testing.T) {
	f := workflowActionFixture(t)
	cfg, id := f.h.cfg, f.tkt.ID
	cfg.TicketFields = creationCatalog(1)
	graph := cfg.Pipelines[f.tkt.Pipeline].Graph
	graph.TicketFields = map[string]string{"severity": "triage/annotation", "flag": "triage/ready"}
	graph.FieldSchemas = pluginwire.TicketFieldCatalog{
		"severity": cfg.TicketFields["triage/annotation"], "flag": cfg.TicketFields["triage/ready"],
	}
	const source = `{{ .TicketFields.severity }} {{ with .TicketFields.flag }}yes{{ else }}unset{{ end }} {{ .TicketFields }}`
	cfg.ResumePrompt = "Resume: " + source
	require.NoError(t, os.Remove(executionPath(cfg, id)))
	require.NoError(t, f.tkt.SetField("invocation_id", ""))
	require.NoError(t, f.tkt.DeleteField("graph_state"))
	require.NoError(t, f.tkt.DeleteField("stage"))
	require.NoError(t, f.tkt.PatchPluginFields("triage", "test/triage", 1, map[string]any{"annotation": "urgent", "rank": 923574}, nil))
	f.write(t)
	require.NoError(t, f.d.SetStage(id, graph.Entry))
	f.tkt = f.h.readTask(id + ".md")
	require.Equal(t, map[string]any{"severity": "urgent"}, f.tkt.GraphState.SelectedFields())
	require.NoError(t, f.tkt.PatchPluginFields("triage", "test/triage", 1, map[string]any{"annotation": "low", "ready": true}, nil))
	f.write(t)
	saved := f.h.readTask(id + ".md")
	stage, err := f.d.renderTicketPrompt(cfg, source, saved, f.path, f.h.repoDir)
	require.NoError(t, err)
	p := spawnAgentParams{cfg: cfg, filePath: f.path, wtPath: f.h.repoDir, isPipeline: true}
	resume, err := f.d.buildResumePrompt(saved, p)
	require.NoError(t, err)
	for _, rendered := range []string{stage, resume} {
		require.Contains(t, rendered, `"urgent"`)
		require.Contains(t, rendered, "untrusted ticket field")
		require.Contains(t, rendered, "unset")
		require.NotContains(t, rendered, `"low"`)
		require.NotContains(t, rendered, "923574")
		require.NotContains(t, rendered, "triage/annotation")
	}
	bindings, err := app.ValidateWorkflowBindings(graph, saved, saved.GraphState, graph.Nodes[0])
	require.NoError(t, err)
	require.Empty(t, bindings, "prompt selections must not become plugin tool snapshots")

	broken := saved.Clone()
	delete(broken.GraphState.TicketFields, "severity")
	_, err = f.d.buildResumePrompt(broken, p)
	require.ErrorContains(t, err, "severity")
	_, err = f.d.renderTicketPrompt(cfg, `{{ .TicketFields.rank }}`, saved, f.path, f.h.repoDir)
	require.ErrorContains(t, err, "rank")

	graph.FieldSchemas["severity"] = creationCatalog(2)["triage/annotation"]
	require.ErrorIs(t, f.d.SetStage(id, graph.Entry), web.ErrInvalidState)
	_, err = f.d.renderTicketPrompt(cfg, source, saved, f.path, f.h.repoDir)
	require.ErrorContains(t, err, "severity")
	graph.FieldSchemas["severity"] = cfg.TicketFields["triage/annotation"]
	require.NoError(t, f.d.WorkflowRestart(id))
	restarted := f.h.readTask(id + ".md")
	require.Equal(t, map[string]any{"severity": "low", "flag": true}, restarted.GraphState.SelectedFields())
}
