package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
)

func inventoryFixture(t *testing.T) (string, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "plugins")
	source := filepath.Join(dir, "plugin.lua")
	archive := filepath.Join(dir, "a.tar")
	require.NoError(t, os.WriteFile(source, []byte(`error("never load")`), 0600))
	digest, err := packagefs.Pack(source, archive)
	require.NoError(t, err)
	rel, err := packagefs.Install(archive, digest, root)
	require.NoError(t, err)
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, fmt.Appendf(nil, "agents: {claude: {binary: claude}}\ntickets_dir: %s\nplugins_dir: %s\nplugins:\n  forge: {package: %s}\n", dir, root, rel), 0600))
	return root, cfg, digest, archive
}

func TestPluginDependencyLocations(t *testing.T) {
	cfg := &config.Config{
		Pipelines: map[string]config.PipelineDefinition{"work": {Graph: &config.WorkflowGraph{
			TicketFields: map[string]string{"rating": "forge/score", "flag": "forge2/flag"},
			Nodes:        []config.WorkflowNode{{ID: "wait", Mode: "forge/checks"}, {ID: "another", Mode: "forge2/checks"}},
		}}},
		Stages:  map[string]config.Stage{"test": {PluginTools: map[string]string{"fetch": "forge/read"}}},
		Plugins: map[string]config.Plugin{"sender": {EventRoutes: map[string][]string{"build": {"forge/index", "forge2/index"}}}, "reader": {CollectionReads: map[string]string{"issues": "forge/issues", "other": "forge2/issues"}}, "forge": {CollectionReads: map[string]string{"own": "forge2/issues"}, Datasets: map[string]string{"issues": "work"}, Webhooks: map[string]config.PluginWebhook{"push": {Subscription: "index"}}}},
	}
	require.Equal(t, []string{"pipelines.work.ticket_fields.rating: forge/score", "pipelines.work.wait: forge/checks", "plugins.forge.webhooks.push", "plugins.reader.collection_reads.issues: forge/issues", "plugins.sender.event_routes.build: forge/index", "stages.test.plugin_tools.fetch: forge/read"}, pluginConsumers(cfg, "forge"))
}

func TestInstalledPluginInventory(t *testing.T) {
	root, cfg, digest, _ := inventoryFixture(t)
	alias := root + "-alias"
	require.NoError(t, os.Symlink(root, alias))
	other := cfg + ".other"
	require.NoError(t, os.WriteFile(other, fmt.Appendf(nil, "agents: {claude: {binary: claude}}\nplugins_dir: %s\nplugins:\n  second: {package: %s/packages/%s}\nnotifications: {channels: {test: {type: second/send}}}\n", alias, alias, digest), 0600))
	inv, err := InstalledPlugins("", []string{cfg, other})
	require.NoError(t, err)
	require.Empty(t, inv.Gaps)
	require.Len(t, inv.Instances, 2)
	require.Nil(t, inv.Archives[0].Version)
	require.Equal(t, []string{other + ":second"}, inv.Instances[0].Siblings)
	require.Equal(t, []string{"notifications.channels.test: second/send"}, inv.Instances[1].Consumers)
	require.NoError(t, os.Remove(filepath.Join(root, "packages", digest)))
	inv, err = InstalledPlugins(root, []string{cfg, other + "missing"})
	require.NoError(t, err)
	require.Len(t, inv.Gaps, 2)
	require.Empty(t, inv.Unused)
}
