package loggerutil

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
)

// Log file format, decided from JIMO_LOG_FORMAT on first sight of a value.
const (
	formatUnknown int32 = iota
	formatText
	formatJSON
)

var logFileFormat atomic.Int32

// useJSONFileFormat reports whether log records go to the file as JSON.
// While JIMO_LOG_FORMAT is unset (e.g. a program has not loaded .env yet) it
// answers "text" without deciding; the first non-empty value fixes the format
// for the rest of the process, so a file never mixes the two.
func useJSONFileFormat() bool {
	switch logFileFormat.Load() {
	case formatJSON:
		return true
	case formatText:
		return false
	}
	raw := strings.TrimSpace(strings.ToLower(os.Getenv("JIMO_LOG_FORMAT")))
	if raw == "" {
		return false
	}
	decided := formatText
	if raw == "json" {
		decided = formatJSON
	}
	logFileFormat.CompareAndSwap(formatUnknown, decided)
	return logFileFormat.Load() == formatJSON
}

// formatSwitchHandler sends each record to the JSON or the text file handler,
// per useJSONFileFormat.
type formatSwitchHandler struct {
	text slog.Handler
	json slog.Handler
}

func (h formatSwitchHandler) pick() slog.Handler {
	if useJSONFileFormat() {
		return h.json
	}
	return h.text
}

func (h formatSwitchHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.pick().Enabled(ctx, level)
}

func (h formatSwitchHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.pick().Handle(ctx, r)
}

func (h formatSwitchHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return formatSwitchHandler{text: h.text.WithAttrs(attrs), json: h.json.WithAttrs(attrs)}
}

func (h formatSwitchHandler) WithGroup(name string) slog.Handler {
	return formatSwitchHandler{text: h.text.WithGroup(name), json: h.json.WithGroup(name)}
}
