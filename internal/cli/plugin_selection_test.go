package cli

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
)

func TestPluginSelection(t *testing.T) {
	root, path, digest, _ := inventoryFixture(t)
	other := path + ".lua"
	require.NoError(t, os.WriteFile(other, []byte(`error("second")`), 0600))
	next, err := packagefs.Pack(other, path+".tar")
	require.NoError(t, err)
	_, err = packagefs.Install(path+".tar", next, root)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, `agents: {claude: {binary: claude}}
plugins_dir: %s
plugins:
  second: {package: packages/%s, grants: ['records.read:issues'], collection_reads: {issues: local/issues}}
  local: {package: %s, datasets: {issues: work}}
  github: {}
  café:
    package: packages/%s
    with: {token: private-value}
    grants: [env:SENSITIVE]
    providers: {http: {ci: {origin: https://example.com, methods: [GET], credential: SECRET_TOKEN}}}
`, root, next, other, digest), 0600))
	out := path + ".json"
	hash, err := ExportPlugins(path, out)
	require.NoError(t, err)
	again, err := ExportPlugins(path, out+".again")
	require.NoError(t, err)
	require.Equal(t, hash, again)
	data, err := os.ReadFile(out)
	require.NoError(t, err)
	for _, secret := range []string{root, other, "private-value", "SECRET_TOKEN", "SENSITIVE", "example.com", "grants"} {
		require.NotContains(t, string(data), secret)
	}
	require.Contains(t, string(data), "café")
	require.Contains(t, string(data), `"requires":["local"]`)
	require.Contains(t, string(data), "http:ci")
	require.Contains(t, string(data), "legacy")
	require.Contains(t, string(data), "development")
	dest := filepath.Join(t.TempDir(), "new")
	archives := filepath.Join(root, "packages")
	_, err = ImportPlugins(out, archives, dest, strings.Repeat("0", 64))
	require.ErrorContains(t, err, "digest mismatch")
	for _, tc := range []struct {
		name   string
		change func(*PluginSelection)
	}{
		{"version", func(s *PluginSelection) { s.Version++ }},
		{"duplicate", func(s *PluginSelection) { s.Instances = append(s.Instances, s.Instances[0]) }},
		{"dependency", func(s *PluginSelection) { s.Instances[0].Requires = []string{"absent"} }},
		{"library", func(s *PluginSelection) { s.Instances[0].Libraries = []string{"lib/missing.lua"} }},
		{"archive", func(s *PluginSelection) { s.Instances[3].Digest = strings.Repeat("f", 64) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s PluginSelection
			require.NoError(t, json.Unmarshal(data, &s))
			tc.change(&s)
			invalid, err := json.Marshal(s)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(out+".bad", invalid, 0600))
			_, err = ImportPlugins(out+".bad", archives, dest, fmt.Sprintf("%x", sha256.Sum256(invalid)))
			require.Error(t, err)
			require.NoDirExists(t, dest)
		})
	}
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(root, link))
	wrong := filepath.Join(filepath.Dir(link), "store")
	require.NoError(t, os.Mkdir(wrong, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(wrong, "active.lua"), nil, 0600))
	_, err = ImportPlugins(out, archives, link+"/../store", hash)
	require.Error(t, err)
	require.NoDirExists(t, filepath.Join(wrong, "packages"))
	var first string
	_, err = importPlugins(out, archives, dest, hash, func(src, d, dir string) (string, error) {
		if first != "" {
			return "", errors.New("disk full")
		}
		first = filepath.Join(dir, "packages", d)
		return packagefs.Install(src, d, dir)
	})
	require.ErrorContains(t, err, "1 of 2")
	before, err := os.Stat(first)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dest, "packages", ".pack-interrupted"), []byte("partial"), 0o400))
	selection, err := ImportPlugins(out, archives, dest, hash)
	require.NoError(t, err)
	require.Len(t, selection.Instances, 4)
	after, err := os.Stat(first)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after))
	for _, d := range []string{digest, next} {
		_, err = packagefs.Rollback(dest, d)
		require.NoError(t, err)
	}
}
