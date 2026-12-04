package pluginsdk

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"sync/atomic"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

var processLogger atomic.Pointer[slog.Logger]

// Logger sends records to Kontora in serve mode. Outside serve mode it uses slog.Default.
func Logger() *slog.Logger {
	if logger := processLogger.Load(); logger != nil {
		return logger
	}
	return slog.Default()
}

func newLogger(out *pluginwire.Encoder) *slog.Logger {
	return slog.New(slog.NewJSONHandler(logWriter{out}, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	})).WithGroup("attrs")
}

type logWriter struct {
	out *pluginwire.Encoder
}

func (w logWriter) Write(line []byte) (int, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	p := pluginwire.LogParams{Attrs: make(map[string]any)}
	if err := dec.Decode(&p); err != nil {
		return 0, err
	}
	params, err := json.Marshal(p)
	if err != nil {
		return 0, err
	}
	if err := w.out.Encode(pluginwire.Message{JSONRPC: pluginwire.JSONRPC, Method: pluginwire.Log, Params: params}); err != nil {
		return 0, err
	}
	return len(line), nil
}
