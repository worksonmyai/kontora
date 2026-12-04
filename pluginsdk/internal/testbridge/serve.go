// Package testbridge lets plugintest use the SDK server without exporting a second Serve API.
package testbridge

import "io"

// Serve is set by pluginsdk at initialization and accepts a pluginsdk.Plugin.
var Serve func(plugin any, stream io.ReadWriter) error
