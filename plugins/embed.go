package plugins

import "embed"

// Standalone packages require installation with their library files.
//
//go:embed github/plugin.lua slack/plugin.lua
var Scripts embed.FS
