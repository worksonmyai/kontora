package ticket

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	pluginFieldFormat   = "kontora/v1"
	maxPluginFieldBytes = 64 << 10
)

// PluginFieldNamespace is a detached, unvalidated view of one instance's data.
// A present nil value is an invalid leaf, not an absent field.
type PluginFieldNamespace struct {
	Identity string         `json:"identity"`
	Version  int            `json:"version"`
	Values   map[string]any `json:"values"`
}

// Only direct, unambiguous string keys can identify owned data. In particular,
// never shadow a plugin_fields key inherited through a frontmatter merge.
func (t *Ticket) pluginFieldNode() (*yaml.Node, error) {
	if t.rawNode == nil {
		return nil, nil
	}
	if t.rawNode.Kind != yaml.MappingNode || t.rawNode.Anchor != "" || t.rawNode.ShortTag() != "!!map" {
		return nil, fmt.Errorf("plugin_fields requires an unanchored frontmatter mapping")
	}
	var node *yaml.Node
	for i := 0; i < len(t.rawNode.Content); i += 2 {
		key := t.rawNode.Content[i]
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" {
			return nil, fmt.Errorf("plugin_fields: ambiguous frontmatter key or merge")
		}
		if key.Value == "plugin_fields" {
			if node != nil || key.Anchor != "" {
				return nil, fmt.Errorf("ambiguous plugin_fields key")
			}
			node = t.rawNode.Content[i+1]
		}
	}
	return node, nil
}

// Do not follow aliases, or mutate anchors that may be used outside the tree.
func checkPluginFieldTree(n *yaml.Node) error {
	if n.Anchor != "" || n.Kind == yaml.AliasNode || n.ShortTag() == "!!merge" {
		return fmt.Errorf("plugin_fields cannot contain YAML anchors, aliases or merges")
	}
	for _, child := range n.Content {
		if err := checkPluginFieldTree(child); err != nil {
			return err
		}
	}
	return nil
}

func pluginMapping(n *yaml.Node) (map[string]*yaml.Node, error) {
	if n == nil || n.Kind != yaml.MappingNode || n.ShortTag() != "!!map" {
		return nil, fmt.Errorf("plugin_fields: expected a mapping")
	}
	out := make(map[string]*yaml.Node, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		key := n.Content[i]
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || key.Value == "" || out[key.Value] != nil {
			return nil, fmt.Errorf("plugin_fields: ambiguous mapping key")
		}
		out[key.Value] = n.Content[i+1]
	}
	return out, nil
}

func pluginScalar(n *yaml.Node) any {
	if n == nil || n.Kind != yaml.ScalarNode {
		return nil
	}
	switch n.ShortTag() {
	case "!!str":
		return n.Value
	case "!!bool", "!!int":
		var value any
		if n.Decode(&value) == nil {
			switch value.(type) {
			case bool, int:
				return value
			}
		}
	}
	return nil
}

func pluginInstances(node *yaml.Node) (*yaml.Node, map[string]*yaml.Node, error) {
	if _, err := encodePluginFields(node); err != nil {
		return nil, nil, err
	}
	if err := checkPluginFieldTree(node); err != nil {
		return nil, nil, err
	}
	root, err := pluginMapping(node)
	if err != nil || pluginScalar(root["format"]) != pluginFieldFormat {
		return nil, nil, fmt.Errorf("plugin_fields is not a %s mapping", pluginFieldFormat)
	}
	instances, err := pluginMapping(root["instances"])
	return root["instances"], instances, err
}

func pluginNamespace(node *yaml.Node) (PluginFieldNamespace, *yaml.Node, error) {
	parts, err := pluginMapping(node)
	if err != nil {
		return PluginFieldNamespace{}, nil, err
	}
	identity, _ := pluginScalar(parts["identity"]).(string)
	version, _ := pluginScalar(parts["version"]).(int)
	if identity == "" || version <= 0 {
		return PluginFieldNamespace{}, nil, fmt.Errorf("plugin_fields: invalid schema identity or version")
	}
	leaves, err := pluginMapping(parts["values"])
	if err != nil {
		return PluginFieldNamespace{}, nil, err
	}
	values := make(map[string]any, len(leaves))
	for key, leaf := range leaves {
		values[key] = pluginScalar(leaf)
	}
	return PluginFieldNamespace{Identity: identity, Version: version, Values: values}, parts["values"], nil
}

type pluginFieldBuffer struct{ bytes.Buffer }

func (b *pluginFieldBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxPluginFieldBytes {
		return 0, fmt.Errorf("plugin_fields exceeds 64 KiB")
	}
	return b.Buffer.Write(p)
}

// Encode with the same indentation and parent key as Ticket.Marshal. Count
// metadata, comments and inactive namespaces against the same ticket budget.
func encodePluginFields(node *yaml.Node) ([]byte, error) {
	var buf pluginFieldBuffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(map[string]*yaml.Node{"plugin_fields": node}); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// PluginFieldRevision excludes the description, Notes and lifecycle fields.
func (t *Ticket) PluginFieldRevision() string {
	node, err := t.pluginFieldNode()
	var data []byte
	if err == nil && node != nil {
		data, err = encodePluginFields(node)
	}
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// PluginFields does not consult the applied catalog or decode unrelated YAML.
func (t Ticket) PluginFields() (map[string]PluginFieldNamespace, error) {
	node, err := t.pluginFieldNode()
	if err != nil || node == nil {
		return nil, err
	}
	_, instances, err := pluginInstances(node)
	if err != nil {
		return nil, err
	}
	out := make(map[string]PluginFieldNamespace, len(instances))
	for name, instance := range instances {
		// An unreadable namespace has no matching identity. Keep it opaque
		// without hiding valid values owned by another instance.
		ns, _, err := pluginNamespace(instance)
		if err != nil {
			out[name] = PluginFieldNamespace{}
			continue
		}
		out[name] = ns
	}
	return out, nil
}

// Build new mappings in block style rather than expanding an encoded {} in place.
func newPluginMapping(content ...*yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: content}
}

type PluginFieldPatch struct {
	Identity string
	Version  int
	Set      map[string]any
	Unset    []string
}

func (t *Ticket) PatchPluginFields(instance, identity string, version int, set map[string]any, unset []string) error {
	return t.PatchPluginFieldInstances(map[string]*PluginFieldPatch{instance: {Identity: identity, Version: version, Set: set, Unset: unset}})
}

// A patch can move data between instances. Only the final document has to fit.
func (t *Ticket) PatchPluginFieldInstances(groups map[string]*PluginFieldPatch) error {
	candidate := t.Clone()
	node, err := candidate.pluginFieldNode()
	if err != nil {
		return err
	}
	create := node == nil
	if create {
		node = newPluginMapping(yamlText("format"), yamlText(pluginFieldFormat), yamlText("instances"), newPluginMapping())
	}
	parent, instances, err := pluginInstances(node)
	if err != nil {
		return err
	}
	for _, instance := range slices.Sorted(maps.Keys(groups)) {
		g := groups[instance]
		if g == nil {
			return fmt.Errorf("plugin_fields: missing patch for %q", instance)
		}
		if err := g.apply(parent, instances[instance], instance); err != nil {
			return err
		}
	}
	if create {
		if len(parent.Content) == 0 {
			return nil
		}
		if candidate.rawNode == nil {
			return fmt.Errorf("plugin_fields requires ticket frontmatter")
		}
		candidate.rawNode.Content = append(candidate.rawNode.Content, yamlText("plugin_fields"), node)
	}
	if _, err := encodePluginFields(node); err != nil {
		return err
	}
	t.rawNode = candidate.rawNode
	return nil
}

func (p *PluginFieldPatch) apply(parent, instanceNode *yaml.Node, instance string) error {
	identity, version, set, unset := p.Identity, p.Version, p.Set, p.Unset
	if instance == "" || identity == "" || version <= 0 || !utf8.ValidString(instance) || !utf8.ValidString(identity) {
		return fmt.Errorf("plugin_fields: invalid instance, identity or version")
	}
	remove := make(map[string]bool, len(unset))
	for _, name := range unset {
		if _, conflict := set[name]; conflict || name == "" || remove[name] || !utf8.ValidString(name) {
			return fmt.Errorf("plugin_fields: ambiguous unset")
		}
		remove[name] = true
	}
	if instanceNode == nil {
		if len(set) == 0 {
			return nil
		}
		instanceNode = newPluginMapping(
			yamlText("identity"), yamlText(identity),
			yamlText("version"), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(version)},
			yamlText("values"), newPluginMapping(),
		)
		parent.Content = append(parent.Content, yamlText(instance), instanceNode)
	}
	ns, values, err := pluginNamespace(instanceNode)
	if err != nil {
		return fmt.Errorf("plugin_fields instance %q: %w", instance, err)
	}
	if ns.Identity != identity || ns.Version != version {
		return fmt.Errorf("plugin_fields instance %q: incompatible schema identity or version; restore the matching declaration or migrate the stored data", instance)
	}
	return patchPluginValues(values, set, remove)
}

func patchPluginValues(values *yaml.Node, set map[string]any, remove map[string]bool) error {
	removedLast := len(values.Content) > 0 && remove[values.Content[len(values.Content)-2].Value]
	keep := values.Content[:0]
	leaves := make(map[string]*yaml.Node)
	for i := 0; i < len(values.Content); i += 2 {
		key, value := values.Content[i], values.Content[i+1]
		if !remove[key.Value] {
			keep = append(keep, key, value)
			leaves[key.Value] = value
		}
	}
	values.Content = keep
	for _, name := range slices.Sorted(maps.Keys(set)) {
		if name == "" || !utf8.ValidString(name) {
			return fmt.Errorf("plugin_fields: invalid field name")
		}
		var leaf yaml.Node
		switch value := set[name].(type) {
		case int, bool:
			if err := leaf.Encode(value); err != nil {
				return err
			}
		case string:
			if !utf8.ValidString(value) {
				return fmt.Errorf("plugin_fields: invalid UTF-8")
			}
			leaf = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
			if value == "<<" || strings.ContainsAny(value, "\n\r\u0085\u2028\u2029") {
				leaf.Style = yaml.DoubleQuotedStyle
			}
		default:
			return fmt.Errorf("plugin_fields: expected string, int or bool")
		}
		if old := leaves[name]; old != nil {
			leaf.HeadComment, leaf.LineComment, leaf.FootComment = old.HeadComment, old.LineComment, old.FootComment
			*old = leaf
		} else {
			values.Content = append(values.Content, yamlText(name), &leaf)
		}
	}
	// A newly trailing block can lose its last newline when frontmatter.Split
	// removes the newline before the closing delimiter.
	if removedLast && len(values.Content) > 0 {
		last := values.Content[len(values.Content)-1]
		if last.Kind == yaml.ScalarNode && last.ShortTag() == "!!str" && strings.HasSuffix(last.Value, "\n") {
			last.Style = yaml.DoubleQuotedStyle
		}
	}
	return nil
}
