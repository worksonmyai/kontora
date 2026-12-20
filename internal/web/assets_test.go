package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestServer_VendoredAssets verifies the self-hosted front-end assets are
// embedded and served with the right content types. The .mjs check matters:
// app.js loads xterm via dynamic import(), and browsers reject ES modules that
// aren't served with a JavaScript MIME type.
func TestServer_VendoredAssets(t *testing.T) {
	srv := newTestServer(t)

	cases := []struct {
		path     string
		wantType string
	}{
		{"/app.js", "javascript"},
		{"/app.js.map", "application/json"},
		{"/app.css", "text/css"},
		{"/theme.js", "javascript"},
		{"/tips.js", "javascript"},
		{"/vendor/yaml@2.9.1/yaml.mjs", "javascript"},
		{"/vendor/alpinejs@3.17.6/cdn.min.js", "javascript"},
		{"/vendor/sortablejs@1.15.7/Sortable.min.js", "javascript"},
		{"/vendor/marked@18.4.1/marked.umd.js", "javascript"},
		{"/vendor/dompurify@3.5.1/purify.min.js", "javascript"},
		{"/vendor/xterm@6.0.0/xterm.css", "text/css"},
		{"/vendor/xterm@6.0.0/xterm.mjs", "javascript"},
		{"/vendor/addon-fit@0.11.0/addon-fit.mjs", "javascript"},
		{"/vendor/addon-unicode11@0.9.0/addon-unicode11.mjs", "javascript"},
		{"/vendor/addon-webgl@0.19.0/addon-webgl.mjs", "javascript"},
		{"/vendor/fonts/fonts.css", "text/css"},
		{"/kotik.png", "image/png"},
		{"/vendor/fonts/dm-sans-latin.woff2", "font/woff2"},
		{"/vendor/fonts/jetbrains-mono-latin.woff2", "font/woff2"},
	}

	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			resp, err := http.Get("http://" + srv.Addr() + tc.path)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Contains(t, resp.Header.Get("Content-Type"), tc.wantType)
		})
	}
}

func TestServer_InstallMetadata(t *testing.T) {
	srv := startAuthTestServer(t, &mockService{}, "secret")
	const manifestPath = "/manifest.webmanifest"
	const touchIconPath = "/apple-touch-icon.png"
	for _, path := range []string{"/", "/index.html"} {
		t.Run(path, func(t *testing.T) {
			page := rawGet(t, srv, path, nil)
			require.Equal(t, http.StatusOK, page.status)
			assert.Contains(t, string(page.body), `<link rel="manifest" href="`+manifestPath+`">`)
			assert.Contains(t, string(page.body), `<link rel="apple-touch-icon" href="`+touchIconPath+`">`)
		})
	}

	resp := rawGet(t, srv, manifestPath, nil)
	require.Equal(t, http.StatusOK, resp.status)
	assert.Equal(t, "application/manifest+json", resp.get("Content-Type"))
	type icon struct {
		Src   string `json:"src"`
		Sizes string `json:"sizes"`
		Type  string `json:"type"`
	}
	var manifest struct {
		ID              string `json:"id"`
		Name            string `json:"name"`
		ShortName       string `json:"short_name"`
		StartURL        string `json:"start_url"`
		Scope           string `json:"scope"`
		Display         string `json:"display"`
		BackgroundColor string `json:"background_color"`
		ThemeColor      string `json:"theme_color"`
		Icons           []icon `json:"icons"`
	}
	require.NoError(t, json.Unmarshal(resp.body, &manifest))
	assert.Equal(t, "/", manifest.ID)
	assert.Equal(t, "Kontora", manifest.Name)
	assert.Equal(t, "Kontora", manifest.ShortName)
	assert.Equal(t, "/", manifest.StartURL)
	assert.Equal(t, "/", manifest.Scope)
	assert.Equal(t, "standalone", manifest.Display)
	assert.Equal(t, "#10121a", manifest.BackgroundColor)
	assert.Equal(t, "#10121a", manifest.ThemeColor)
	require.ElementsMatch(t, []icon{
		{Src: "/pwa-icon-192.png", Sizes: "192x192", Type: "image/png"},
		{Src: "/pwa-icon-512.png", Sizes: "512x512", Type: "image/png"},
	}, manifest.Icons)

	for _, icon := range append(manifest.Icons, icon{Src: touchIconPath, Sizes: "180x180", Type: "image/png"}) {
		t.Run(icon.Src, func(t *testing.T) {
			resp := rawGet(t, srv, icon.Src, nil)
			require.Equal(t, http.StatusOK, resp.status)
			assert.Equal(t, icon.Type, resp.get("Content-Type"))
			img, err := png.Decode(bytes.NewReader(resp.body))
			require.NoError(t, err)
			assert.Equal(t, icon.Sizes, fmt.Sprintf("%dx%d", img.Bounds().Dx(), img.Bounds().Dy()))
		})
	}
}

// TestServer_UISourceMapIsLinked keeps the map out of /app.js. Inline, it was
// two thirds of the script every page load downloaded; linked, a browser
// fetches it only while DevTools is open.
func TestServer_UISourceMapIsLinked(t *testing.T) {
	srv := newTestServer(t)

	js := string(rawGet(t, srv, "/app.js", nil).body)
	assert.NotContains(t, js, "sourceMappingURL=data:")
	assert.True(t, strings.HasSuffix(strings.TrimSpace(js), "//# sourceMappingURL="+uiSourceMapAsset), "the script does not link its map")

	resp := rawGet(t, srv, "/"+uiSourceMapAsset, nil)
	require.Equal(t, http.StatusOK, resp.status)
	sources := checkUISourceMap(t, resp.body, "tickets.js")
	for _, entry := range []string{settingsEntry, statsEntry} {
		assert.False(t, slices.ContainsFunc(sources, func(s string) bool { return strings.HasSuffix(s, entry) }),
			"%s must not be in the startup bundle", entry)
	}
}

func checkUISourceMap(t *testing.T, body []byte, name string) []string {
	t.Helper()
	var sourceMap struct {
		Sources        []string `json:"sources"`
		SourcesContent []string `json:"sourcesContent"`
		Mappings       string   `json:"mappings"`
	}
	require.NoError(t, json.Unmarshal(body, &sourceMap))
	assert.NotEmpty(t, sourceMap.Mappings)
	require.Len(t, sourceMap.SourcesContent, len(sourceMap.Sources))
	i := slices.IndexFunc(sourceMap.Sources, func(s string) bool { return strings.HasSuffix(s, name) })
	require.NotEqual(t, -1, i, "the map does not name %s: %v", name, sourceMap.Sources)
	source, err := uiFS.ReadFile("ui/" + name)
	require.NoError(t, err)
	assert.Equal(t, string(source), sourceMap.SourcesContent[i])
	return sourceMap.Sources
}

func TestServer_StartupStylesheet(t *testing.T) {
	srv := newTestServer(t)
	html := string(rawGet(t, srv, "/", nil).body)
	require.Equal(t, 1, strings.Count(html, `rel="stylesheet"`))
	link := regexp.MustCompile(`<link rel="stylesheet" href="([^"]+)">`).FindStringSubmatch(html)
	require.NotNil(t, link)
	assert.Less(t, strings.Index(html, link[0]), strings.Index(html, "<style>"))

	bundle := rawGet(t, srv, link[1], gzipHeader())
	require.Equal(t, http.StatusOK, bundle.status)
	assert.Equal(t, "text/css; charset=utf-8", bundle.get("Content-Type"))
	require.Equal(t, "gzip", bundle.get("Content-Encoding"))
	body := gunzip(t, bundle.body)
	assert.Equal(t, "/bundle/app.css?v="+strings.Trim(ContentETag(body, ""), `"`)[:12], link[1])
	css := string(body)
	assert.Contains(t, css, "url(/kotik.png)")
	for _, family := range []string{"dm-sans", "jetbrains-mono"} {
		font := "/vendor/fonts/" + family + "-latin"
		assert.NotContains(t, html, `href="`+font+`.woff2" crossorigin`)
		assert.Contains(t, css, "url("+font+".woff2)")
		assert.Contains(t, css, "url("+font+"-ext.woff2)")
	}

	// Apart from the font paths, the bundle must contain the original files
	// in cascade order. Old documents can still request each file separately.
	css = strings.ReplaceAll(css, "url(/vendor/fonts/", "url(")
	separateBytes := 0
	for _, path := range []string{"/app.css", "/automations.css", "/bots.css", "/bot-chat.css", "/vendor/fonts/fonts.css"} {
		source, err := staticFS.ReadFile("static" + path)
		require.NoError(t, err)
		resp := rawGet(t, srv, path, gzipHeader())
		require.Equal(t, http.StatusOK, resp.status, path)
		assert.True(t, bytes.Equal(source, gunzip(t, resp.body)), "standalone %s changed", path)
		separateBytes += len(resp.body)
		var ok bool
		css, ok = strings.CutPrefix(strings.TrimSpace(css), strings.TrimSpace(string(source)))
		require.True(t, ok, "missing or out of order: %s", path)
	}
	assert.Empty(t, strings.TrimSpace(css))
	t.Logf("gzipped CSS: %d bytes in five requests, %d bytes in one", separateBytes, len(bundle.body))
	assert.Less(t, len(bundle.body), separateBytes)
}

func TestServer_StartupScreens(t *testing.T) {
	srv := newTestServer(t)
	html := string(rawGet(t, srv, "/", nil).body)
	require.NotContains(t, html, `src="/vendor/`)
	require.NotContains(t, html, `src="/tips.js`)
	require.NotContains(t, html, `rel="preload" as="font"`)
	for _, view := range []string{"automations", "settings", "stats", "bots"} {
		t.Run(view, func(t *testing.T) {
			match := regexp.MustCompile(`data-screen="` + view + `" data-module="(/bundle/` + view + `-[0-9a-f]{16}\.js)"`).FindStringSubmatch(html)
			require.NotNil(t, match)
			module := rawGet(t, srv, match[1], nil)
			require.Equal(t, http.StatusOK, module.status)
			assert.Equal(t, cacheImmutable, module.get("Cache-Control"))
			assert.Equal(t, "/bundle/"+view+"-"+strings.Trim(ContentETag(module.body, ""), `"`)[:16]+".js", match[1])
			code, markup, ok := bytes.Cut(module.body, []byte("export default "))
			require.True(t, ok)
			if view == "settings" || view == "stats" {
				entry, factory := settingsEntry, "createSettingsCodec"
				if view == "stats" {
					entry, factory = statsEntry, "createStatsCharts"
				}
				assert.True(t, bytes.Contains(code, []byte(factory)))
				assert.False(t, bytes.Contains(code, []byte("import(")))
				var link []byte
				markup, link, ok = bytes.Cut(markup, []byte("\n//# sourceMappingURL="))
				require.True(t, ok)
				mapName := strings.TrimSpace(string(link))
				resp := rawGet(t, srv, "/bundle/"+mapName, nil)
				require.Equal(t, http.StatusOK, resp.status)
				assert.Equal(t, cacheImmutable, resp.get("Cache-Control"))
				assert.Equal(t, "application/json", resp.get("Content-Type"))
				assert.Equal(t, view+"-"+strings.Trim(ContentETag(resp.body, ""), `"`)[:16]+".js.map", mapName)
				checkUISourceMap(t, resp.body, entry)
			} else {
				assert.Empty(t, code)
			}
			var content string
			require.NoError(t, json.Unmarshal(markup, &content))
			assert.NotContains(t, html, content)
			original, err := staticFS.ReadFile("static/index.html")
			require.NoError(t, err)
			assert.Contains(t, string(original), content)
			assert.Greater(t, len(content), 10000)
		})
	}
}

// TestServer_VersionedAssetURLs covers the reload path: index.html is the one
// response that revalidates, and every script and stylesheet it names carries
// a content hash that makes its bytes cacheable without asking again.
func TestServer_VersionedAssetURLs(t *testing.T) {
	srv := newTestServer(t)
	page := rawGet(t, srv, "/", nil)
	html := string(page.body)

	cases := []struct {
		path          string
		wantVersioned bool
	}{
		{"/app.js", true},
		{"/bundle/app.css", true},
		{"/theme.js", true},
		{"/bundle/runtime.js", true},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			versioned := regexp.MustCompile(`"` + regexp.QuoteMeta(tc.path) + `\?v=([0-9a-f]+)"`).FindStringSubmatch(html)
			if !tc.wantVersioned {
				assert.Nil(t, versioned)
				assert.Contains(t, html, `"`+tc.path+`"`)
				return
			}
			require.NotNil(t, versioned, "index.html does not version %s", tc.path)
			assert.NotContains(t, html, `"`+tc.path+`"`)

			url := tc.path + "?v=" + versioned[1]
			if tc.path == "/app.js" {
				assert.Equal(t, "<"+url+">; rel=preload; as=script", page.get("Link"))
			}
			current := rawGet(t, srv, url, gzipHeader())
			require.Equal(t, http.StatusOK, current.status)
			assert.Equal(t, cacheImmutable, current.get("Cache-Control"))
			assert.Equal(t, rawGet(t, srv, tc.path, gzipHeader()).body, current.body)

			// A document from an older build names an older version, which the
			// current bytes must not answer for as immutable.
			stale := rawGet(t, srv, tc.path+"?v=000000000000", gzipHeader())
			assert.Equal(t, cacheRevalidate, stale.get("Cache-Control"))
		})
	}
}

type documentThemeService struct {
	mockService
	mode string
}

func (s *documentThemeService) ThemePreference() string { return s.mode }

func TestServer_DocumentTheme(t *testing.T) {
	for _, dev := range []bool{false, true} {
		name := "embedded"
		if dev {
			name = "development"
		}
		t.Run(name, func(t *testing.T) {
			if dev {
				dir := t.TempDir()
				static := filepath.Join(dir, "internal", "web", "static")
				require.NoError(t, os.MkdirAll(static, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(static, "index.html"),
					[]byte(`<html `+documentTheme+`>development document</html>`), 0o600))
				t.Setenv(webDirEnv, dir)
			}
			assets, err := buildAssets()
			require.NoError(t, err)
			svc := &documentThemeService{mode: `" invalid="`}
			srv := Server{assets: assets, svc: svc}
			get := func(etag string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.Header.Set("Accept-Encoding", "gzip")
				r.Header.Set("If-None-Match", etag)
				w := httptest.NewRecorder()
				srv.serveAsset(w, r)
				return w
			}
			before := get("")
			require.Equal(t, http.StatusOK, before.Code)
			assert.Contains(t, string(gunzip(t, before.Body.Bytes())), documentTheme)
			svc.mode = "light"
			after := get(before.Header().Get("ETag"))
			require.Equal(t, http.StatusOK, after.Code)
			assert.Equal(t, strconv.Itoa(after.Body.Len()), after.Header().Get("Content-Length"))
			html := string(gunzip(t, after.Body.Bytes()))
			assert.Contains(t, html, `data-theme-preference="light"`)
			assert.Equal(t, dev, strings.Contains(html, "development document"))
			assert.Equal(t, http.StatusNotModified, get(after.Header().Get("ETag")).Code)
		})
	}
}

// TestServer_NoExternalAssets guards against reintroducing runtime CDN
// dependencies: the page must load entirely from the embedded file server.
func TestServer_NoExternalAssets(t *testing.T) {
	srv := newTestServer(t)

	resp, err := http.Get("http://" + srv.Addr() + "/")
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	html := string(body)

	for _, host := range []string{"cdn.tailwindcss.com", "cdn.jsdelivr.net", "fonts.googleapis.com", "fonts.gstatic.com"} {
		assert.False(t, strings.Contains(html, host), "index.html still references external host %q", host)
	}
}

// TestServer_NoInlineScript keeps the document servable under script-src 'self'.
// Every script the page needs has to be its own file: the CSP carries no nonce,
// because the assets are compressed once at startup and rewriting the document
// per request would give up the ETag.
func TestServer_NoInlineScript(t *testing.T) {
	srv := newTestServer(t)

	resp, err := http.Get("http://" + srv.Addr() + "/")
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	// "</script>" does not contain the separator, so every piece but the first
	// starts at the attributes of an opening tag.
	pieces := strings.Split(string(body), "<script")
	require.Greater(t, len(pieces), 1, "index.html loads no scripts at all")
	for _, piece := range pieces[1:] {
		attrs, _, _ := strings.Cut(piece, ">")
		assert.Contains(t, attrs, "src=", "index.html carries an inline script element")
	}
}

// TestServer_DevStaticOverlay covers the rest of KONTORA_WEB_DIR: the JS is
// only half of the UI, and a markup or CSS edit has to reach the same reload.
// A name with no file in the working copy keeps serving the embedded one.
func TestServer_DevStaticOverlay(t *testing.T) {
	dir := t.TempDir()
	static := filepath.Join(dir, "internal", "web", "static")
	require.NoError(t, os.MkdirAll(static, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(static, "index.html"),
		[]byte("<html>devStaticMarker_4e21</html>\n"), 0o600))

	t.Setenv(webDirEnv, dir)
	srv := newTestServer(t)

	get := func(path string) string {
		resp, err := http.Get("http://" + srv.Addr() + path)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Empty(t, resp.Header.Get("Link"), "a dev page must not preload the embedded bundle")
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return string(body)
	}

	assert.Contains(t, get("/"), "devStaticMarker_4e21")
	assert.Contains(t, get("/app.css"), "--", "app.css is not in the working copy, so the embedded one serves")

	source, err := staticFS.ReadFile("static/index.html")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(static, "index.html"), source, 0o600))
	assert.True(t, get("/") == string(source), "dev must keep the original stylesheet links")
	for _, edit := range []string{".first {}", ".second {}"} {
		require.NoError(t, os.WriteFile(filepath.Join(static, "automations.css"), []byte(edit), 0o600))
		assert.Equal(t, edit, get("/automations.css"))
	}
}

// TestServer_DevBundleRebuilds covers the KONTORA_WEB_DIR path. The asset
// table is built once at startup, so /app.js has to be compiled in the request
// path or a browser reload would keep serving the copy from then.
func TestServer_DevBundleRebuilds(t *testing.T) {
	dir := t.TempDir()
	ui := filepath.Join(dir, "internal", "web", "ui")
	require.NoError(t, os.MkdirAll(ui, 0o755))
	write := func(body string) {
		require.NoError(t, os.WriteFile(filepath.Join(ui, "index.js"), []byte(body), 0o600))
	}

	// Markers no real bundle can contain: an assertion on a word like "first"
	// would pass against the embedded copy and hide the rebuild never
	// happening, which is the one thing this test exists to catch.
	const first, second = "devBundleMarker_c1f0", "devBundleMarker_9ab7"

	write("globalThis.kontora = () => ({ mark: '" + first + "' });\n")
	t.Setenv(webDirEnv, dir)
	srv := newTestServer(t)

	get := func() (int, string) {
		resp, err := http.Get("http://" + srv.Addr() + "/app.js")
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}

	status, body := get()
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, first)

	write("globalThis.kontora = () => ({ mark: '" + second + "' });\n")
	status, body = get()
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, second)
	assert.NotContains(t, body, first, "the reply still carries the previous build")
	sourceMap := rawGet(t, srv, "/"+uiSourceMapAsset, nil)
	assert.Equal(t, http.StatusOK, sourceMap.status)
	assert.Contains(t, string(sourceMap.body), second, "the map describes another build")

	// A broken edit must not fall back to the last good bundle. The esbuild
	// message goes to the log, not to an unauthenticated response body.
	write("function (\n")
	status, body = get()
	assert.Equal(t, http.StatusInternalServerError, status)
	assert.NotContains(t, body, dir, "the reply leaks the source path it read")
	assert.NotContains(t, body, second)
}
