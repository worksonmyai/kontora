package artifact

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/evanw/esbuild/pkg/api"
)

func buildKitHTML(t *testing.T) string {
	t.Helper()
	_, tail, found := strings.Cut(LibraryGuide, "```html\n")
	source, _, closed := strings.Cut(tail, "```")
	if !found || !closed {
		t.Fatal("missing HTML example in library guide")
	}
	page, err := Build([]byte(source), "html", "blueprint")
	if err != nil {
		t.Fatal(err)
	}
	return string(page)
}

func TestComponentKit(t *testing.T) {
	buildKitHTML(t)
	if len(Components) < 36 {
		t.Fatalf("only %d components", len(Components))
	}
	seen := map[string]bool{}
	for _, name := range Components {
		if seen[name] || !strings.Contains(ReactComponents, "export function "+name+"(") || !bytes.Contains(LibrarySample, []byte("<K."+name)) {
			t.Errorf("%q is duplicated or missing from module or sample", name)
		}
		seen[name] = true
	}
	for _, class := range regexp.MustCompile(`\bka-[a-z-]+`).FindAllString(ReactComponents, -1) {
		if !strings.Contains(ComponentCSS, class) {
			t.Errorf("no HTML style for %s", class)
		}
	}
	css := api.Transform(ComponentCSS+"\n"+MotionCSS, api.TransformOptions{Loader: api.LoaderCSS})
	if len(css.Errors)+len(css.Warnings) != 0 {
		t.Fatalf("kit CSS: %v %v", css.Errors, css.Warnings)
	}
	if _, err := Build(LibrarySample, "react", "native"); err != nil {
		t.Fatal(err)
	}
}

func TestComponentKitBrowser(t *testing.T) {
	if os.Getenv("KONTORA_TEST_BROWSER") != "1" {
		t.Skip("set KONTORA_TEST_BROWSER=1 with the web Playwright fixture installed")
	}
	page, err := Build(LibrarySample, "react", "native")
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal([]string{string(page), buildKitHTML(t)})
	if err != nil {
		t.Fatal(err)
	}
	for _, engine := range []string{"chromium", "webkit"} {
		t.Run(engine, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "node", "library/browser.test.mjs", engine)
			cmd.Stdin = bytes.NewReader(input)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}
