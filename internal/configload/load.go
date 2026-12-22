package configload

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/bundled"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/plugin/worker"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func Load(path string) (*config.Config, error) {
	return Loader{}.Load(path)
}

func LoadReader(r io.Reader) (*config.Config, error) {
	return Loader{}.LoadReader(r)
}

type Loader struct {
	// WatchScripts receives the discovered disk paths before any script is opened.
	// It can receive partial results on discovery failure and is not called if the
	// config cannot be decoded or has no plugins.
	WatchScripts func(paths []string)
	Describe     catalog.DescribeFunc
	// PluginsDir pins relative script resolution and plugin state to the running
	// daemon's directory. Draft paths must still be resolvable on restart.
	PluginsDir string
}

type LoadedPlugin struct {
	Path       string
	Descriptor pluginwire.Descriptor
	Runtime    pluginwire.Runtime
	// Keep the registry's identity and diagnostics tied to the policy the worker received.
	Grants    []string
	Providers pluginwire.ProviderPolicy
	// Collections resolves each local collection name against the whole config.
	Collections map[string]pluginwire.CollectionBinding
}

func (p LoadedPlugin) Spec(entry config.Plugin) registry.Spec {
	return registry.Spec{
		Path: p.Path, ConfiguredPath: entry.SourcePath(), With: entry.With,
		Grants: p.Grants, Providers: p.Providers, Descriptor: p.Descriptor, Runtime: p.Runtime,
		Datasets: entry.Datasets, CollectionReads: entry.CollectionReads, Collections: p.Collections,
	}
}

type Plugins map[string]LoadedPlugin

func (p Plugins) Close() {
	for _, plugin := range p {
		_ = plugin.Runtime.Close(context.Background())
	}
}

func (l Loader) Load(path string) (*config.Config, error) {
	return config.Load(path, config.WithCatalogResolver(l.resolver(context.Background(), nil)))
}

// LoadPlugins transfers the loaded runtimes to the caller on success.
func (l Loader) LoadPlugins(ctx context.Context, path string, options ...config.LoadOption) (*config.Config, Plugins, error) {
	plugins := make(Plugins)
	options = append(options, config.WithCatalogResolver(l.resolver(ctx, plugins)))
	cfg, err := config.Load(path, options...)
	if err != nil {
		plugins.Close()
		return nil, nil, err
	}
	return cfg, plugins, nil
}

func (l Loader) LoadReader(r io.Reader) (*config.Config, error) {
	return config.LoadReader(r, config.WithCatalogResolver(l.resolver(context.Background(), nil)))
}

func (l Loader) Validate(cfg *config.Config) error {
	return cfg.ValidateWithResolver(l.resolver(context.Background(), nil))
}

func (l Loader) resolver(ctx context.Context, plugins Plugins) config.CatalogResolver {
	return func(cfg *config.Config) (config.Catalog, error) {
		snapshot := *cfg
		if l.PluginsDir != "" {
			snapshot.PluginsDir = l.PluginsDir
		}
		scripts, err := catalog.DiscoverScripts(&snapshot)
		if l.WatchScripts != nil {
			l.WatchScripts(scripts.DiskPaths())
		}
		if err != nil {
			return nil, err
		}
		if snapshot.PluginsDir != cfg.PluginsDir {
			// The saved paths must also resolve on restart.
			if _, err := catalog.DiscoverScripts(cfg); err != nil {
				return nil, err
			}
		}
		descriptors := make(map[string]pluginwire.Descriptor, len(scripts))
		resolved, err := scripts.Describe(ctx, func(ctx context.Context, name, path string) (pluginwire.Descriptor, error) {
			opts := lua.Options{SourcePath: path, StateDir: pluginStateDir(snapshot.PluginsDir, name)}
			if l.Describe != nil {
				desc, err := l.Describe(ctx, name, path)
				if err != nil {
					return pluginwire.Descriptor{}, err
				}
				if err := validatePackageBindings(snapshot.Plugins[name], desc); err != nil {
					return pluginwire.Descriptor{}, err
				}
				descriptors[name] = desc
				return desc, checkPluginState(ctx, opts, desc)
			}
			plugin, err := LoadConfigured(ctx, name, path, snapshot.Plugins[name], opts)
			if err != nil {
				return pluginwire.Descriptor{}, err
			}
			if plugins == nil {
				_ = plugin.Runtime.Close(context.Background())
			} else {
				plugins[name] = plugin
			}
			descriptors[name] = plugin.Descriptor
			return plugin.Descriptor, nil
		})
		if err != nil {
			return nil, err
		}
		if err := validateEventRoutes(snapshot.Plugins, descriptors); err != nil {
			return nil, err
		}
		collections, err := resolveCollections(snapshot.Plugins, descriptors)
		if err != nil {
			return nil, err
		}
		for name, plugin := range plugins {
			plugin.Collections = collections[name]
			plugins[name] = plugin
		}
		return resolved, nil
	}
}

// HostVersion is set once by the executable, before loading any config.
var HostVersion = "dev"

// LoadConfigured checks named installations against their operator bindings.
// Local author tools pass an empty name and have no live provider bindings.
func LoadConfigured(ctx context.Context, name, path string, entry config.Plugin, opts lua.Options) (LoadedPlugin, error) {
	// Only the offline test runner supplies grants for a nameless source. Its
	// named calls go to fixture transcripts, never to live providers.
	configured := name != "" || !entry.Providers.Empty() || entry.EventRoutes != nil || entry.Webhooks != nil ||
		entry.Datasets != nil || entry.CollectionReads != nil ||
		len(entry.Grants) != 0 && opts.FixtureClock == nil
	if configured {
		if err := entry.NormalizeSource(); err != nil {
			return LoadedPlugin{}, err
		}
	}
	opts.Providers = entry.Providers
	if entry.Package == "" {
		return LoadScriptWithOptions(ctx, name, path, opts)
	}
	snapshot, release, err := packagefs.LoadLeased(path)
	if err != nil {
		return LoadedPlugin{}, err
	}
	opts.Name, opts.SourcePath = name, path
	if len(opts.Providers.HTTP) > 0 && opts.Credential == nil {
		lookup := opts.LookupEnv
		if lookup == nil {
			lookup = os.Getenv
		}
		opts.Credential = func(key string) (string, error) { return lookup(key), nil }
	}
	grants := entry.RuntimeGrants()
	workerPlugin, desc, err := worker.Load(ctx, snapshot, opts, grants)
	if err != nil {
		if release != nil {
			release()
		}
		return LoadedPlugin{}, err
	}
	var runtime pluginwire.Runtime = workerPlugin
	if release != nil {
		runtime = &leasedRuntime{Plugin: workerPlugin, release: release}
	}
	err = desc.CheckHost(HostVersion)
	if err == nil && configured {
		err = validatePackageBindings(entry, desc)
	}
	if err == nil {
		err = checkPluginState(ctx, opts, desc)
	}
	if err != nil {
		_ = runtime.Close(context.Background())
		return LoadedPlugin{}, err
	}
	plugin := LoadedPlugin{Path: path, Descriptor: desc, Runtime: runtime, Grants: grants, Providers: entry.Providers}
	plugin.Descriptor.PackageIdentity = plugin.Spec(entry).PackageIdentity()
	return plugin, nil
}

// Retirement revokes the worker immediately, but the registry defers Close
// until outstanding calls finish. A timed-out Close must retain the lease.
type leasedRuntime struct {
	*worker.Plugin
	release func()
}

func (r *leasedRuntime) Close(ctx context.Context) error {
	if err := r.Plugin.Close(ctx); err != nil {
		return err
	}
	r.release()
	return nil
}

// LoadScript loads a disk script, or the bundled script named by name if path
// is empty. The caller chooses stateDir and owns the returned runtime on
// success, including closing it when done.
func LoadScript(ctx context.Context, name, path, stateDir string) (LoadedPlugin, error) {
	return LoadScriptWithOptions(ctx, name, path, lua.Options{StateDir: stateDir})
}

func LoadScriptWithOptions(ctx context.Context, name, path string, opts lua.Options) (LoadedPlugin, error) {
	var files fs.FS
	var file string
	if path == "" {
		var err error
		files, file, err = bundled.Lookup(name)
		if err != nil {
			return LoadedPlugin{}, err
		}
	} else {
		files, file = scriptFile(path), filepath.Base(path)
	}
	opts.Name, opts.SourcePath = name, path
	runtime, desc, err := lua.Load(ctx, files, file, opts)
	if err != nil {
		return LoadedPlugin{}, err
	}
	if err := checkPluginState(ctx, opts, desc); err != nil {
		_ = runtime.Close(context.Background())
		return LoadedPlugin{}, err
	}
	return LoadedPlugin{Path: path, Descriptor: desc, Runtime: runtime}, nil
}

// CheckPluginStates repeats the load-time checks just before publication, while
// the daemon excludes first writes by the previous generation.
func CheckPluginStates(ctx context.Context, pluginsDir string, specs map[string]registry.Spec) error {
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[name]
		opts := lua.Options{SourcePath: spec.Path, StateDir: pluginStateDir(pluginsDir, name)}
		if err := checkPluginState(ctx, opts, spec.Descriptor); err != nil {
			return &catalog.ScriptError{Name: name, Path: spec.Path, Err: err}
		}
	}
	return nil
}

func checkPluginState(ctx context.Context, opts lua.Options, desc pluginwire.Descriptor) error {
	if err := desc.ValidateStateVersion(); err != nil {
		return err
	}
	if opts.MemoryState != nil || opts.StateDir == "" {
		return nil
	}
	// A rollback to a legacy script must also match the instance's stored version.
	if err := lua.CheckStateVersion(ctx, opts.StateDir, desc.StateVersion); err != nil {
		// Legacy scripts can be keyed by their filename. The script itself
		// cannot contain state.json; leave actual state operations unchanged.
		if desc.APIVersion <= 1 && errors.Is(err, syscall.ENOTDIR) {
			dir, dirErr := os.Stat(opts.StateDir)
			source, sourceErr := os.Stat(opts.SourcePath)
			if dirErr == nil && sourceErr == nil && dir.Mode().IsRegular() && os.SameFile(dir, source) {
				return nil
			}
		}
		return fmt.Errorf("plugin state in %q: %w", opts.StateDir, err)
	}
	return nil
}

func pluginStateDir(pluginsDir, name string) string {
	sep := string(filepath.Separator)
	if strings.ContainsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("._-", r)
	}) {
		// Leading whitespace is invalid in plugin keys. Hex avoids case and Unicode normalization collisions.
		encoded := hex.EncodeToString([]byte(name))
		name = " state"
		for len(encoded) > 240 {
			name += sep + encoded[:240]
			encoded = encoded[240:]
		}
		name += sep + encoded
	}
	dir := config.ExpandTilde(pluginsDir)
	// Let the OS resolve symlink/.. just as it does for scripts.
	if dir != "" && !os.IsPathSeparator(dir[len(dir)-1]) {
		dir += sep
	}
	return dir + name
}

type scriptFile string

func (path scriptFile) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) || name != filepath.Base(string(path)) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	notRegular := func() error {
		return &fs.PathError{Op: "open", Path: string(path), Err: errors.New("plugin script must be a regular file")}
	}
	info, err := os.Stat(string(path))
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, notRegular()
	}
	// The path may now point to a different file. Do not block on a FIFO or read a special file.
	file, err := os.OpenFile(string(path), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err = file.Stat()
	if err == nil && info.Mode().IsRegular() {
		return file, nil
	}
	_ = file.Close()
	if err != nil {
		return nil, err
	}
	return nil, notRegular()
}

// LoadRemoteDraft validates a remote edit without checking plugin descriptors.
// The daemon checks them before saving.
func LoadRemoteDraft(r io.Reader) (*config.Config, error) {
	return config.LoadReader(r, config.WithCatalogResolver(deferDescriptors))
}

// LoadPluginConfig loads and validates the config without opening scripts or
// checking their descriptors. It is for callers that inspect plugin entries
// individually and still need to report on broken scripts.
func LoadPluginConfig(path string) (*config.Config, error) {
	return config.Load(path, config.WithCatalogResolver(deferDescriptors))
}

// ResolveRecoveryFields completes the workflow contracts needed for offline
// fingerprint checks after LoadPluginConfig. Leave unrelated descriptors deferred:
// the package being disabled may itself be unloadable.
func ResolveRecoveryFields(cfg *config.Config) error {
	selected := *cfg
	selected.Plugins = make(map[string]config.Plugin)
	for _, pipeline := range cfg.Pipelines {
		if pipeline.Graph == nil {
			continue
		}
		for _, key := range pipeline.Graph.TicketFields {
			name, _, _ := strings.Cut(key, "/")
			selected.Plugins[name] = cfg.Plugins[name]
		}
	}
	if len(selected.Plugins) == 0 {
		return nil
	}
	resolve := catalog.Resolver(context.Background(), func(ctx context.Context, name, path string) (pluginwire.Descriptor, error) {
		plugin, err := LoadConfigured(ctx, name, path, selected.Plugins[name], lua.Options{StateDir: pluginStateDir(cfg.PluginsDir, name)})
		if err != nil {
			return pluginwire.Descriptor{}, err
		}
		return plugin.Descriptor, plugin.Runtime.Close(ctx)
	})
	fields, err := resolve(&selected)
	if err != nil {
		return err
	}
	return cfg.ValidateWithResolver(func(*config.Config) (config.Catalog, error) {
		return remoteCatalog{fields: fields}, nil
	})
}

// LoadForDoctor prefers descriptor errors over errors they can cause later in
// validation (for example, unreachable nodes). It returns a config alongside
// the error only if the config passes validation without descriptors.
func LoadForDoctor(path string, resolve config.CatalogResolver) (*config.Config, error) {
	var descriptorErr error
	cfg, err := config.Load(path, config.WithCatalogResolver(func(cfg *config.Config) (config.Catalog, error) {
		catalog, err := resolve(cfg)
		if err == nil {
			snapshot := *cfg
			err = snapshot.ValidateWithResolver(func(*config.Config) (config.Catalog, error) { return catalog, nil })
		}
		descriptorErr = err
		return deferDescriptors(cfg)
	}))
	if descriptorErr != nil {
		return cfg, descriptorErr
	}
	return cfg, err
}

// LoadDaemonConnection reads only the settings needed to connect to the local
// daemon, so commands can inspect running state while the draft is invalid.
// Apply process-wide board overrides with Config.ApplyEnvOverrides before
// verifying the board; daemon-only token overrides are not client credentials.
func LoadDaemonConnection(path string) (*config.Config, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", config.ErrNotFound, path)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return config.ReadDaemonConnection(f)
}

func deferDescriptors(*config.Config) (config.Catalog, error) { return remoteCatalog{}, nil }

type remoteCatalog struct{ fields config.Catalog }

func (remoteCatalog) PluginSettings(string) (*config.PluginSettings, error) { return nil, nil }
func (remoteCatalog) ChannelType(string) (*config.PluginChannelType, error) { return nil, nil }
func (remoteCatalog) ChannelTypes() []config.PluginChannelTypeInfo          { return nil }
func (remoteCatalog) WaitMode(string) (*config.PluginWaitMode, error)       { return nil, nil }
func (remoteCatalog) WaitModes() []config.PluginWaitModeInfo                { return nil }
func (remoteCatalog) ActionMode(string) (*config.PluginActionMode, error)   { return nil, nil }
func (remoteCatalog) ActionModes() []config.PluginActionModeInfo            { return nil }
func (remoteCatalog) Tool(string) (*config.PluginTool, error)               { return nil, nil }
func (remoteCatalog) TelegramHandler(string) (*pluginwire.TelegramHandlerDescriptor, error) {
	return nil, nil
}
func (c remoteCatalog) TicketFields() pluginwire.TicketFieldCatalog {
	if c.fields == nil {
		return nil
	}
	return c.fields.TicketFields()
}
