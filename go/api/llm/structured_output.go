package llm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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
) (result *StructuredOutputResult, resultErr error) {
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
	var failures []structuredOutputFailure
	attempts := 0
	defer func() {
		if len(failures) > 0 {
			c.logStructuredOutputOutcome(ctx, in, contract, model, attempts, maxAttempts, failures, result, resultErr)
		}
	}()

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		attempts = attempt
		in.InputText = buildStructuredRetryInput(originalInput, contract.Name, attempt, lastErr)
		if len(failures) > 0 {
			failures[len(failures)-1].Correction = buildStructuredRetryInput("", contract.Name, attempt, lastErr)
		}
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
			failures = append(failures, structuredOutputFailure{Attempt: attempt, Stage: stage, Raw: content, Error: lastErr.Error(), EventID: eventID, parsed: parsed})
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
			failures = append(failures, structuredOutputFailure{Attempt: attempt, Stage: "provider", Raw: content, Error: err.Error(), EventID: eventID})
			// extractTextWithFormat already captured this attempt's usage event
			// (including raw_response on error) at the transport layer.
			if errors.Is(err, ErrLLMResponseTruncated) {
				// Deterministic given the same input and max_tokens -- retrying
				// without raising max_tokens would just truncate identically
				// again, burning the retry budget for nothing. Alarm and stop.
				logger := c.ensureLogger()
				maxOutputTokens := c.MaxOutputTokens
				ReportCallAlert(ctx, func() {
					logger.Error("ALARM: llm response truncated before completion; raise max_output_tokens for this model (MID-20261214-08)",
						"llm_usage_event_id", eventID,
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

// Keep diagnostic history local to an invocation, including concurrent calls
// sharing the same client. A correction is recorded only when actually sent.
type structuredOutputFailure struct {
	Attempt    int    `json:"attempt"`
	Stage      string `json:"failure_stage"`
	Error      string `json:"error"`
	Raw        string `json:"raw_response"`
	EventID    string `json:"event_id"`
	Correction string `json:"correction_instructions,omitempty"`
	parsed     map[string]any
}

func (c *OpenAIJSONClient) logStructuredOutputOutcome(ctx context.Context, in JSONExtractionInput, contract StructuredOutputContract, model string, attempts, maxAttempts int, failures []structuredOutputFailure, result *StructuredOutputResult, resultErr error) {
	outcome := "failed"
	var explanation strings.Builder
	var correctionSummary string
	fmt.Fprintf(&explanation, "Model %q did not produce an accepted answer on its first attempt. ", model)
	for _, failure := range failures {
		if failure.EventID != "" {
			fmt.Fprintf(&explanation, "Attempt %d public.llm_usage_event.id: %s. ", failure.Attempt, failure.EventID)
		} else {
			fmt.Fprintf(&explanation, "Attempt %d public.llm_usage_event.id: unavailable (no usage row was saved). ", failure.Attempt)
		}
		switch failure.Stage {
		case "provider":
			fmt.Fprintf(&explanation, "Attempt %d could not complete the provider request: %s. ", failure.Attempt, failure.Error)
		case "parse":
			fmt.Fprintf(&explanation, "Attempt %d could not be read as JSON: %s. ", failure.Attempt, failure.Error)
		case "schema_validation":
			fmt.Fprintf(&explanation, "Attempt %d did not match the required response fields: %s. ", failure.Attempt, failure.Error)
		default:
			fmt.Fprintf(&explanation, "Attempt %d failed the task's response checks: %s. ", failure.Attempt, failure.Error)
		}
		if contract.DescribeFailure != nil {
			if detail := strings.TrimSpace(contract.DescribeFailure(failure.parsed)); detail != "" {
				explanation.WriteString(detail)
				explanation.WriteString(" ")
			}
		}
		if failure.Correction != "" {
			explanation.WriteString("The software sent correction instructions. ")
		}
	}
	if resultErr == nil && result != nil {
		outcome = "recovered"
		// Keep the alert readable; full errors, corrections and usage IDs remain
		// in the diagnostic attributes below (ChenWeb#117).
		explanation.Reset()
		first := failures[0]
		reason := strings.TrimSpace(strings.TrimPrefix(first.Error, "structured output check failure: "))
		if first.Stage == "parse" {
			var value any
			if err := json.Unmarshal([]byte(first.Raw), &value); err != nil {
				reason = "The model returned invalid JSON: " + err.Error()
			} else {
				reason = "The model returned JSON of the wrong shape; an object was required"
			}
		} else if first.Stage == "schema_validation" {
			if _, detail, ok := strings.Cut(first.Error, "\n"); ok {
				reason = "The model response failed validation: " + strings.TrimPrefix(strings.TrimSpace(detail), "- ")
			}
		}
		if contract.DescribeCorrection != nil && first.parsed != nil {
			if detail := strings.TrimSpace(contract.DescribeCorrection(first.parsed, result.Parsed)); detail != "" {
				reason = detail
				correctionSummary = detail
			}
		}
		if contract.DescribeFailure != nil {
			if detail := strings.TrimSpace(contract.DescribeFailure(first.parsed)); detail != "" {
				reason = detail
			}
		}
		reason, _, _ = strings.Cut(reason, "\n")
		if runes := []rune(reason); len(runes) > 400 {
			reason = string(runes[:400]) + "…"
		}
		fmt.Fprintf(&explanation, "%s. Attempt %d succeeded.", strings.TrimRight(reason, ". "), attempts)

	} else if errors.Is(resultErr, ErrStructuredOutputRetriesExhausted) {
		outcome = "exhausted"
		fmt.Fprintf(&explanation, "All %d allowed attempts failed validation. No answer was accepted. Inspect the rejected answers and correction instructions, fix the response handling or prompt, and retry the affected operation when ready.", attempts)
	} else {
		fmt.Fprintf(&explanation, "The call stopped after %d of %d allowed attempts: %v. No answer was accepted. Inspect the final error and restore provider access or caller availability before retrying the affected operation.", attempts, maxAttempts, resultErr)
	}
	last := failures[len(failures)-1]
	if outcome != "recovered" && last.Stage == "provider" {
		// HTTP error bodies are retained in diagnostic attributes. Surface only
		// the provider's message and the outcome in the alert itself.
		if _, detail, ok := strings.Cut(last.Error, "openai request failed with status "); ok {
			status, rest, _ := strings.Cut(detail, ", model=")
			_, body, _ := strings.Cut(rest, ": ")
			body = strings.TrimSpace(body)
			var response struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			message := "The provider response contained no error message"
			if json.Unmarshal([]byte(body), &response) == nil && strings.TrimSpace(response.Error.Message) != "" {
				message = strings.TrimSpace(response.Error.Message)
			} else if body != "" && !json.Valid([]byte(body)) {
				message = body
			}
			message = strings.Join(strings.Fields(message), " ")
			if runes := []rune(message); len(runes) > 400 {
				message = string(runes[:400]) + "…"
			}
			explanation.Reset()
			fmt.Fprintf(&explanation, "%s. The provider request failed with HTTP %s on attempt %d; no answer was accepted.", strings.TrimRight(message, ". "), status, attempts)
			if last.EventID != "" {
				fmt.Fprintf(&explanation, " Usage event: %s.", last.EventID)
			}
		}
	}
	history, _ := json.Marshal(failures)
	fields := []any{
		"record_id", in.RecordID, "run_id", in.RunID,
		"model_name", model, "provider", normalizeOpenAIJSONProvider(c.Provider, c.BaseURL),
		"profile_name", c.ProfileName, "prompt_name", in.PromptName,
		"contract_name", contract.Name, "schema_sha256", fmt.Sprintf("%x", sha256.Sum256(contract.Schema)),
		"call_reason", in.CallReason, "attempt", attempts, "max_attempts", maxAttempts,
		"retry_outcome", outcome, "failure_stage", last.Stage,
		"error", last.Error, "raw_response", last.Raw, "failure_history", string(history),
		"event_id", last.EventID,
	}
	if correctionSummary != "" {
		fields = append(fields, "correction_summary", correctionSummary)
	}
	if result != nil {
		fields = append(fields, "accepted_response", result.Raw, "accepted_event_id", result.EventID)
	}
	for _, key := range []string{"chunk_index", "chunk_total", "source_line_start", "source_line_end"} {
		if value, ok := in.Metadata[key]; ok {
			fields = append(fields, key, value)
		}
	}
	logger := c.ensureLogger()
	loc := "MID-20261214-46"
	if outcome != "recovered" {
		loc = "MID-20261214-48"
	}
	if jimoLogger, ok := logger.(*loggerutil.JimoLoggerImpl); ok {
		logger = jimoLogger.WithLocation(loc)
	}
	fields = append(fields, "call_loc", loc, "loc", loc)
	message := strings.TrimSpace(explanation.String()) + " (ChenWeb#117)"
	ReportCallAlert(ctx, func() {
		if outcome == "recovered" {
			logger.Warn(message+" (MID-20261214-46)", fields...)
		} else {
			logger.Error(message+" (MID-20261214-48)", fields...)
		}
	})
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
