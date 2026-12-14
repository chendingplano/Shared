package loggerutil

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"

	"github.com/chendingplano/shared/go/api/ApiUtils"
)

// lazyFileHandler writes log records to the log file, attaching to it on first
// use rather than when the logger is created.
//
// Loggers are often created in package-level vars, which Go initializes before
// main() runs and so before a program loads its .env file. A file handler built
// then would never see LOG_FILE_DIR. This handler instead asks ApiUtils for the
// file writer on each record until one exists, then builds the real handler
// once and keeps it.
type lazyFileHandler struct {
	loc   string
	level slog.Level
	build func(io.Writer) slog.Handler
	// ops replays WithAttrs/WithGroup calls made before the file was ready.
	ops      []func(slog.Handler) slog.Handler
	resolved *atomic.Pointer[slog.Handler]
}

func newLazyFileHandler(loc string, level slog.Level, build func(io.Writer) slog.Handler) *lazyFileHandler {
	return &lazyFileHandler{
		loc:      loc,
		level:    level,
		build:    build,
		resolved: &atomic.Pointer[slog.Handler]{},
	}
}

// handler returns the real file handler, or nil while file logging is unset.
func (h *lazyFileHandler) handler() slog.Handler {
	if p := h.resolved.Load(); p != nil {
		return *p
	}
	_ = ApiUtils.InitFileLogging(h.loc)
	w := ApiUtils.CurrentFileWriter()
	if w == nil {
		return nil
	}
	built := h.build(w)
	for _, op := range h.ops {
		built = op(built)
	}
	h.resolved.CompareAndSwap(nil, &built)
	return *h.resolved.Load()
}

func (h *lazyFileHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if level < h.level {
		return false
	}
	real := h.handler()
	return real != nil && real.Enabled(ctx, level)
}

func (h *lazyFileHandler) Handle(ctx context.Context, r slog.Record) error {
	if real := h.handler(); real != nil {
		return real.Handle(ctx, r)
	}
	return nil
}

func (h *lazyFileHandler) derive(op func(slog.Handler) slog.Handler) slog.Handler {
	if p := h.resolved.Load(); p != nil {
		return op(*p)
	}
	ops := make([]func(slog.Handler) slog.Handler, 0, len(h.ops)+1)
	ops = append(append(ops, h.ops...), op)
	return &lazyFileHandler{
		loc:      h.loc,
		level:    h.level,
		build:    h.build,
		ops:      ops,
		resolved: &atomic.Pointer[slog.Handler]{},
	}
}

func (h *lazyFileHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return h.derive(func(x slog.Handler) slog.Handler { return x.WithAttrs(attrs) })
}

func (h *lazyFileHandler) WithGroup(name string) slog.Handler {
	return h.derive(func(x slog.Handler) slog.Handler { return x.WithGroup(name) })
}
