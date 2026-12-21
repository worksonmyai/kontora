package daemon

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

func (d *Daemon) PutRawConfigIf(content, expected string) error {
	d.configMutationMu.Lock()
	defer d.configMutationMu.Unlock()
	_, err := d.replaceConfigSnapshot(content, &expected)
	return err
}

// PutThemePreference patches the current document rather than replacing it with a UI draft.
func (d *Daemon) PutThemePreference(theme string) (web.ThemeSnapshot, error) {
	if err := config.ValidateWebTheme(theme); err != nil {
		return web.ThemeSnapshot{}, fmt.Errorf("%w: %v", web.ErrInvalidConfig, err)
	}
	d.configMutationMu.Lock()
	defer d.configMutationMu.Unlock()
	_, before, _, err := d.configDocument()
	if err != nil {
		return web.ThemeSnapshot{}, err
	}
	after, err := themeYAML(before, theme)
	if err != nil {
		return web.ThemeSnapshot{}, fmt.Errorf("%w: %v", web.ErrInvalidConfig, err)
	}
	expected := string(before)
	cfg, err := d.replaceConfigSnapshot(string(after), &expected)
	if err != nil {
		return web.ThemeSnapshot{}, err
	}
	return web.ThemeSnapshot{Preference: cfg.Web.ThemePreference(), Revision: cfg.RuntimeRevision}, nil
}

func (d *Daemon) replaceConfigSnapshot(content string, expected *string) (*config.Config, error) {
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()
	return d.replaceConfigAndReload(content, expected, d.reloadConfigLocked)
}

// The caller holds configMutationMu and reloadMu through validation, writing,
// and reload so the candidate is compared with the same applied snapshot.
func (d *Daemon) replaceConfigAndReload(content string, expected *string, reload func() (*config.Config, error)) (*config.Config, error) {
	path, before, mode, err := d.configDocument()
	if err != nil {
		return nil, err
	}
	if expected != nil && *expected != string(before) {
		return nil, fmt.Errorf("%w: config changed; reload before saving", automation.ErrConflict)
	}
	if err := d.validateConfigDraft(content); err != nil {
		return nil, fmt.Errorf("%w: %w", web.ErrInvalidConfig, err)
	}
	// An operator can revoke a client's access on disk before restarting.
	// A draft that matches the running config must not restore that access.
	var disk struct {
		Servers []config.RemoteServer `yaml:"remote_servers"`
		Access  config.RemoteAccess   `yaml:"remote_access"`
	}
	if yaml.Unmarshal(before, &disk) == nil {
		if err := validateRemoteMutation(d.config(), &config.Config{RemoteServers: disk.Servers, RemoteAccess: disk.Access}); err != nil {
			return nil, fmt.Errorf("%w: %w", web.ErrInvalidConfig, err)
		}
	}
	currentPath, current, _, err := d.configDocument()
	if err != nil {
		return nil, err
	}
	if path != currentPath || !bytes.Equal(before, current) {
		return nil, fmt.Errorf("%w: config changed during save", automation.ErrConflict)
	}
	if err := durableConfigWrite(path, []byte(content), mode); err != nil {
		return nil, err
	}
	cfg, err := reload()
	if err != nil {
		return nil, &web.ConfigSavedReloadError{Err: err}
	}
	return cfg, nil
}

func (d *Daemon) configDocument() (string, []byte, os.FileMode, error) {
	if d.configPath == "" {
		return "", nil, 0, web.ErrConfigPathNotSet
	}
	path, err := filepath.EvalSymlinks(d.configPath)
	if err != nil {
		return "", nil, 0, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return "", nil, 0, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, 0, errors.New("config must be a regular file")
	}
	b, err := os.ReadFile(path)
	return path, b, info.Mode().Perm(), err
}

func (d *Daemon) validateConfigDraft(content string) error {
	if _, err := parseConfigYAML([]byte(content)); err != nil {
		return err
	}
	next, err := d.configLoader().LoadReader(strings.NewReader(content))
	if err != nil {
		return err
	}
	d.applyConfigOverrides(next)
	cur := d.config()
	if err := validateLivePipelineKinds(cur, next); err != nil {
		return err
	}
	if err := validateRemoteMutation(cur, next); err != nil {
		return err
	}
	if d.pocketIDConfigPath != "" || next.PocketIDConfigPath != "" {
		if err := d.validatePocketIDMutation(cur, next); err != nil {
			return err
		}
	}
	return d.reconcileBotProfiles(next, true)
}

func parseConfigYAML(b []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("config must contain one YAML document")
	}
	return &doc, nil
}

func durableConfigWrite(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".kontora-config-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func themeYAML(content []byte, theme string) ([]byte, error) {
	doc, err := parseConfigYAML(content)
	if err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode || doc.Content[0].Anchor != "" {
		return nil, errors.New("use a top-level YAML mapping without an anchor")
	}
	root := doc.Content[0]
	webKey, webNode, err := findThemeWebNode(root)
	if err != nil {
		return nil, err
	}
	var patched []byte
	if webNode == nil {
		newline := themeYAMLNewline(content)
		if bytes.HasSuffix(content, []byte("\n")) {
			patched = []byte(string(content) + "web:" + newline + "  theme: " + theme + newline)
		} else {
			patched = []byte(string(content) + newline + "web:" + newline + "  theme: " + theme)
		}
		webNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "web"}, webNode)
	} else if webNode.Kind == yaml.ScalarNode {
		if webNode.Value == "" {
			patched = insertThemeLine(content, webKey.Line, webKey.Column+1, theme)
		}
		webNode.Kind, webNode.Tag, webNode.Value, webNode.Style = yaml.MappingNode, "!!map", "", 0
	}
	var current *yaml.Node
	for i := 0; i < len(webNode.Content); i += 2 {
		key, value := webNode.Content[i], webNode.Content[i+1]
		switch {
		case key.ShortTag() == "!!merge":
			return nil, errors.New("theme edits do not support YAML merges in web")
		case key.Value == "theme":
			if current != nil || yamlShared(key) || value.Kind != yaml.ScalarNode || value.Anchor != "" {
				return nil, errors.New("define `web.theme` once as a scalar without anchors or aliases on the key or value")
			}
			current = value
		}
	}
	if current == nil {
		index := len(webNode.Content)
		if webKey != nil && webNode.Style == 0 && index != 0 {
			first := webNode.Content[0]
			if first.Line > webKey.Line {
				patched = insertThemeLine(content, webKey.Line, first.Column-1, theme)
				if patched != nil {
					index = 0
				}
			}
		}
		webNode.Content = slices.Insert(webNode.Content, index,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "theme"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: theme},
		)
	} else {
		if current.ShortTag() == "!!str" && current.Value == theme {
			return content, nil
		}
		patched = patchThemeScalar(content, current, theme)
		current.Tag = "!!str"
		current.Value = theme
	}
	// Never infer YAML structure from a splice. Fall back to the existing
	// round trip if a layout (such as flow insertion) cannot be patched safely.
	if patched != nil {
		if parsed, err := parseConfigYAML(patched); err == nil && sameThemeYAMLTree(doc, parsed) {
			return patched, nil
		}
	}
	return yaml.Marshal(doc)
}

func findThemeWebNode(root *yaml.Node) (*yaml.Node, *yaml.Node, error) {
	var webKey, webNode *yaml.Node
	rootMerge := false
	for i := 0; i < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]
		switch {
		case key.ShortTag() == "!!merge":
			rootMerge = true
		case key.Value == "web":
			isNull := value.Kind == yaml.ScalarNode && value.ShortTag() == "!!null"
			if webNode != nil || yamlShared(key) || value.Anchor != "" || (value.Kind != yaml.MappingNode && !isNull) {
				return nil, nil, errors.New("define `web` once as a mapping without anchors or aliases on the key or value")
			}
			webKey, webNode = key, value
		}
	}
	if webNode == nil && rootMerge {
		return nil, nil, errors.New("edit `config.yaml` directly; if a YAML merge supplies `web`, copy all inherited web settings before defining `web` directly")
	}
	return webKey, webNode, nil
}

func themeYAMLNewline(content []byte) string {
	if bytes.Contains(content, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

func insertThemeLine(content []byte, after, indent int, theme string) []byte {
	lines := strings.SplitAfter(string(content), "\n")
	if after < 1 || after >= len(lines) || indent < 1 {
		return nil
	}
	line := strings.Repeat(" ", indent) + "theme: " + theme + themeYAMLNewline(content)
	return []byte(strings.Join(slices.Insert(lines, after, line), ""))
}

func patchThemeScalar(content []byte, scalar *yaml.Node, theme string) []byte {
	if config.ValidateWebTheme(scalar.Value) != nil {
		return nil
	}
	var quote string
	switch scalar.Style {
	case 0:
	case yaml.SingleQuotedStyle:
		quote = "'"
	case yaml.DoubleQuotedStyle:
		quote = `"`
	case yaml.TaggedStyle, yaml.LiteralStyle, yaml.FoldedStyle, yaml.FlowStyle:
		return nil
	default:
		// Combined styles also fall back to marshaling.
		return nil
	}
	lines := strings.SplitAfter(string(content), "\n")
	if scalar.Line < 1 || scalar.Line > len(lines) || scalar.Column < 1 {
		return nil
	}
	line := lines[scalar.Line-1]
	token := quote + scalar.Value + quote
	column := 1
	for offset := range line {
		if column == scalar.Column {
			if !strings.HasPrefix(line[offset:], token) {
				return nil
			}
			lines[scalar.Line-1] = line[:offset] + quote + theme + quote + line[offset+len(token):]
			return []byte(strings.Join(lines, ""))
		}
		column++
	}
	return nil
}

func sameThemeYAMLTree(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || a.Tag != b.Tag || a.Style != b.Style || a.Value != b.Value || a.Anchor != b.Anchor || len(a.Content) != len(b.Content) {
		return false
	}
	for i, child := range a.Content {
		if !sameThemeYAMLTree(child, b.Content[i]) {
			return false
		}
	}
	return true
}

func automationYAML(content []byte, key string, spec *automation.Spec) ([]byte, error) {
	if spec == nil {
		return profileEntryYAML(content, "automations", key, "prompt", nil, false)
	}
	return profileEntryYAML(content, "automations", key, "prompt", spec, false)
}

func profileEntryYAML(content []byte, section, key, literal string, value any, createOnly bool) ([]byte, error) {
	doc, err := parseConfigYAML(content)
	if err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("config must be a mapping")
	}
	root := doc.Content[0]
	var entries *yaml.Node
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == section {
			entries = root.Content[i+1]
			break
		}
	}
	if entries == nil {
		for i := 0; i < len(root.Content); i += 2 {
			if root.Content[i].Value == "<<" {
				return nil, fmt.Errorf("%s edits cannot shadow a root YAML merge; define %s explicitly first", section, section)
			}
		}
		if value == nil {
			return content, nil
		}
		entries = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: section}, entries)
	}
	if entries.Kind != yaml.MappingNode || entries.Anchor != "" {
		return nil, fmt.Errorf("%s must be an unaliased mapping", section)
	}
	// Deleting an explicit entry can expose an inherited entry from a merge anywhere in the mapping.
	for i := 0; i < len(entries.Content); i += 2 {
		if entries.Content[i].Value == "<<" {
			return nil, fmt.Errorf("%s edits do not support YAML merges", section)
		}
	}
	for i := 0; i < len(entries.Content); i += 2 {
		if entries.Content[i].Value != key {
			continue
		}
		if createOnly {
			return nil, fmt.Errorf("%w: %s entry %q already exists", automation.ErrConflict, section, key)
		}
		if yamlShared(entries.Content[i+1]) {
			return nil, fmt.Errorf("%s entry contains an anchor or alias; edit config directly", section)
		}
		if value == nil {
			entries.Content = append(entries.Content[:i], entries.Content[i+2:]...)
			return yaml.Marshal(doc)
		}
		var node yaml.Node
		if err := node.Encode(value); err != nil {
			return nil, err
		}
		preserveYAMLComments(entries.Content[i+1], &node)
		literalConfigField(&node, literal)
		entries.Content[i+1] = &node
		return yaml.Marshal(doc)
	}
	if value == nil {
		return content, nil
	}
	var node yaml.Node
	if err := node.Encode(value); err != nil {
		return nil, err
	}
	literalConfigField(&node, literal)
	entries.Content = append(entries.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &node)
	return yaml.Marshal(doc)
}

func preserveYAMLComments(before, after *yaml.Node) {
	after.HeadComment, after.LineComment, after.FootComment = before.HeadComment, before.LineComment, before.FootComment
	if before.Kind != yaml.MappingNode || after.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(after.Content); i += 2 {
		for j := 0; j+1 < len(before.Content); j += 2 {
			if after.Content[i].Value == before.Content[j].Value {
				preserveYAMLComments(before.Content[j], after.Content[i])
				preserveYAMLComments(before.Content[j+1], after.Content[i+1])
				break
			}
		}
	}
}

func yamlShared(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Anchor != "" || n.Value == "<<" {
		return true
	}
	return slices.ContainsFunc(n.Content, yamlShared)
}

func literalConfigField(n *yaml.Node, field string) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == field {
			n.Content[i+1].Style = yaml.LiteralStyle
		}
	}
}

func (d *Daemon) automationControlDir() (string, error) {
	path, _, _, err := d.configDocument()
	if err != nil {
		return "", err
	}
	root := d.automationRoot
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".kontora", "automations")
	}
	hash := sha256.Sum256([]byte(path))
	dir := filepath.Join(root, fmt.Sprintf("%x", hash), "controls")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}
