package cli

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type PluginSelection struct {
	Version   int              `json:"version"`
	Instances []SelectedPlugin `json:"instances"`
}

type SelectedPlugin struct {
	Name      string   `json:"name"`
	Digest    string   `json:"sha256,omitempty"`
	Manual    string   `json:"manual,omitempty"`
	Libraries []string `json:"libraries"`
	Providers []string `json:"provider_bindings"`
	Requires  []string `json:"requires"`
}

func ExportPlugins(path, output string) (string, error) {
	inv, err := InstalledPlugins("", []string{path})
	if err != nil {
		return "", err
	}
	if len(inv.Gaps) > 0 {
		return "", fmt.Errorf("incomplete inventory: %v", inv.Gaps)
	}
	cfg, err := configload.LoadPluginConfig(path)
	if err != nil {
		return "", err
	}
	selection := PluginSelection{Version: 1, Instances: []SelectedPlugin{}}
	for _, d := range inv.Instances {
		item := SelectedPlugin{Name: d.Name, Providers: d.Providers}
		if d.Source == "installed" {
			item.Digest = d.Digest
			item.Libraries = d.Libraries
		} else {
			item.Manual = d.Source
		}
		for _, targets := range cfg.Plugins[d.Name].EventRoutes {
			for _, target := range targets {
				name, _, _ := strings.Cut(target, "/")
				item.Requires = append(item.Requires, name)
			}
		}
		for _, target := range cfg.Plugins[d.Name].CollectionReads {
			name, _, _ := strings.Cut(target, "/")
			item.Requires = append(item.Requires, name)
		}
		slices.Sort(item.Requires)
		item.Requires = slices.Compact(item.Requires)
		selection.Instances = append(selection.Instances, item)
	}
	if _, err := selection.validate(); err != nil {
		return "", err
	}
	data, err := json.Marshal(selection)
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	tmp, err := saveConfigFile(output+".tmp-", data)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	if err := os.Link(tmp, output); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), syncPluginParent(output)
}

var selectionDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (s PluginSelection) validate() (map[string][]string, error) {
	if s.Version != 1 || s.Instances == nil {
		return nil, fmt.Errorf("expected version 1 plugin installation manifest with instances")
	}
	names := map[string]bool{}
	archives := map[string][]string{}
	for _, item := range s.Instances {
		if !config.ValidPluginKey(item.Name) || names[item.Name] {
			return nil, fmt.Errorf("invalid or duplicate instance name %q", item.Name)
		}
		names[item.Name] = true
		if err := pluginwire.CheckList("provider bindings", item.Providers, func(id string) bool {
			kind, name, _ := strings.Cut(id, ":")
			return (kind == "http" || kind == "exec") && pluginwire.ValidLocalID(name)
		}); err != nil {
			return nil, err
		}
		if item.Manual != "" {
			if (item.Manual != "legacy" && item.Manual != "development") || item.Digest != "" || len(item.Libraries) > 0 {
				return nil, fmt.Errorf("invalid manual setup for %s", item.Name)
			}
			continue
		}
		if !selectionDigest.MatchString(item.Digest) {
			return nil, fmt.Errorf("invalid digest for %s", item.Name)
		}
		if libs, ok := archives[item.Digest]; ok && !slices.Equal(libs, item.Libraries) {
			return nil, fmt.Errorf("conflicting libraries for %s", item.Digest)
		}
		archives[item.Digest] = item.Libraries
	}
	for _, item := range s.Instances {
		if err := pluginwire.CheckList(item.Name+" dependencies", item.Requires, func(name string) bool { return names[name] }); err != nil {
			return nil, err
		}
	}
	return archives, nil
}

func ImportPlugins(path, archivesDir, root, expected string) (PluginSelection, error) {
	return importPlugins(path, archivesDir, root, expected, packagefs.Install)
}

func importPlugins(path, archivesDir, root, expected string, install func(string, string, string) (string, error)) (PluginSelection, error) {
	var selection PluginSelection
	if archivesDir == "" || root == "" || !selectionDigest.MatchString(expected) {
		return selection, fmt.Errorf("require --archives-dir, --plugins-dir and trusted manifest --sha256")
	}
	for _, dir := range []string{root, archivesDir} {
		if err := checkPluginPath(dir); err != nil {
			return selection, err
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return selection, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != expected {
		return selection, fmt.Errorf("installation manifest digest mismatch")
	}
	if err := json.Unmarshal(data, &selection, json.RejectUnknownMembers(true)); err != nil {
		return selection, err
	}
	archives, err := selection.validate()
	if err != nil {
		return selection, err
	}
	digests := slices.Sorted(maps.Keys(archives))
	for _, digest := range digests {
		libs, err := packagefs.ArchiveLibraries(filepath.Join(archivesDir, digest), digest)
		if err != nil {
			return selection, err
		}
		if !slices.Equal(libs, archives[digest]) {
			return selection, fmt.Errorf("package %s library dependencies differ", digest)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return selection, err
	}
	for _, entry := range entries {
		if entry.Name() != "packages" || !entry.IsDir() {
			return selection, fmt.Errorf("import into a fresh, unwatched plugins directory")
		}
	}
	existing, damaged, err := packagefs.Inventory(root)
	if err != nil {
		return selection, err
	}
	for _, name := range damaged {
		// A crash can leave an unpublished temporary file. Install never reads or replaces it.
		info, err := os.Lstat(filepath.Join(root, "packages", name))
		if err != nil || !info.Mode().IsRegular() || !strings.HasPrefix(name, ".pack-") {
			return selection, fmt.Errorf("damaged destination entry: %s", name)
		}
	}
	for _, a := range existing {
		if _, ok := archives[a.Digest]; !ok {
			return selection, fmt.Errorf("destination contains unrelated package %s", a.Digest)
		}
	}
	for i, digest := range digests {
		if _, err := install(filepath.Join(archivesDir, digest), digest, root); err != nil {
			return selection, fmt.Errorf("import stopped after %d of %d archives; retry the same selection: %w", i, len(digests), err)
		}
	}
	return selection, nil
}
