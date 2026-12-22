package artifact

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed gallery.html
var galleryShell []byte

// Gallery includes only the bundled examples, never files from the checkout.
func Gallery() ([]byte, error) {
	type example struct {
		Name, HTML string
		Recipe     Recipe
	}
	type style struct{ CSS, Direction string }
	catalog := struct {
		Version  string
		Examples []example
		Styles   map[string]style
	}{Version: Version, Styles: make(map[string]style)}
	for _, name := range Styles {
		css, err := StyleCSS(name)
		if err != nil {
			return nil, err
		}
		catalog.Styles[name] = style{css, StyleDirection(name)}
	}
	for _, name := range ExampleNames() {
		source, err := Example(name)
		if err != nil {
			return nil, err
		}
		page, err := Build(source, "html", "native")
		if err != nil {
			return nil, fmt.Errorf("gallery: %s: %w", name, err)
		}
		// Keep the style in its original cascade position when switching packs.
		page = bytes.Replace(page, []byte(catalog.Styles["native"].CSS), []byte("/*style-pack*/"), 1)
		catalog.Examples = append(catalog.Examples, example{name, string(page), Recipes[name]})
	}
	data, err := json.Marshal(catalog)
	if err != nil {
		return nil, err
	}
	return bytes.Replace(galleryShell, []byte("/*catalog*/"), data, 1), nil
}
