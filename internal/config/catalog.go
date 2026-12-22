package config

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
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
	Tool(name string) (*PluginTool, error)
	TelegramHandler(name string) (*pluginwire.TelegramHandlerDescriptor, error)
	TicketFields() pluginwire.TicketFieldCatalog
}

type PluginTool struct {
	pluginwire.ToolDescriptor
	PackageIdentity string `yaml:"-" json:"-"`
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
	Fields          []PluginField
	Ports           []string
	Needs           []string
	Inputs          []string                       `json:"inputs,omitempty"`
	Produces        map[string]pluginwire.Contract `json:"produces,omitempty"`
	Accepts         map[string]pluginwire.Contract `json:"accepts,omitempty"`
	PackageIdentity string                         `yaml:"-" json:"-"`
	DefaultPoll     time.Duration
	MinPoll         time.Duration
}

type PluginWaitModeInfo struct {
	Mode        string                         `json:"mode"`
	Plugin      string                         `json:"plugin"`
	Fields      []PluginField                  `json:"fields"`
	Ports       []string                       `json:"ports"`
	Needs       []string                       `json:"needs,omitempty"`
	Inputs      []string                       `json:"inputs,omitempty"`
	Produces    map[string]pluginwire.Contract `json:"produces,omitempty"`
	Accepts     map[string]pluginwire.Contract `json:"accepts,omitempty"`
	DefaultPoll string                         `json:"default_poll"`
	MinPoll     string                         `json:"min_poll"`
}

type PluginActionMode struct {
	Fields          []PluginField
	Ports           []string
	Inputs          []string                       `json:"inputs,omitempty"`
	Produces        map[string]pluginwire.Contract `json:"produces,omitempty"`
	Accepts         map[string]pluginwire.Contract `json:"accepts,omitempty"`
	PackageIdentity string                         `yaml:"-" json:"-"`
}

type PluginActionModeInfo struct {
	Mode     string                         `json:"mode"`
	Plugin   string                         `json:"plugin"`
	Fields   []PluginField                  `json:"fields"`
	Ports    []string                       `json:"ports"`
	Inputs   []string                       `json:"inputs,omitempty"`
	Produces map[string]pluginwire.Contract `json:"produces,omitempty"`
	Accepts  map[string]pluginwire.Contract `json:"accepts,omitempty"`
}

type PluginWebViewInfo struct {
	Plugin string `json:"plugin"`
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Label  string `json:"label"`
}

type PluginField = pluginwire.Field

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
	resolve    CatalogResolver
	sourceHash *[32]byte
}

func WithSourceHash(hash *[32]byte) LoadOption {
	return func(opts *loadOptions) { opts.sourceHash = hash }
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

func ValidPluginKey(key string) bool {
	return key != "" && key != "." && key != ".." && strings.TrimSpace(key) == key && !strings.ContainsAny(key, "/\\\x00")
}

func (c *Config) ValidateWithResolver(resolve CatalogResolver) error {
	for _, key := range slices.Sorted(maps.Keys(c.Plugins)) {
		if !ValidPluginKey(key) {
			return fmt.Errorf("invalid key %q under plugins", key)
		}
		if path := c.Plugins[key].Path; path != "" && (filepath.Ext(path) != ".lua" || strings.ContainsRune(path, '\x00')) {
			return &PluginCandidateError{Name: key, Path: path, Err: fmt.Errorf("plugin %q: path must name a .lua file", key)}
		}
		if err := cmp.Or(c.validateEventTargets(key), c.validateCollectionTargets(key)); err != nil {
			return &PluginCandidateError{Name: key, Path: c.Plugins[key].SourcePath(), Err: fmt.Errorf("plugin %q: %w", key, err)}
		}
	}
	if resolve == nil {
		return c.Validate()
	}
	var catalog Catalog
	if len(c.Plugins) > 0 {
		var err error
		catalog, err = resolve(c)
		if err != nil {
			return err
		}
	}
	previous, fields := c.catalog, c.TicketFields
	c.catalog, c.TicketFields = catalog, nil
	if catalog != nil {
		c.TicketFields = catalog.TicketFields()
	}
	if err := c.Validate(); err != nil {
		c.catalog, c.TicketFields = previous, fields
		return err
	}
	return nil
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
