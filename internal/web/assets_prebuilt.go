//go:build prebuilt_web

package web

import (
	_ "embed"
	"sync"
)

//go:embed assets.bin
var prebuiltAssets []byte

var productionAssets = sync.OnceValues(func() (map[string]*staticAsset, error) {
	return readAssetPack(prebuiltAssets)
})
