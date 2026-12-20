package web

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/stretchr/testify/require"
)

func TestAssetPack(t *testing.T) {
	script := bytes.Repeat([]byte("console.log('packed');\n"), 100)
	document := append([]byte(`<html `+documentTheme+`>`), bytes.Repeat([]byte("<p>packed</p>"), 100)...)
	index := newAsset("index.html", document)
	index.themeVariants = map[string]*staticAsset{
		"dark":  newAsset("index.html", themedDocument(document, "dark")),
		"light": newAsset("index.html", themedDocument(document, "light")),
	}
	assets := map[string]*staticAsset{
		"index.html":     index,
		uiBundleAsset:    newAsset(uiBundleAsset, script),
		uiSourceMapAsset: newLazyAsset(uiSourceMapAsset, bytes.Repeat([]byte("mapping"), 100)),
		"bundle/view.js": newAsset("bundle/view.js", script),
		"image.png":      newAsset("image.png", []byte{0, '\n', 255}),
	}
	assets["bundle/view.js"].cacheControl = cacheImmutable
	assets[uiBundleAsset].version = "test"
	var first, second bytes.Buffer
	require.NoError(t, writeAssetPack(&first, assets))
	require.NoError(t, writeAssetPack(&second, assets))
	require.Equal(t, first.Bytes(), second.Bytes())
	_, err := readAssetPack(first.Bytes()[:first.Len()-1])
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	got, err := readAssetPack(first.Bytes())
	require.NoError(t, err)
	require.Len(t, got, len(assets))
	svc := &documentThemeService{}
	srv := &Server{assets: got, svc: svc}
	for _, tc := range []struct {
		path, theme, encoding string
		want                  *staticAsset
	}{
		{"/", "", "br", index},
		{"/", "dark", "gzip", index.themeVariants["dark"]},
		{"/", "light", "br", index.themeVariants["light"]},
		{"/app.js", "", "br", assets[uiBundleAsset]},
		{"/app.js.map", "", "gzip", assets[uiSourceMapAsset]},
		{"/bundle/view.js", "", "br", assets["bundle/view.js"]},
		{"/image.png", "", "", assets["image.png"]},
	} {
		t.Run(tc.path+"/"+tc.theme, func(t *testing.T) {
			svc.mode = tc.theme
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			r.Header.Set("Accept-Encoding", tc.encoding)
			w := httptest.NewRecorder()
			srv.serveAsset(w, r)
			require.Equal(t, http.StatusOK, w.Code)
			require.Equal(t, tc.want.contentType, w.Header().Get("Content-Type"))
			require.Equal(t, tc.want.cacheControl, w.Header().Get("Cache-Control"))
			require.Equal(t, tc.encoding, w.Header().Get("Content-Encoding"))
			if tc.path == "/" {
				require.Equal(t, "</app.js?v=test>; rel=preload; as=script", w.Header().Get("Link"))
			}
			body := w.Body.Bytes()
			switch tc.encoding {
			case "br":
				require.Equal(t, ContentETag(body, "-br"), w.Header().Get("ETag"))
				plain, err := io.ReadAll(brotli.NewReader(w.Body))
				require.NoError(t, err)
				body = plain
			case "gzip":
				require.Equal(t, ContentETag(body, "-gz"), w.Header().Get("ETag"))
				body = gunzip(t, body)
			default:
				require.Equal(t, tc.want.etag, w.Header().Get("ETag"))
			}
			require.Equal(t, tc.want.body, body)
		})
	}
}
