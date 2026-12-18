package worker

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
)

func childLogger(enabled bool) *slog.Logger {
	if !enabled {
		return nil
	}
	w := &logWriter{remaining: 64 << 10}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug})).WithGroup("fields")
}

type logWriter struct{ remaining int }

func (w *logWriter) Write(data []byte) (int, error) {
	if len(data) > w.remaining {
		return len(data), nil
	}
	w.remaining -= len(data)
	return len(data), callParent("log", json.RawMessage(data), nil)
}

func replayLog(ctx context.Context, logger *slog.Logger, data json.RawMessage) error {
	if logger == nil {
		return nil
	}
	var entry struct {
		Level  slog.Level
		Msg    string
		Fields map[string]any
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		return err
	}
	attrs := make([]slog.Attr, 0, len(entry.Fields))
	for _, key := range slices.Sorted(maps.Keys(entry.Fields)) {
		attrs = append(attrs, slog.Any(key, entry.Fields[key]))
	}
	logger.LogAttrs(ctx, entry.Level, entry.Msg, attrs...)
	return nil
}
