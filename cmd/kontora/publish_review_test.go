package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/session"
)

func TestPublishReview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review.json")
	env := []string{session.ReviewStagingFileEnvVar + "=" + path, "KONTORA_URL=http://127.0.0.1:1"}
	out, err := runCLI(t, env, "publish-review", "--markdown", "./review.md", "--image", "./shots/before.png", "--image", "after.png", "--repo", "owner/repo", "--pr", "42")
	require.NoError(t, err, out)
	require.Equal(t, "staged\n", out)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.JSONEq(t, `{"markdown":"review.md","images":["shots/before.png","after.png"],"external":{"repo":"owner/repo","pr":42}}`, string(data))
	outputs, ref, err := session.ReadReviewStageWithRef(path)
	require.NoError(t, err)
	require.Equal(t, &session.ReviewExternalRef{Repo: "owner/repo", PR: 42}, ref)
	require.Zero(t, outputs.PullRequest)
	require.NoError(t, session.ValidateOutputs(outputs))
	require.Equal(t, "review.md", outputs.Documents[0].Path)
	require.Equal(t, "shots/before.png", outputs.Artifacts[0].Path)
	require.Equal(t, "after.png", outputs.Artifacts[1].Path)

	_, err = runCLI(t, env, "publish-review", "--markdown", "replacement.md")
	require.Error(t, err)
	unchanged, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, data, unchanged)
}

func TestPublishReviewRefusals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review.json")
	for _, args := range [][]string{
		{}, {"--markdown", "../report.md"}, {"--markdown", "/tmp/report.md"},
		{"--markdown", "report.md", "--image", "screens/../shot.png"},
		{"--markdown", "report.md", "--repo", "owner/repo"},
		{"--markdown", "report.md", "--pr", "1"},
		{"--markdown", "report.md", "--repo", "owner/repo", "--pr", "0"},
		{"--markdown", "report.md", "--repo", "owner/repo", "--pr", "1e3"},
		{"--markdown", "report.md", "ticket-id"},
	} {
		out, err := runCLI(t, []string{session.ReviewStagingFileEnvVar + "=" + path}, append([]string{"publish-review"}, args...)...)
		require.Error(t, err, "%v: %s", args, out)
		require.NoFileExists(t, path)
	}
	out, err := runCLI(t, []string{session.ReviewStagingFileEnvVar + "="}, "publish-review", "--markdown", "report.md")
	require.Error(t, err)
	require.Contains(t, out, session.ReviewStagingFileEnvVar)
}
