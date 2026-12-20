package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Keep the development document self-contained. Production only needs the
// template for a secondary screen when the router first selects it.
func optimizeStartupAssets(assets map[string]*staticAsset, html []byte) ([]byte, error) {
	deferred := regexp.MustCompile(`<script defer src="(/vendor/[^"]+\.js)"></script>`)
	tags := deferred.FindAllSubmatch(html, -1)
	if len(tags) == 0 || !bytes.Contains(tags[len(tags)-1][1], []byte("/alpinejs@")) {
		return nil, fmt.Errorf("expected Alpine last in deferred scripts")
	}
	const runtimeName = "bundle/runtime.js"
	scripts := [][]byte{assets["tips.js"].body}
	html = bytes.Replace(html, []byte(`<script src="/tips.js"></script>`), nil, 1)
	for i, tag := range tags {
		asset := assets[string(tag[1][1:])]
		if asset == nil {
			return nil, fmt.Errorf("missing script %s", tag[1])
		}
		scripts = append(scripts, asset.body)
		var replacement []byte
		if i == 0 {
			replacement = []byte(`<script defer fetchpriority="high" src="/` + runtimeName + `"></script>`)
		}
		html = bytes.Replace(html, tag[0], replacement, 1)
	}
	assets[runtimeName] = newAsset(runtimeName, bytes.Join(scripts, []byte("\n;\n")))
	// Request configuration alongside the parser-blocking theme script.
	html = bytes.Replace(html, []byte(`<link rel="manifest"`), []byte(`<link id="startup-config" rel="preload" as="fetch" href="/api/config" crossorigin>
  <link rel="manifest"`), 1)
	// Let CSS request fonts after the browser has dispatched the startup reads.
	html = regexp.MustCompile(`<link rel="preload" as="font" [^>]+>`).ReplaceAll(html, nil)
	entries := map[string]string{"settings": settingsEntry, "stats": statsEntry}
	for _, view := range []string{"automations", "stats", "settings", "bots"} {
		tag := `<template x-if="!loading && currentView === '` + view + `'"`
		before, rest, found := bytes.Cut(html, []byte(tag+">"))
		// Nested templates close at a deeper indentation than their owner.
		indent := before[bytes.LastIndexByte(before, '\n')+1:]
		end := "\n" + string(indent) + "</template>"
		content, after, closed := bytes.Cut(rest, []byte(end))
		if !found || !closed || strings.TrimSpace(string(indent)) != "" || bytes.Count(content, []byte("<template")) != bytes.Count(content, []byte("</template>")) {
			return nil, fmt.Errorf("cannot isolate %s template", view)
		}
		markup, err := json.Marshal(string(content))
		if err != nil {
			return nil, err
		}
		module := append([]byte("export default "), markup...)
		if entry := entries[view]; entry != "" {
			module, err = screenModule(assets, view, entry, module)
			if err != nil {
				return nil, err
			}
		}
		// A tab from an older binary must never mount a new template against its old controller.
		version := strings.Trim(ContentETag(module, ""), `"`)[:16]
		name := "bundle/" + view + "-" + version + ".js"
		a := newAsset(name, module)
		a.cacheControl, a.version = cacheImmutable, version
		assets[name] = a
		placeholder := tag + ` data-screen="` + view + `" data-module="/` + name + `"></template>`
		html = bytes.Join([][]byte{before, []byte(placeholder), after}, nil)
	}
	return html, nil
}

// Send the code and template in one request. Keep the code first so its
// source positions match the map.
func screenModule(assets map[string]*staticAsset, view, entry string, template []byte) ([]byte, error) {
	bundle, err := buildScreenBundle(view, entry)
	if err != nil {
		return nil, err
	}
	version := strings.Trim(ContentETag(bundle.sourceMap, ""), `"`)[:16]
	mapName := view + "-" + version + ".js.map"
	sourceMap := newSourceMapAsset(mapName, bundle.sourceMap)
	sourceMap.cacheControl, sourceMap.version = cacheImmutable, version
	assets["bundle/"+mapName] = sourceMap
	link := []byte("//# sourceMappingURL=" + mapName + "\n")
	return bytes.Join([][]byte{bundle.js, template, link}, []byte("\n")), nil
}
