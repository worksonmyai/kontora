package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/session"
)

func TestWorkflowArtifactBoundTitle(t *testing.T) {
	f := newWorkflowRecoveryFixture(t)
	rec := f.rec
	node := config.WorkflowNode{ID: rec.Invocation.Stage, Type: "artifact", Title: "  Release – details  "}
	bindGraphInvocation(rec, f.tkt, spawnAgentParams{}, node)
	require.Equal(t, "Release – details", rec.Invocation.Env()[session.ArtifactTitleEnvVar])
	require.NoError(t, saveExecution(f.h.cfg, rec))
	saved, err := loadExecution(f.h.cfg, f.tkt.ID)
	require.NoError(t, err)
	require.Equal(t, "Release – details", saved.Invocation.ArtifactTitle)

	// The publisher can change its environment. A self-consistent report and
	// manifest must still agree with the daemon's original invocation.
	publisher := rec.Invocation
	publisher.ArtifactTitle = "Unrelated revision"
	page := []byte("<html>page</html>")
	report := artifactReport(publisher.ArtifactTitle, page)
	require.NoError(t, os.MkdirAll(publisher.ArtifactDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(publisher.ArtifactDir, "page.html"), page, 0o600))
	_, err = session.CaptureOutputs(publisher, report.Outputs)
	require.NoError(t, err)
	_, err = publisher.PublishResult(report)
	require.NoError(t, err)
	var run agentRun
	classifyGraphExecution(saved, &run, "")
	require.Equal(t, "protocol_error", run.Outcome)
	require.Contains(t, run.OutcomeReason, "title")
	require.Nil(t, run.Outputs)
	require.Empty(t, run.Captures)
}
