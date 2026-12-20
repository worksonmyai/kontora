//go:build prebuilt_web

package web

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPrebuiltAssetsMatchSources(t *testing.T) {
	got, err := loadAssets()
	require.NoError(t, err)
	want, err := buildAssets()
	require.NoError(t, err)
	require.Len(t, got, len(want))
	for name, source := range want {
		asset := got[name]
		require.NotNil(t, asset, name)
		require.True(t, bytes.Equal(source.body, asset.body), name)
		require.Equal(t, source.version, asset.version, name)
		require.Equal(t, source.cacheControl, asset.cacheControl, name)
		require.Equal(t, source.etag, asset.etag, name)
		require.Equal(t, source.gzipBody != nil, asset.gzipBody != nil, name)
		for mode, variant := range source.themeVariants {
			gotVariant := asset.themeVariants[mode]
			require.NotNil(t, gotVariant, mode)
			require.True(t, bytes.Equal(variant.body, gotVariant.body), mode)
			require.NotNil(t, gotVariant.br.Load(), mode)
		}
	}
	for _, name := range []string{"index.html", uiBundleAsset, uiStylesAsset, uiSourceMapAsset} {
		require.NotNil(t, got[name].br.Load(), name)
	}
}
