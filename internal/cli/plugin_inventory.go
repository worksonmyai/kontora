package cli

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
)

type PluginInventory struct {
	Archives  []packagefs.Archive `json:"archives"`
	Damaged   []string            `json:"damaged"`
	Instances []PluginDependency  `json:"instances"`
	Gaps      []string            `json:"incomplete,omitempty"`
	Unused    []string            `json:"unused_by_supplied_configs,omitempty"`
}

type PluginDependency struct {
	Config    string   `json:"config"`
	Name      string   `json:"name"`
	Source    string   `json:"source"`
	Digest    string   `json:"sha256,omitempty"`
	Libraries []string `json:"libraries"`
	Providers []string `json:"provider_bindings"`
	Siblings  []string `json:"siblings"`
	Consumers []string `json:"consumers"`
}

func InstalledPlugins(root string, paths []string) (PluginInventory, error) {
	var inv PluginInventory
	configs := map[string]*config.Config{}
	for _, path := range paths {
		cfg, err := configload.LoadPluginConfig(path)
		if err != nil {
			inv.Gaps = append(inv.Gaps, fmt.Sprintf("%s: %v", path, err))
			continue
		}
		if root == "" {
			root = cfg.PluginsDir
		}
		configs[path] = cfg
	}
	if root == "" {
		return inv, fmt.Errorf("need --plugins-dir or a readable --config: %v", inv.Gaps)
	}
	dir, err := config.DirectoryIdentity(root)
	if err != nil {
		return inv, err
	}
	inv.Archives, inv.Damaged, err = packagefs.Inventory(dir)
	if err != nil {
		return inv, err
	}
	used := map[string][]string{}
	for _, path := range slices.Sorted(maps.Keys(configs)) {
		cfg := configs[path]
		if same, err := config.SameDirectory(dir, cfg.PluginsDir); err != nil || !same {
			inv.Gaps = append(inv.Gaps, path+": plugins_dir differs or is unavailable")
		}
		for _, name := range slices.Sorted(maps.Keys(cfg.Plugins)) {
			p := cfg.Plugins[name]
			d := PluginDependency{Config: path, Name: name, Source: "legacy", Consumers: pluginConsumers(cfg, name)}
			for id := range p.Providers.HTTP {
				d.Providers = append(d.Providers, "http:"+id)
			}
			for id := range p.Providers.Exec {
				d.Providers = append(d.Providers, "exec:"+id)
			}
			slices.Sort(d.Providers)
			if err := d.matchArchive(cfg, inv.Archives); err != nil {
				inv.Gaps = append(inv.Gaps, fmt.Sprintf("%s:%s: %v", path, name, err))
				d.Source = "unavailable"
			} else if d.Digest != "" {
				used[d.Digest] = append(used[d.Digest], path+":"+name)
			}
			inv.Instances = append(inv.Instances, d)
		}
	}
	for i, d := range inv.Instances {
		for _, id := range used[d.Digest] {
			if id != d.Config+":"+d.Name {
				inv.Instances[i].Siblings = append(inv.Instances[i].Siblings, id)
			}
		}
	}
	if len(paths) > 0 && len(inv.Gaps) == 0 && len(inv.Damaged) == 0 {
		for _, a := range inv.Archives {
			if len(used[a.Digest]) == 0 {
				inv.Unused = append(inv.Unused, a.Digest)
			}
		}
	}
	return inv, nil
}

func (d *PluginDependency) matchArchive(cfg *config.Config, archives []packagefs.Archive) error {
	source, err := catalog.ConfiguredScriptPath(cfg, d.Name)
	if err != nil || source == "" {
		return err
	}
	packaged := cfg.Plugins[d.Name].Package != ""
	if packaged {
		source = filepath.Clean(source)
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	for _, a := range archives {
		if os.SameFile(info, a.Info) {
			d.Digest, d.Libraries = a.Digest, a.Libraries
			if packaged {
				d.Source = "installed"
			}
			return nil
		}
	}
	if !packaged {
		return nil
	}
	snapshot, err := packagefs.Load(source)
	if err != nil {
		return err
	}
	if strings.EqualFold(filepath.Base(filepath.Dir(source)), "packages") {
		return fmt.Errorf("archive outside verified store: %s", source)
	}
	d.Source, d.Libraries = "development", packagefs.Libraries(snapshot)
	return nil
}

func pluginConsumers(cfg *config.Config, name string) []string {
	var refs []string
	add := func(target, location string) {
		if strings.HasPrefix(target, name+"/") {
			refs = append(refs, location+": "+target)
		}
	}
	for key, p := range cfg.Pipelines {
		if p.Graph != nil {
			for alias, target := range p.Graph.TicketFields {
				add(target, "pipelines."+key+".ticket_fields."+alias)
			}
			for _, node := range p.Graph.Nodes {
				add(node.Mode, "pipelines."+key+"."+node.ID)
			}
		}
	}
	for key, ch := range cfg.Notifications.Channels {
		add(ch.Type, "notifications.channels."+key)
		if ch.Review != nil {
			add(ch.Review.Handler, "notifications.channels."+key+".review.handler")
		}
	}
	for key, s := range cfg.Stages {
		for alias, target := range s.PluginTools {
			add(target, "stages."+key+".plugin_tools."+alias)
		}
	}
	for owner, p := range cfg.Plugins {
		for topic, targets := range p.EventRoutes {
			for _, target := range targets {
				loc := "plugins." + owner + ".event_routes." + topic
				if owner == name {
					refs = append(refs, loc+": "+target)
				} else {
					add(target, loc)
				}
			}
		}
		for alias, target := range p.CollectionReads {
			add(target, "plugins."+owner+".collection_reads."+alias)
		}
		if owner == name {
			for endpoint := range p.Webhooks {
				refs = append(refs, "plugins."+owner+".webhooks."+endpoint)
			}
		}
	}
	slices.Sort(refs)
	return refs
}
