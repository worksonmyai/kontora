package config

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Catalog reports unknown names as errors. Loads that defer descriptor checks can return a nil descriptor without an error.
type Catalog interface {
	PluginSettings(key string) (*PluginSettings, error)
	ChannelType(name string) (*PluginChannelType, error)
	ChannelTypes() []PluginChannelTypeInfo
	WaitMode(name string) (*PluginWaitMode, error)
	WaitModes() []PluginWaitModeInfo
	ActionMode(name string) (*PluginActionMode, error)
	ActionModes() []PluginActionModeInfo
}

type PluginSettings struct {
	Fields []PluginField
}

type PluginChannelType struct {
	Fields []PluginField
	Secret bool
}

type PluginChannelTypeInfo struct {
	Type   string        `json:"type"`
	Plugin string        `json:"plugin"`
	Secret bool          `json:"secret"`
	Fields []PluginField `json:"fields"`
}

type PluginWaitMode struct {
	Fields      []PluginField
	Ports       []string
	Needs       []string
	DefaultPoll time.Duration
	MinPoll     time.Duration
}

type PluginWaitModeInfo struct {
	Mode        string        `json:"mode"`
	Plugin      string        `json:"plugin"`
	Fields      []PluginField `json:"fields"`
	Ports       []string      `json:"ports"`
	Needs       []string      `json:"needs,omitempty"`
	DefaultPoll string        `json:"default_poll"`
	MinPoll     string        `json:"min_poll"`
}

type PluginActionMode struct {
	Fields []PluginField
	Ports  []string
}

type PluginActionModeInfo struct {
	Mode   string        `json:"mode"`
	Plugin string        `json:"plugin"`
	Fields []PluginField `json:"fields"`
	Ports  []string      `json:"ports"`
}

type PluginWebViewInfo struct {
	Plugin string `json:"plugin"`
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Label  string `json:"label"`
}

type PluginField struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Required  bool     `json:"required,omitempty"`
	Enum      []string `json:"enum,omitempty"`
	Sensitive bool     `json:"sensitive,omitempty"`
}

type CatalogResolver func(*Config) (Catalog, error)

// PluginCandidateError identifies the plugin entry that failed validation.
// Path is the configured path, which may not resolve to a file.
type PluginCandidateError struct {
	Name string
	Path string
	Err  error
}

func (e *PluginCandidateError) Error() string { return e.Err.Error() }
func (e *PluginCandidateError) Unwrap() error { return e.Err }

type LoadOption func(*loadOptions)

type loadOptions struct {
	resolve CatalogResolver
}

func WithCatalogResolver(resolve CatalogResolver) LoadOption {
	return func(opts *loadOptions) { opts.resolve = resolve }
}

func (c *Config) PluginCatalog() Catalog { return c.catalog }

// PluginWebViews returns no views for drafts that skip plugin descriptor checks.
func (c *Config) PluginWebViews() []PluginWebViewInfo {
	if catalog, ok := c.catalog.(interface{ WebViews() []PluginWebViewInfo }); ok {
		return catalog.WebViews()
	}
	return []PluginWebViewInfo{}
}

func (c *Config) ValidateWithResolver(resolve CatalogResolver) error {
	for _, key := range slices.Sorted(maps.Keys(c.Plugins)) {
		if key == "" || key == "." || key == ".." || strings.TrimSpace(key) != key || strings.ContainsAny(key, "/\\\x00") {
			return fmt.Errorf("invalid key %q under plugins", key)
		}
		if path := c.Plugins[key].Path; path != "" && (filepath.Ext(path) != ".lua" || strings.ContainsRune(path, '\x00')) {
			return &PluginCandidateError{Name: key, Path: path, Err: fmt.Errorf("plugin %q: path must name a .lua file", key)}
		}
	}
	if len(c.Plugins) > 0 && resolve != nil {
		catalog, err := resolve(c)
		if err != nil {
			return err
		}
		c.catalog = catalog
	}
	return c.Validate()
}

var errPluginCatalogRequired = errors.New("plugin configuration requires a catalog resolver")

func (c *Config) checkPluginType(name string) error {
	key, kind, _ := strings.Cut(name, "/")
	if key == "" || kind == "" || strings.Contains(kind, "/") {
		return fmt.Errorf("invalid plugin type %q: expected <plugin-key>/<type>", name)
	}
	if _, ok := c.Plugins[key]; !ok {
		return fmt.Errorf("%q: plugin %q is not configured", name, key)
	}
	if c.catalog == nil {
		return fmt.Errorf("%q: %w", name, errPluginCatalogRequired)
	}
	return nil
}
