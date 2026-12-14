package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/chendingplano/shared/go/api/ApiTypes"
)

// openaiClient speaks the OpenAI Chat Completions REST API. It also powers
// the ProviderOpenAICompatible path when a user supplies a different BaseURL
// (e.g. Ollama, DeepSeek, Groq).
type openaiClient struct {
	cfg     ProviderConfig
	baseURL string // no trailing slash
	logger  ApiTypes.JimoLogger
}

/*
func newOpenAIClient(cfg ProviderConfig, baseURL string) *openaiClient {
	return newOpenAIClientWithLogger(cfg, baseURL, nil)
}
*/

func newOpenAIClientWithLogger(cfg ProviderConfig, baseURL string, logger ApiTypes.JimoLogger) *openaiClient {
	return &openaiClient{
		cfg:     cfg,
		baseURL: strings.TrimRight(baseURL, "/"),
		logger:  logger,
	}
}

type oaRequestBody struct {
	Model       string            `json:"model"`
	Messages    []oaMessage       `json:"messages"`
	Temperature *float64          `json:"temperature,omitempty"`
	MaxTokens   *int              `json:"max_tokens,omitempty"`
	TopP        *float64          `json:"top_p,omitempty"`
	Stream      bool              `json:"stream,omitempty"`
	Tools       []oaTool          `json:"tools,omitempty"`
	ToolChoice  json.RawMessage   `json:"tool_choice,omitempty"`
	Thinking    map[string]string `json:"thinking,omitempty"`
}

type oaMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	Name       string          `json:"name,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	ToolCalls  []oaToolCall    `json:"tool_calls,omitempty"`
}

type oaTool struct {
	Type     string        `json:"type"`
	Function oaToolFuncDef `json:"function"`
}

type oaToolFuncDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type oaToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function oaToolCallFn `json:"function"`
}

type oaToolCallFn struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type oaCompletion struct {
	ID      string `json:"id"`
	Choices []struct {
		Index        int    `json:"index"`
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Role      string       `json:"role"`
			Content   string       `json:"content"`
			ToolCalls []oaToolCall `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage *oaUsage `json:"usage"`
}

type oaUsage struct {
	Prompt                int `json:"prompt_tokens"`
	Completion            int `json:"completion_tokens"`
	Total                 int `json:"total_tokens"`
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`
	PromptTokensDetails   *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// cacheTokens returns the prompt-cache hit and miss counts. DeepSeek reports both directly.
// Qwen (DashScope) and other OpenAI-style providers report only the cached part of
// prompt_tokens in prompt_tokens_details.cached_tokens; the rest of the prompt is the miss.
// A response with neither reports no cache information, so both stay 0.
func (u *oaUsage) cacheTokens() (hit, miss int) {
	if u == nil {
		return 0, 0
	}
	if u.PromptCacheHitTokens > 0 || u.PromptCacheMissTokens > 0 || u.PromptTokensDetails == nil {
		return u.PromptCacheHitTokens, u.PromptCacheMissTokens
	}
	hit = u.PromptTokensDetails.CachedTokens
	return hit, max(u.Prompt-hit, 0)
}

func (u *oaUsage) toUsage() *Usage {
	if u == nil {
		return nil
	}
	hit, miss := u.cacheTokens()
	return &Usage{
		InputTokens:           u.Prompt,
		OutputTokens:          u.Completion,
		TotalTokens:           u.Total,
		PromptCacheHitTokens:  hit,
		PromptCacheMissTokens: miss,
	}
}

type oaStreamFrame struct {
	Choices []struct {
		Index        int     `json:"index"`
		FinishReason string  `json:"finish_reason"`
		Delta        oaDelta `json:"delta"`
	} `json:"choices"`
	Usage *oaUsage `json:"usage"`
}

type oaDelta struct {
	Role             string       `json:"role"`
	Content          string       `json:"content"`
	ReasoningContent string       `json:"reasoning_content"`
	ToolCalls        []oaToolCall `json:"tool_calls"`
}

func (c *openaiClient) buildBody(req Request, stream bool) ([]byte, error) {
	msgs := make([]oaMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		om := oaMessage{Role: string(m.Role), ToolCallID: m.ToolCallID}
		switch {
		case len(m.Parts) > 0:
			parts := make([]map[string]any, 0, len(m.Parts))
			for _, p := range m.Parts {
				switch p.Type {
				case "text", "":
					parts = append(parts, map[string]any{"type": "text", "text": p.Text})
				case "image_url":
					parts = append(parts, map[string]any{
						"type":      "image_url",
						"image_url": map[string]string{"url": p.ImageURL},
					})
				case "image_b64":
					url := "data:" + p.MIME + ";base64," + p.ImageB64
					parts = append(parts, map[string]any{
						"type":      "image_url",
						"image_url": map[string]string{"url": url},
					})
				}
			}
			b, err := json.Marshal(parts)
			if err != nil {
				return nil, err
			}
			om.Content = b
		default:
			b, err := json.Marshal(m.Content)
			if err != nil {
				return nil, err
			}
			om.Content = b
		}
		for _, tc := range m.ToolCalls {
			om.ToolCalls = append(om.ToolCalls, oaToolCall{
				ID: tc.ID, Type: "function",
				Function: oaToolCallFn{Name: tc.Name, Arguments: tc.Arguments},
			})
		}
		msgs = append(msgs, om)
	}

	body := oaRequestBody{
		Model:       req.Model,
		Messages:    msgs,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
		TopP:        req.TopP,
		Stream:      stream,
	}
	if thinking := normalizeThinkingType(c.cfg.Extra["thinking_type"]); thinking != "" {
		body.Thinking = map[string]string{"type": thinking}
	}
	for _, t := range req.Tools {
		body.Tools = append(body.Tools, oaTool{
			Type: "function",
			Function: oaToolFuncDef{
				Name: t.Name, Description: t.Description, Parameters: t.Parameters,
			},
		})
	}
	if req.ToolChoice != "" {
		body.ToolChoice = json.RawMessage(`"` + req.ToolChoice + `"`)
	}
	return json.Marshal(body)
}

func (c *openaiClient) newHTTPRequest(ctx context.Context, payload []byte) (*http.Request, error) {
	url := c.baseURL + "/v1/chat/completions"
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json")
	r.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	return r, nil
}

func (c *openaiClient) Complete(ctx context.Context, req Request) (answer *Response, resultErr error) {
	ctx, annotateUsageError := withUsageEventErrors(ctx)
	defer func() { resultErr = annotateUsageError(resultErr) }()
	startedAt := time.Now().UTC()
	payload, err := c.buildBody(req, false)
	if err != nil {
		return nil, err
	}
	httpReq, err := c.newHTTPRequest(ctx, payload)
	if err != nil {
		return nil, err
	}
	if err := waitForRequestGate(ctx, chatRequestGateCall(req, c.captureProvider(), c.baseURL, c.cfg.APIKey, c.cfg.ProfileName)); err != nil {
		return nil, err
	}
	resp, err := c.cfg.HTTPClient.Do(httpReq)
	if err != nil {
		captureUsageRecord(ctx, req, UsageCaptureInput{
			AccountID:         captureAccountID(req),
			ProfileID:         captureProfileID(req),
			Provider:          c.captureProvider(),
			BaseURL:           c.baseURL,
			APIKey:            c.cfg.APIKey,
			ProfileName:       c.cfg.ProfileName,
			ModelName:         req.Model,
			PromptName:        req.PromptName,
			RequestStartedAt:  startedAt,
			RequestFinishedAt: time.Now().UTC(),
			InputBodyRef:      captureInputBodyRef(req),
			OutputBodyRef:     captureOutputBodyRef(req),
			ErrorMessage:      err.Error(),
			InputBody:         payload,
			RecordID:          req.RecordID,
			CallReason:        req.CallReason,
			CallLoc:           req.CallLoc,
			RunID:             req.RunID,
		}, c.logger)
		return nil, &ProviderError{Provider: ProviderOpenAI, Model: req.Model, Err: err}
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		captureUsageRecord(ctx, req, UsageCaptureInput{
			AccountID:         captureAccountID(req),
			ProfileID:         captureProfileID(req),
			Provider:          c.captureProvider(),
			BaseURL:           c.baseURL,
			APIKey:            c.cfg.APIKey,
			ProfileName:       c.cfg.ProfileName,
			ModelName:         req.Model,
			PromptName:        req.PromptName,
			RequestStartedAt:  startedAt,
			RequestFinishedAt: time.Now().UTC(),
			InputBodyRef:      captureInputBodyRef(req),
			OutputBodyRef:     captureOutputBodyRef(req),
			ErrorMessage:      err.Error(),
			InputBody:         payload,
			RecordID:          req.RecordID,
			CallReason:        req.CallReason,
			CallLoc:           req.CallLoc,
			RunID:             req.RunID,
		}, c.logger)
		return nil, &ProviderError{Provider: ProviderOpenAI, Model: req.Model, HTTPStatus: resp.StatusCode, Err: err}
	}
	if resp.StatusCode >= 400 {
		captureUsageRecord(ctx, req, UsageCaptureInput{
			AccountID:         captureAccountID(req),
			ProfileID:         captureProfileID(req),
			Provider:          c.captureProvider(),
			BaseURL:           c.baseURL,
			APIKey:            c.cfg.APIKey,
			ProfileName:       c.cfg.ProfileName,
			ModelName:         req.Model,
			PromptName:        req.PromptName,
			RequestStartedAt:  startedAt,
			RequestFinishedAt: time.Now().UTC(),
			InputBodyRef:      captureInputBodyRef(req),
			OutputBodyRef:     captureOutputBodyRef(req),
			ErrorMessage:      httpErrorMessage(resp.StatusCode, raw),
			InputBody:         payload,
			OutputBody:        raw,
			RecordID:          req.RecordID,
			CallReason:        req.CallReason,
			CallLoc:           req.CallLoc,
			RunID:             req.RunID,
		}, c.logger)
		return nil, &ProviderError{
			Provider: ProviderOpenAI, Model: req.Model,
			HTTPStatus: resp.StatusCode, Body: string(raw),
		}
	}

	var parsed oaCompletion
	if err := json.Unmarshal(raw, &parsed); err != nil {
		captureUsageRecord(ctx, req, UsageCaptureInput{
			AccountID:         captureAccountID(req),
			ProfileID:         captureProfileID(req),
			Provider:          c.captureProvider(),
			BaseURL:           c.baseURL,
			APIKey:            c.cfg.APIKey,
			ProfileName:       c.cfg.ProfileName,
			ModelName:         req.Model,
			PromptName:        req.PromptName,
			RequestStartedAt:  startedAt,
			RequestFinishedAt: time.Now().UTC(),
			InputBodyRef:      captureInputBodyRef(req),
			OutputBodyRef:     captureOutputBodyRef(req),
			ErrorMessage:      err.Error(),
			InputBody:         payload,
			OutputBody:        raw,
			RecordID:          req.RecordID,
			CallReason:        req.CallReason,
			CallLoc:           req.CallLoc,
			RunID:             req.RunID,
		}, c.logger)
		return nil, &ProviderError{
			Provider: ProviderOpenAI, Model: req.Model,
			HTTPStatus: resp.StatusCode, Body: string(raw), Err: err,
		}
	}
	out := &Response{Raw: raw}
	if len(parsed.Choices) > 0 {
		out.Content = parsed.Choices[0].Message.Content
		for _, tc := range parsed.Choices[0].Message.ToolCalls {
			out.ToolCalls = append(out.ToolCalls, ToolCall{
				ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments,
			})
		}
	}
	out.Usage = parsed.Usage.toUsage()
	eventID := captureUsageRecord(ctx, req, UsageCaptureInput{
		AccountID:             captureAccountID(req),
		ProfileID:             captureProfileID(req),
		Provider:              c.captureProvider(),
		BaseURL:               c.baseURL,
		APIKey:                c.cfg.APIKey,
		ProfileName:           c.cfg.ProfileName,
		ModelName:             req.Model,
		PromptName:            req.PromptName,
		RecordID:              req.RecordID,
		CallReason:            req.CallReason,
		CallLoc:               req.CallLoc,
		RunID:                 req.RunID,
		RequestStartedAt:      startedAt,
		RequestFinishedAt:     time.Now().UTC(),
		InputTokens:           usageInputTokens(out.Usage),
		OutputTokens:          usageOutputTokens(out.Usage),
		PromptCacheHitTokens:  usagePromptCacheHitTokens(out.Usage),
		PromptCacheMissTokens: usagePromptCacheMissTokens(out.Usage),
		InputBodyRef:          captureInputBodyRef(req),
		OutputBodyRef:         captureOutputBodyRef(req),
		ProviderRequestID:     parsed.ID,
		InputBody:             payload,
		OutputBody:            raw,
	}, c.logger)
	if eventID != "" {
		if out.Usage == nil {
			out.Usage = &Usage{}
		}
		out.Usage.EventID = eventID
	}
	return out, nil
}

func (c *openaiClient) Stream(ctx context.Context, req Request, on StreamHandler) (resultErr error) {
	ctx, annotateUsageError := withUsageEventErrors(ctx)
	defer func() { resultErr = annotateUsageError(resultErr) }()
	startedAt := time.Now().UTC()
	payload, err := c.buildBody(req, true)
	if err != nil {
		return err
	}
	httpReq, err := c.newHTTPRequest(ctx, payload)
	if err != nil {
		return err
	}
	httpReq.Header.Set("Accept", "text/event-stream")
	if err := waitForRequestGate(ctx, chatRequestGateCall(req, c.captureProvider(), c.baseURL, c.cfg.APIKey, c.cfg.ProfileName)); err != nil {
		return err
	}
	resp, err := c.cfg.HTTPClient.Do(httpReq)
	if err != nil {
		captureUsageRecord(ctx, req, UsageCaptureInput{
			AccountID:         captureAccountID(req),
			ProfileID:         captureProfileID(req),
			Provider:          c.captureProvider(),
			BaseURL:           c.baseURL,
			APIKey:            c.cfg.APIKey,
			ProfileName:       c.cfg.ProfileName,
			ModelName:         req.Model,
			PromptName:        req.PromptName,
			RecordID:          req.RecordID,
			CallReason:        req.CallReason,
			CallLoc:           req.CallLoc,
			RunID:             req.RunID,
			RequestStartedAt:  startedAt,
			RequestFinishedAt: time.Now().UTC(),
			InputBodyRef:      captureInputBodyRef(req),
			OutputBodyRef:     captureOutputBodyRef(req),
			ErrorMessage:      err.Error(),
			InputBody:         payload,
		}, c.logger)
		return &ProviderError{Provider: ProviderOpenAI, Model: req.Model, Err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		captureUsageRecord(ctx, req, UsageCaptureInput{
			AccountID:         captureAccountID(req),
			ProfileID:         captureProfileID(req),
			Provider:          c.captureProvider(),
			BaseURL:           c.baseURL,
			APIKey:            c.cfg.APIKey,
			ProfileName:       c.cfg.ProfileName,
			ModelName:         req.Model,
			PromptName:        req.PromptName,
			RecordID:          req.RecordID,
			CallReason:        req.CallReason,
			CallLoc:           req.CallLoc,
			RunID:             req.RunID,
			RequestStartedAt:  startedAt,
			RequestFinishedAt: time.Now().UTC(),
			InputBodyRef:      captureInputBodyRef(req),
			OutputBodyRef:     captureOutputBodyRef(req),
			ErrorMessage:      httpErrorMessage(resp.StatusCode, body),
			InputBody:         payload,
			OutputBody:        body,
		}, c.logger)
		return &ProviderError{
			Provider: ProviderOpenAI, Model: req.Model,
			HTTPStatus: resp.StatusCode, Body: string(body),
		}
	}

	finishReason := ""
	var lastUsage *Usage
	var output strings.Builder

	reader := bufio.NewReader(resp.Body)
	for {
		if ctx.Err() != nil {
			captureUsageRecord(ctx, req, UsageCaptureInput{
				AccountID:             captureAccountID(req),
				ProfileID:             captureProfileID(req),
				Provider:              c.captureProvider(),
				BaseURL:               c.baseURL,
				APIKey:                c.cfg.APIKey,
				ProfileName:           c.cfg.ProfileName,
				ModelName:             req.Model,
				PromptName:            req.PromptName,
				RecordID:              req.RecordID,
				CallReason:            req.CallReason,
				CallLoc:               req.CallLoc,
				RunID:                 req.RunID,
				RequestStartedAt:      startedAt,
				RequestFinishedAt:     time.Now().UTC(),
				InputTokens:           usageInputTokens(lastUsage),
				OutputTokens:          usageOutputTokens(lastUsage),
				PromptCacheHitTokens:  usagePromptCacheHitTokens(lastUsage),
				PromptCacheMissTokens: usagePromptCacheMissTokens(lastUsage),
				InputBodyRef:          captureInputBodyRef(req),
				OutputBodyRef:         captureOutputBodyRef(req),
				ErrorMessage:          ctx.Err().Error(),
				InputBody:             payload,
				OutputBody:            []byte(output.String()),
			}, c.logger)
			return ctx.Err()
		}
		line, rerr := reader.ReadString('\n')
		if rerr != nil {
			if errors.Is(rerr, io.EOF) && line == "" {
				break
			}
			if !errors.Is(rerr, io.EOF) {
				if ctx.Err() != nil {
					captureUsageRecord(ctx, req, UsageCaptureInput{
						AccountID:             captureAccountID(req),
						ProfileID:             captureProfileID(req),
						Provider:              c.cfg.ID,
						ModelName:             req.Model,
						PromptName:            req.PromptName,
						RequestStartedAt:      startedAt,
						RequestFinishedAt:     time.Now().UTC(),
						InputTokens:           usageInputTokens(lastUsage),
						OutputTokens:          usageOutputTokens(lastUsage),
						PromptCacheHitTokens:  usagePromptCacheHitTokens(lastUsage),
						PromptCacheMissTokens: usagePromptCacheMissTokens(lastUsage),
						InputBodyRef:          captureInputBodyRef(req),
						OutputBodyRef:         captureOutputBodyRef(req),
						ErrorMessage:          ctx.Err().Error(),
						InputBody:             payload,
						OutputBody:            []byte(output.String()),
					}, c.logger)
					return ctx.Err()
				}
				captureUsageRecord(ctx, req, UsageCaptureInput{
					AccountID:             captureAccountID(req),
					ProfileID:             captureProfileID(req),
					Provider:              c.cfg.ID,
					ModelName:             req.Model,
					PromptName:            req.PromptName,
					RequestStartedAt:      startedAt,
					RequestFinishedAt:     time.Now().UTC(),
					InputTokens:           usageInputTokens(lastUsage),
					OutputTokens:          usageOutputTokens(lastUsage),
					PromptCacheHitTokens:  usagePromptCacheHitTokens(lastUsage),
					PromptCacheMissTokens: usagePromptCacheMissTokens(lastUsage),
					InputBodyRef:          captureInputBodyRef(req),
					OutputBodyRef:         captureOutputBodyRef(req),
					ErrorMessage:          rerr.Error(),
					InputBody:             payload,
					OutputBody:            []byte(output.String()),
				}, c.logger)
				return &ProviderError{Provider: ProviderOpenAI, Model: req.Model, Err: rerr}
			}
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var frame oaStreamFrame
		if jerr := json.Unmarshal([]byte(data), &frame); jerr != nil {
			continue
		}
		if len(frame.Choices) > 0 {
			ch := frame.Choices[0]
			if ch.FinishReason != "" {
				finishReason = ch.FinishReason
			}
			delta := ch.Delta
			if delta.ReasoningContent != "" && c.cfg.Extra["stream_reasoning"] == "true" {
				if herr := on(StreamChunk{ReasoningDelta: delta.ReasoningContent}); herr != nil {
					return herr
				}
			}
			if delta.Content != "" {
				output.WriteString(delta.Content)
				if herr := on(StreamChunk{Delta: delta.Content}); herr != nil {
					captureUsageRecord(ctx, req, UsageCaptureInput{
						AccountID:             captureAccountID(req),
						ProfileID:             captureProfileID(req),
						Provider:              c.cfg.ID,
						ModelName:             req.Model,
						PromptName:            req.PromptName,
						RequestStartedAt:      startedAt,
						RequestFinishedAt:     time.Now().UTC(),
						InputTokens:           usageInputTokens(lastUsage),
						OutputTokens:          usageOutputTokens(lastUsage),
						PromptCacheHitTokens:  usagePromptCacheHitTokens(lastUsage),
						PromptCacheMissTokens: usagePromptCacheMissTokens(lastUsage),
						InputBodyRef:          captureInputBodyRef(req),
						OutputBodyRef:         captureOutputBodyRef(req),
						ErrorMessage:          herr.Error(),
						InputBody:             payload,
						OutputBody:            []byte(output.String()),
					}, c.logger)
					return herr
				}
			}
			for _, tc := range delta.ToolCalls {
				toolCall := ToolCall{
					ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments,
				}
				if herr := on(StreamChunk{ToolCall: &toolCall}); herr != nil {
					captureUsageRecord(ctx, req, UsageCaptureInput{
						AccountID:             captureAccountID(req),
						ProfileID:             captureProfileID(req),
						Provider:              c.cfg.ID,
						ModelName:             req.Model,
						PromptName:            req.PromptName,
						RequestStartedAt:      startedAt,
						RequestFinishedAt:     time.Now().UTC(),
						InputTokens:           usageInputTokens(lastUsage),
						OutputTokens:          usageOutputTokens(lastUsage),
						PromptCacheHitTokens:  usagePromptCacheHitTokens(lastUsage),
						PromptCacheMissTokens: usagePromptCacheMissTokens(lastUsage),
						InputBodyRef:          captureInputBodyRef(req),
						OutputBodyRef:         captureOutputBodyRef(req),
						ErrorMessage:          herr.Error(),
						InputBody:             payload,
						OutputBody:            []byte(output.String()),
					}, c.logger)
					return herr
				}
			}
		}
		if frame.Usage != nil {
			lastUsage = frame.Usage.toUsage()
		}
	}

	if err := on(StreamChunk{Done: true, FinishReason: finishReason, Usage: lastUsage}); err != nil {
		captureUsageRecord(ctx, req, UsageCaptureInput{
			AccountID:             captureAccountID(req),
			ProfileID:             captureProfileID(req),
			Provider:              c.captureProvider(),
			BaseURL:               c.baseURL,
			APIKey:                c.cfg.APIKey,
			ProfileName:           c.cfg.ProfileName,
			ModelName:             req.Model,
			PromptName:            req.PromptName,
			RecordID:              req.RecordID,
			CallReason:            req.CallReason,
			CallLoc:               req.CallLoc,
			RunID:                 req.RunID,
			RequestStartedAt:      startedAt,
			RequestFinishedAt:     time.Now().UTC(),
			InputTokens:           usageInputTokens(lastUsage),
			OutputTokens:          usageOutputTokens(lastUsage),
			PromptCacheHitTokens:  usagePromptCacheHitTokens(lastUsage),
			PromptCacheMissTokens: usagePromptCacheMissTokens(lastUsage),
			InputBodyRef:          captureInputBodyRef(req),
			OutputBodyRef:         captureOutputBodyRef(req),
			ErrorMessage:          err.Error(),
			InputBody:             payload,
			OutputBody:            []byte(output.String()),
		}, c.logger)
		return err
	}

	captureUsageRecord(ctx, req, UsageCaptureInput{
		AccountID:             captureAccountID(req),
		ProfileID:             captureProfileID(req),
		Provider:              c.captureProvider(),
		BaseURL:               c.baseURL,
		APIKey:                c.cfg.APIKey,
		ProfileName:           c.cfg.ProfileName,
		ModelName:             req.Model,
		PromptName:            req.PromptName,
		RecordID:              req.RecordID,
		CallReason:            req.CallReason,
		CallLoc:               req.CallLoc,
		RunID:                 req.RunID,
		RequestStartedAt:      startedAt,
		RequestFinishedAt:     time.Now().UTC(),
		InputTokens:           usageInputTokens(lastUsage),
		OutputTokens:          usageOutputTokens(lastUsage),
		PromptCacheHitTokens:  usagePromptCacheHitTokens(lastUsage),
		PromptCacheMissTokens: usagePromptCacheMissTokens(lastUsage),
		InputBodyRef:          captureInputBodyRef(req),
		OutputBodyRef:         captureOutputBodyRef(req),
		InputBody:             payload,
		OutputBody:            []byte(output.String()),
	}, c.logger)
	return nil
}

// captureProvider returns the canonical provider ID for usage-capture resolution.
// For ProviderOpenAICompatible it infers the actual provider from the base URL
// (e.g. "deepseek", "qwen") so it matches the value stored in llm_account.provider.
func (c *openaiClient) captureProvider() ProviderID {
	if c.cfg.ID == ProviderOpenAICompatible {
		return normalizeOpenAIJSONProvider("", c.baseURL)
	}
	return c.cfg.ID
}

func captureAccountID(req Request) string {
	if req.Capture == nil {
		return ""
	}
	return req.Capture.AccountID
}

func captureProfileID(req Request) string {
	if req.Capture == nil {
		return ""
	}
	return req.Capture.ProfileID
}

func captureInputBodyRef(req Request) string {
	if req.Capture == nil {
		return ""
	}
	return req.Capture.InputBodyRef
}

func captureOutputBodyRef(req Request) string {
	if req.Capture == nil {
		return ""
	}
	return req.Capture.OutputBodyRef
}

func usageInputTokens(usage *Usage) int {
	if usage == nil {
		return 0
	}
	return usage.InputTokens
}

func usageOutputTokens(usage *Usage) int {
	if usage == nil {
		return 0
	}
	return usage.OutputTokens
}

func usagePromptCacheHitTokens(usage *Usage) int {
	if usage == nil {
		return 0
	}
	return usage.PromptCacheHitTokens
}

func usagePromptCacheMissTokens(usage *Usage) int {
	if usage == nil {
		return 0
	}
	return usage.PromptCacheMissTokens
}

var _ Client = (*openaiClient)(nil)
