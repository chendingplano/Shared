package loggerutil

import (
	"context"
	"testing"

	"github.com/chendingplano/shared/go/api/ApiTypes"
)

func TestCreateLoggerFromContextUsesRequestID(t *testing.T) {
	ctx := context.WithValue(context.Background(), ApiTypes.RequestIDKey, "req-fixed")

	logger := CreateLoggerFromContext(ctx, "SHD_JLG_TEST")
	impl, ok := logger.(*JimoLoggerImpl)
	if !ok {
		t.Fatalf("logger type = %T, want *JimoLoggerImpl", logger)
	}
	if impl.reqID != "req-fixed" {
		t.Fatalf("reqID = %q, want req-fixed", impl.reqID)
	}
}

func TestUseJSONFileFormatFromEnv(t *testing.T) {
	defer logFileFormat.Store(formatUnknown)

	logFileFormat.Store(formatUnknown)
	t.Setenv("JIMO_LOG_FORMAT", "")
	if useJSONFileFormat() {
		t.Fatalf("unset JIMO_LOG_FORMAT should mean text")
	}
	if logFileFormat.Load() != formatUnknown {
		t.Fatalf("unset JIMO_LOG_FORMAT should leave the format undecided")
	}

	t.Setenv("JIMO_LOG_FORMAT", "json")
	if !useJSONFileFormat() {
		t.Fatalf("expected JIMO_LOG_FORMAT=json to enable JSON")
	}

	// Once decided, the format stays fixed for the process.
	t.Setenv("JIMO_LOG_FORMAT", "text")
	if !useJSONFileFormat() {
		t.Fatalf("format changed after it was decided")
	}
}
