package web

import (
	"bytes"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/andybalholm/brotli"
)

type brotliAsset struct {
	body []byte
	etag string
}

// A cold request can use gzip while the worker prepares Brotli. Process the
// startup assets first and reuse the encoder's workspace across files.
func prepareBrotli(assets map[string]*staticAsset) {
	w := brotli.NewWriterLevel(nil, 6)
	for _, name := range []string{uiBundleAsset, "index.html", uiStylesAsset} {
		assets[name].prepareBrotli(w)
	}
	for _, variant := range assets["index.html"].themeVariants {
		variant.prepareBrotli(w)
	}
	for name, a := range assets {
		switch path.Ext(name) {
		case ".js", ".mjs", ".css":
			if name != uiBundleAsset && name != uiStylesAsset && (a.version != "" || versionedVendorPath(name)) {
				a.prepareBrotli(w)
			}
		}
	}
}

func (a *staticAsset) prepareBrotli(w *brotli.Writer) {
	if a.gzipBody == nil {
		return
	}
	if br, err := compressBrotli(w, a.body, len(a.gzipBody())); err == nil && br != nil {
		a.br.Store(br)
	}
}

func compressBrotli(w *brotli.Writer, body []byte, gzipSize int) (*brotliAsset, error) {
	var buf bytes.Buffer
	w.Reset(&buf)
	if _, err := w.Write(body); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	if buf.Len() >= gzipSize {
		return nil, nil
	}
	return &brotliAsset{body: buf.Bytes(), etag: ContentETag(buf.Bytes(), "-br")}, nil
}

// An unlisted identity encoding is a fallback unless the client refuses it
// explicitly or excludes all unlisted encodings with *;q=0 (RFC 9110 §12.5.3).
func assetEncoding(h http.Header, hasBR, hasGzip bool) (string, bool) {
	br, gz, identity, wildcard := -1, -1, -1, -1
	for _, value := range h.Values("Accept-Encoding") {
		for part := range strings.SplitSeq(value, ",") {
			name, params, _ := strings.Cut(part, ";")
			q := encodingQuality(params)
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "br":
				br = q
			case "gzip":
				gz = q
			case "identity":
				identity = q
			case "*":
				wildcard = q
			}
		}
	}
	if br < 0 {
		br = wildcard
	}
	if gz < 0 {
		gz = wildcard
	}
	if !hasBR {
		br = 0
	}
	if !hasGzip {
		gz = 0
	}
	if br > 0 && br >= gz && br >= identity {
		return "br", true
	}
	if gz > 0 && gz >= identity {
		return "gzip", true
	}
	return "", identity > 0 || (identity < 0 && wildcard != 0)
}

func encodingQuality(params string) int {
	if params == "" {
		return 1000
	}
	key, value, ok := strings.Cut(params, "=")
	if !ok || !strings.EqualFold(strings.TrimSpace(key), "q") {
		return 0
	}
	whole, frac, _ := strings.Cut(strings.TrimSpace(value), ".")
	if (whole != "0" && whole != "1") || len(frac) > 3 || strings.Trim(frac, "0123456789") != "" {
		return 0
	}
	n, _ := strconv.Atoi(whole + frac + "000"[:3-len(frac)])
	if n > 1000 {
		return 0
	}
	return n
}
