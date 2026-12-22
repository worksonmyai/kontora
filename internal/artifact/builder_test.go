package artifact

import (
	"bytes"
	"strings"
	"testing"
)

func TestBuildHTML(t *testing.T) {
	const source = `<!doctype html><html lang="en"><head><title>Report</title>
<meta name="viewport" content="width=device-width">
<style>.a {mask:url(#mask)}</style></head>
<body><img src="data:image/png;base64,AA=="><a href="#evidence">more</a>
<svg><use href="#shape"/></svg><!-- <script src="example"></script> -->
<script type="application/json">{"label":"<img src=x>"}</script>
<script>if (1 < 2) throw Error('not executed')</script></body></html>`
	page, err := Build([]byte(source), "auto", "blueprint")
	if err != nil {
		t.Fatal(err)
	}
	style, err := StyleCSS("blueprint")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<!doctype html><html lang="en"><head>` + pagePolicy, style, ComponentCSS, MotionCSS, MotionJS, strings.TrimPrefix(source, `<!doctype html><html lang="en"><head>`)} {
		if want == "" || !bytes.Contains(page, []byte(want)) {
			t.Fatalf("missing %.70s", want)
		}
	}
	if bytes.Count(page, []byte(`name="viewport"`)) != 1 || bytes.Contains(page, []byte(reactJS)) {
		t.Fatal("unexpected duplicate viewport or React dependency")
	}
	fragment, err := Build([]byte("<main>Fragment</main>"), "", "")
	if err != nil || !bytes.HasPrefix(fragment, []byte("<!doctype html>"+pagePolicy+viewport)) {
		t.Fatalf("fragment not packaged: %v", err)
	}
}

func TestBuildReact(t *testing.T) {
	const source = `import {useState} from 'react';
import {Panel} from '@kontora/artifacts';
export default function Report() {
  const [count, set] = useState<number>(1);
  return <Panel title="Local"><button onClick={()=>set(count+1)}>{count}{"</script>"}</button></Panel>
}`
	page, err := Build([]byte(source), "auto", "native")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{pagePolicy, reactJS, reactDOMJS, reactLicense, `id="root"`, "createRoot", "ka-panel", "useState", MotionJS} {
		if !bytes.Contains(page, []byte(want)) {
			t.Fatalf("missing %.60s", want)
		}
	}
	if bytes.Count(page, []byte("</script>")) != 2 || bytes.Contains(page, []byte(`ka-inspector`+`"`)) {
		t.Fatal("unescaped script terminator or unused component in output")
	}
	again, err := Build([]byte(source), "react", "native")
	if err != nil || !bytes.Equal(again, page) {
		t.Fatalf("build not reproducible: %v", err)
	}
}

func TestBuildAllowsDisplayedCodeAndInlineResources(t *testing.T) {
	for _, tc := range []struct{ runtime, source string }{
		{"react", `export default () => <code>require('example') or import('example')</code>`},
		{"react", `export default () => <div style={{filter:'url("#blur")', background:'URL(data:image/png;base64,AA==)'}}/>`},
		{"html", "<script>document.body.textContent = `require('example') or import('example')`</script>"},
		{"html", `<script>function show(require) { return require('local') }</script>`},
		{"html", `<script>const params = new URL(location.href).searchParams</script>`},
		{"html", `<script type="module">export const value = await Promise.resolve(1)</script>`},
	} {
		page, err := Build([]byte(tc.source), tc.runtime, "native")
		if err != nil || len(page) == 0 {
			t.Errorf("%s: %v", tc.source, err)
		}
	}
}

func TestBuildRejectsDependenciesAndReportsLocations(t *testing.T) {
	for _, tc := range []struct{ runtime, source, want string }{
		{"react", `import x from 'missing'; export default () => null`, "artifact.tsx:1"},
		{"react", `import './local'; export default () => null`, "./local"},
		{"react", `import 'https://cdn.invalid/lib.js'; export default () => null`, "not allowed"},
		{"react", `import 'node:fs'; export default () => null`, "node:fs"},
		{"react", `import {Missing} from '@kontora/artifacts'; export default () => <Missing/>`, "Missing"},
		{"react", "export default () =>\n import /* comment */ (`./${x}.js`)", "dynamic import"},
		{"react", `export default () => require('./' + name)`, "require"},
		{"react", `export default () => <img src="https://cdn.invalid/photo"/>`, "external"},
		{"react", `export default () => <div style={{backgroundImage:'url(./missing.png)'}}/>`, "external"},
		{"react", `export const other = 1`, "default"},
		{"react", `function Report() { return <main/> }`, "default"},
		{"react", `export default () => <img src="./photo.png"/>`, "external"},
		{"react", "export default function Report(){\n const a = ; }", "artifact.tsx:2"},
		{"html", "<main>\n<script src='local.js'></script>", "artifact.html:2"},
		{"html", `<script type=module>import 'react'</script>`, "not allowed"},
		{"html", `<script>fetch('https://cdn.invalid/data')</script>`, "external"},
		{"html", `<script>import(url)</script>`, "dynamic import"},
		{"html", `<script>export const value = 1</script>`, "classic script"},
		{"html", `<script type="text/javascript">export {}</script>`, "classic script"},
		{"html", `<script>await Promise.resolve()</script>`, "await"},
		{"html", `<script>document.body.style.background = 'url("missing.png")'</script>`, "external"},
		{"html", `<script>const text = "require('example')"; requ\u0069re /* comment */ (name)</script>`, "require"},
		{"html", "<script>const text = `require('example') ${require(name)}`</script>", "require"},
		{"html", `<svg><path fill="url(missing.svg#fill)"/></svg>`, "external SVG"},
		{"html", `<IMG alt="1 > 0" SRC=//cdn.invalid/img>`, "external"},
		{"html", `<link rel=stylesheet href="site.css">`, "external"},
		{"html", `<style>@import 'https://cdn.invalid/lib.css';</style>`, "not allowed"},
		{"html", `<style>.a {background:url(./img.png)}</style>`, "not allowed"},
		{"html", `<main style="background:url(//cdn.invalid/img)"></main>`, "not allowed"},
		{"html", `<meta http-equiv=refresh content='0; url=somewhere'>`, "redirects"},
		{"html", "<main>\n<script>\nconst x = ;</script>", "artifact.html:3"},
		{"html", `<script>`, "missing </script>"},
		{"html", `<svg><path fill="url(https://cdn.invalid/fill)"/></svg>`, "external SVG"},
		{"html", `<main`, "expected an HTML element"},
		{"html", "  ", "non-empty"},
		{"unknown", "<main></main>", "runtime"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			page, err := Build([]byte(tc.source), tc.runtime, "native")
			if page != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %d bytes, %v; want failure containing %q", len(page), err, tc.want)
			}
		})
	}
	if _, err := Build([]byte("<main>"), "html", "unknown"); err == nil {
		t.Fatal("unknown style accepted")
	}
}
