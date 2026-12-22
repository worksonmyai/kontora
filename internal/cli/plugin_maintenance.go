package cli

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/jobs"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
)

type PluginMaintenance struct {
	Configs    []string
	PluginsDir string
	Backup     string
	Apply      bool
	Exclusive  bool
	Recovery   func(*config.Config, string, string) ([]string, error)
}

// filepath.Join would discard a symlink before the OS resolves its parent.
func checkPluginPath(path string) error {
	named := false
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		switch part {
		case "", ".":
		case "..":
			if named {
				return fmt.Errorf("use a path without embedded .. components: %s", path)
			}
		default:
			named = true
		}
	}
	return nil
}

func (m PluginMaintenance) locked(run func(PluginMaintenance, PluginInventory, map[string][]byte, []string) error) error {
	if len(m.Configs) == 0 {
		return fmt.Errorf("supply every --config sharing the store")
	}
	locks := map[string]bool{}
	// Resolve each parent once. Inventory, review and publication must use
	// the same directory as the lock even if a caller's symlink changes.
	m.Configs = slices.Clone(m.Configs)
	for i, path := range m.Configs {
		if err := checkPluginPath(path); err != nil {
			return err
		}
		dir, err := config.DirectoryIdentity(filepath.Dir(path))
		if err != nil {
			return err
		}
		_, name := filepath.Split(path)
		path = filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("expected regular config: %s", path)
		}
		m.Configs[i] = path
		locks[config.DaemonLockPathForConfig(path)] = true
	}
	lockPaths := slices.Sorted(maps.Keys(locks))
	var acquire func([]string) error
	acquire = func(paths []string) error {
		if len(paths) > 0 {
			return withDaemonLock(paths[0], func(active bool) error {
				if active {
					return fmt.Errorf("stop daemon holding %s", paths[0])
				}
				return acquire(paths[1:])
			})
		}
		originals := map[string][]byte{}
		for _, path := range m.Configs {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			originals[path] = data
		}
		inv, err := InstalledPlugins(m.PluginsDir, m.Configs)
		if err != nil {
			return err
		}
		if len(inv.Gaps) > 0 || len(inv.Damaged) > 0 {
			return fmt.Errorf("incomplete inventory: %v; damaged: %v", inv.Gaps, inv.Damaged)
		}
		return run(m, inv, originals, lockPaths)
	}
	return acquire(lockPaths)
}

func unchangedConfigs(originals map[string][]byte) error {
	for path, before := range originals {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("config changed during maintenance: %s is no longer a regular file", path)
		}
		now, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(now, before) {
			return fmt.Errorf("config changed during maintenance: %s", path)
		}
	}
	return nil
}

func (m PluginMaintenance) Uninstall(digest string) error {
	if m.PluginsDir == "" {
		return fmt.Errorf("--plugins-dir is required")
	}
	if m.Apply && (!m.Exclusive || m.Backup == "") {
		return fmt.Errorf("uninstall requires --exclusive and --backup outside the store")
	}
	return m.locked(func(m PluginMaintenance, inv PluginInventory, originals map[string][]byte, lockPaths []string) error {
		for _, d := range inv.Instances {
			if strings.EqualFold(d.Digest, digest) {
				return fmt.Errorf("archive referenced by %s:%s", d.Config, d.Name)
			}
		}
		// A manual config edit can remove the last reference without resolving
		// jobs, including those for a board the daemon no longer serves.
		for _, lock := range lockPaths {
			blockers, err := jobs.Blockers(lock, "", strings.ToLower(digest))
			if err != nil {
				return fmt.Errorf("inspect plugin jobs for %s: %w", lock, err)
			}
			if len(blockers) != 0 {
				return fmt.Errorf("archive has outstanding work for %s: %s", lock, strings.Join(blockers, ", "))
			}
		}
		if err := unchangedConfigs(originals); err != nil {
			return err
		}
		root, err := config.DirectoryIdentity(m.PluginsDir)
		if err != nil {
			return err
		}
		backup := ""
		if m.Apply {
			backup = m.Backup
		}
		return packagefs.Uninstall(root, digest, backup)
	})
}

func (m PluginMaintenance) Disable(name string) (string, error) {
	var backup string
	err := m.locked(func(m PluginMaintenance, inv PluginInventory, originals map[string][]byte, _ []string) error {
		path := m.Configs[0]
		cfg, err := configload.LoadPluginConfig(path)
		if err != nil {
			return err
		}
		if cfg.Plugins[name].Package == "" {
			return fmt.Errorf("%s is not a configured API 2 package", name)
		}
		var consumers error
		for _, d := range inv.Instances {
			if d.Config == path && d.Name == name && len(d.Consumers) > 0 {
				consumers = fmt.Errorf("%s has consumers: %s", name, strings.Join(d.Consumers, ", "))
			}
		}
		board := cfg.TicketsDir
		if env := cfg.ApplyEnvOverrides(); env != "" {
			if same, err := config.SameDirectory(board, cfg.TicketsDir); err != nil || !same {
				return fmt.Errorf("%s overrides the configured board; verify tickets_dir and unset the override", env)
			}
		}
		if m.Recovery == nil {
			return fmt.Errorf("recovery inspection unavailable")
		}
		if err := configload.ResolveRecoveryFields(cfg); err != nil {
			return errors.Join(consumers, err)
		}
		blockers, err := m.Recovery(cfg, path, name)
		if len(blockers) > 0 {
			err = errors.Join(err, fmt.Errorf("%s has outstanding work: %s", name, strings.Join(blockers, ", ")))
		}
		if err := errors.Join(consumers, err); err != nil {
			return err
		}
		candidate, err := removePluginEntry(originals[path], name)
		if err != nil {
			return err
		}
		backup, err = m.replaceConfig(originals, candidate)
		return err
	})
	return backup, err
}

// replaceConfig publishes only while the caller holds the maintenance locks.
func (m PluginMaintenance) replaceConfig(originals map[string][]byte, candidate []byte) (string, error) {
	if !m.Apply {
		return "", unchangedConfigs(originals)
	}
	path := m.Configs[0]
	backup, err := saveConfigFile(path+".backup-", originals[path])
	if err != nil {
		return "", err
	}
	tmp, err := saveConfigFile(path+".new-", candidate)
	if err != nil {
		return backup, err
	}
	defer os.Remove(tmp)
	if err := unchangedConfigs(originals); err != nil {
		return backup, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return backup, err
	}
	return backup, syncPluginParent(path)
}

func saveConfigFile(prefix string, data []byte) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(prefix), filepath.Base(prefix)+"*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = syncPluginParent(f.Name())
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func syncPluginParent(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func removePluginEntry(data []byte, name string) ([]byte, error) {
	if bytes.ContainsAny(data, "\u0085\u2028\u2029") || bytes.Count(data, []byte("\r")) != bytes.Count(data, []byte("\r\n")) {
		return nil, fmt.Errorf("cannot disable with YAML line breaks other than LF or CRLF")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if ambiguousPluginYAML(&doc) {
		return nil, fmt.Errorf("cannot disable with YAML anchors, aliases or merges")
	}
	root := doc.Content[0]
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value != "plugins" {
			continue
		}
		plugins := root.Content[i+1]
		for j := 0; j < len(plugins.Content); j += 2 {
			if plugins.Content[j].Value != name {
				continue
			}
			candidate, err := withoutPlugin(data, &doc, i, j)
			if err != nil {
				return nil, err
			}
			cfg, err := configload.LoadRemoteDraft(bytes.NewReader(candidate))
			if err != nil {
				return nil, err
			}
			if _, ok := cfg.Plugins[name]; ok {
				return nil, fmt.Errorf("plugin %q still configured", name)
			}
			return candidate, nil
		}
	}
	return nil, fmt.Errorf("missing explicit plugins.%s entry", name)
}

func withoutPlugin(data []byte, doc *yaml.Node, i, j int) ([]byte, error) {
	root := doc.Content[0]
	plugins := root.Content[i+1]
	start := plugins.Content[j].Line
	lines := bytes.SplitAfter(data, []byte("\n"))
	end := len(lines) + 1
	if j+2 < len(plugins.Content) {
		end = plugins.Content[j+2].Line
	} else if i+2 < len(root.Content) {
		end = root.Content[i+2].Line
	}
	plugins.Content = slices.Delete(plugins.Content, j, j+2)
	if plugins.Style&yaml.FlowStyle != 0 {
		candidate, err := yaml.Marshal(doc)
		if err != nil {
			return nil, err
		}
		return checkedPluginEdit(doc, candidate)
	}
	if len(plugins.Content) == 0 {
		start = root.Content[i].Line
		root.Content = slices.Delete(root.Content, i, i+2)
	}
	if start < 1 || end <= start || end > len(lines)+1 {
		return nil, fmt.Errorf("cannot isolate YAML lines for plugin entry")
	}
	for end > start+1 {
		line := bytes.TrimSpace(lines[end-2])
		if len(line) > 0 && line[0] != '#' && string(line) != "..." {
			break
		}
		end--
	}
	return checkedPluginEdit(doc, bytes.Join(slices.Delete(lines, start-1, end-1), nil))
}

func checkedPluginEdit(doc *yaml.Node, candidate []byte) ([]byte, error) {
	var check yaml.Node
	if err := yaml.Unmarshal(candidate, &check); err != nil || !samePluginYAML(doc, &check) {
		return nil, fmt.Errorf("cannot isolate plugin entry safely")
	}
	return candidate, nil
}

func samePluginYAML(a, b *yaml.Node) bool {
	return a.Kind == b.Kind && a.Tag == b.Tag && a.Value == b.Value && slices.EqualFunc(a.Content, b.Content, samePluginYAML)
}

func ambiguousPluginYAML(n *yaml.Node) bool {
	return n.Anchor != "" || n.Kind == yaml.AliasNode || n.ShortTag() == "!!merge" || slices.ContainsFunc(n.Content, ambiguousPluginYAML)
}
