package llm

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chendingplano/shared/go/api/ApiTypes"
)

type recordingLogger struct {
	mu       sync.Mutex
	warnings []logEntry
	errors   []logEntry
}

type logEntry struct {
	message string
	args    []any
}

func (l *recordingLogger) Debug(string, ...any) {}
func (l *recordingLogger) Line(string, ...any)  {}
func (l *recordingLogger) Info(string, ...any)  {}
func (l *recordingLogger) Trace(string)         {}
func (l *recordingLogger) Close()               {}

func (l *recordingLogger) Warn(message string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.warnings = append(l.warnings, logEntry{message: message, args: append([]any(nil), args...)})
}

func (l *recordingLogger) Error(message string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, logEntry{message: message, args: append([]any(nil), args...)})
}

func (l *recordingLogger) Warnings() []logEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]logEntry, len(l.warnings))
	copy(out, l.warnings)
	return out
}

func (l *recordingLogger) Errors() []logEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]logEntry, len(l.errors))
	copy(out, l.errors)
	return out
}

func TestWriteAndReadGzipFileRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "archive", "body.json.gz")
	body := []byte(`{"prompt":"hello","response":"world"}`)

	if err := WriteGzipFile(path, body); err != nil {
		t.Fatalf("WriteGzipFile() error = %v", err)
	}

	got, err := ReadGzipFile(path)
	if err != nil {
		t.Fatalf("ReadGzipFile() error = %v", err)
	}

	if string(got) != string(body) {
		t.Fatalf("ReadGzipFile() = %q, want %q", string(got), string(body))
	}
}

func TestNewUsageCaptureRecordPreservesPromptTokensRefsAndErrors(t *testing.T) {
	startedAt := time.Date(2026, time.June, 19, 14, 5, 0, 0, time.UTC)
	finishedAt := startedAt.Add(2 * time.Second)
	inputBody := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	outputBody := []byte(`{"content":"world"}`)

	record := NewUsageCaptureRecord(UsageCaptureInput{
		UserID:                "usr_30",
		AccountID:             "acct_10",
		ProfileID:             "prof_20",
		Provider:              ProviderOpenAICompatible,
		ModelName:             "deepseek-v4-flash",
		PromptName:            "extract-products-v2",
		RequestStartedAt:      startedAt,
		RequestFinishedAt:     finishedAt,
		InputTokens:           123,
		OutputTokens:          45,
		PromptCacheHitTokens:  100,
		PromptCacheMissTokens: 23,
		InputBodyRef:          "archive/in.json.gz",
		OutputBodyRef:         "archive/out.json.gz",
		ErrorMessage:          "upstream timeout",
		ProviderRequestID:     "req_123",
		InputBody:             inputBody,
		OutputBody:            outputBody,
		RecordID:              77,
		CallReason:            "extract_products",
		CallLoc:               "MID-CWB-USAGE-CAPTURE",
	})

	if record.AccountID != "acct_10" {
		t.Fatalf("AccountID = %q, want acct_10", record.AccountID)
	}
	if record.ProfileID != "prof_20" {
		t.Fatalf("ProfileID = %q, want prof_20", record.ProfileID)
	}
	if record.UserID != "usr_30" {
		t.Fatalf("UserID = %q, want usr_30", record.UserID)
	}
	if record.Provider != ProviderOpenAICompatible {
		t.Fatalf("Provider = %q, want %q", record.Provider, ProviderOpenAICompatible)
	}
	if record.ModelName != "deepseek-v4-flash" {
		t.Fatalf("ModelName = %q", record.ModelName)
	}
	if record.PromptName != "extract-products-v2" {
		t.Fatalf("PromptName = %q", record.PromptName)
	}
	if record.RequestStartedAt != startedAt || record.RequestFinishedAt != finishedAt {
		t.Fatalf("unexpected request times: %#v", record)
	}
	if record.InputTokens != 123 || record.OutputTokens != 45 || record.TotalTokens != 168 {
		t.Fatalf("unexpected tokens: %+v", record)
	}
	if record.PromptCacheHitTokens != 100 || record.PromptCacheMissTokens != 23 {
		t.Fatalf("unexpected cache tokens: %+v", record)
	}
	if record.InputBodyRef != "archive/in.json.gz" || record.OutputBodyRef != "archive/out.json.gz" {
		t.Fatalf("unexpected refs: %+v", record)
	}
	if record.ErrorMessage != "upstream timeout" {
		t.Fatalf("ErrorMessage = %q", record.ErrorMessage)
	}
	if record.ProviderRequestID != "req_123" {
		t.Fatalf("ProviderRequestID = %q", record.ProviderRequestID)
	}
	if record.RecordID != 77 || record.CallReason != "extract_products" || record.CallLoc != "MID-CWB-USAGE-CAPTURE" {
		t.Fatalf("unexpected capture metadata: %+v", record)
	}
	if string(record.InputBody) != string(inputBody) {
		t.Fatalf("InputBody = %q", string(record.InputBody))
	}
	if string(record.OutputBody) != string(outputBody) {
		t.Fatalf("OutputBody = %q", string(record.OutputBody))
	}
}

func TestCaptureUsageRecordPropagatesRequestUserIDToSink(t *testing.T) {
	sink := &testUsageCaptureSink{}
	captureUsageRecord(context.Background(), Request{
		UserID:  "usr_40",
		Capture: &RequestCapture{Sink: sink},
	}, UsageCaptureInput{
		ModelName:  "deepseek-chat",
		PromptName: "review-provision",
		CallReason: "review-provision",
		CallLoc:    "MID-20260920-001",
	}, &recordingLogger{})

	records := sink.Records()
	if len(records) != 1 {
		t.Fatalf("captured records = %d, want 1", len(records))
	}
	if got := records[0].UserID; got != "usr_40" {
		t.Fatalf("UserID = %q, want usr_40", got)
	}
}

func TestCaptureUsageRecordFallsBackToCaptureUserID(t *testing.T) {
	sink := &testUsageCaptureSink{}
	captureUsageRecord(context.Background(), Request{
		Capture: &RequestCapture{UserID: "usr_41", Sink: sink},
	}, UsageCaptureInput{
		ModelName:  "deepseek-chat",
		PromptName: "review-provision",
		CallReason: "review-provision",
		CallLoc:    "MID-20260920-003",
	}, &recordingLogger{})

	records := sink.Records()
	if len(records) != 1 {
		t.Fatalf("captured records = %d, want 1", len(records))
	}
	if got := records[0].UserID; got != "usr_41" {
		t.Fatalf("UserID = %q, want usr_41", got)
	}
}

func TestCaptureUsageRecordIgnoresWhitespaceInputUserIDForRequestFallback(t *testing.T) {
	sink := &testUsageCaptureSink{}
	captureUsageRecord(context.Background(), Request{
		UserID:  "usr_request",
		Capture: &RequestCapture{Sink: sink},
	}, UsageCaptureInput{
		UserID:     " \t\n ",
		ModelName:  "deepseek-chat",
		PromptName: "review-provision",
		CallReason: "review-provision",
		CallLoc:    "MID-20260920-004",
	}, &recordingLogger{})

	records := sink.Records()
	if len(records) != 1 {
		t.Fatalf("captured records = %d, want 1", len(records))
	}
	if got := records[0].UserID; got != "usr_request" {
		t.Fatalf("UserID = %q, want usr_request", got)
	}
}

func TestCaptureUsageRecordIgnoresWhitespaceRequestUserIDForCaptureFallback(t *testing.T) {
	sink := &testUsageCaptureSink{}
	captureUsageRecord(context.Background(), Request{
		UserID:  " \t\n ",
		Capture: &RequestCapture{UserID: "usr_capture", Sink: sink},
	}, UsageCaptureInput{
		ModelName:  "deepseek-chat",
		PromptName: "review-provision",
		CallReason: "review-provision",
		CallLoc:    "MID-20260920-005",
	}, &recordingLogger{})

	records := sink.Records()
	if len(records) != 1 {
		t.Fatalf("captured records = %d, want 1", len(records))
	}
	if got := records[0].UserID; got != "usr_capture" {
		t.Fatalf("UserID = %q, want usr_capture", got)
	}
}

func TestCaptureUsageRecordTrimsUserIDBeforePersistence(t *testing.T) {
	sink := &testUsageCaptureSink{}
	captureUsageRecord(context.Background(), Request{Capture: &RequestCapture{Sink: sink}}, UsageCaptureInput{
		UserID:     "  usr_trimmed \t",
		ModelName:  "deepseek-chat",
		PromptName: "review-provision",
		CallReason: "review-provision",
		CallLoc:    "MID-20260920-006",
	}, &recordingLogger{})

	records := sink.Records()
	if len(records) != 1 {
		t.Fatalf("captured records = %d, want 1", len(records))
	}
	if got := records[0].UserID; got != "usr_trimmed" {
		t.Fatalf("UserID = %q, want usr_trimmed", got)
	}
}

func TestCaptureUsageRecordLogsMissingUserIDAndStillCaptures(t *testing.T) {
	logger := &recordingLogger{}
	sink := &testUsageCaptureSink{}
	captureUsageRecord(context.Background(), Request{Capture: &RequestCapture{Sink: sink}}, UsageCaptureInput{
		Provider:   ProviderOpenAI,
		ModelName:  "gpt-test",
		PromptName: "review-provision",
		CallReason: "review-provision",
		CallLoc:    "MID-20260920-002",
	}, logger)

	if got := len(sink.Records()); got != 1 {
		t.Fatalf("captured records = %d, want 1", got)
	}
	errors := logger.Errors()
	if len(errors) != 1 {
		t.Fatalf("error count = %d, want 1", len(errors))
	}
	if !strings.HasPrefix(errors[0].message, "llm usage event missing mandatory user_id") {
		t.Fatalf("error message = %q", errors[0].message)
	}
	fields := map[string]any{}
	for i := 0; i+1 < len(errors[0].args); i += 2 {
		fields[errors[0].args[i].(string)] = errors[0].args[i+1]
	}
	if fields["provider"] != "openai" || fields["model"] != "gpt-test" || fields["call_loc"] != "MID-20260920-002" {
		t.Fatalf("error fields = %+v", fields)
	}
}

func TestNewUsageCaptureRecordPreservesMetadata(t *testing.T) {
	record := NewUsageCaptureRecord(UsageCaptureInput{
		CallReason: "review-provision",
		CallLoc:    "MID-20260706-0001",
		Metadata:   map[string]any{"run_id": int64(123), "provision_id": "244-prv-2"},
	})

	if record.Metadata["run_id"] != int64(123) || record.Metadata["provision_id"] != "244-prv-2" {
		t.Fatalf("Metadata = %+v, want run_id/provision_id preserved", record.Metadata)
	}
}

func TestCaptureUsageRecordFallsBackToRequestCallFieldsAndMetadata(t *testing.T) {
	sink := &testUsageCaptureSink{}
	req := Request{
		CallReason: "review-provision",
		CallLoc:    "MID-20260706-0001",
		Metadata:   map[string]any{"run_id": int64(123)},
		Capture:    &RequestCapture{Sink: sink},
	}

	captureUsageRecord(context.Background(), req, UsageCaptureInput{ModelName: "deepseek-chat"}, &recordingLogger{})

	records := sink.Records()
	if len(records) != 1 {
		t.Fatalf("captured records = %d, want 1", len(records))
	}
	got := records[0]
	if got.CallReason != "review-provision" || got.CallLoc != "MID-20260706-0001" {
		t.Fatalf("unexpected call fields: %+v", got)
	}
	if got.Metadata["run_id"] != int64(123) {
		t.Fatalf("Metadata = %+v, want run_id fallback from request", got.Metadata)
	}
}

func TestPromptWarningLogFieldsIncludesPromptEnvContext(t *testing.T) {
	fields := promptWarningLogFields(UsageCaptureInput{
		Provider:   ProviderOpenAICompatible,
		ModelName:  "deepseek-v4-flash",
		CallReason: "review_metrics",
		CallLoc:    "MID-20260706-011",
		Metadata: map[string]any{
			"prompt_ref":         "prompt-review-metrics-v3.md",
			"prompt_dir_env_var": "PROMPT_DIR",
			"prompt_dir":         "/Users/cding/Workspace/ChenWeb/prompts",
		},
	})

	got := map[string]any{}
	for i := 0; i+1 < len(fields); i += 2 {
		got[fields[i].(string)] = fields[i+1]
	}
	if got["prompt_ref"] != "prompt-review-metrics-v3.md" {
		t.Fatalf("prompt_ref=%v", got["prompt_ref"])
	}
	if got["prompt_dir_env_var"] != "PROMPT_DIR" {
		t.Fatalf("prompt_dir_env_var=%v", got["prompt_dir_env_var"])
	}
	if got["prompt_dir"] != "/Users/cding/Workspace/ChenWeb/prompts" {
		t.Fatalf("prompt_dir=%v", got["prompt_dir"])
	}
}

func TestCaptureUsageRecordWarnsWhenCallLocOrCallReasonMissing(t *testing.T) {
	logger := &recordingLogger{}
	sink := &testUsageCaptureSink{}

	captureUsageRecord(context.Background(), Request{Capture: &RequestCapture{Sink: sink}}, UsageCaptureInput{
		ModelName:  "deepseek-chat",
		PromptName: "extract-products-v2",
	}, logger)

	warnings := logger.Warnings()
	if len(warnings) != 1 {
		t.Fatalf("warning count = %d, want 1", len(warnings))
	}
}

func TestCaptureUsageRecordDoesNotWarnWhenCallLocAndCallReasonSet(t *testing.T) {
	logger := &recordingLogger{}
	sink := &testUsageCaptureSink{}

	captureUsageRecord(context.Background(), Request{Capture: &RequestCapture{Sink: sink}}, UsageCaptureInput{
		ModelName:  "deepseek-chat",
		PromptName: "review-provision",
		CallReason: "review-provision",
		CallLoc:    "MID-20260706-0001",
	}, logger)

	if got := logger.Warnings(); len(got) != 0 {
		t.Fatalf("warning count = %d, want 0; got %+v", len(got), got)
	}
}

type contextCheckingUsageCaptureSink struct {
	ctxErr error
}

func (s *contextCheckingUsageCaptureSink) Capture(ctx context.Context, _ UsageCaptureRecord) (string, error) {
	s.ctxErr = ctx.Err()
	if s.ctxErr != nil {
		return "", s.ctxErr
	}
	return "evt-test", nil
}

func TestCaptureUsageRecordDetachesSinkFromCanceledCallerContext(t *testing.T) {
	sink := &contextCheckingUsageCaptureSink{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	eventID := captureUsageRecord(ctx, Request{Capture: &RequestCapture{Sink: sink}}, UsageCaptureInput{
		ModelName:  "deepseek-chat",
		CallReason: "review-provision",
		CallLoc:    "MID-20260706-0001",
	}, &recordingLogger{})

	if eventID != "evt-test" {
		t.Fatalf("eventID = %q, want evt-test", eventID)
	}
	if errors.Is(sink.ctxErr, context.Canceled) {
		t.Fatalf("sink received canceled context")
	}
}

var _ ApiTypes.JimoLogger = (*recordingLogger)(nil)

func TestUsageEventErrorsStayWithInvocation(t *testing.T) {
	root := errors.New("provider unavailable")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, annotate := withUsageEventErrors(context.Background())
			sink := &testUsageCaptureSink{}
			var calls sync.WaitGroup
			for n := 0; n < 3; n++ {
				calls.Add(1)
				go func() {
					defer calls.Done()
					captureUsageRecord(ctx, Request{UserID: "test-user", PromptName: "test", CallReason: "test", CallLoc: "test", Capture: &RequestCapture{Sink: sink}}, UsageCaptureInput{}, &recordingLogger{})
				}()
			}
			calls.Wait()
			err := annotate(root)
			if !errors.Is(err, root) {
				t.Errorf("lost underlying error: %v", err)
			}
			for _, id := range []string{"test-event-1", "test-event-2", "test-event-3"} {
				if strings.Count(err.Error(), id) != 1 {
					t.Errorf("missing or duplicated %s: %v", id, err)
				}
			}
			if annotate(nil) != nil {
				t.Error("successful call became an error")
			}
		}()
	}
	wg.Wait()
	_, annotate := withUsageEventErrors(context.Background())
	if annotate(root) != root {
		t.Error("invented an ID for a call without a usage row")
	}
}

func TestUsageMetadataWarningsContainSavedEventID(t *testing.T) {
	logger := &recordingLogger{}
	sink := &testUsageCaptureSink{}
	id := captureUsageRecord(context.Background(), Request{Capture: &RequestCapture{Sink: sink}}, UsageCaptureInput{}, logger)
	for _, entry := range append(logger.Warnings(), logger.Errors()...) {
		fields := map[string]any{}
		for i := 0; i+1 < len(entry.args); i += 2 {
			fields[entry.args[i].(string)] = entry.args[i+1]
		}
		if fields["llm_usage_event_id"] != id || id == "" {
			t.Errorf("warning omitted saved ID: %+v", entry)
		}
	}
}
