package config

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type SecondaryTicketsDir struct {
	Path  string `yaml:"path"`
	Name  string `yaml:"name,omitempty"`
	Color string `yaml:"color,omitempty"`
}

func (d *SecondaryTicketsDir) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode && value.ShortTag() == "!!str" {
		*d = SecondaryTicketsDir{Path: value.Value}
		return nil
	}
	if value.Kind != yaml.MappingNode || value.ShortTag() != "!!map" {
		return fmt.Errorf("line %d: expected a secondary ticket folder path or mapping", value.Line)
	}
	var fields map[string]yaml.Node
	if err := value.Decode(&fields); err != nil {
		return err
	}
	for key, field := range fields {
		if key != "path" && key != "name" && key != "color" {
			return fmt.Errorf("line %d: field %s not found in secondary_tickets_dirs entry", field.Line, key)
		}
	}
	path, ok := secondaryYAMLString(fields["path"])
	if !ok {
		return fmt.Errorf("line %d: secondary ticket folder path must be a string", value.Line)
	}
	var name string
	if field, present := fields["name"]; present {
		name, ok = secondaryYAMLString(field)
		if !ok {
			return fmt.Errorf("line %d: secondary ticket folder name must be a string", field.Line)
		}
		if !validSecondaryName(name) {
			return fmt.Errorf("line %d: secondary_tickets_dirs name must not be blank or contain a newline", field.Line)
		}
	}
	var color string
	if field, present := fields["color"]; present {
		color, ok = secondaryYAMLString(field)
		if !ok {
			return fmt.Errorf("line %d: secondary ticket folder color must be a string", field.Line)
		}
		if err := validateInstanceColor(color); err != nil {
			return fmt.Errorf("line %d: secondary_tickets_dirs color: %w", field.Line, err)
		}
	}
	*d = SecondaryTicketsDir{Path: path, Name: name, Color: color}
	return nil
}

func secondaryYAMLString(field yaml.Node) (string, bool) {
	if field.Kind == yaml.AliasNode {
		field = *field.Alias
	}
	return field.Value, field.Kind == yaml.ScalarNode && field.ShortTag() == "!!str"
}

func validSecondaryName(name string) bool {
	return strings.TrimSpace(name) != "" && !strings.ContainsAny(name, "\r\n\v\f\u0085\u2028\u2029")
}

func validateInstanceColor(color string) error {
	switch color {
	case "", "indigo", "cyan", "amber", "green", "rose", "mauve":
		return nil
	default:
		return fmt.Errorf("%q must be one of indigo, cyan, amber, green, rose, mauve", color)
	}
}

func (d SecondaryTicketsDir) MarshalYAML() (any, error) {
	if d.Name == "" && d.Color == "" {
		return d.Path, nil
	}
	type plain SecondaryTicketsDir
	return plain(d), nil
}

type TicketSource struct {
	ID, Path, Name, Color string
}

// SecondarySources resolves and validates sources after environment and command-line overrides.
// LoadReader cannot check aliases because an override can change the primary directory.
// Missing or unreadable directories remain configured; callers must report their availability.
func (c *Config) SecondarySources() ([]TicketSource, error) {
	if len(c.SecondaryTicketsDirs) == 0 {
		return nil, nil
	}
	primary, err := sourceDirectoryIdentity(c.TicketsDir)
	if err != nil {
		return nil, fmt.Errorf("tickets_dir: %w", err)
	}
	primaryInfo, _ := os.Stat(primary)
	var identities []string
	var indices []int
	var sources []TicketSource
	for i, entry := range c.SecondaryTicketsDirs {
		if entry.Name != "" && !validSecondaryName(entry.Name) {
			return nil, fmt.Errorf("secondary_tickets_dirs[%d]: name must not be blank or contain a newline", i)
		}
		if err := validateInstanceColor(entry.Color); err != nil {
			return nil, fmt.Errorf("secondary_tickets_dirs[%d] color: %w", i, err)
		}
		identity, err := sourceDirectoryIdentity(entry.Path)
		if err != nil {
			return nil, fmt.Errorf("secondary_tickets_dirs[%d]: %w", i, err)
		}
		info, _ := os.Stat(identity)
		if identity == primary || (info != nil && primaryInfo != nil && os.SameFile(info, primaryInfo)) {
			continue
		}
		for j, previous := range identities {
			previousInfo, _ := os.Stat(previous)
			if identity != previous && (info == nil || previousInfo == nil || !os.SameFile(info, previousInfo)) {
				continue
			}
			return nil, fmt.Errorf("secondary_tickets_dirs[%d]: %q aliases secondary_tickets_dirs[%d]", i, entry.Path, indices[j])
		}
		identities = append(identities, identity)
		indices = append(indices, i)
		hash := sha256.Sum256([]byte(identity))
		sources = append(sources, TicketSource{ID: fmt.Sprintf("secondary-%x", hash), Path: identity, Name: strings.TrimSpace(entry.Name), Color: entry.Color})
	}
	return sources, nil
}

func sourceDirectoryIdentity(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("directory path is empty")
	}
	absolute := ExpandTilde(path)
	if !filepath.IsAbs(absolute) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// Preserve symlink/.. traversal until DirectoryIdentity resolves existing directories.
		absolute = wd + string(filepath.Separator) + absolute
	}
	return resolveSourceDirectory(absolute, 0), nil
}

func resolveSourceDirectory(path string, links int) string {
	if identity, err := DirectoryIdentity(path); err == nil {
		return identity
	}
	if links >= 40 {
		return filepath.Clean(path)
	}
	trimmed := strings.TrimRight(path, string(filepath.Separator))
	if target, err := os.Readlink(trimmed); err == nil {
		if !filepath.IsAbs(target) {
			parent, _ := filepath.Split(trimmed)
			target = parent + target
		}
		return resolveSourceDirectory(target, links+1)
	}
	// Resolve accessible ancestors without creating unavailable directories.
	parent, base := filepath.Split(trimmed)
	if base == "" {
		return filepath.Clean(path)
	}
	return filepath.Join(resolveSourceDirectory(parent, links), base)
}
