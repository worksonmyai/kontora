package artifact

import (
	"encoding/base64"
	"encoding/xml"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/evanw/esbuild/pkg/api"
)

func TestStyleSelection(t *testing.T) {
	defaultCSS, err := StyleCSS("")
	if err != nil {
		t.Fatal(err)
	}
	native, err := StyleCSS("native")
	if err != nil || native != defaultCSS {
		t.Fatalf("default must be native: %v", err)
	}
	for _, name := range []string{"unknown", "base", "../native", "native</style>"} {
		if css, err := StyleCSS(name); err == nil || css != "" {
			t.Errorf("unexpectedly accepted %q", name)
		}
	}
}

func TestStylePacks(t *testing.T) {
	if len(Styles) != 12 || len(stylePacks) != len(Styles) {
		t.Fatalf("expected twelve packs, got %v", Styles)
	}
	seen := make(map[string]string)
	for _, name := range Styles {
		t.Run(name, func(t *testing.T) {
			direction := StyleDirection(name)
			if prior := seen[direction]; direction == "" || prior != "" {
				t.Fatalf("art direction missing or identical to %s", prior)
			}
			seen[direction] = name
			css, err := StyleCSS(name)
			if err != nil {
				t.Fatal(err)
			}
			result := api.Transform(css, api.TransformOptions{Loader: api.LoaderCSS})
			if len(result.Errors)+len(result.Warnings) != 0 {
				t.Fatalf("CSS diagnostics: %v %v", result.Errors, result.Warnings)
			}
			if strings.Count(css, "url(") != 2 || strings.Contains(css, "@import") || strings.Contains(css, "</style") {
				t.Fatal("expected only the face and the illustration in a self-contained stylesheet")
			}
			pack := stylePacks[name]
			for _, token := range []string{"SIL OPEN FONT LICENSE Version 1.1", "prefers-color-scheme:dark", "prefers-reduced-motion:reduce", pack.light.css(), pack.dark.css()} {
				if !strings.Contains(css, token) {
					t.Errorf("missing %q", token)
				}
			}
			for _, key := range []string{"--title:", "--space:", "--tempo:", "--plate:"} {
				_, rest, found := strings.Cut(css, key)
				value, _, _ := strings.Cut(rest, ";")
				if key == "--plate:" {
					value, _, _ = strings.Cut(rest, ")")
				}
				if prior := seen[key+value]; !found || prior != "" {
					t.Errorf("missing %s or identical to %s", key, prior)
				}
				seen[key+value] = name
			}
			if !strings.HasPrefix(styleData(t, css, "font/woff2"), "wOF2") {
				t.Fatal("invalid WOFF2")
			}
			svg := styleData(t, css, "image/svg+xml")
			var image struct {
				XMLName xml.Name `xml:"svg"`
			}
			if err := xml.Unmarshal([]byte(svg), &image); err != nil || strings.Contains(svg, "href=") {
				t.Fatalf("expected a self-contained SVG: %v", err)
			}
		})
	}
}

func styleData(t *testing.T, css, mime string) string {
	t.Helper()
	_, tail, ok := strings.Cut(css, "url(data:"+mime+";base64,")
	payload, _, _ := strings.Cut(tail, ")")
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if !ok || err != nil {
		t.Fatalf("missing or malformed %s data: %v", mime, err)
	}
	return string(decoded)
}

func TestStyleTextContrast(t *testing.T) {
	// WCAG relative luminance, with the normal-text threshold for both
	// the page and its panels (including inverted selected controls).
	luminance := func(s string) float64 {
		rgb, err := strconv.ParseUint(s, 16, 24)
		if err != nil || len(s) != 6 {
			t.Fatalf("invalid color %q", s)
		}
		linear := func(v uint64) float64 {
			x := float64(v&255) / 255
			if x <= .04045 {
				return x / 12.92
			}
			return math.Pow((x+.055)/1.055, 2.4)
		}
		return .2126*linear(rgb>>16) + .7152*linear(rgb>>8) + .0722*linear(rgb)
	}
	for name, pack := range stylePacks {
		for _, p := range []palette{pack.light, pack.dark} {
			for _, fg := range []string{p.ink, p.accent, p.muted} {
				for _, bg := range []string{p.paper, p.panel} {
					a, b := luminance(fg), luminance(bg)
					if ratio := (max(a, b) + .05) / (min(a, b) + .05); ratio < 4.5 {
						t.Errorf("%s: #%s on #%s contrast %.2f < 4.5", name, fg, bg, ratio)
					}
				}
			}
		}
	}
}
