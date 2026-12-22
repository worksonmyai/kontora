package artifact

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/evanw/esbuild/pkg/api"
)

//go:embed runtime/react.production.min.js
var reactJS string

//go:embed runtime/react-dom.production.min.js
var reactDOMJS string

//go:embed runtime/LICENSE
var reactLicense string

// This limits runtime resource loads, including URLs computed by scripts. It
// does not isolate a document: built pages must still be treated as untrusted.
const pagePolicy = `<meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; font-src data:; media-src data:; base-uri 'none'; form-action 'none'">`
const viewport = `<meta name="viewport" content="width=device-width, initial-scale=1">`

// Build compiles one offline document in memory. It neither evaluates the
// supplied scripts nor type-checks TSX or verifies browser behavior.
func Build(source []byte, runtime, style string) ([]byte, error) {
	text := strings.TrimPrefix(string(source), "\ufeff")
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) || strings.TrimSpace(text) == "" {
		return nil, errors.New("artifact: expected non-empty UTF-8 source")
	}
	if runtime == "" || runtime == "auto" {
		runtime = "react"
		if strings.HasPrefix(strings.TrimSpace(text), "<") {
			runtime = "html"
		}
	}
	css, err := StyleCSS(style)
	if err != nil {
		return nil, err
	}
	assets := `<style id="kontora-style">` + css + "\n</style><style>" + ComponentCSS + "\n" + MotionCSS + "\n</style><script>" + MotionJS + "\n</script>"
	switch runtime {
	case "html":
		return buildHTML(text, assets)
	case "react":
		return buildReact(text, assets)
	default:
		return nil, fmt.Errorf("unknown artifact runtime %q: expected auto, html or react", runtime)
	}
}

const reactEntry = `import App from 'artifact.tsx';
ReactDOM.createRoot(document.getElementById('root')).render(React.createElement(App));`

func buildReact(source, assets string) ([]byte, error) {
	if err := checkScript(source, "artifact.tsx", api.LoaderTSX); err != nil {
		return nil, err
	}
	js, err := bundle(reactEntry, "entry.js", api.LoaderJS, source, api.FormatIIFE)
	if err != nil {
		return nil, err
	}
	return []byte(`<!doctype html><html><head>` + pagePolicy + viewport + assets +
		`</head><body><div id="root"></div><script>/*` + reactLicense + "*/\n" +
		reactJS + "\n" + reactDOMJS + "\n" + js + "\n</script></body></html>"), nil
}

// Keep unused value imports visible to the resolver. Type-only imports don't
// introduce runtime dependencies.
const compilerConfig = `{"compilerOptions":{"verbatimModuleSyntax":true}}`

var dynamicLoad = regexp.MustCompile(`\b(?:import(?:\.(?:source|defer))?\s*\(|require\b)`)
var resourceLiteral = regexp.MustCompile(`(?i)\b(?:fetch\s*\(|(?:src|srcset|poster|href)\s*[:=]\s*\{?)\s*["'\x60]([^"'\x60]+)`)

// esbuild may escape the CSS quotes inside a JavaScript string. Skip the
// JavaScript URL constructor, which parses a URL without loading anything.
var cssURL = regexp.MustCompile(`\bnew URL\(|(?i)\burl\(\s*\\?["'\x60]?([^)]*)\)`)

func hasExternalURL(value string) bool {
	for _, match := range cssURL.FindAllStringSubmatchIndex(value, -1) {
		if match[2] >= 0 && !inlineURL(value[match[2]:match[3]]) {
			return true
		}
	}
	return false
}

func checkScript(source, name string, loader api.Loader) error {
	opts := api.TransformOptions{
		Sourcefile: name, Loader: loader, TsconfigRaw: compilerConfig, LogLevel: api.LogLevelSilent,
	}
	parsed := api.Transform(source, opts)
	if err := diagnostics(parsed.Errors, parsed.Warnings); err != nil {
		return err
	}
	// Glob imports are expanded before OnResolve, so check before bundling.
	// Ask esbuild to rewrite global require and lower dynamic imports. Only
	// actual references change, not displayed code, comments or local names.
	if match := dynamicLoad.Find(parsed.Code); match != nil {
		opts.Define = map[string]string{"require": "__offlineRequire"}
		opts.Supported = map[string]bool{"dynamic-import": false, "import-source": false, "import-defer": false}
		probe := api.Transform(source, opts)
		if len(probe.Errors) > 0 || !bytes.Equal(parsed.Code, probe.Code) {
			keyword, _, _ := strings.Cut(string(match), "(")
			return sourceError(name, source, strings.LastIndex(source, keyword), "dynamic import and require are not allowed; use static imports")
		}
	}
	const external = "external resources are not allowed; inline data instead"
	if hasExternalURL(string(parsed.Code)) {
		return sourceError(name, source, strings.Index(source, "url("), external)
	}
	for _, match := range resourceLiteral.FindAllSubmatch(parsed.Code, -1) {
		url := string(match[1])
		if !inlineURL(strings.TrimSpace(url)) {
			return sourceError(name, source, strings.Index(source, url), external)
		}
	}
	return nil
}

// Every module is virtual. Never fall through to esbuild's filesystem,
// package.json, tsconfig or URL resolution, even for optional dependencies.
func bundle(text, name string, loader api.Loader, app string, format api.Format) (string, error) {
	modules := map[string]string{}
	if app != "" {
		// Force ESM even if the author forgot every export: otherwise esbuild
		// supplies a synthetic CommonJS default instead of diagnosing it.
		modules["artifact.tsx"] = app + "\nexport {};"
		modules["react"] = `module.exports = globalThis.React;`
		modules["@kontora/artifacts"] = ReactComponents
	}
	plugin := api.Plugin{Name: "offline", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			if args.Kind == api.ResolveCSSURLToken && inlineURL(args.Path) {
				return api.OnResolveResult{Path: args.Path, External: true}, nil
			}
			_, known := modules[args.Path]
			if !known || args.Kind != api.ResolveJSImportStatement || (args.Path == "artifact.tsx" && args.Importer != "entry.js") {
				return api.OnResolveResult{}, fmt.Errorf("import %q is not allowed in an offline artifact", args.Path)
			}
			return api.OnResolveResult{Namespace: "artifact", Path: args.Path}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "artifact"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			return api.OnLoadResult{Contents: new(modules[args.Path]), Loader: api.LoaderTSX}, nil
		})
	}}
	classic := loader == api.LoaderJS && format == api.FormatDefault
	result := api.Build(api.BuildOptions{
		Stdin:   &api.StdinOptions{Contents: text, Sourcefile: name, Loader: loader},
		Plugins: []api.Plugin{plugin}, Bundle: true, Write: false, TsconfigRaw: compilerConfig,
		Format: format, Metafile: classic, Target: api.ES2022, LogLevel: api.LogLevelSilent,
		MinifyWhitespace: true, MinifyIdentifiers: true, LegalComments: api.LegalCommentsNone,
	})
	if err := diagnostics(result.Errors, result.Warnings); err != nil {
		return "", err
	}
	// HTML keeps the original script. Don't let bundling silently strip
	// module syntax that a browser would reject in a classic script.
	if classic {
		var meta struct {
			Inputs map[string]struct{ Format string }
		}
		if err := json.Unmarshal([]byte(result.Metafile), &meta); err != nil {
			return "", err
		}
		for _, input := range meta.Inputs {
			if input.Format == "esm" {
				return "", sourceError(name, text, len(text)-len(strings.TrimLeft(text, " \r\n\t")), `module syntax (import/export) is not allowed in a classic script; use type="module"`)
			}
		}
	}
	if len(result.OutputFiles) != 1 {
		return "", fmt.Errorf("expected one inline bundle, got %d files", len(result.OutputFiles))
	}
	return string(result.OutputFiles[0].Contents), nil
}

func diagnostics(errs, warnings []api.Message) error {
	if len(errs)+len(warnings) == 0 {
		return nil
	}
	lines := api.FormatMessages(errs, api.FormatMessagesOptions{Kind: api.ErrorMessage})
	lines = append(lines, api.FormatMessages(warnings, api.FormatMessagesOptions{Kind: api.WarningMessage})...)
	return errors.New(strings.TrimSpace(strings.Join(lines, "")))
}

func sourceError(name, source string, offset int, message string) error {
	prefix := source[:max(0, offset)]
	return fmt.Errorf("%s:%d:%d: %s", name, strings.Count(prefix, "\n")+1, len(prefix)-strings.LastIndexByte(prefix, '\n'), message)
}
