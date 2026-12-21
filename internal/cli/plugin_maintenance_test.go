package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
)

func TestPluginMaintenance(t *testing.T) {
	t.Setenv(config.TicketsDirEnvVar, "")
	t.Setenv(config.LegacyTicketsDirEnvVar, "")
	root, path, digest, _ := inventoryFixture(t)
	original, err := os.ReadFile(path)
	require.NoError(t, err)
	second := path + ".second"
	require.NoError(t, os.WriteFile(second, original, 0600))
	m := PluginMaintenance{PluginsDir: root, Configs: []string{path, second}, Recovery: func(*config.Config, string, string) ([]string, error) { return nil, nil }}
	backup, err := m.Disable("forge")
	require.NoError(t, err)
	require.Empty(t, backup)
	m.Apply = true
	require.NoError(t, withDaemonLock(config.DaemonLockPathForConfig(path), func(active bool) error {
		require.False(t, active)
		_, err := m.Disable("forge")
		require.ErrorContains(t, err, "stop daemon")
		return nil
	}))
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(root, link))
	alias := m
	alias.Apply = false
	alias.Configs = []string{link + "/../config.yaml"}
	require.NoError(t, withDaemonLock(config.DaemonLockPathForConfig(path), func(active bool) error {
		require.False(t, active)
		_, err := alias.Disable("forge")
		require.Error(t, err)
		return nil
	}))
	checked := m.Recovery
	m.Recovery = func(*config.Config, string, string) ([]string, error) { return []string{"ticket-1"}, nil }
	_, err = m.Disable("forge")
	require.ErrorContains(t, err, "ticket-1")
	m.Recovery = checked
	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, contents)
	backup, err = m.Disable("forge")
	require.NoError(t, err)
	info, err := os.Stat(backup)
	require.NoError(t, err)
	require.Zero(t, info.Mode().Perm()&0077)
	saved, err := os.ReadFile(backup)
	require.NoError(t, err)
	require.Equal(t, original, saved)
	m.Exclusive = true
	m.Backup = path + ".tar"
	require.ErrorContains(t, m.Uninstall(digest), second)
	m.Configs = []string{second, path}
	_, err = m.Disable("forge")
	require.NoError(t, err)
	state := filepath.Join(root, "receipt")
	require.NoError(t, os.WriteFile(state, original, 0600))
	require.NoError(t, m.Uninstall(digest))
	require.NoFileExists(t, filepath.Join(root, "packages", digest))
	_, err = packagefs.Install(m.Backup, digest, root)
	require.NoError(t, err)
	require.NoError(t, os.Rename(backup, path))
	inv, err := InstalledPlugins(root, m.Configs)
	require.NoError(t, err)
	require.Len(t, inv.Instances, 1)
	require.Equal(t, digest, inv.Instances[0].Digest)
	got, err := os.ReadFile(state)
	require.NoError(t, err)
	require.Equal(t, original, got)
}

func TestPluginMaintenanceResolvesWorkflowFields(t *testing.T) {
	t.Setenv(config.TicketsDirEnvVar, "")
	t.Setenv(config.LegacyTicketsDirEnvVar, "")
	root, path, _, _ := inventoryFixture(t) // forge errors if loaded.
	base, err := os.ReadFile(path)
	require.NoError(t, err)
	provider := writePackageScript(t, `return k.plugin {api_version=2, name="provider", version="1.0",
  required_features={"ticket_fields"}, ticket_fields={{name="priority", type="string", label="Priority"}}}`)
	data := string(base) + `  triage: {package: ` + filepath.Dir(provider) + `}
stages:
  assess: {prompt: Assess}
pipelines:
  work:
    version: 2
    ticket_fields: {urgency: triage/priority}
    entry: assess
    nodes:
      - {id: assess, type: agent, stage: assess, agent: claude}
      - {id: done, type: end, status: done}
    edges:
      - {from: {node: assess, port: complete}, to: done}
`
	require.NoError(t, os.WriteFile(path, []byte(data), 0600))
	inspections := 0
	m := PluginMaintenance{PluginsDir: root, Configs: []string{path}, Recovery: func(cfg *config.Config, _, _ string) ([]string, error) {
		inspections++
		schema := cfg.Pipelines["work"].Graph.FieldSchemas["urgency"]
		require.Equal(t, "priority", schema.Name)
		require.Equal(t, "provider", schema.Identity)
		return nil, nil
	}}
	_, err = m.Disable("forge")
	require.NoError(t, err)
	require.Equal(t, 1, inspections)

	bad := strings.Replace(data, "triage/priority", "triage/missing", 1)
	require.NoError(t, os.WriteFile(path, []byte(bad), 0600))
	_, err = m.Disable("forge")
	require.ErrorContains(t, err, "unknown ticket field")
	require.Equal(t, 1, inspections)
}

func TestPluginDisableUnsafeEdit(t *testing.T) {
	for _, input := range []string{
		"plugins: {forge: &shared {package: a.lua}, another: *shared}",
		"plugins: {forge: {<<: {package: a.lua}}}",
		"plugins:\r  forge: {package: a.lua}\r  other: {}\r",
		"plugins:\u0085  forge: {package: a.lua}\u0085  other: {}",
	} {
		_, err := removePluginEntry([]byte(input), "forge")
		require.ErrorContains(t, err, "YAML")
	}
}
