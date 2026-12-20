package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/andybalholm/brotli"
)

// The first line is a JSON index. The bodies follow in index order so the
// server can serve slices of the embed without copying or decoding them.
type packedAsset struct {
	Name, Theme, Version       string
	ContentType, CacheControl  string
	ETag, GzipETag, BrotliETag string
	Size, GzipSize, BrotliSize int
}

func WritePrebuiltAssets(out io.Writer) error {
	assets, err := buildAssets()
	if err != nil {
		return err
	}
	return writeAssetPack(out, assets)
}

func writeAssetPack(out io.Writer, assets map[string]*staticAsset) error {
	var data bytes.Buffer
	index := make([]packedAsset, 0, len(assets))
	w := brotli.NewWriterLevel(nil, 9)
	add := func(name, theme string, a *staticAsset) error {
		entry := packedAsset{
			Name: name, Theme: theme, Version: a.version,
			ContentType: a.contentType, CacheControl: a.cacheControl,
			Size: len(a.body), ETag: a.etag,
		}
		data.Write(a.body)
		if a.gzipBody != nil {
			gz := gzipBytesAtLevel(a.body, gzip.BestCompression)
			entry.GzipSize, entry.GzipETag = len(gz), ContentETag(gz, "-gz")
			data.Write(gz)
			br, err := compressBrotli(w, a.body, len(gz))
			if err != nil {
				return fmt.Errorf("compress %s: %w", name, err)
			}
			if br != nil {
				entry.BrotliSize, entry.BrotliETag = len(br.body), br.etag
				data.Write(br.body)
			}
		}
		index = append(index, entry)
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(assets)) {
		a := assets[name]
		if err := add(name, "", a); err != nil {
			return err
		}
		for _, theme := range slices.Sorted(maps.Keys(a.themeVariants)) {
			if err := add(name, theme, a.themeVariants[theme]); err != nil {
				return err
			}
		}
	}
	if err := json.NewEncoder(out).Encode(index); err != nil {
		return err
	}
	_, err := data.WriteTo(out)
	return err
}

func readAssetPack(pack []byte) (map[string]*staticAsset, error) {
	header, payload, ok := bytes.Cut(pack, []byte{'\n'})
	if !ok {
		return nil, fmt.Errorf("missing web asset index")
	}
	var index []packedAsset
	if err := json.Unmarshal(header, &index); err != nil {
		return nil, fmt.Errorf("read web asset index: %w", err)
	}
	data := bytes.NewBuffer(payload)
	assets := make(map[string]*staticAsset, len(index))
	for _, entry := range index {
		a, err := entry.read(data)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", entry.Name, err)
		}
		if entry.Theme == "" {
			assets[entry.Name] = a
			continue
		}
		base := assets[entry.Name]
		if base == nil {
			return nil, fmt.Errorf("missing base asset for %s", entry.Name)
		}
		if base.themeVariants == nil {
			base.themeVariants = make(map[string]*staticAsset)
		}
		base.themeVariants[entry.Theme] = a
	}
	if data.Len() != 0 || assets["index.html"] == nil {
		return nil, fmt.Errorf("invalid web asset index")
	}
	return assets, nil
}

func (p packedAsset) read(data *bytes.Buffer) (*staticAsset, error) {
	if p.Size < 0 || p.GzipSize < 0 || p.BrotliSize < 0 {
		return nil, fmt.Errorf("negative web asset size")
	}
	body, gz, br := data.Next(p.Size), data.Next(p.GzipSize), data.Next(p.BrotliSize)
	if len(body) != p.Size || len(gz) != p.GzipSize || len(br) != p.BrotliSize {
		return nil, io.ErrUnexpectedEOF
	}
	a := &staticAsset{
		contentType: p.ContentType, cacheControl: p.CacheControl, version: p.Version,
		body: body, etag: p.ETag, gzipETag: p.GzipETag,
	}
	if len(gz) != 0 {
		a.gzipBody = func() []byte { return gz }
	}
	if len(br) != 0 {
		a.br.Store(&brotliAsset{body: br, etag: p.BrotliETag})
	}
	return a, nil
}
