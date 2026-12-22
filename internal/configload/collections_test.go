package configload

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const collectionConfig = `agents: {claude: {binary: claude}}
plugins_dir: /fake
plugins:
  tracker: {package: tracker, grants: ['records.write:issues'], datasets: {issues: work}}
  reader: {package: reader, grants: ['records.read:tickets'], collection_reads: {tickets: tracker/issues}}
`

func collectionDescriptors() map[string]pluginwire.Descriptor {
	status := pluginwire.Field{Name: "status", Type: "string"}
	return map[string]pluginwire.Descriptor{
		"tracker": {
			Name: "issue-tracker", APIVersion: 2, RequiredFeatures: []string{"collections"}, Permissions: []string{"records.write:issues"},
			Collections: []pluginwire.CollectionDescriptor{{
				ID: "issues", Version: 4, Fields: []pluginwire.Field{status, {Name: "internal", Type: "string"}},
				Exports: []pluginwire.Contract{{Version: 1, Fields: []pluginwire.Field{status}}},
			}, {ID: "unused", Version: 1, Fields: []pluginwire.Field{status}}},
		},
		"reader": {
			Name: "reader", APIVersion: 2, RequiredFeatures: []string{"collections"}, Permissions: []string{"records.read:tickets"},
			CollectionReads: map[string]pluginwire.Contract{"tickets": {Version: 1, Fields: []pluginwire.Field{status}}},
		},
	}
}

func collectionLoader(descriptors map[string]pluginwire.Descriptor) Loader {
	return Loader{Describe: func(_ context.Context, name, _ string) (pluginwire.Descriptor, error) { return descriptors[name], nil }}
}

func TestCollectionBindings(t *testing.T) {
	t.Run("resolved", func(t *testing.T) {
		cfg, err := collectionLoader(collectionDescriptors()).LoadReader(strings.NewReader(collectionConfig))
		require.NoError(t, err)
		got, err := resolveCollections(cfg.Plugins, collectionDescriptors())
		require.NoError(t, err)
		owned, imported := got["tracker"]["issues"], got["reader"]["tickets"]
		require.Len(t, got["tracker"], 1, "the unused collection has no dataset")
		require.Equal(t, owned.Stored, owned.Read)
		require.False(t, owned.Imported)
		require.Equal(t, []string{"tracker", "issue-tracker", "work", "issues"}, []string{imported.Owner, imported.Package, imported.Dataset, imported.Collection})
		require.True(t, imported.Imported)
		require.Equal(t, 1, imported.Read.Version)
		require.Equal(t, 4, imported.Stored.Version)
	})
	// These need no descriptors, so a remote draft must reject them too.
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"unknown owner", "tracker/issues", "other/issues", `plugin "other" is not configured`},
		{"self", "tracker/issues", "reader/issues", "cannot import its own"},
		{"no dataset", "tracker/issues", "tracker/builds", `has no datasets entry for "builds"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Replace(collectionConfig, tc.old, tc.replacement, 1)
			_, err := LoadRemoteDraft(strings.NewReader(text))
			require.ErrorContains(t, err, tc.want)
			_, err = collectionLoader(collectionDescriptors()).LoadReader(strings.NewReader(text))
			require.ErrorContains(t, err, tc.want)
		})
	}
	for _, tc := range []struct {
		name, plugin, want string
		change             func(map[string]pluginwire.Descriptor)
	}{
		{"undeclared collection", "tracker", "does not declare this collection", func(d map[string]pluginwire.Descriptor) {
			p := d["tracker"]
			p.Collections = p.Collections[1:]
			d["tracker"] = p
		}},
		{"undeclared alias", "reader", "does not declare this alias", func(d map[string]pluginwire.Descriptor) { delete(d["reader"].CollectionReads, "tickets") }},
		{"unrequested grant", "reader", "did not request records.read:tickets", func(d map[string]pluginwire.Descriptor) { d["reader"].Permissions[0] = "tickets.read" }},
		{"incompatible fields", "reader", "contract mismatch", func(d map[string]pluginwire.Descriptor) {
			d["reader"].CollectionReads["tickets"].Fields[0].Type = "int"
		}},
		{"private contract", "reader", "does not export contract version 4", func(d map[string]pluginwire.Descriptor) {
			d["reader"].CollectionReads["tickets"] = d["tracker"].Collections[0].Contract()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadRemoteDraft(strings.NewReader(collectionConfig))
			require.NoError(t, err, "a draft defers descriptor checks")
			d := collectionDescriptors()
			tc.change(d)
			err = collectionLoader(d).Validate(cfg)
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, tc.plugin)
			var candidate *config.PluginCandidateError
			if tc.want == "contract mismatch" {
				require.ErrorAs(t, err, &candidate)
				require.Equal(t, "reader", candidate.Name)
			}
		})
	}
}
