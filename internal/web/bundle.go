package web

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/evanw/esbuild/pkg/api"
)

// Entry points are relative to the UI source root.
const (
	uiEntry       = "index.js"
	settingsEntry = "settings_codec.js"
	statsEntry    = "stats_charts.js"
)

// uiNamespace keeps the UI sources out of esbuild's own file namespace: the
// plugin reads them through an fs.FS (the embed, or the dev directory), never
// off disk by absolute path.
const uiNamespace = "kontora-ui"

// webDirEnv holds a repo root to serve the UI from instead of the embedded
// copy. serveAsset reads it per request, so an edit shows up on a reload.
const webDirEnv = "KONTORA_WEB_DIR"

func devWebDir() string { return os.Getenv(webDirEnv) }

// uiBuild is the compiled web UI: one script and the sourcemap it links to.
type uiBuild struct {
	js        []byte
	sourceMap []byte
}

// uiBundle returns the compiled web UI.
//
// The dev path reads $DIR/internal/web/ui and nothing else: falling back to
// the embedded copy per file would resurrect a module deleted from the working
// tree. Its error names the variable and the directory, because every way of
// pointing it somewhere wrong ends in the same esbuild message about a missing
// entry point.
func uiBundle() (uiBuild, error) {
	dir := devWebDir()
	if dir == "" {
		return embeddedUIBundle()
	}
	src := filepath.Join(dir, "internal", "web", "ui")
	bundle, err := buildUIBundle(os.DirFS(src), false)
	if err != nil {
		return uiBuild{}, fmt.Errorf("%s=%s: building the web UI from %s: %w", webDirEnv, dir, src, err)
	}
	return bundle, nil
}

// embeddedUIBundle compiles the sources baked into the binary. They cannot
// change while the process runs, so the result is built once and kept.
var embeddedUIBundle = sync.OnceValues(func() (uiBuild, error) {
	sources, err := fs.Sub(uiFS, "ui")
	if err != nil {
		return uiBuild{}, err
	}
	return buildUIBundle(sources, true)
})

// index.html loads /app.js before Alpine. A module would defer execution until
// after Alpine starts, so the main bundle must stay a classic script.
func buildUIBundle(sources fs.FS, production bool) (uiBuild, error) {
	return compileUI(sources, uiEntry, uiBundleAsset, production)
}

func buildScreenBundle(view, entry string) (uiBuild, error) {
	sources, err := fs.Sub(uiFS, "ui")
	if err != nil {
		return uiBuild{}, err
	}
	return compileUI(sources, entry, view+".js", true)
}

// Errors carry esbuild's own messages, which name the file and line.
//
// A warning fails the build too. esbuild reports a duplicate object key as a
// warning, and that is the defect a component split across a dozen mixin
// literals invites: the later definition silently wins and the method it
// replaced is simply gone.
func compileUI(sources fs.FS, entry, outfile string, production bool) (uiBuild, error) {
	options := api.BuildOptions{
		EntryPoints: []string{entry},
		Outfile:     outfile,
		Bundle:      true,
		Format:      api.FormatIIFE,
		Target:      api.ES2022,
		// Alpine expressions in the markup refer to component properties by
		// name. Minify local identifiers, but leave MangleProps unset.
		MinifyIdentifiers: production,
		MinifySyntax:      production,
		MinifyWhitespace:  production,
		// Link the original sources so only DevTools downloads the map.
		Sourcemap: api.SourceMapLinked,
		Plugins:   []api.Plugin{uiPlugin(sources, entry)},
		Write:     false,
		LogLevel:  api.LogLevelSilent,
	}
	if entry != uiEntry {
		options.Format = api.FormatESModule
		// Link the hashed map after appending the template to the module.
		options.Sourcemap = api.SourceMapExternal
	} else if production {
		options.Define = map[string]string{"KONTORA_LAZY_SCREENS": "true"}
	}
	result := api.Build(options)
	if msgs := buildMessages(result); msgs != "" {
		return uiBuild{}, errors.New(msgs)
	}
	var out uiBuild
	for _, f := range result.OutputFiles {
		switch path.Base(filepath.ToSlash(f.Path)) {
		case outfile:
			out.js = f.Contents
		case outfile + ".map":
			out.sourceMap = f.Contents
		}
	}
	if len(result.OutputFiles) != 2 || out.js == nil || out.sourceMap == nil {
		return uiBuild{}, fmt.Errorf("web UI bundle: esbuild produced %d output files, want %s and %s",
			len(result.OutputFiles), outfile, outfile+".map")
	}
	return out, nil
}

// buildMessages formats everything esbuild complained about, or returns "" when
// it complained about nothing.
func buildMessages(result api.BuildResult) string {
	out := make([]string, 0, len(result.Errors)+len(result.Warnings))
	out = append(out, api.FormatMessages(result.Errors, api.FormatMessagesOptions{Kind: api.ErrorMessage})...)
	out = append(out, api.FormatMessages(result.Warnings, api.FormatMessagesOptions{Kind: api.WarningMessage})...)
	return strings.TrimSpace(strings.Join(out, ""))
}

// uiPlugin teaches esbuild to read from sources instead of the filesystem.
func uiPlugin(sources fs.FS, entry string) api.Plugin {
	return api.Plugin{
		Name: "kontora-ui",
		Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: `.*`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				if args.Kind == api.ResolveEntryPoint {
					// Not args.Path: esbuild rewrites the entry to
					// "./name.js" when the daemon's working directory holds a
					// file of that name, and fs.FS rejects that spelling.
					return api.OnResolveResult{Path: entry, Namespace: uiNamespace}, nil
				}
				if strings.HasPrefix(args.Path, "/") {
					return externalVendorImport(args)
				}
				// There is no package manager here, so a bare import would
				// resolve to nothing. Fail the build instead.
				if !strings.HasPrefix(args.Path, "./") && !strings.HasPrefix(args.Path, "../") {
					return api.OnResolveResult{}, fmt.Errorf(
						"%q is imported by %q but is not a relative path", args.Path, args.Importer)
				}
				resolved, err := resolveUISource(sources, path.Join(path.Dir(args.Importer), args.Path))
				if err != nil {
					return api.OnResolveResult{}, err
				}
				return api.OnResolveResult{Path: resolved, Namespace: uiNamespace}, nil
			})

			build.OnLoad(api.OnLoadOptions{Filter: `.*`, Namespace: uiNamespace},
				func(args api.OnLoadArgs) (api.OnLoadResult, error) {
					body, err := fs.ReadFile(sources, args.Path)
					if err != nil {
						return api.OnLoadResult{}, err
					}
					contents := string(body)
					return api.OnLoadResult{Contents: &contents, Loader: api.LoaderJS}, nil
				})
		},
	}
}

// externalVendorImport handles an absolute path: a URL the browser fetches
// itself, which is how the UI reaches the vendored xterm and yaml modules.
//
// Only a dynamic import() may go out this way. esbuild turns an external
// static import under FormatIIFE into a __require() call whose shim throws in
// the browser, which kills the bundle before it assigns globalThis.kontora and
// leaves a blank page behind a green build. The target has to exist too, so a
// version bump that misses one of these paths fails here rather than 404ing at
// runtime.
func externalVendorImport(args api.OnResolveArgs) (api.OnResolveResult, error) {
	if args.Kind != api.ResolveJSDynamicImport {
		return api.OnResolveResult{}, fmt.Errorf(
			"%q is imported by %q with a static import; a vendored module must be reached through import()",
			args.Path, args.Importer)
	}
	if _, err := fs.Stat(staticFS, "static"+args.Path); err != nil {
		return api.OnResolveResult{}, fmt.Errorf("no vendored asset at %q, imported by %q", args.Path, args.Importer)
	}
	return api.OnResolveResult{Path: args.Path, External: true}, nil
}

// resolveUISource turns an import target into a path that exists in sources,
// adding .js when the import carries no extension.
func resolveUISource(sources fs.FS, target string) (string, error) {
	if path.Ext(target) == "" {
		target += ".js"
	}
	if _, err := fs.Stat(sources, target); err != nil {
		return "", fmt.Errorf("no web UI module at %q", target)
	}
	return target, nil
}
