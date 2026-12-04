package configload

import (
	"context"
	"errors"
	"io"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func Load(path string) (*config.Config, error) {
	return Loader{}.Load(path)
}

func LoadReader(r io.Reader) (*config.Config, error) {
	return Loader{}.LoadReader(r)
}

type Loader struct {
	Describe catalog.DescribeFunc
	// On daemon saves and reloads, resolve relative script paths against the running plugins_dir until restart.
	PluginsDir string
}

func (l Loader) Load(path string) (*config.Config, error) {
	return config.Load(path, config.WithCatalogResolver(l.resolver()))
}

func (l Loader) LoadReader(r io.Reader) (*config.Config, error) {
	return config.LoadReader(r, config.WithCatalogResolver(l.resolver()))
}

func (l Loader) Validate(cfg *config.Config) error {
	return cfg.ValidateWithResolver(l.resolver())
}

func (l Loader) resolver() config.CatalogResolver {
	describe := l.Describe
	if describe == nil {
		describe = runtimeUnavailable
	}
	resolve := catalog.Resolver(context.Background(), describe)
	return func(cfg *config.Config) (config.Catalog, error) {
		if l.PluginsDir == "" || l.PluginsDir == cfg.PluginsDir {
			return resolve(cfg)
		}
		// The saved paths must resolve on restart, even though we describe the running scripts.
		if err := catalog.ValidatePaths(cfg); err != nil {
			return nil, err
		}
		snapshot := *cfg
		snapshot.PluginsDir = l.PluginsDir
		return resolve(&snapshot)
	}
}

func runtimeUnavailable(context.Context, string, string) (pluginwire.Descriptor, error) {
	return pluginwire.Descriptor{}, errors.New("plugin runtime not available")
}

// LoadRemoteDraft validates a remote edit without checking plugin descriptors.
// The daemon checks them before saving.
func LoadRemoteDraft(r io.Reader) (*config.Config, error) {
	return config.LoadReader(r, config.WithCatalogResolver(deferDescriptors))
}

func deferDescriptors(*config.Config) (config.Catalog, error) { return remoteCatalog{}, nil }

type remoteCatalog struct{}

func (remoteCatalog) PluginSettings(string) (*config.PluginSettings, error) { return nil, nil }
func (remoteCatalog) ChannelType(string) (*config.PluginChannelType, error) { return nil, nil }
func (remoteCatalog) WaitMode(string) (*config.PluginWaitMode, error)       { return nil, nil }
