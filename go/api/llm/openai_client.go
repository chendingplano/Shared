package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chendingplano/shared/go/api/ApiTypes"
	"github.com/chendingplano/shared/go/api/loggerutil"
)

type JSONExtractionInput struct {
	UserID        string
	PromptName    string
	PromptText    string
	ModelName     string
	InputText     string
	DocumentFirst bool
	RecordID      int64
	RunID         int64
	CallReason    string
	CallLoc       string
	Metadata      map[string]any
}

type OpenAIJSONClient struct {
	Host                string
	BaseURL             string
	APIKey              string
	AccountID           string
	ProfileID           string
	ProfileName         string
	Provider            ProviderID
	ModelName           string
	ThinkingType        string
	EmbeddingDimensions int
	// MaxOutputTokens, when > 0, is sent as the request's max_tokens so a
	// large chunk's response isn't cut off mid-JSON by the provider's own
	// default cap. Zero omits max_tokens from the request entirely.
	MaxOutputTokens int
	// OmitTemperature, when true, leaves "temperature" out of chat requests
	// (for models that only accept the default). False sends temperature 0.
	OmitTemperature    bool
	HTTPClient         *http.Client
	logger             ApiTypes.JimoLogger
	usageMu            sync.Mutex
	lastJSONUsage      *Usage
	lastEmbeddingUsage *Usage
}

type OpenAIJSONClientConfig struct {
	Host                string
	ModelName           string
	APIKey              string
	BaseURL             string
	AccountID           string
	ProfileID           string
	ProfileName         string
	Provider            ProviderID
	TimeoutSec          int
	ThinkingType        string
	EmbeddingDimensions int
	// MaxOutputTokens, when > 0, is sent as the request's max_tokens. See
	// OpenAIJSONClient.MaxOutputTokens.
	MaxOutputTokens int
	// OmitTemperature, when true, leaves "temperature" out of chat requests.
	// See OpenAIJSONClient.OmitTemperature.
	OmitTemperature bool
	// Per-model concurrency and rate budget from .models.toml (ADR 2026061802 DR6).
	// Zero values mean "use the process-wide env-var default".
	MaxInflight          int
	MaxRequestsPerMinute int
	MaxTokensPerMinute   int
	TokenReservePerCall  int
}

func (c *OpenAIJSONClient) LastJSONUsage() *Usage {
	if c == nil {
		return nil
	}
	c.usageMu.Lock()
	defer c.usageMu.Unlock()
	if c.lastJSONUsage == nil {
		return nil
	}
	usage := *c.lastJSONUsage
	return &usage
}

func (c *OpenAIJSONClient) setLastJSONUsage(inputTokens, outputTokens, cacheHitTokens, cacheMissTokens int, eventID string) {
	if c == nil {
		return
	}
	c.usageMu.Lock()
	c.lastJSONUsage = &Usage{
		InputTokens:           inputTokens,
		OutputTokens:          outputTokens,
		TotalTokens:           inputTokens + outputTokens,
		PromptCacheHitTokens:  cacheHitTokens,
		PromptCacheMissTokens: cacheMissTokens,
		EventID:               eventID,
	}
	c.usageMu.Unlock()
}

// LastEmbeddingUsage returns token usage reported by the most recent Embed call.
func (c *OpenAIJSONClient) LastEmbeddingUsage() *Usage {
	if c == nil {
		return nil
	}
	c.usageMu.Lock()
	defer c.usageMu.Unlock()
	if c.lastEmbeddingUsage == nil {
		return nil
	}
	usage := *c.lastEmbeddingUsage
	return &usage
}

func (c *OpenAIJSONClient) setLastEmbeddingUsage(inputTokens int) {
	if c == nil {
		return
	}
	c.usageMu.Lock()
	c.lastEmbeddingUsage = &Usage{InputTokens: inputTokens, TotalTokens: inputTokens}
	c.usageMu.Unlock()
}

func (c *OpenAIJSONClient) ensureLogger() ApiTypes.JimoLogger {
	if c == nil {
		return loggerutil.CreateDefaultLogger("MID_26061901")
	}
	if c.logger == nil {
		c.logger = loggerutil.CreateDefaultLogger("MID-20260619-02")
	}
	return c.logger
}

func (c *OpenAIJSONClient) httpClient() *http.Client {
	if c.HTTPClient == nil {
		c.HTTPClient = defaultHTTPClient()
	}
	return c.HTTPClient
}

func NewOpenAIJSONClientFromConfig(cfg OpenAIJSONClientConfig, logger ApiTypes.JimoLogger) (*OpenAIJSONClient, error) {
	model := strings.TrimSpace(cfg.ModelName)
	if model == "" {
		return nil, errors.New("(MID_26050155) model name is required")
	}

	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" {
		return nil, errors.New("(MID_26050170) api key is required")
	}

	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		return nil, errors.New("(MID_26050171) base url is required")
	}

	timeoutSec := cfg.TimeoutSec
	if timeoutSec <= 0 {
		return nil, errors.New("(MID_26050172) timeout_sec must be a positive integer")
	}

	if logger == nil {
		logger = loggerutil.CreateDefaultLogger("MID_26052101")
	}

	// Register per-model concurrency and rate budget from the config so that
	// the process-wide permit controller and rate limiter use the model's own
	// .models.toml limits rather than the global env-var defaults.
	if cfg.MaxInflight > 0 {
		RegisterModelInflightLimit(model, cfg.MaxInflight)
	}
	if cfg.MaxRequestsPerMinute > 0 || cfg.MaxTokensPerMinute > 0 || cfg.TokenReservePerCall > 0 {
		RegisterLLMModelRateConfig(model, cfg.MaxRequestsPerMinute, cfg.MaxTokensPerMinute, cfg.TokenReservePerCall)
	}

	return &OpenAIJSONClient{
		Host:                strings.TrimSpace(cfg.Host),
		BaseURL:             baseURL,
		APIKey:              apiKey,
		AccountID:           strings.TrimSpace(cfg.AccountID),
		ProfileID:           strings.TrimSpace(cfg.ProfileID),
		ProfileName:         strings.TrimSpace(cfg.ProfileName),
		Provider:            normalizeOpenAIJSONProvider(cfg.Provider, baseURL),
		ModelName:           model,
		ThinkingType:        normalizeThinkingType(cfg.ThinkingType),
		EmbeddingDimensions: cfg.EmbeddingDimensions,
		MaxOutputTokens:     cfg.MaxOutputTokens,
		OmitTemperature:     cfg.OmitTemperature,
		logger:              logger,
		HTTPClient: &http.Client{
			Timeout: time.Duration(timeoutSec) * time.Second,
		},
	}, nil
}

// RegisterModelBudget registers the per-model concurrency and rate budget from
// a LLMModelDef with the process-wide permit controller and rate limiter.
// Call this after loading a model definition from .models.toml, before making
// the first LLM request for that model. Fields with value zero are ignored.
func RegisterModelBudget(modelDef ApiTypes.LLMModelDef) {
	modelName := strings.TrimSpace(modelDef.ModelName)
	if modelName == "" {
		return
	}
	if modelDef.MaxInflight > 0 {
		RegisterModelInflightLimit(modelName, modelDef.MaxInflight)
	}
	if modelDef.MaxRequestsPerMinute > 0 || modelDef.MaxTokensPerMinute > 0 || modelDef.TokenReservePerCall > 0 {
		RegisterLLMModelRateConfig(modelName, modelDef.MaxRequestsPerMinute, modelDef.MaxTokensPerMinute, modelDef.TokenReservePerCall)
	}
}

// ExtractJSON is the legacy compatibility API for callers that still expect a
// top-level JSON object without supplying an explicit schema contract. New code
// should prefer ExtractStructuredJSON so shape validation lives in code rather
// than prompts.
func (c *OpenAIJSONClient) ExtractJSON(ctx context.Context, in JSONExtractionInput) (map[string]any, error) {
	if c == nil {
		return nil, errors.New("(MID_26061903) openai json client is nil")
	}
	result, err := c.ExtractStructuredJSON(ctx, in, legacyJSONObjectContract())
	if err != nil {
		if errors.Is(err, ErrStructuredOutputProvider) || errors.Is(err, ErrStructuredOutputTruncated) {
			return nil, err
		}
		raw := ""
		var structuredErr *StructuredOutputError
		if errors.As(err, &structuredErr) {
			raw = structuredErr.Raw
		}
		return nil, fmt.Errorf("(MID_26050140) llm response is not valid json: %w; response=%q", err, strings.TrimSpace(raw))
	}
	return result.Parsed, nil
}

func (c *OpenAIJSONClient) ExtractText(ctx context.Context, in JSONExtractionInput) (string, error) {
	if c == nil {
		return "", errors.New("(MID_26061904) openai json client is nil")
	}
	content, eventID, err := c.extractTextWithFormat(ctx, in, false, nil)
	if err != nil && eventID != "" {
		err = fmt.Errorf("public.llm_usage_event.id: %s: %w", eventID, err)
	}
	return content, err
}

func (c *OpenAIJSONClient) extractTextWithFormat(ctx context.Context, in JSONExtractionInput, jsonResponse bool, check func(string) error) (string, string, error) {
	if c == nil {
		return "", "", errors.New("(MID_26061907) openai json client is nil")
	}
	startedAt := time.Now().UTC()
	model := strings.TrimSpace(in.ModelName)
	if model == "" {
		model = strings.TrimSpace(c.ModelName)
	}
	if model == "" {
		return "", "", errors.New("(MID_26050164) model name is empty")
	}

	prompt := strings.TrimSpace(in.PromptText)
	if prompt == "" {
		return "", "", errors.New("(MID_26050156) prompt text is empty")
	}
	c.ensureLogger()
	// c.ensureLogger().Info("llm-call",
	// 	"model", model,
	// 	"estimated_tokens", estimateChatRequestTokensForModel(model, prompt, in.InputText))

	permit, err := c.acquireGatedModelPermit(ctx, model, c.chatGateCall(in, model), func() error {
		if err := waitForLLMRequestRateLimit(ctx, model, prompt, in.InputText); err != nil {
			return fmt.Errorf("(MID_26061820) llm request rate limit wait failed: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	defer permit.Release()

	body := map[string]any{
		"model":    model,
		"messages": buildMessages(prompt, in.InputText, in.DocumentFirst, UntrustedDocumentFromContext(ctx)),
	}
	if !c.OmitTemperature {
		body["temperature"] = 0
	}
	// c.logger.Info("llm-call", "body", body)

	// Both "enabled" and "disabled" are sent on the wire: providers whose
	// hybrid-reasoning models think by default (DeepSeek's deepseek-flash /
	// deepseek-v4-pro, verified 2026-09-22) only stop when explicitly told to,
	// so omitting the field for "disabled" silently left thinking on. An empty
	// ThinkingType still sends nothing, which keeps endpoints that reject the
	// field (local llama.cpp/ollama hosts) working as long as they leave
	// thinking_type unset in .models.toml.
	if thinkingType := normalizeThinkingType(c.ThinkingType); thinkingType != "" {
		body["thinking"] = map[string]string{"type": thinkingType}
	}
	if jsonResponse {
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	if c.MaxOutputTokens > 0 {
		body["max_tokens"] = c.MaxOutputTokens
	}

	bs, err := json.Marshal(body)
	if err != nil {
		eventID := c.captureUsage(ctx, in, model, startedAt, nil, nil, "", "", 0, 0, 0, 0, err)
		return "", eventID, fmt.Errorf("(MID_26050175) failed resolveScopedString, error:%w", err)
	}

	endpoint := buildChatCompletionsEndpoint(c.BaseURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bs))
	if err != nil {
		eventID := c.captureUsage(ctx, in, model, startedAt, bs, nil, "", "", 0, 0, 0, 0, err)
		return "", eventID, fmt.Errorf("(MID_26050176) failed resolveScopedString, error:%w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Content-Type", "application/json")

	// Note: cross-processor request sequencing for DeepSeek cache-locality has been
	// moved to the application layer (doc-processing per-chunk batching coordinator).
	// See ADR 2026062701 and the ChunkBatchProcessor coordinator in control.go.

	httpClient := c.httpClient()
	resp, err := httpClient.Do(req)
	if err != nil {
		eventID := c.captureUsage(ctx, in, model, startedAt, bs, nil, "", "", 0, 0, 0, 0, err)
		return "", eventID, fmt.Errorf("(MID_26050154) openai request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		// Keep any bytes received before the read failed in the usage archive (Shared#28).
		eventID := c.captureUsage(ctx, in, model, startedAt, bs, respBody, "", "", 0, 0, 0, 0, readErr)
		if ctx.Err() != nil {
			return "", eventID, fmt.Errorf("(MID_26053001) caller_context_cancelled: %w", readErr)
		}
		var netErr net.Error
		if errors.As(readErr, &netErr) && netErr.Timeout() {
			return "", eventID, fmt.Errorf("(MID_26053002) http_client_timeout (%v): %w", httpClient.Timeout, readErr)
		}
		return "", eventID, fmt.Errorf("(MID_26053057) network_error: %w", readErr)
	}

	/*
		c.logger.Info("llm raw http response",
			"model_name", model,
			"status_code", resp.StatusCode,
			"response_body", strings.TrimSpace(string(respBody)))
	*/

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		providerRequestID, inputTokens, outputTokens, cacheHitTokens, cacheMissTokens := parseOpenAIUsageMetadata(respBody)
		statusErr := fmt.Errorf("(MID_26050141) openai request failed with status %d, model=%s: %s", resp.StatusCode, model, strings.TrimSpace(string(respBody)))
		eventID := c.captureUsage(ctx, in, model, startedAt, bs, respBody, providerRequestID, "", inputTokens, outputTokens, cacheHitTokens, cacheMissTokens, statusErr)
		return "", eventID, statusErr
	}

	content, err := parseOpenAIContent(respBody)
	if err != nil {
		providerRequestID, inputTokens, outputTokens, cacheHitTokens, cacheMissTokens := parseOpenAIUsageMetadata(respBody)
		eventID := c.captureUsage(ctx, in, model, startedAt, bs, respBody, providerRequestID, "", inputTokens, outputTokens, cacheHitTokens, cacheMissTokens, err)
		return "", eventID, fmt.Errorf("(MID_26050177) failed resolveScopedString, error:%w", err)
	}
	providerRequestID, inputTokens, outputTokens, cacheHitTokens, cacheMissTokens := parseOpenAIUsageMetadata(respBody)

	// The provider cut the completion short (hit max_tokens) before the model
	// finished writing its JSON. The content is real but incomplete, so
	// returning it as a normal success would let downstream JSON-repair
	// heuristics (parseLLMJSONMap's scanForBestJSONObject) silently pick some
	// arbitrary complete-looking fragment out of it and report that as a
	// schema-validation failure, hiding the real cause (see MID_26092201).
	if finishReason := parseOpenAIFinishReason(respBody); finishReason == "length" {
		truncErr := fmt.Errorf("(MID_26092201) llm response truncated (finish_reason=length, max_tokens=%d): %w", c.MaxOutputTokens, ErrLLMResponseTruncated)
		eventID := c.captureUsage(ctx, in, model, startedAt, bs, respBody, providerRequestID, content, inputTokens, outputTokens, cacheHitTokens, cacheMissTokens, truncErr)
		return content, eventID, truncErr
	}

	// Structured callers validate before capture so each provider request has one
	// usage event with its final outcome, including rejected answers and usage.
	if check != nil {
		err = check(content)
	}
	eventID := c.captureUsage(ctx, in, model, startedAt, bs, respBody, providerRequestID, content, inputTokens, outputTokens, cacheHitTokens, cacheMissTokens, err)
	c.setLastJSONUsage(inputTokens, outputTokens, cacheHitTokens, cacheMissTokens, eventID)
	return content, eventID, err
}

// parseOpenAIFinishReason returns the first choice's finish_reason (e.g.
// "stop", "length", "content_filter"), or "" if it can't be determined.
func parseOpenAIFinishReason(respBody []byte) string {
	var out oaCompletion
	if err := json.Unmarshal(respBody, &out); err != nil || len(out.Choices) == 0 {
		return ""
	}
	return out.Choices[0].FinishReason
}

func (c *OpenAIJSONClient) captureUsage(
	ctx context.Context,
	in JSONExtractionInput,
	model string,
	startedAt time.Time,
	inputBody,
	outputBody []byte,
	providerRequestID string,
	outputContent string,
	inputTokens,
	outputTokens,
	cacheHitTokens,
	cacheMissTokens int,
	err error) string {
	errorMessage := ""
	rawResponse := ""
	if err != nil {
		errorMessage = err.Error()
		// Only persist the raw content inline on failure; on success it's
		// already archived via OutputBody, and duplicating it here would
		// bloat every successful row for no benefit.
		rawResponse = outputContent
	}
	// A note-only message marks a successful correction. Failed corrections keep
	// the actual error first, followed by the same link to the preceding call.
	if id, ok := in.Metadata["correcting_call_id"].(string); ok && strings.TrimSpace(id) != "" {
		note := "correcting call: " + strings.TrimSpace(id)
		if errorMessage != "" {
			errorMessage += "\n"
		}
		errorMessage += note
	}
	metadata := maps.Clone(in.Metadata)
	if metadata == nil {
		metadata = make(map[string]any)
	}
	if strings.TrimSpace(c.Host) != "" {
		metadata["host"] = strings.TrimSpace(c.Host)
	}
	eventID := captureUsageRecord(ctx, Request{}, UsageCaptureInput{
		UserID:                strings.TrimSpace(in.UserID),
		AccountID:             strings.TrimSpace(c.AccountID),
		ProfileID:             strings.TrimSpace(c.ProfileID),
		ProfileName:           strings.TrimSpace(c.ProfileName),
		Provider:              normalizeOpenAIJSONProvider(c.Provider, c.BaseURL),
		BaseURL:               strings.TrimSpace(c.BaseURL),
		APIKey:                strings.TrimSpace(c.APIKey),
		ModelName:             strings.TrimSpace(model),
		PromptName:            strings.TrimSpace(in.PromptName),
		RequestStartedAt:      startedAt,
		RequestFinishedAt:     time.Now().UTC(),
		InputTokens:           inputTokens,
		OutputTokens:          outputTokens,
		PromptCacheHitTokens:  cacheHitTokens,
		PromptCacheMissTokens: cacheMissTokens,
		ProviderRequestID:     strings.TrimSpace(providerRequestID),
		InputBody:             inputBody,
		OutputBody:            outputBody,
		ErrorMessage:          errorMessage,
		RawResponse:           rawResponse,
		RecordID:              in.RecordID,
		RunID:                 in.RunID,
		CallReason:            strings.TrimSpace(in.CallReason),
		CallLoc:               strings.TrimSpace(in.CallLoc),
		Metadata:              metadata,
	}, c.logger)
	return eventID
}

func parseOpenAIUsageMetadata(respBody []byte) (providerRequestID string, inputTokens int, outputTokens int, cacheHitTokens int, cacheMissTokens int) {
	var out oaCompletion
	if err := json.Unmarshal(respBody, &out); err != nil {
		return "", 0, 0, 0, 0
	}
	providerRequestID = strings.TrimSpace(out.ID)
	if out.Usage == nil {
		return providerRequestID, 0, 0, 0, 0
	}
	cacheHitTokens, cacheMissTokens = out.Usage.cacheTokens()
	return providerRequestID, out.Usage.Prompt, out.Usage.Completion, cacheHitTokens, cacheMissTokens
}

func normalizeOpenAIJSONProvider(provider ProviderID, baseURL string) ProviderID {
	if strings.TrimSpace(string(provider)) != "" {
		return provider
	}
	base := strings.ToLower(strings.TrimSpace(baseURL))
	switch {
	case strings.Contains(base, "deepseek"):
		return ProviderID("deepseek")
	case strings.Contains(base, "dashscope"):
		return ProviderID("qwen")
	case strings.Contains(base, "openai"):
		return ProviderOpenAI
	default:
		return ProviderOpenAICompatible
	}
}

func buildChatCompletionsEndpoint(baseURL string) string {
	base := strings.TrimSpace(baseURL)
	if base == "" {
		base = "https://api.openai.com"
	}
	if !strings.Contains(base, "://") {
		base = "http://" + base
	}
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

func buildMessages(prompt string, documentText string, documentFirst bool, untrusted ...bool) []map[string]string {
	const documentPlaceholder = "{{DOCUMENT_TEXT}}"
	if len(untrusted) > 0 && untrusted[0] {
		// Authored tasks retain the system role. The document never replaces a
		// system placeholder or shares a message with task instructions, even
		// when the caller requests the legacy document-first cache layout.
		systemPrompt := strings.ReplaceAll(prompt, documentPlaceholder, "")
		envelope, _ := json.Marshal(struct {
			Document string `json:"document"`
		}{Document: documentText})
		return []map[string]string{
			{"role": "system", "content": systemPrompt + "\n\n" + strings.TrimSpace(untrustedDocumentInstruction)},
			{"role": "user", "content": string(envelope)},
		}
	}
	if strings.Contains(prompt, documentPlaceholder) {
		systemPrompt := strings.ReplaceAll(prompt, documentPlaceholder, documentText)
		return []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": "Return JSON only."},
		}
	}
	if documentFirst {
		// Document-first layout for prompt caching: a constant system message and the
		// repeated document/window text form a stable, cacheable prefix, with the
		// per-call task instructions after it. Wording is workload-neutral so the same
		// envelope serves doc reviewers and doc processors. See ADR 2026062501.
		return []map[string]string{
			{"role": "system", "content": "You are a document processing engine. Return strict JSON only."},
			{"role": "user", "content": "<DOCUMENT_INPUT>\n" + documentText + "\n</DOCUMENT_INPUT>\n\n<TASK>\n" + prompt + "\n</TASK>"},
		}
	}
	return []map[string]string{
		{"role": "system", "content": prompt},
		{"role": "user", "content": documentText},
	}
}

// PreviewMessages renders the effective chat messages for a JSON extraction
// request. It is intended for debugging/logging so callers can inspect the
// real prompt layout rather than the raw JSONExtractionInput field order.
func PreviewMessages(in JSONExtractionInput) []map[string]string {
	return PreviewMessagesWithContext(context.Background(), in)
}

// PreviewMessagesWithContext includes the caller's untrusted-document policy in
// the preview. Use it when the extraction context may have that policy set.
func PreviewMessagesWithContext(ctx context.Context, in JSONExtractionInput) []map[string]string {
	return buildMessages(in.PromptText, in.InputText, in.DocumentFirst, UntrustedDocumentFromContext(ctx))
}

func normalizeThinkingType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "enable":
		return "enabled"
	case "enabled", "disabled":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func parseOpenAIContent(respBody []byte) (string, error) {
	var payload struct {
		Choices []struct {
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBody, &payload); err != nil {
		return "", fmt.Errorf("(MID_26050142) decode llm response: %w, json:%s", err, payload)
	}
	if len(payload.Choices) == 0 {
		return "", errors.New("(MID_26050157) llm response has no choices")
	}

	switch content := payload.Choices[0].Message.Content.(type) {
	case string:
		return strings.TrimSpace(content), nil
	case []any:
		var b strings.Builder
		for _, item := range content {
			part, _ := item.(map[string]any)
			if strings.EqualFold(asString(part["type"]), "text") {
				b.WriteString(asString(part["text"]))
			}
		}
		text := strings.TrimSpace(b.String())
		if text == "" {
			return "", errors.New("(MID_26050158) llm response content is empty")
		}
		return text, nil
	default:
		return "", errors.New("(MID_26050159) unsupported llm content shape")
	}
}

func parseLLMJSONMap(content string) (map[string]any, error) {
	tryDecode := func(s string) (map[string]any, error) {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(s), &parsed); err != nil {
			return nil, fmt.Errorf("(MID_26050178) failed resolveScopedString, error:%w", err)
		}
		return parsed, nil
	}

	raw := strings.TrimSpace(content)
	if raw == "" {
		return nil, errors.New("(MID_26050160) empty llm content")
	}
	if parsed, err := tryDecode(raw); err == nil {
		return parsed, nil
	}

	if repaired, ok := RepairLLMJSON(raw); ok {
		if parsed, err := tryDecode(repaired); err == nil {
			return parsed, nil
		}
		raw = repaired
	}

	// LLM sometimes wraps the object in an array — extract the first element.
	if firstObj, ok := extractFirstJSONObjectFromArray(raw); ok {
		if parsed, err := tryDecode(firstObj); err == nil {
			return parsed, nil
		}
	}

	if extracted, ok := extractJSONObject(raw); ok {
		if parsed, err := tryDecode(extracted); err == nil {
			return parsed, nil
		}
	}

	// Last resort: the top-level JSON is malformed (e.g. an array whose outer
	// object is never closed). Scan all complete {..} blocks and return the
	// first one that contains nested map values — those are richer than leaf
	// nodes and more likely to carry the data the caller needs.
	if m, ok := scanForBestJSONObject(raw); ok {
		return m, nil
	}

	return nil, fmt.Errorf("(MID_26050144) unable to parse llm json content")
}

func cleanMarkdownJSONFence(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	firstNL := strings.IndexByte(s, '\n')
	if firstNL >= 0 {
		s = s[firstNL+1:]
	}
	if idx := strings.LastIndex(s, "```"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

func extractJSONObject(s string) (string, bool) {
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start < 0 || end <= start {
		return "", false
	}
	return strings.TrimSpace(s[start : end+1]), true
}

// extractFirstJSONObjectFromArray extracts the first JSON object from a
// JSON array like [{"k":"v"},{...}]. Returns the object text without the
// enclosing array brackets.
func extractFirstJSONObjectFromArray(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[") {
		return "", false
	}
	start := strings.IndexByte(s, '{')
	if start < 1 {
		return "", false
	}
	obj, _, ok := extractBalancedObject(s, start)
	return obj, ok
}

// extractBalancedObject returns the {..} block starting at position start in s,
// tracking balanced braces and string literals. Returns the extracted text,
// the end index (inclusive), and whether the block was properly terminated.
func extractBalancedObject(s string, start int) (string, int, bool) {
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inString {
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[start : i+1]), i, true
			}
		}
	}
	return "", -1, false
}

// scanForBestJSONObject scans s for all complete {..} blocks. It returns the
// first one that contains a value which is itself a map or an array whose
// elements include at least one map — these "rich" objects are more useful
// than leaf nodes (e.g. {"name":"x","confidence":0.9}). Falls back to the
// first valid parseable map if no rich object is found.
func scanForBestJSONObject(s string) (map[string]any, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] != '{' {
			continue
		}
		obj, end, ok := extractBalancedObject(s, i)
		if !ok {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(obj), &m); err != nil || len(m) == 0 {
			i = end
			continue
		}
		// Only objects that carry nested collections are salvaged. A flat
		// object salvaged from a broken outer envelope is one leaf of that
		// envelope (for example the first product of a truncated
		// {"v":2,"p":[...]} response), and returning it silently replaces the
		// whole response with the wrong shape.
		if hasNestedCollections(m) {
			return m, true
		}
		i = end
	}
	return nil, false
}

// hasNestedCollections reports whether m has at least one value that is a
// map[string]any or a []any containing at least one map[string]any element.
func hasNestedCollections(m map[string]any) bool {
	for _, v := range m {
		switch val := v.(type) {
		case map[string]any:
			return true
		case []any:
			for _, elem := range val {
				if _, ok := elem.(map[string]any); ok {
					return true
				}
			}
		}
	}
	return false
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", x)
	}
}

/*
func parsePositiveInt(raw string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("(MID_26050179) failed resolveScopedString, error:%w", err)
	}
	if n < 1 {
		return 0, fmt.Errorf("(MID_26050145) must be >= 1")
	}
	return n, nil
}
*/

// EmbedInput holds parameters for a single embedding call.
type EmbedInput struct {
	UserID     string
	RecordID   int64
	RunID      int64
	ModelName  string
	InputText  string
	Dimensions int
	CallReason string
	CallLoc    string
}

// EmbedBatchInput holds parameters for a batched embedding call.
type EmbedBatchInput struct {
	UserID     string
	RecordID   int64
	RunID      int64
	ModelName  string
	InputTexts []string
	Dimensions int
	CallReason string
	CallLoc    string
}

type embeddingResponsePayload struct {
	Data []struct {
		Embedding []float64 `json:"embedding"`
	} `json:"data"`
	Usage *struct {
		Prompt int `json:"prompt_tokens"`
		Total  int `json:"total_tokens"`
	} `json:"usage"`
}

// Embed calls the OpenAI embeddings API and returns the embedding vector.
func (c *OpenAIJSONClient) Embed(ctx context.Context, in EmbedInput) (answer []float64, resultErr error) {
	ctx, annotateUsageError := withUsageEventErrors(ctx)
	defer func() { resultErr = annotateUsageError(resultErr) }()
	if c == nil {
		return nil, errors.New("(MID_26061905) openai json client is nil")
	}
	startedAt := time.Now().UTC()
	model := strings.TrimSpace(in.ModelName)
	if model == "" {
		model = strings.TrimSpace(c.ModelName)
	}
	if model == "" {
		return nil, errors.New("(MID_26050161) embedding model name is empty")
	}
	if strings.TrimSpace(in.InputText) == "" {
		return nil, errors.New("(MID_26050162) embedding input text is empty")
	}
	c.ensureLogger().Info("llm-call embed",
		"model", model,
		"estimated_tokens", estimateEmbeddingTokens([]string{in.InputText}))
	identity := embedCallIdentity{
		UserID: in.UserID, RecordID: in.RecordID, RunID: in.RunID, CallReason: in.CallReason, CallLoc: in.CallLoc,
	}
	permit, err := c.acquireGatedModelPermit(ctx, model, c.embeddingGateCall(model, identity), func() error {
		if err := waitForEmbeddingRateLimit(ctx, []string{in.InputText}); err != nil {
			return fmt.Errorf("(MID_26060801) embedding rate limit wait failed: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	defer permit.Release()

	// Always send input as a list: some OpenAI-compatible embedding servers
	// (e.g. the production bge-m3 endpoint) reject a bare string with 422.
	body := map[string]any{
		"model": model,
		"input": []string{in.InputText},
	}
	if dims := resolveEmbeddingDimensions(c.EmbeddingDimensions, in.Dimensions); dims > 0 {
		body["dimensions"] = dims
	}
	vecs, err := c.embedRequest(ctx, body, model, startedAt, identity)
	if err != nil {
		return nil, err
	}
	if len(vecs) == 0 {
		return nil, errors.New("(MID_26050163) embedding response has no data")
	}
	return vecs[0], nil
}

// EmbedBatch calls the OpenAI embeddings API for multiple inputs in one request.
func (c *OpenAIJSONClient) EmbedBatch(ctx context.Context, in EmbedBatchInput) (answer [][]float64, resultErr error) {
	ctx, annotateUsageError := withUsageEventErrors(ctx)
	defer func() { resultErr = annotateUsageError(resultErr) }()
	if c == nil {
		return nil, errors.New("(MID_26061906) openai json client is nil")
	}
	startedAt := time.Now().UTC()
	model := strings.TrimSpace(in.ModelName)
	if model == "" {
		model = strings.TrimSpace(c.ModelName)
	}
	if model == "" {
		return nil, errors.New("(MID_26060601) embedding model name is empty")
	}
	if len(in.InputTexts) == 0 {
		return nil, errors.New("(MID_26060602) embedding input texts are empty")
	}

	inputs := make([]string, 0, len(in.InputTexts))
	for _, text := range in.InputTexts {
		text = strings.TrimSpace(text)
		if text == "" {
			return nil, errors.New("(MID_26060603) embedding batch input text is empty")
		}
		inputs = append(inputs, text)
	}
	c.ensureLogger().Info("llm-call batch embed",
		"model", model,
		"estimated_tokens", estimateEmbeddingTokens(inputs))
	identity := embedCallIdentity{
		UserID: in.UserID, RecordID: in.RecordID, RunID: in.RunID, CallReason: in.CallReason, CallLoc: in.CallLoc,
	}
	permit, err := c.acquireGatedModelPermit(ctx, model, c.embeddingGateCall(model, identity), func() error {
		if err := waitForEmbeddingRateLimit(ctx, inputs); err != nil {
			return fmt.Errorf("(MID_26060802) embedding batch rate limit wait failed: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	defer permit.Release()

	body := map[string]any{
		"model": model,
		"input": inputs,
	}
	if dims := resolveEmbeddingDimensions(c.EmbeddingDimensions, in.Dimensions); dims > 0 {
		body["dimensions"] = dims
	}
	return c.embedRequest(ctx, body, model, startedAt, identity)
}

func resolveEmbeddingDimensions(clientDimensions int, requestDimensions int) int {
	if requestDimensions > 0 {
		return requestDimensions
	}
	if clientDimensions > 0 {
		return clientDimensions
	}
	return 0
}

// embedCallIdentity carries the attribution fields (who/what/which run) for
// one embedding call across embedRequest/captureEmbeddingUsage -- grouped
// into a struct rather than more positional params since embedRequest
// already has several call sites per branch.
type embedCallIdentity struct {
	UserID     string
	RecordID   int64
	RunID      int64
	CallReason string
	CallLoc    string
}

func (c *OpenAIJSONClient) embedRequest(
	ctx context.Context,
	body map[string]any,
	modelName string,
	startedAt time.Time,
	identity embedCallIdentity) ([][]float64, error) {
	// c.ensureLogger().Info("llm-call embed", "model", modelName)
	bs, err := json.Marshal(body)
	if err != nil {
		c.captureEmbeddingUsage(ctx, modelName, startedAt, nil, nil, 0, identity, err)
		return nil, fmt.Errorf("(MID_26050180) failed resolveScopedString, error:%w", err)
	}

	endpoint := buildEmbeddingsEndpoint(c.BaseURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bs))
	if err != nil {
		c.captureEmbeddingUsage(ctx, modelName, startedAt, bs, nil, 0, identity, err)
		return nil, fmt.Errorf("(MID_26050181) failed resolveScopedString, error:%w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		c.captureEmbeddingUsage(ctx, modelName, startedAt, bs, nil, 0, identity, err)
		return nil, fmt.Errorf("(MID_26050146) embedding request failed: %w, model-name:%s", err, modelName)
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		c.captureEmbeddingUsage(ctx, modelName, startedAt, bs, nil, 0, identity, readErr)
		return nil, fmt.Errorf("(MID_26052902) failed reading embedding response body: %w", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		statusErr := fmt.Errorf("(MID_26050147) embedding request failed with status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
		c.captureEmbeddingUsage(ctx, modelName, startedAt, bs, respBody,
			parseEmbeddingInputTokens(respBody),
			identity,
			statusErr)
		return nil, statusErr
	}

	var payload embeddingResponsePayload
	if err := json.Unmarshal(respBody, &payload); err != nil {
		c.captureEmbeddingUsage(ctx, modelName, startedAt, bs, respBody, 0, identity, err)
		return nil, fmt.Errorf("(MID_26050148) decode embedding response: %w", err)
	}
	if len(payload.Data) == 0 {
		c.captureEmbeddingUsage(ctx, modelName, startedAt, bs, respBody,
			parseEmbeddingUsageInputTokens(payload.Usage),
			identity,
			errors.New("(MID_26050163) embedding response has no data"))
		return nil, errors.New("(MID_26050163) embedding response has no data")
	}
	inputTokens := parseEmbeddingUsageInputTokens(payload.Usage)
	c.setLastEmbeddingUsage(inputTokens)
	out := make([][]float64, 0, len(payload.Data))
	for _, item := range payload.Data {
		out = append(out, item.Embedding)
	}
	c.captureEmbeddingUsage(ctx, modelName, startedAt, bs, respBody, inputTokens, identity, nil)
	return out, nil
}

func (c *OpenAIJSONClient) captureEmbeddingUsage(
	ctx context.Context,
	model string,
	startedAt time.Time,
	inputBody,
	outputBody []byte,
	inputTokens int,
	identity embedCallIdentity,
	err error) {
	errorMessage := ""
	if err != nil {
		errorMessage = err.Error()
	}
	metadata := map[string]any{}
	if strings.TrimSpace(c.Host) != "" {
		metadata["host"] = strings.TrimSpace(c.Host)
	}
	captureUsageRecord(ctx, Request{}, UsageCaptureInput{
		UserID:            strings.TrimSpace(identity.UserID),
		AccountID:         strings.TrimSpace(c.AccountID),
		ProfileID:         strings.TrimSpace(c.ProfileID),
		ProfileName:       strings.TrimSpace(c.ProfileName),
		Provider:          normalizeOpenAIJSONProvider(c.Provider, c.BaseURL),
		BaseURL:           strings.TrimSpace(c.BaseURL),
		APIKey:            strings.TrimSpace(c.APIKey),
		ModelName:         strings.TrimSpace(model),
		PromptName:        "embedding_no_prompt",
		RequestStartedAt:  startedAt,
		RequestFinishedAt: time.Now().UTC(),
		InputTokens:       inputTokens,
		OutputTokens:      0,
		InputBody:         inputBody,
		OutputBody:        outputBody,
		ErrorMessage:      errorMessage,
		Metadata:          metadata,
		RecordID:          identity.RecordID,
		RunID:             identity.RunID,
		CallReason:        identity.CallReason,
		CallLoc:           identity.CallLoc,
	}, c.logger)
}

func parseEmbeddingInputTokens(respBody []byte) int {
	var payload embeddingResponsePayload
	if err := json.Unmarshal(respBody, &payload); err != nil {
		return 0
	}
	return parseEmbeddingUsageInputTokens(payload.Usage)
}

func parseEmbeddingUsageInputTokens(usage *struct {
	Prompt int `json:"prompt_tokens"`
	Total  int `json:"total_tokens"`
}) int {
	if usage == nil {
		return 0
	}
	return usage.Prompt
}

func buildEmbeddingsEndpoint(baseURL string) string {
	base := strings.TrimSpace(baseURL)
	if base == "" {
		base = "https://api.openai.com"
	}
	if !strings.Contains(base, "://") {
		base = "http://" + base
	}
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/embeddings"
	}
	return base + "/v1/embeddings"
}

func (c *OpenAIJSONClient) acquireModelPermit(ctx context.Context, modelName string) (modelPermit, error) {
	permit, err := defaultOpenAIClientPermitController.Acquire(ctx, modelName)
	if err != nil {
		return nil, fmt.Errorf("(MID_26061811) acquire llm permit for model %q: %w", strings.TrimSpace(modelName), err)
	}
	if permit == nil {
		return &acquiredModelPermit{}, nil
	}
	return permit, nil
}

// acquireGatedModelPermit passes ctx's request gate, then waitRateLimit and
// the model permit. If the gate closed while the call waited for its permit,
// the permit is released and the call goes back to the gate, so a held call
// never sits on a permit that other callers need.
func (c *OpenAIJSONClient) acquireGatedModelPermit(ctx context.Context, modelName string, call RequestGateCall, waitRateLimit func() error) (modelPermit, error) {
	for {
		if err := waitForRequestGate(ctx, call); err != nil {
			return nil, err
		}
		if err := waitRateLimit(); err != nil {
			return nil, err
		}
		permit, err := c.acquireModelPermit(ctx, modelName)
		if err != nil {
			return nil, err
		}
		if requestGateOpen(ctx) {
			return permit, nil
		}
		permit.Release()
	}
}

// usageIdentity is the client part of a usage event's identity for model.
func (c *OpenAIJSONClient) usageIdentity(model string) UsageCaptureInput {
	return UsageCaptureInput{
		AccountID:   strings.TrimSpace(c.AccountID),
		ProfileID:   strings.TrimSpace(c.ProfileID),
		ProfileName: strings.TrimSpace(c.ProfileName),
		Provider:    normalizeOpenAIJSONProvider(c.Provider, c.BaseURL),
		BaseURL:     strings.TrimSpace(c.BaseURL),
		APIKey:      strings.TrimSpace(c.APIKey),
		ModelName:   strings.TrimSpace(model),
	}
}

func (c *OpenAIJSONClient) chatGateCall(in JSONExtractionInput, model string) RequestGateCall {
	usage := c.usageIdentity(model)
	usage.UserID = strings.TrimSpace(in.UserID)
	usage.PromptName = strings.TrimSpace(in.PromptName)
	usage.RecordID = in.RecordID
	usage.RunID = in.RunID
	usage.CallReason = strings.TrimSpace(in.CallReason)
	usage.CallLoc = strings.TrimSpace(in.CallLoc)
	return RequestGateCall{Kind: RequestGateCallChat, Usage: usage}
}

func (c *OpenAIJSONClient) embeddingGateCall(model string, identity embedCallIdentity) RequestGateCall {
	usage := c.usageIdentity(model)
	usage.UserID = strings.TrimSpace(identity.UserID)
	usage.PromptName = "embedding_no_prompt"
	usage.RecordID = identity.RecordID
	usage.RunID = identity.RunID
	usage.CallReason = identity.CallReason
	usage.CallLoc = identity.CallLoc
	return RequestGateCall{Kind: RequestGateCallEmbedding, Usage: usage}
}

/*
func estimateChatRequestTokensForModel(modelName string, promptText string, inputText string) int {
	reservePerCall := defaultLLMTokenReservePerCall
	cfg := llmRequestRateLimitConfigFromEnv()
	if cfg.tokenReservePerCall > 0 {
		reservePerCall = cfg.tokenReservePerCall
	}

	trimmedModel := strings.TrimSpace(modelName)
	llmModelRateRegistry.mu.RLock()
	if entry, ok := llmModelRateRegistry.configs[trimmedModel]; ok && entry.tokenReservePerCall > 0 {
		reservePerCall = entry.tokenReservePerCall
	}
	llmModelRateRegistry.mu.RUnlock()

	return estimateLLMRequestTokens(promptText, inputText, reservePerCall)
}
*/
