package loggerutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Marlliton/slogpretty"
	"github.com/chendingplano/shared/go/api/ApiTypes"
	"github.com/chendingplano/shared/go/api/ApiUtils"
	"github.com/lmittmann/tint"
)

type ContextType string

const (
	ContextTypeBackground ContextType = "background"
	ContextTypeWithCancel ContextType = "with_cancel"
	ContextTypeTimeout    ContextType = "timeout"
	ContextTypeTODO       ContextType = "todo"
)

type LogFormat int

const (
	LogHandlerTypeDefault LogFormat = iota
	LogHandlerTypePretty
	LogHandlerTypeTint
)

// Singleton logger instances - created once and reused
var (
	devLogger  *slog.Logger
	jsonLogger *slog.Logger

	devOnce  sync.Once
	jsonOnce sync.Once

	stdioOutputEnabled atomic.Bool
)

func init() {
	stdioOutputEnabled.Store(readStdioFlagFromEnv())
}

func readStdioFlagFromEnv() bool {
	raw := strings.TrimSpace(strings.ToLower(os.Getenv("JIMO_LOG_STDIO")))
	switch raw {
	case "", "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

func shouldUseJSONLogger() bool {
	raw := strings.TrimSpace(strings.ToLower(os.Getenv("JIMO_LOG_FORMAT")))
	return raw == "json"
}

// SetStdioOutputEnabled toggles whether JimoLogger writes to stdio handlers.
// It returns the previous setting.
func SetStdioOutputEnabled(enabled bool) bool {
	prev := stdioOutputEnabled.Load()
	stdioOutputEnabled.Store(enabled)
	return prev
}

// IsStdioOutputEnabled reports whether JimoLogger currently writes to stdio handlers.
func IsStdioOutputEnabled() bool {
	return stdioOutputEnabled.Load()
}

type JimoLoggerImpl struct {
	ctx         context.Context
	cancel      context.CancelFunc
	logger      *slog.Logger
	reqID       string
	trace       string
	currentFile string
	call_depth  int
	loc         string
}

func CreateDefaultLogger(loc string) ApiTypes.JimoLogger {
	return createLogger(ContextTypeBackground, LogHandlerTypeDefault, 10000, loc)
}

// WithLocation returns a logger with the same request ID and output handler.
// The returned logger does not own the original logger's cancellation or trace.
func (l *JimoLoggerImpl) WithLocation(loc string) *JimoLoggerImpl {
	return &JimoLoggerImpl{
		ctx:        l.ctx,
		logger:     l.logger,
		reqID:      l.reqID,
		call_depth: l.call_depth,
		loc:        loc,
	}
}

func CreateLoggerFromContext(ctx context.Context, loc string) ApiTypes.JimoLogger {
	logger := createLogger(ContextTypeBackground, LogHandlerTypeDefault, 10000, loc)
	impl, ok := logger.(*JimoLoggerImpl)
	if !ok {
		return logger
	}
	if ctx != nil {
		if reqID, ok := ctx.Value(ApiTypes.RequestIDKey).(string); ok && reqID != "" {
			impl.reqID = reqID
		}
		impl.ctx = ctx
	}
	return impl
}

func createLogger(
	contextType ContextType,
	loggerType LogFormat,
	timeoutSec int,
	loc string) ApiTypes.JimoLogger {
	var ctx context.Context
	var cancelFunc context.CancelFunc
	if timeoutSec < 5 {
		timeoutSec = 5
	}
	switch contextType {
	case ContextTypeBackground:
		ctx = context.Background()

	case ContextTypeWithCancel:
		ctx, cancelFunc = context.WithCancel(context.Background())

	case ContextTypeTimeout:
		timeout := time.Duration(timeoutSec) * time.Second
		ctx, cancelFunc = context.WithTimeout(context.Background(), timeout)

	case ContextTypeTODO:
		ctx = context.TODO()

	default:
		slog.Error("***** Alarm",
			"message", "Invalid context type",
			"context_type", contextType,
			"loc", loc)
		default_timeout_sec := 30
		timeout := time.Duration(default_timeout_sec) * time.Second
		ctx, cancelFunc = context.WithTimeout(context.Background(), timeout)
	}

	return &JimoLoggerImpl{
		ctx:        ctx,
		cancel:     cancelFunc,
		call_depth: 2,
		loc:        loc,
		logger:     getLogger(loggerType),
		reqID:      generateRequestID("e")}
}

func newDevLogger(consoleHandler slog.Handler) *slog.Logger {
	ApiUtils.InitFileLogging("SHD_JLG_118")
	fileWriter := ApiUtils.FileWriter

	handlers := make([]slog.Handler, 0, 2)
	if consoleHandler != nil {
		handlers = append(handlers, consoleHandler)
	}

	if fileWriter != nil {
		// file -> text, no color
		slog.Info("newDevLogger with file writer (SHD_JLG_129)")
		fileHandler := slog.NewTextHandler(fileWriter, &slog.HandlerOptions{
			Level:     slog.LevelDebug,
			AddSource: false,
			ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
				if a.Key == slog.TimeKey {
					return slog.String("time", a.Value.Time().Format("2006-01-02 15:04:05"))
				}
				return a
			},
		})
		handlers = append(handlers, fileHandler)
	} else {
		slog.Info("newDevLogger with no file writer (SHD_JLG_124)")
	}

	if len(handlers) == 0 {
		return slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if len(handlers) == 1 {
		return slog.New(handlers[0])
	}

	return slog.New(MultiHandler{handlers: handlers})
}

func newJSONLogger(consoleHandler slog.Handler) *slog.Logger {
	ApiUtils.InitFileLogging("SHD_JLG_141")
	fileWriter := ApiUtils.FileWriter

	handlers := make([]slog.Handler, 0, 2)
	if consoleHandler != nil {
		handlers = append(handlers, consoleHandler)
	}

	if fileWriter != nil {
		fileHandler := slog.NewJSONHandler(fileWriter, &slog.HandlerOptions{
			Level:     slog.LevelInfo,
			AddSource: true,
		})
		handlers = append(handlers, fileHandler)
	}

	if len(handlers) == 0 {
		return slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if len(handlers) == 1 {
		return slog.New(handlers[0])
	}
	return slog.New(MultiHandler{handlers: handlers})
}

func getConsoleHandler(handlerType LogFormat, loc string) slog.Handler {
	if !IsStdioOutputEnabled() {
		return nil
	}

	switch handlerType {
	case LogHandlerTypeDefault:
		// Default: use slogpretty
		// Source: https://github.com/Marlliton/slogpretty
		handler := slogpretty.New(os.Stdout, &slogpretty.Options{
			TimeFormat: "2006-01-02 15:04:05",
		})
		return handler

	case LogHandlerTypePretty:
		// Source: https://github.com/Marlliton/slogpretty
		handler := slogpretty.New(os.Stdout, &slogpretty.Options{
			TimeFormat: "2006-01-02 15:04:05",
		})
		return handler

	case LogHandlerTypeTint:
		handler := tint.NewHandler(os.Stdout, &tint.Options{
			Level:      slog.LevelDebug,
			AddSource:  true,
			TimeFormat: "15:04:05",
		})
		return handler

	default:
		slog.Error("Invalid log handler type. Falling back to default handler",
			"handlerType", handlerType,
			"loc", loc)
		// Fall back to default handler
		return getConsoleHandler(LogHandlerTypeDefault, loc)
	}
}

func getLogger(handlerType LogFormat) *slog.Logger {
	is_json := shouldUseJSONLogger()
	if is_json {
		jsonOnce.Do(func() {
			consoleHandler := getConsoleHandler(handlerType, "SHD_JLG_250")
			jsonLogger = newJSONLogger(consoleHandler)
		})
		return jsonLogger
	}

	devOnce.Do(func() {
		consoleHandler := getConsoleHandler(handlerType, "SHD_JLG_259")
		devLogger = newDevLogger(consoleHandler)
	})
	return devLogger
}

// Debug logs a debug-level message for happy-path diagnostics that are too noisy for Info
func (l *JimoLoggerImpl) Debug(message string, args ...any) {
	msg := fmt.Sprintf("[req=%s] %s %s", l.reqID, message, GetCallStack(l.call_depth+1, false))
	l.logger.Debug(msg, args...)
}

// Info logs an informational message with context, location, and additional key-value pairs
func (l *JimoLoggerImpl) Line(message string, args ...any) {
	msg := fmt.Sprintf("[req=%s] %s", l.reqID, message)
	l.logger.Info(msg, args...)
}

// Info logs an informational message with context, location, and additional key-value pairs
func (l *JimoLoggerImpl) Info(message string, args ...any) {
	msg := fmt.Sprintf("[req=%s] %s %s", l.reqID, message, GetCallStack(l.call_depth+1, false))
	l.logger.Info(msg, args...)
}

// Warn logs a warning message with context, location, and additional key-value pairs
func (l *JimoLoggerImpl) Warn(message string, args ...any) {
	message = withLLMUsageEventIDs(message, args)
	call_flow := GetCallStack(10, true)
	msg := fmt.Sprintf("[req=%s] %s%s", l.reqID, message, call_flow)
	l.logger.Warn(msg, args...)
	l.emitAlert("WARN", message, call_flow, args)
}

// Error logs an error message with context, location, and additional key-value pairs
func (l *JimoLoggerImpl) Error(message string, args ...any) {
	message = withLLMUsageEventIDs(message, args)
	call_flow := GetCallStack(10, true)
	msg := fmt.Sprintf("[req=%s] %s%s", l.reqID, message, call_flow)
	l.logger.Error(msg, args...)
	l.emitAlert("ERROR", message, call_flow, args)
}

func (l *JimoLoggerImpl) Trace(msg string) {
	filename, line := GetCurrentLoc()
	if l.trace == "" {
		l.trace = fmt.Sprintf("[%s:%d %s]", filename, line, msg)
	}

	if len(l.trace) > 300 {
		l.trace = l.trace[50:]
	}

	if filename == l.currentFile {
		l.trace += fmt.Sprintf(", [%d %s]", line, msg)
		return
	}

	l.currentFile = filename
	l.trace += fmt.Sprintf(", [%s:%d %s]", filename, line, msg)
}

func (l *JimoLoggerImpl) Close() {
	if l.cancel != nil {
		l.cancel()
		l.cancel = nil // avoid double-cancel (harmless but good practice)
	}
}

func GetCallStack(depth int, vertical bool) string {
	if depth <= 0 {
		return "empty stack"
	}

	// Start from caller level 1 (skip GetCallStack itself)
	var frames []string
	for i := 2; i <= depth; i++ {
		_, file, line, ok := runtime.Caller(i)
		if !ok {
			break
		}
		filename := filepath.Base(file)
		frames = append(frames, fmt.Sprintf("%s:%d", filename, line))
	}

	if len(frames) == 0 {
		return "empty stack"
	}

	// Reverse to show caller first (outermost -> innermost)
	for i, j := 0, len(frames)-1; i < j; i, j = i+1, j-1 {
		frames[i], frames[j] = frames[j], frames[i]
	}

	if vertical {
		return "\ncall_flow=[\n    " + joinStrings(frames, "\n    ") + "\n]"
	}
	return "[" + joinStrings(frames, "->") + "]"
}

// joinStrings joins a slice of strings with the given separator
func joinStrings(strs []string, sep string) string {
	if len(strs) == 0 {
		return ""
	}
	if len(strs) == 1 {
		return strs[0]
	}
	result := strs[0]
	for _, s := range strs[1:] {
		result += sep + s
	}
	return result
}

func GetCurrentLoc() (string, int) {
	_, file, line, ok := runtime.Caller(0)
	if !ok {
		return "callstack-error", -1
	}
	filename := filepath.Base(file)
	return filename, line
}

// Note: this function is copied from ApiUtils. It is created so that
// this package is not dependent on ApiUtils.
func generateRequestID(key string) string {
	bytes := make([]byte, 4) // 4 bytes = 8 hex chars
	if _, err := rand.Read(bytes); err != nil {
		// Fallback if crypto/rand fails (very rare)
		return "fallback-req-id"
	}
	return key + "-" + hex.EncodeToString(bytes)
}
