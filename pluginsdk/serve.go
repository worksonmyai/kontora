package pluginsdk

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/pluginsdk/internal/testbridge"
)

const modeEnv = "KONTORA_PLUGIN_MODE"

var startupMode = os.Getenv(modeEnv)
var startupOutput *os.File
var startupEncoder *pluginwire.Encoder
var startupOutputErr error

func init() {
	testbridge.Serve = func(plugin any, stream io.ReadWriter) error {
		s, err := newServer(plugin.(Plugin), pluginwire.NewEncoder(stream))
		if err != nil {
			return err
		}
		return s.serve(stream)
	}
	if startupMode != "describe" && startupMode != "serve" {
		return
	}
	// Child commands such as kontora must not enter plugin mode by inheritance.
	if startupOutputErr = os.Unsetenv(modeEnv); startupOutputErr != nil {
		return
	}
	startupOutput, startupOutputErr = redirectStdout()
	if startupOutputErr == nil && startupMode == "serve" {
		startupEncoder = pluginwire.NewEncoder(startupOutput)
		processLogger.Store(newLogger(startupEncoder))
	}
}

// Serve runs describe or serve mode and exits the process. Call it from main.
// The SDK redirects stdout during its own initialization. Packages that initialize
// before the SDK must not write to stdout.
func Serve(p Plugin) {
	if startupMode != "describe" && startupMode != "serve" {
		fmt.Fprintln(os.Stderr, "This is a Kontora plugin. Set `plugins.<name>.run` to this executable's path in your Kontora config.")
		os.Exit(2)
	}
	if err := run(p); err != nil {
		fmt.Fprintln(os.Stderr, "Kontora plugin:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func run(p Plugin) error {
	if startupOutputErr != nil {
		return startupOutputErr
	}
	defer startupOutput.Close()
	if startupMode == "describe" {
		d, err := descriptor(p)
		if err != nil {
			return err
		}
		return json.NewEncoder(startupOutput).Encode(d)
	}
	s, err := newServer(p, startupEncoder)
	if err != nil {
		return err
	}
	return s.serve(os.Stdin)
}
