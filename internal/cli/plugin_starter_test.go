package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
)

func TestPluginApplicationStarterPreview(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "starter")
	require.NoError(t, NewPluginPackage(source, "application"))
	archive, store := filepath.Join(dir, "starter.tar"), filepath.Join(dir, "packages")
	digest, err := packagefs.Pack(source, archive)
	require.NoError(t, err)
	rel, err := packagefs.Install(archive, digest, store)
	require.NoError(t, err)
	path := filepath.Join(dir, "config.yaml")
	cfg := fmt.Appendf(nil, `plugins_dir: %q
plugins:
  releases:
    package: %q
    providers:
      http:
        readiness: {origin: https://checks.example.org, methods: [GET]}
projects: {repo: {path: %q}}
agents: {reviewer: {binary: pi}}
`, store, rel, dir)
	require.NoError(t, os.WriteFile(path, cfg, 0600))
	preview, _ := appReview(t, PluginMaintenance{Configs: []string{path}}, PluginAppOptions{
		Instance: "releases", Prefix: "rel", Project: "repo", Agent: "reviewer",
	})
	for _, want := range []string{"rel-draft", "rel-ship", "rel-review", "Review the release ticket", "provider.http:readiness", "jobs.run", "tickets.read"} {
		require.Contains(t, preview, want)
	}
}
