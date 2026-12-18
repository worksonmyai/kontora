package configload

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/bundled"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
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
func (l Loader) LoadPlugins(ctx context.Context, path string) (*config.Config, Plugins, error) {
	plugins := make(Plugins)
	cfg, err := config.Load(path, config.WithCatalogResolver(l.resolver(ctx, plugins)))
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
		describe := l.Describe
		if describe == nil {
			describe = func(ctx context.Context, name, path string) (pluginwire.Descriptor, error) {
				plugin, err := LoadConfigured(ctx, name, path, snapshot.Plugins[name], lua.Options{StateDir: pluginStateDir(snapshot.PluginsDir, name)})
				if err != nil {
					return pluginwire.Descriptor{}, err
				}
				if plugins == nil {
					_ = plugin.Runtime.Close(context.Background())
				} else {
					plugins[name] = plugin
				}
				return plugin.Descriptor, nil
			}
		}
		return scripts.Describe(ctx, describe)
	}
}

// HostVersion is set once by the executable, before loading any config.
var HostVersion = "dev"

func LoadConfigured(ctx context.Context, name, path string, entry config.Plugin, opts lua.Options) (LoadedPlugin, error) {
	if entry.Package == "" {
		return LoadScriptWithOptions(ctx, name, path, opts)
	}
	snapshot, err := packagefs.Load(path)
	if err != nil {
		return LoadedPlugin{}, err
	}
	opts.Name, opts.SourcePath = name, path
	runtime, desc, err := worker.Load(ctx, snapshot, opts, entry.Grants)
	if err != nil {
		return LoadedPlugin{}, err
	}
	if err := desc.CheckHost(HostVersion); err != nil {
		_ = runtime.Close(context.Background())
		return LoadedPlugin{}, err
	}
	return LoadedPlugin{Path: path, Descriptor: desc, Runtime: runtime}, nil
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
	return LoadedPlugin{Path: path, Descriptor: desc, Runtime: runtime}, nil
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

type remoteCatalog struct{}

func (remoteCatalog) PluginSettings(string) (*config.PluginSettings, error) { return nil, nil }
func (remoteCatalog) ChannelType(string) (*config.PluginChannelType, error) { return nil, nil }
func (remoteCatalog) ChannelTypes() []config.PluginChannelTypeInfo          { return nil }
func (remoteCatalog) WaitMode(string) (*config.PluginWaitMode, error)       { return nil, nil }
func (remoteCatalog) WaitModes() []config.PluginWaitModeInfo                { return nil }
func (remoteCatalog) ActionMode(string) (*config.PluginActionMode, error)   { return nil, nil }
func (remoteCatalog) ActionModes() []config.PluginActionModeInfo            { return nil }
