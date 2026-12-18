package configload

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestLegacyV1ConfigAndDescriptors(t *testing.T) {
	dir, err := filepath.Abs("testdata")
	require.NoError(t, err)
	path := filepath.Join(dir, "legacy_v1.yaml")
	cfg, plugins, err := (Loader{PluginsDir: dir}).LoadPlugins(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(plugins.Close)

	input, err := os.ReadFile(path)
	require.NoError(t, err)
	var original struct{ Plugins map[string]any }
	require.NoError(t, yaml.Unmarshal(input, &original))
	want, err := yaml.Marshal(original.Plugins)
	require.NoError(t, err)
	got, err := yaml.Marshal(cfg.Plugins)
	require.NoError(t, err)
	require.YAMLEq(t, string(want), string(got))

	descriptors := make(map[string]pluginwire.Descriptor)
	for key, plugin := range plugins {
		descriptors[key] = plugin.Descriptor
	}
	want, err = os.ReadFile(filepath.Join(dir, "legacy_v1_descriptors.json"))
	require.NoError(t, err)
	got, err = json.Marshal(descriptors)
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(got))
}
