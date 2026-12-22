package artifact

import (
	"embed"
	"encoding/base64"
	"fmt"
)

// Styles is the presentation order in the authoring kit.
var Styles = []string{
	"native", "blueprint", "newsprint", "field-notes", "observatory", "swiss-grid",
	"technical-manual", "darkroom", "signal", "paper-cut", "pixel-lab", "cinema",
}

//go:embed styles/*.css styles/*.svg styles/fonts/*.woff2 styles/fonts/*-OFL.txt
var styleAssets embed.FS

var fontWeights = map[string]string{
	"dm-sans": "400 600", "jetbrains-mono": "400 700", "source-serif-4": "200 900",
}

type palette struct{ paper, ink, accent, muted, rule, panel string }

func (p palette) css() string {
	return fmt.Sprintf("--paper:#%s;--ink:#%s;--accent:#%s;--muted:#%s;--rule:#%s;--panel:#%s;",
		p.paper, p.ink, p.accent, p.muted, p.rule, p.panel)
}

type stylePack struct {
	font        string
	light, dark palette
}

var stylePacks = map[string]stylePack{
	"native": {"dm-sans",
		palette{"f6f7fa", "20242d", "3054bf", "565e71", "cdd2de", "ffffff"},
		palette{"17191e", "edf1fb", "a5baff", "afb6cb", "424956", "22262e"}},
	"blueprint": {"jetbrains-mono",
		palette{"ebf4ff", "092c52", "0055ad", "3c5a79", "afcbe6", "f8fcff"},
		palette{"081d39", "e7f7ff", "77d6ff", "9ebede", "315478", "0e294c"}},
	"newsprint": {"source-serif-4",
		palette{"f7f3e8", "201f1b", "943420", "615b51", "bcb6a6", "fffdf5"},
		palette{"1d1b19", "faf2df", "ffa58a", "c0b9ab", "575149", "282522"}},
	"field-notes": {"source-serif-4",
		palette{"f4f3df", "293629", "336338", "536149", "c3caad", "fffef2"},
		palette{"16241e", "f1f0cc", "b3dd89", "afc4a4", "455b45", "213129"}},
	"observatory": {"dm-sans",
		palette{"f1f2ff", "1d1944", "5941ad", "56537b", "c3c4e6", "fcfcff"},
		palette{"0c0e25", "eeeeff", "bdadff", "b1b1db", "37385f", "171a39"}},
	"swiss-grid": {"dm-sans",
		palette{"fafafa", "121212", "be2410", "565656", "bdbdbd", "ffffff"},
		palette{"151515", "ffffff", "ff8268", "bcbcbc", "494949", "222222"}},
	"technical-manual": {"jetbrains-mono",
		palette{"f1f4f2", "1f2c30", "135d66", "445d63", "afbfbd", "ffffff"},
		palette{"151f23", "e1f3f2", "74d7ce", "acc5c5", "405256", "202d31"}},
	"darkroom": {"dm-sans",
		palette{"f5f0f0", "271b21", "a61e42", "65515b", "c7b9bf", "fffafa"},
		palette{"160f14", "fff0ed", "ff8496", "c9adb6", "553943", "251920"}},
	"signal": {"jetbrains-mono",
		palette{"edf8f7", "082e32", "00625c", "375d60", "a4cac6", "faffff"},
		palette{"061c20", "ddfff7", "50f3bb", "9ebfbc", "2a565a", "0e292c"}},
	"paper-cut": {"dm-sans",
		palette{"fff0dc", "372048", "803284", "705070", "dbbdd0", "fffbf6"},
		palette{"261638", "fff2dc", "ffc074", "d8b8d5", "624567", "38234a"}},
	"pixel-lab": {"jetbrains-mono",
		palette{"f5f0ff", "241642", "5c28bd", "5d5077", "b9a5df", "ffffff"},
		palette{"171029", "fff0ff", "c4a4ff", "c6afd9", "544271", "261a40"}},
	"cinema": {"source-serif-4",
		palette{"f8f2e9", "252022", "884713", "695b4d", "cbb9a1", "fffaf4"},
		palette{"141416", "fff4dd", "ffca7e", "c4baa8", "51493d", "232326"}},
}

// StyleCSS returns a standalone stylesheet, including just the selected
// face, its redistribution notice and the original plate for the masthead.
func StyleCSS(style string) (string, error) {
	if style == "" {
		style = "native"
	}
	pack, ok := stylePacks[style]
	if !ok {
		return "", fmt.Errorf("unknown artifact style %q", style)
	}
	fontPath := "styles/fonts/" + pack.font
	license, err := styleAssets.ReadFile(fontPath + "-OFL.txt")
	if err != nil {
		return "", err
	}
	font, err := styleAssets.ReadFile(fontPath + "-latin.woff2")
	if err != nil {
		return "", err
	}
	art, err := styleAssets.ReadFile("styles/" + style + ".svg")
	if err != nil {
		return "", err
	}
	base, err := styleAssets.ReadFile("styles/base.css")
	if err != nil {
		return "", err
	}
	treatment, err := styleAssets.ReadFile("styles/" + style + ".css")
	if err != nil {
		return "", err
	}
	// Outrank standalone examples' :root defaults. An explicit theme chosen
	// in the page takes precedence over the reader's system preference.
	return fmt.Sprintf(`/*! %s */
@font-face {font-family:ka-%s;font-weight:%s;font-display:swap;src:url(data:font/woff2;base64,%s) format("woff2")}
html:root {color-scheme:light;%s--face:ka-%s;--plate:url(data:image/svg+xml;base64,%s)}
html:root[data-theme=dark] {color-scheme:dark;%s}
@media (prefers-color-scheme:dark) { html:root:not([data-theme=light]) {color-scheme:dark;%s} }
%s%s`, license, pack.font, fontWeights[pack.font], base64.StdEncoding.EncodeToString(font),
		pack.light.css(), pack.font, base64.StdEncoding.EncodeToString(art), pack.dark.css(), pack.dark.css(), base, treatment), nil
}
