package llm

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/chendingplano/shared/go/api/ApiTypes"
)

// var captureLogger = slog.Default()

const usageCaptureTimeout = 5 * time.Second

// Keep usage IDs local to the invocation, including parallel decision requests.
// Returned errors carry these IDs into alerts emitted by callers.
type usageEventIDsKey struct{}
type usageEventIDs struct {
	mu  sync.Mutex
	ids []string
}

func withUsageEventErrors(ctx context.Context) (context.Context, func(error) error) {
	ids := &usageEventIDs{}
	ctx = context.WithValue(ctx, usageEventIDsKey{}, ids)
	return ctx, func(err error) error {
		if err == nil {
			return nil
		}
		ids.mu.Lock()
		defer ids.mu.Unlock()
		var missing []string
		for _, id := range ids.ids {
			if !strings.Contains(err.Error(), id) {
				missing = append(missing, id)
			}
		}
		if len(missing) == 0 {
			return err
		}
		return fmt.Errorf("public.llm_usage_event IDs: %s: %w", strings.Join(missing, ", "), err)
	}
}

type UsageCaptureSink interface {
	// Capture persists one llm_usage_event row and returns its id (empty on
	// failure or when the sink does not persist, e.g. no DB configured).
	Capture(ctx context.Context, record UsageCaptureRecord) (string, error)
}

var DefaultUsageCaptureSink UsageCaptureSink

type RequestCapture struct {
	UserID        string
	RunID         int64
	AccountID     string
	ProfileID     string
	InputBodyRef  string
	OutputBodyRef string
	Sink          UsageCaptureSink
}

// UsageCaptureInput carries caller-provided attribution. RunID is the execution
// ID allocated from the "llm_run_id" sequence, shared across parallel calls,
// embeddings, fallbacks and retries. Keep 0 for an execution if allocation fails;
// the capture sink decides how to persist an unavailable ID.
type UsageCaptureInput struct {
	UserID                string
	AccountID             string
	ProfileID             string
	ProfileName           string
	Provider              ProviderID
	BaseURL               string
	APIKey                string
	ModelName             string
	PromptName            string
	RequestStartedAt      time.Time
	RequestFinishedAt     time.Time
	InputTokens           int
	OutputTokens          int
	PromptCacheHitTokens  int
	PromptCacheMissTokens int
	InputBodyRef          string
	OutputBodyRef         string
	ErrorMessage          string
	// RawResponse is the raw text content the LLM returned, persisted inline
	// (not via the gzip-archived OutputBody) so a failed/truncated/malformed
	// response is queryable directly off llm_usage_event without needing to
	// fetch the archive. Only meaningful when ErrorMessage is non-empty.
	RawResponse       string
	ProviderRequestID string
	InputBody         []byte
	OutputBody        []byte
	RecordID          int64
	RunID             int64
	CallReason        string
	CallLoc           string
	Metadata          map[string]any
	// EventKind is "" (stored as "request") for a provider request, or a
	// lifecycle kind such as "llm_hold" that usage aggregates do not count.
	EventKind string
}

type UsageCaptureRecord struct {
	UserID                string
	AccountID             string
	ProfileID             string
	ProfileName           string
	Provider              ProviderID
	BaseURL               string
	APIKey                string
	ModelName             string
	PromptName            string
	RequestStartedAt      time.Time
	RequestFinishedAt     time.Time
	InputTokens           int
	OutputTokens          int
	TotalTokens           int
	PromptCacheHitTokens  int
	PromptCacheMissTokens int
	InputBodyRef          string
	OutputBodyRef         string
	ErrorMessage          string
	RawResponse           string
	ProviderRequestID     string
	InputBody             []byte
	OutputBody            []byte
	RecordID              int64
	RunID                 int64
	CallReason            string
	CallLoc               string
	Metadata              map[string]any
	EventKind             string
}

func NewUsageCaptureRecord(in UsageCaptureInput) UsageCaptureRecord {
	promptName := EnsurePromptName(in.PromptName, in.CallReason, in.CallLoc, in.ModelName)
	return UsageCaptureRecord{
		UserID:                in.UserID,
		AccountID:             in.AccountID,
		ProfileID:             in.ProfileID,
		ProfileName:           in.ProfileName,
		Provider:              in.Provider,
		BaseURL:               in.BaseURL,
		APIKey:                in.APIKey,
		ModelName:             in.ModelName,
		PromptName:            promptName,
		RequestStartedAt:      in.RequestStartedAt,
		RequestFinishedAt:     in.RequestFinishedAt,
		InputTokens:           in.InputTokens,
		OutputTokens:          in.OutputTokens,
		TotalTokens:           in.InputTokens + in.OutputTokens,
		PromptCacheHitTokens:  in.PromptCacheHitTokens,
		PromptCacheMissTokens: in.PromptCacheMissTokens,
		InputBodyRef:          in.InputBodyRef,
		OutputBodyRef:         in.OutputBodyRef,
		ErrorMessage:          in.ErrorMessage,
		RawResponse:           in.RawResponse,
		ProviderRequestID:     in.ProviderRequestID,
		InputBody:             in.InputBody,
		OutputBody:            in.OutputBody,
		RecordID:              in.RecordID,
		RunID:                 in.RunID,
		CallReason:            in.CallReason,
		CallLoc:               in.CallLoc,
		Metadata:              in.Metadata,
		EventKind:             in.EventKind,
	}
}

func EnsurePromptName(promptName, callReason, callLoc, modelName string) string {
	if promptName != "" {
		return promptName
	}
	if callLoc != "" {
		return "missing_prompt_name@" + callLoc
	}
	if callReason != "" {
		return "missing_prompt_name@" + callReason
	}
	if modelName != "" {
		return "missing_prompt_name@" + modelName
	}
	return "missing_prompt_name"
}

func promptWarningLogFields(in UsageCaptureInput) []any {
	fields := []any{
		"provider", string(in.Provider),
		"model", in.ModelName,
		"call_reason", in.CallReason,
		"call_loc", in.CallLoc,
	}
	if in.Metadata == nil {
		return fields
	}
	if promptRef, ok := in.Metadata["prompt_ref"]; ok {
		fields = append(fields, "prompt_ref", promptRef)
	}
	if promptEnvVar, ok := in.Metadata["prompt_dir_env_var"]; ok {
		fields = append(fields, "prompt_dir_env_var", promptEnvVar)
	}
	if promptDir, ok := in.Metadata["prompt_dir"]; ok {
		fields = append(fields, "prompt_dir", promptDir)
	}
	return fields
}

func captureUsageRecord(
	ctx context.Context,
	req Request,
	in UsageCaptureInput,
	logger ApiTypes.JimoLogger) (eventID string) {
	in.UserID = strings.TrimSpace(in.UserID)
	if in.RecordID == 0 {
		in.RecordID = req.RecordID
	}
	if in.UserID == "" {
		in.UserID = strings.TrimSpace(req.UserID)
	}
	if in.UserID == "" && req.Capture != nil {
		in.UserID = strings.TrimSpace(req.Capture.UserID)
	}
	if in.RunID == 0 {
		in.RunID = req.RunID
	}
	if in.CallReason == "" {
		in.CallReason = req.CallReason
	}
	if in.CallLoc == "" {
		in.CallLoc = req.CallLoc
	}
	if in.PromptName == "" {
		in.PromptName = req.PromptName
	}
	if in.Metadata == nil {
		in.Metadata = req.Metadata
	}
	defer func() {
		if in.PromptName == "" {
			logger.Warn("llm usage event missing mandatory prompt_name (MID-20261214-43)",
				append(promptWarningLogFields(in), "llm_usage_event_id", eventID)...)
		}
		if in.CallReason == "" || in.CallLoc == "" {
			logger.Warn("llm usage event missing mandatory call_reason/call_loc (MID-20261214-47)",
				"llm_usage_event_id", eventID,
				"provider", string(in.Provider),
				"model", in.ModelName,
				"call_reason", in.CallReason,
				"call_loc", in.CallLoc)
		}
		if strings.TrimSpace(in.UserID) == "" {
			logger.Error("llm usage event missing mandatory user_id (MID-20261214-55)",
				"llm_usage_event_id", eventID,
				"provider", string(in.Provider),
				"model", in.ModelName,
				"call_reason", in.CallReason,
				"call_loc", in.CallLoc)
		}
	}()
	sink := DefaultUsageCaptureSink
	if req.Capture != nil && req.Capture.Sink != nil {
		sink = req.Capture.Sink
	}
	if sink == nil {
		return ""
	}
	captureCtx, cancel := newUsageCaptureContext(ctx)
	defer cancel()
	var err error
	eventID, err = sink.Capture(captureCtx, NewUsageCaptureRecord(in))
	if err != nil {
		logger.Error("llm usage capture failed (ChenWeb#12) (MID-20261214-75)",
			"llm_usage_event_id", "",
			"error", err,
			"provider", string(in.Provider),
			"model", in.ModelName,
			"call_loc", in.CallLoc)
	}
	if eventID != "" && err == nil {
		if ids, ok := ctx.Value(usageEventIDsKey{}).(*usageEventIDs); ok {
			ids.mu.Lock()
			ids.ids = append(ids.ids, eventID)
			ids.mu.Unlock()
		}
	}
	return eventID
}

func newUsageCaptureContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(parent), usageCaptureTimeout)
}
