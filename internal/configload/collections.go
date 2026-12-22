package configload

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// A package can declare collections that the operator does not use. Only
// configured names need a dataset, a binding and grants.
func validateCollectionRequests(entry config.Plugin, desc pluginwire.Descriptor) error {
	for _, id := range slices.Sorted(maps.Keys(entry.Datasets)) {
		if _, ok := desc.Collection(id); !ok {
			return fmt.Errorf("datasets[%q]: package does not declare this collection", id)
		}
	}
	for _, alias := range slices.Sorted(maps.Keys(entry.CollectionReads)) {
		if _, ok := desc.CollectionReads[alias]; !ok {
			return fmt.Errorf("collection_reads[%q]: package does not declare this alias", alias)
		}
	}
	for _, grant := range entry.Grants {
		if strings.HasPrefix(grant, "records.") && !slices.Contains(desc.Permissions, grant) {
			return fmt.Errorf("package did not request %s", grant)
		}
	}
	return nil
}

// resolveCollections runs once per config load. Callbacks use the result
// without calling the owner's package.
func resolveCollections(entries map[string]config.Plugin, descriptors map[string]pluginwire.Descriptor) (map[string]map[string]pluginwire.CollectionBinding, error) {
	out := make(map[string]map[string]pluginwire.CollectionBinding)
	bind := func(name, local string, b pluginwire.CollectionBinding) {
		if out[name] == nil {
			out[name] = make(map[string]pluginwire.CollectionBinding)
		}
		out[name][local] = b
	}
	for name, entry := range entries {
		desc := descriptors[name]
		for id, dataset := range entry.Datasets {
			c, _ := desc.Collection(id)
			bind(name, id, pluginwire.CollectionBinding{
				Owner: name, Package: desc.Name, Dataset: dataset, Collection: id, Stored: c.Contract(), Read: c.Contract(),
			})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		entry := entries[name]
		for _, alias := range slices.Sorted(maps.Keys(entry.CollectionReads)) {
			target := entry.CollectionReads[alias]
			instance, id, _ := strings.Cut(target, "/")
			c, _ := descriptors[instance].Collection(id)
			read := descriptors[name].CollectionReads[alias]
			if err := c.Export(read); err != nil {
				return nil, &config.PluginCandidateError{
					Name: name, Path: entry.SourcePath(),
					Err: fmt.Errorf("plugin %q collection_reads[%q] to %q: %w", name, alias, target, err),
				}
			}
			b := out[instance][id]
			b.Read, b.Imported = read, true
			bind(name, alias, b)
		}
	}
	return out, nil
}
