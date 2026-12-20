//go:build !prebuilt_web

package web

import "sync"

var productionAssets = sync.OnceValues(func() (map[string]*staticAsset, error) {
	assets, err := buildAssets()
	if err == nil {
		go prepareBrotli(assets)
	}
	return assets, err
})
