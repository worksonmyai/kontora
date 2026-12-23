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
	want := []string{"feature-overview", "change-review", "architecture-explorer", "scenario-simulator", "investigation", "plan-studio", "benchmark-report", "codebase-tour", "concept-explainer", "runbook", "threat-model", "release-notes"}
	if !slices.Equal(Templates, want) {
		t.Fatalf("primary templates: %v", Templates)
	}
	for _, name := range Specialized {
		if !slices.Contains(Templates, Recipes[name].Template) {
			t.Errorf("example %s needs a primary template", name)
		}
	}
	files, err := fs.Glob(examples, "examples/*.html")
	if err != nil {
		t.Fatal(err)
	}
	names := ExampleNames()
	if len(files) != len(names) || len(Recipes) != len(names) {
		t.Fatalf("want %d sources and recipes; got %d and %d", len(names), len(files), len(Recipes))
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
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

func TestExampleNames(t *testing.T) {
	for old, current := range map[string]string{"feature-review": "change-review", "decision-simulator": "scenario-simulator"} {
		before, err := Example(old)
		if err != nil {
			t.Fatal(err)
		}
		after, err := Example(current)
		if err != nil || !bytes.Equal(before, after) {
			t.Errorf("%s must resolve to %s", old, current)
		}
	}
	for _, name := range []string{"", "missing", "feature-review.html", "../examples/feature-review", "./feature-review", "cases.json"} {
		if source, err := Example(name); err == nil || source != nil {
			t.Errorf("Example(%q) returned %d bytes, %v; want no source and an error", name, len(source), err)
		}
	}
}
