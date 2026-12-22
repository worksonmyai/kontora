package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestArtifactRequiresOutputDirectory(t *testing.T) {
	for _, dir := range []string{"", "."} {
		t.Setenv("KONTORA_ARTIFACT_DIR", dir)
		err := Artifact("init", []string{"feature-review"}, ArtifactOptions{}, io.Discard)
		require.ErrorContains(t, err, "--dir")
	}
}

func TestArtifactProtectsSourceAndChecksExactBuild(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	opts := ArtifactOptions{Dir: dir, Runtime: "html", Style: "native", Title: "Replay"}
	require.NoError(t, Artifact("init", []string{"recovery-replay"}, opts, io.Discard))
	source := filepath.Join(dir, "source.html")
	original, err := os.ReadFile(source)
	require.NoError(t, err)
	require.ErrorIs(t, Artifact("init", []string{"plan-studio"}, opts, io.Discard), os.ErrExist)
	current, err := os.ReadFile(source)
	require.NoError(t, err)
	require.Equal(t, original, current)
	page := filepath.Join(dir, "page.html")
	require.NoError(t, os.Symlink(source, page))
	require.Error(t, Artifact("build", nil, opts, io.Discard))
	require.NoError(t, os.Remove(page))
	require.NoError(t, Artifact("build", nil, opts, io.Discard))
	require.NoError(t, os.WriteFile(page, []byte("changed"), 0o600))
	var out bytes.Buffer
	require.ErrorContains(t, Artifact("check", nil, opts, &out), "does not match")
	require.Empty(t, out.String())
	changed, err := os.ReadFile(page)
	require.NoError(t, err)
	require.Equal(t, "changed", string(changed))
	require.NoError(t, Artifact("build", nil, opts, io.Discard))
	require.NoError(t, Artifact("check", nil, opts, io.Discard))
}
