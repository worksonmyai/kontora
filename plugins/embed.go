package plugins

import "embed"

//go:embed */plugin.lua
var Scripts embed.FS
