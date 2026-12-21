package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

func appDocument(data []byte) (*yaml.Node, error) {
	var doc, extra yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("invalid app YAML: %w", err)
	}
	if doc.Content[0].Kind != yaml.MappingNode || !errors.Is(dec.Decode(&extra), io.EOF) {
		return nil, fmt.Errorf("expected one YAML mapping")
	}
	if ambiguousPluginYAML(&doc) {
		return nil, fmt.Errorf("cannot add contributions with YAML anchors, aliases or merges")
	}
	if err := checkAppYAML(&doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

func checkAppYAML(n *yaml.Node) error {
	if n.Style&yaml.TaggedStyle != 0 {
		return fmt.Errorf("explicit YAML tag on line %d", n.Line)
	}
	if n.Kind == yaml.MappingNode {
		seen := make(map[string]bool)
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || seen[key.Value] {
				return fmt.Errorf("duplicate or ambiguous YAML key on line %d", key.Line)
			}
			seen[key.Value] = true
		}
	}
	for _, child := range n.Content {
		if err := checkAppYAML(child); err != nil {
			return err
		}
	}
	return nil
}

func appField(mapping *yaml.Node, name string) *yaml.Node {
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == name {
			return mapping.Content[i+1]
		}
	}
	return nil
}

// Insert at the start of each affected mapping rather than reformatting the
// operator's document. Compare the result against the intended node tree too:
// YAML positions alone are not evidence that an edit is safe.
func addAppYAML(before, additions []byte) ([]byte, error) {
	doc, err := appDocument(before)
	if err != nil {
		return nil, err
	}
	var delta yaml.Node
	if err := yaml.Unmarshal(additions, &delta); err != nil {
		return nil, err
	}
	root := doc.Content[0]
	newSections := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	insertions := map[*yaml.Node]*yaml.Node{}
	fields := delta.Content[0].Content
	for i := 0; i < len(fields); i += 2 {
		section, items := fields[i], fields[i+1]
		target := appField(root, section.Value)
		if target == nil {
			newSections.Content = append(newSections.Content, section, items)
			continue
		}
		if target.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("expected a mapping for %s", section.Value)
		}
		insertions[target] = items
	}
	if len(newSections.Content) != 0 {
		insertions[root] = newSections
	}
	lines := bytes.SplitAfter(before, []byte("\n"))
	type edit struct {
		at   int
		data []byte
	}
	var edits []edit
	for target, items := range insertions {
		if target.Line < 1 || target.Line > len(lines) || target.Column < 1 {
			return nil, fmt.Errorf("cannot locate YAML mapping")
		}
		line := target.Line - 1
		if target.Style&yaml.FlowStyle == 0 {
			// The block starts at its first key, after any comments that
			// describe it. Keep those lines together, including their indentation.
			for line > 0 && bytes.HasPrefix(bytes.TrimSpace(lines[line-1]), []byte("#")) {
				line--
			}
		}
		at := 0
		for _, part := range lines[:line] {
			at += len(part)
		}
		items.Style = target.Style
		data, err := yaml.Marshal(items)
		if err != nil {
			return nil, err
		}
		if target.Style&yaml.FlowStyle != 0 {
			for col := 1; col < target.Column; col++ {
				_, size := utf8.DecodeRune(before[at:])
				at += size
			}
			data = bytes.TrimSpace(data)
			if at >= len(before) || before[at] != '{' || len(data) < 2 || data[0] != '{' || data[len(data)-1] != '}' {
				return nil, fmt.Errorf("cannot isolate YAML flow mapping")
			}
			at++
			data = data[1 : len(data)-1]
			if len(target.Content) != 0 {
				data = append(data, ',', ' ')
			}
		} else {
			indent := strings.Repeat(" ", target.Column-1)
			var block bytes.Buffer
			for part := range bytes.Lines(data) {
				block.WriteString(indent)
				block.Write(part)
			}
			data = block.Bytes()
		}
		if bytes.Contains(before, []byte("\r\n")) {
			data = bytes.ReplaceAll(data, []byte("\n"), []byte("\r\n"))
		}
		edits = append(edits, edit{at, data})
		target.Content = slices.Concat(items.Content, target.Content)
	}
	slices.SortFunc(edits, func(a, b edit) int { return a.at - b.at })
	var candidate bytes.Buffer
	last := 0
	for _, e := range edits {
		candidate.Write(before[last:e.at])
		candidate.Write(e.data)
		last = e.at
	}
	candidate.Write(before[last:])
	return checkedPluginEdit(doc, candidate.Bytes())
}
