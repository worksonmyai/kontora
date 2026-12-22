package artifact

import (
	"bytes"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

func TestCatalogRelease(t *testing.T) {
	if Version == "" {
		t.Fatal("workflow fingerprints require a catalog version")
	}
	want := []string{
		"feature-review", "architecture-explorer", "recovery-replay", "plan-studio",
		"design-comparison", "investigation", "benchmark-report", "api-migration",
		"test-explorer", "release-walkthrough", "decision-simulator", "presentation-deck",
	}
	files, err := fs.Glob(examples, "examples/*.html")
	if err != nil {
		t.Fatal(err)
	}
	if len(Templates) != len(want) || len(files) != len(want) || len(Recipes) != len(want) {
		t.Fatalf("want %d templates, sources and recipes; got %d, %d and %d", len(want), len(Templates), len(files), len(Recipes))
	}
	for _, name := range want {
		t.Run(name, func(t *testing.T) {
			if !slices.Contains(Templates, name) {
				t.Fatal("missing gallery entry")
			}
			source, err := Example(name)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(bytes.ToLower(source), []byte("fixture")) {
				t.Error("illustrative evidence must be labeled")
			}
			r := Recipes[name]
			if !slices.Contains(Styles, r.Style) || StyleDirection(r.Style) == "" {
				t.Errorf("missing suggested style or art direction for %q", name)
			}
			if r.Use == "" || r.Try == "" || r.Expect == "" || r.Narrow == "" || r.Keyboard == "" || r.Contains == "" {
				t.Errorf("incomplete manual case: %+v", r)
			}
			// Check the browser case has real, unambiguous targets even in
			// environments without a browser. The browser matrix checks the click.
			for _, selector := range []string{r.Selector, r.Result} {
				id, ok := strings.CutPrefix(selector, "#")
				if !ok || id == "" || bytes.Count(source, []byte(`id="`+id+`"`)) != 1 {
					t.Errorf("expected one element for %q", selector)
				}
			}
			if _, err := Build(source, "html", "native"); err != nil {
				t.Fatalf("offline build: %v", err)
			}
		})
	}
}

func TestExampleAcceptsOnlyTemplateNames(t *testing.T) {
	for _, name := range []string{"", "missing", "feature-review.html", "../examples/feature-review", "./feature-review", "cases.json"} {
		if source, err := Example(name); err == nil || source != nil {
			t.Errorf("Example(%q) returned %d bytes, %v; want no source and an error", name, len(source), err)
		}
	}
}
