package llm

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/chendingplano/shared/go/api/loggerutil"
)

// ExtractStructuredJSON returns validated JSON for the supplied machine-readable
// contract, retrying parse or schema failures up to contract.MaxRetries times.
func (c *OpenAIJSONClient) ExtractStructuredJSON(
	ctx context.Context,
	in JSONExtractionInput,
	contract StructuredOutputContract,
) (*StructuredOutputResult, error) {
	if err := contract.Validate(); err != nil {
		return nil, err
	}

	maxAttempts := contract.MaxRetries + 1
	if maxAttempts < 1 {
		maxAttempts = 1
	}

	model := strings.TrimSpace(in.ModelName)
	if model == "" {
		model = strings.TrimSpace(c.ModelName)
	}

	originalInput := in.InputText
	var lastErr error
	var lastRaw string

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		in.InputText = buildStructuredRetryInput(originalInput, contract.Name, attempt, lastErr)
		stage := "provider"
		var parsed map[string]any
		content, eventID, err := c.extractTextWithFormat(ctx, in, true, func(content string) error {
			stage = "parse"
			var err error
			parsed, err = parseLLMJSONMap(content)
			if err != nil {
				err = &StructuredOutputError{Kind: ErrStructuredOutputParse, Err: err, Raw: content}
			} else {
				stage = "schema_validation"
				err = validateStructuredJSON(contract, parsed)
				if err == nil && contract.CheckParsed != nil {
					if checkErr := contract.CheckParsed(parsed); checkErr != nil {
						stage = "check"
						err = &StructuredOutputError{Kind: ErrStructuredOutputCheckFailed, Err: checkErr, Raw: content}
					}
				}
			}
			if err != nil {
				lastErr, lastRaw = err, content
				if attempt == maxAttempts {
					return &StructuredOutputError{Kind: ErrStructuredOutputRetriesExhausted, Err: err, Raw: content}
				}
			}
			return err
		})
		if err != nil && stage != "provider" {
			var failure *StructuredOutputError
			if errors.As(err, &failure) {
				failure.EventID = eventID
			}
			failureIn := in
			failureIn.CallReason = "extract-structured-json"
			failureIn.CallLoc = "MID-20261119-03"
			if stage == "parse" {
				failureIn.CallLoc = "MID-20261119-02"
			}
			c.logStructuredOutputAttemptFailure(ctx, failureIn, contract, model, attempt, maxAttempts, stage, content, lastErr)
			if attempt < maxAttempts {
				in.Metadata = maps.Clone(in.Metadata)
				if in.Metadata == nil {
					in.Metadata = map[string]any{}
				}
				in.Metadata["correcting_call_id"] = eventID
				continue
			}
			return nil, err
		}
		if err != nil {
			in.CallReason = "extract-structured-json"
			in.CallLoc = "MID-20261119-01"
			c.logStructuredOutputAttemptFailure(ctx, in, contract, model, attempt, maxAttempts, "provider", content, err)
			// extractTextWithFormat already captured this attempt's usage event
			// (including raw_response on error) at the transport layer.
			if errors.Is(err, ErrLLMResponseTruncated) {
				// Deterministic given the same input and max_tokens -- retrying
				// without raising max_tokens would just truncate identically
				// again, burning the retry budget for nothing. Alarm and stop.
				logger := c.ensureLogger()
				maxOutputTokens := c.MaxOutputTokens
				ReportCallAlert(ctx, func() {
					logger.Error("(MID_26092202) ALARM: llm response truncated before completion; raise max_output_tokens for this model",
						"model_name", model,
						"call_reason", in.CallReason,
						"call_loc", in.CallLoc,
						"record_id", in.RecordID,
						"run_id", in.RunID,
						"max_output_tokens", maxOutputTokens,
						"raw_response", content)
				})
				return nil, &StructuredOutputError{
					EventID: eventID,
					Kind:    ErrStructuredOutputTruncated,
					Err:     err,
					Raw:     content,
				}
			}
			return nil, &StructuredOutputError{
				EventID: eventID,
				Kind:    ErrStructuredOutputProvider,
				Err:     err,
			}
		}
		return &StructuredOutputResult{
			EventID: eventID,
			Parsed:  parsed,
			Raw:     content,
		}, nil
	}

	exhaustedErr := &StructuredOutputError{
		Kind: ErrStructuredOutputRetriesExhausted,
		Err:  lastErr,
		Raw:  lastRaw,
	}
	return nil, exhaustedErr
}

// Log at the attempt boundary, before retrying or returning an error. Error()
// deliberately summarizes StructuredOutputError and does not include its Raw
// field, so logging only a wrapped error loses the values needed to diagnose a
// schema failure. Never log client credentials, request headers, or arbitrary
// caller metadata here.
func (c *OpenAIJSONClient) logStructuredOutputAttemptFailure(ctx context.Context, in JSONExtractionInput, contract StructuredOutputContract, model string, attempt, maxAttempts int, stage, raw string, err error) {
	fields := []any{
		"record_id", in.RecordID,
		"run_id", in.RunID,
		"model_name", model,
		"provider", normalizeOpenAIJSONProvider(c.Provider, c.BaseURL),
		"profile_name", c.ProfileName,
		"prompt_name", in.PromptName,
		"contract_name", contract.Name,
		"schema_sha256", fmt.Sprintf("%x", sha256.Sum256(contract.Schema)),
		"call_reason", in.CallReason,
		"call_loc", in.CallLoc,
		"attempt", attempt,
		"max_attempts", maxAttempts,
		"failure_stage", stage,
		"error", err,
		"raw_response", raw,
	}
	for _, key := range []string{"chunk_index", "chunk_total", "source_line_start", "source_line_end"} {
		if value, ok := in.Metadata[key]; ok {
			fields = append(fields, key, value)
		}
	}
	logger := c.ensureLogger()
	if jimoLogger, ok := logger.(*loggerutil.JimoLoggerImpl); ok && in.CallLoc != "" {
		logger = jimoLogger.WithLocation(in.CallLoc)
	}
	ReportCallAlert(ctx, func() { logger.Warn("structured output attempt failed", fields...) })
}

func buildStructuredRetryInput(
	originalInput,
	contractName string,
	attempt int,
	lastErr error) string {
	if attempt <= 1 || lastErr == nil {
		return originalInput
	}

	var b strings.Builder
	b.WriteString(originalInput)
	if strings.TrimSpace(originalInput) != "" {
		b.WriteString("\n\n")
	}
	b.WriteString("Retry instructions:\n")
	b.WriteString("Previous response for contract ")
	b.WriteString(contractName)
	b.WriteString(" was invalid.\n")
	b.WriteString("Return JSON only with the same intended data.\n")
	b.WriteString("Validation issue: ")
	b.WriteString(summarizeStructuredRetryError(lastErr))
	return b.String()
}

func summarizeStructuredRetryError(err error) string {
	if err == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(err))
}
