package packagefs

import (
	"crypto/sha256"
	"encoding/hex"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const manifestName = "dependencies.json"

type packageForm uint8

const (
	sourcePackage packageForm = iota
	packedPackage
)

type library struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// A source tree must supply every input under deps/. An archive contains only
// the resolved modules under lib/. Never open a path from the manifest.
func (b *builder) dependencies(form packageForm) error {
	var manifest struct {
		Libraries map[string]library `json:"libraries"`
	}
	if raw, ok := b.files[manifestName]; ok {
		if err := jsonv2.Unmarshal(raw, &manifest, jsonv2.RejectUnknownMembers(true)); err != nil {
			return err
		}
		if len(manifest.Libraries) == 0 {
			return errors.New("expected a nonempty libraries object")
		}
		if len(manifest.Libraries) > maxFiles-2 {
			return fmt.Errorf("package exceeds %d files", maxFiles)
		}
	}
	inputs := make(map[string]bool)
	for _, target := range slices.Sorted(maps.Keys(manifest.Libraries)) {
		pin := manifest.Libraries[target]
		if !strings.HasPrefix(pin.Path, "deps/") || !validName(pin.Path, false) {
			return fmt.Errorf("invalid dependency path %q for %q", pin.Path, target)
		}
		key := strings.ToLower(pin.Path)
		if inputs[key] {
			return fmt.Errorf("duplicate dependency path %q", pin.Path)
		}
		inputs[key] = true
		if err := b.resolveLibrary(form, target, pin); err != nil {
			return err
		}
	}
	for name := range b.files {
		if strings.HasPrefix(name, "deps/") {
			if form == packedPackage {
				return fmt.Errorf("archive contains dependency input %q", name)
			}
			return fmt.Errorf("unlisted dependency %q", name)
		}
	}
	return nil
}

func (b *builder) resolveLibrary(form packageForm, target string, pin library) error {
	// Lua's require maps dots to directories and reserves the kontora module.
	if !strings.HasPrefix(target, "lib/") || !validName(target, false) ||
		strings.Contains(strings.TrimSuffix(target, ".lua"), ".") || target == "lib/kontora.lua" {
		return fmt.Errorf("invalid library target %q", target)
	}
	prefix := strings.ToLower(target) + "/"
	for path := range b.seen {
		if strings.HasPrefix(path, prefix) {
			return fmt.Errorf("duplicate package path %q: already a directory", target)
		}
	}
	want, err := parseDigest(pin.SHA256)
	if err != nil {
		return fmt.Errorf("%q: %w", pin.Path, err)
	}
	name := target
	if form == sourcePackage {
		if err := b.reserve(target); err != nil {
			return err
		}
		name = pin.Path
	}
	data, ok := b.files[name]
	if !ok {
		return fmt.Errorf("missing dependency %q", name)
	}
	got := sha256.Sum256(data)
	if hex.EncodeToString(got[:]) != want {
		return fmt.Errorf("dependency %q SHA-256 mismatch: expected %s, got %x", name, want, got)
	}
	if form == sourcePackage {
		delete(b.files, name)
		b.files[target] = data
	}
	return nil
}
