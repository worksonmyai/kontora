package web

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/stretchr/testify/require"
)

func TestAssetEncoding(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   string
	}{
		{"", ""}, {"deflate", ""}, {"br", "br"}, {"br, gzip", "br"},
		{"br;q=0.25, gzip;q=0.9", "gzip"}, {"gzip; q=1.000, BR;Q=1", "br"},
		{"br;q=0.000, gzip;q=0", ""}, {"br;q=0.1, identity;q=0.5", ""},
		{"br;q=0, *;q=0.5", "gzip"}, {"*;q=0, identity", ""}, {"*;q=0", "refused"},
		{"identity;q=0, br;q=0, gzip;q=0", "refused"}, {"br;q=1.1, gzip", "gzip"},
		{"br;q=bad, gzip;q=0.001", "gzip"}, {"br;q=0.5, gzip;q=0.5", "br"},
	} {
		t.Run(tc.header, func(t *testing.T) {
			enc, ok := assetEncoding(http.Header{"Accept-Encoding": {tc.header}}, true, true)
			if !ok {
				enc = "refused"
			}
			require.Equal(t, tc.want, enc)
		})
	}
}

func TestBrotliAssets(t *testing.T) {
	assets, err := buildAssets()
	require.NoError(t, err)
	svc := &documentThemeService{}
	srv := &Server{assets: assets, svc: svc}
	get := func(url, accept, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, url, nil)
		r.Header.Set("Accept-Encoding", accept)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		srv.serveAsset(w, r)
		return w
	}
	initial := get("/", "gzip, br", "")
	require.Equal(t, "gzip", initial.Header().Get("Content-Encoding"))
	require.Equal(t, http.StatusNotAcceptable, get("/", "br, identity;q=0", "").Code)
	done := make(chan struct{})
	go func() { prepareBrotli(assets); close(done) }()
	for range 8 {
		w := get("/", "br, gzip", "")
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, []string{"br", "gzip"}, w.Header().Get("Content-Encoding"))
	}
	<-done
	check := func(url string, a *staticAsset) {
		t.Helper()
		w := get(url, "gzip, br", initial.Header().Get("ETag"))
		require.Equal(t, http.StatusOK, w.Code, url)
		require.Equal(t, "br", w.Header().Get("Content-Encoding"), url)
		require.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
		require.Equal(t, strconv.Itoa(w.Body.Len()), w.Header().Get("Content-Length"))
		require.Less(t, w.Body.Len(), len(a.gzipBody()))
		plain, err := io.ReadAll(brotli.NewReader(w.Body))
		require.NoError(t, err)
		require.True(t, bytes.Equal(a.body, plain), url)
		tag := w.Header().Get("ETag")
		require.NotEmpty(t, tag)
		require.NotEqual(t, a.etag, tag)
		require.NotEqual(t, a.gzipETag, tag)
		require.Equal(t, http.StatusNotModified, get(url, "br", tag).Code)
		require.Equal(t, http.StatusOK, get(url, "gzip", tag).Code)
	}
	check("/", assets["index.html"])
	for mode, variant := range assets["index.html"].themeVariants {
		svc.mode = mode
		check("/", variant)
	}
	for name, a := range assets {
		if name == "index.html" {
			continue
		}
		if a.br.Load() != nil {
			check("/"+name, a)
		}
	}
	for _, name := range []string{uiBundleAsset, uiStylesAsset, "vendor/xterm@6.0.0/xterm.mjs"} {
		require.NotNil(t, assets[name].br.Load(), name)
	}
	require.Nil(t, assets[uiSourceMapAsset].br.Load())
	require.Nil(t, assets["vendor/fonts/dm-sans-latin.woff2"].br.Load())

	server := httptest.NewServer(http.HandlerFunc(srv.serveAsset))
	defer server.Close()
	req, err := http.NewRequest(http.MethodHead, server.URL+srv.assets[uiBundleAsset].versionedURL(uiBundleAsset), nil)
	require.NoError(t, err)
	req.Header.Set("Accept-Encoding", "br")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Equal(t, "br", res.Header.Get("Content-Encoding"))
	require.Equal(t, cacheImmutable, res.Header.Get("Cache-Control"))
	require.Equal(t, int64(len(srv.assets[uiBundleAsset].br.Load().body)), res.ContentLength)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Empty(t, body)
}

func BenchmarkBrotliStartup(b *testing.B) {
	assets, err := buildAssets()
	require.NoError(b, err)
	for _, level := range []int{6, 11} {
		b.Run(strconv.Itoa(level), func(b *testing.B) {
			var size int
			b.ReportAllocs()
			for b.Loop() {
				w := brotli.NewWriterLevel(nil, level)
				size = 0
				for _, name := range []string{uiBundleAsset, "index.html", uiStylesAsset} {
					a := assets[name]
					a.prepareBrotli(w)
					size += len(a.br.Load().body)
				}
			}
			b.ReportMetric(float64(size), "compressed-B")
		})
	}
}
