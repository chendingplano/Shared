package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chendingplano/shared/go/api/loggerutil"
)

func TestExtractStructuredJSON_AlertUsesFailureLocation(t *testing.T) {
	srv := newStructuredOutputTestServer(t, []string{`{"topics":`, `{"topics":[{"lines":["1-2"]}]}`})
	defer srv.Close()

	logger := loggerutil.CreateDefaultLogger("client-location")
	client := &OpenAIJSONClient{BaseURL: srv.URL(), HTTPClient: srv.Client(), ModelName: "test-model", logger: logger}
	var alerts []loggerutil.AlertRecord
	loggerutil.SetAlertSink(func(record loggerutil.AlertRecord) {
		if record.Message == "structured output attempt failed" || record.Message == "client warning" {
			alerts = append(alerts, record)
		}
	})
	t.Cleanup(func() { loggerutil.SetAlertSink(nil) })

	contract := testTopicContract()
	contract.MaxRetries = 1
	ctx, finish := DeferCallAlerts(context.Background())
	_, err := client.ExtractStructuredJSON(ctx, JSONExtractionInput{
		PromptText: "prompt", InputText: "document", PromptName: "test",
		CallReason: "test", CallLoc: "test-call-site", UserID: "test-user",
	}, contract)
	if err == nil {
		t.Fatal("expected exhausted validation retries")
	}
	finish(false)
	logger.Warn("client warning")
	if len(alerts) != 3 {
		t.Fatalf("got %d alerts, want two attempt alerts and one client warning", len(alerts))
	}
	for i, want := range []string{"MID-20261119-02", "MID-20261119-03"} {
		if got := alerts[i]; got.Loc != want || got.Attrs["call_loc"] != want || got.ReqID != alerts[2].ReqID {
			t.Errorf("attempt %d location = %q, call_loc = %q, request ID = %q; want %q for both locations and request ID %q",
				i+1, got.Loc, got.Attrs["call_loc"], got.ReqID, want, alerts[2].ReqID)
		}
	}
	if got := alerts[2].Loc; got != "client-location" {
		t.Errorf("client warning location = %q, want client-location", got)
	}
}

func TestExtractStructuredJSON_Success(t *testing.T) {
	srv := newStructuredOutputTestServer(t, []string{
		`{"topics":[{"topic_desc":"alarm requirements","lines":["1-2"]}]}`,
	})
	defer srv.Close()

	client := &OpenAIJSONClient{
		BaseURL:    srv.URL(),
		APIKey:     "test-key",
		ModelName:  "gpt-test",
		HTTPClient: srv.Client(),
	}

	result, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{
		PromptText: "prompt",
		InputText:  "text",
	}, testTopicContract())
	if err != nil {
		t.Fatalf("ExtractStructuredJSON() error = %v", err)
	}
	if result == nil {
		t.Fatalf("ExtractStructuredJSON() returned nil result")
	}
	topics, ok := result.Parsed["topics"].([]any)
	if !ok || len(topics) != 1 {
		t.Fatalf("topics = %#v", result.Parsed["topics"])
	}
}

func TestExtractStructuredJSON_RetryAfterParseFailure(t *testing.T) {
	srv := newStructuredOutputTestServer(t, []string{
		`{"topics":[{"topic_desc":`,
		`{"topics":[{"topic_desc":"alarm requirements","lines":["1-2"]}]}`,
	})
	defer srv.Close()

	client := &OpenAIJSONClient{
		BaseURL:    srv.URL(),
		APIKey:     "test-key",
		ModelName:  "gpt-test",
		HTTPClient: srv.Client(),
	}

	result, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{
		PromptText: "prompt",
		InputText:  "text",
	}, StructuredOutputContract{
		Name:       testTopicContract().Name,
		Schema:     testTopicContract().Schema,
		MaxRetries: 1,
	})
	if err != nil {
		t.Fatalf("ExtractStructuredJSON() error = %v", err)
	}
	if result == nil {
		t.Fatalf("ExtractStructuredJSON() returned nil result")
	}
	if srv.requests != 2 {
		t.Fatalf("requests = %d, want 2", srv.requests)
	}
}

func TestExtractStructuredJSON_RetryAfterSchemaValidationFailure(t *testing.T) {
	srv := newStructuredOutputTestServer(t, []string{
		`{"topics":[{"lines":["1-2"]}]}`,
		`{"topics":[{"topic_desc":"alarm requirements","lines":["1-2"]}]}`,
	})
	defer srv.Close()

	client := &OpenAIJSONClient{
		BaseURL:    srv.URL(),
		APIKey:     "test-key",
		ModelName:  "gpt-test",
		HTTPClient: srv.Client(),
	}

	result, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{
		PromptText: "prompt",
		InputText:  "text",
	}, StructuredOutputContract{
		Name:       testTopicContract().Name,
		Schema:     testTopicContract().Schema,
		MaxRetries: 1,
	})
	if err != nil {
		t.Fatalf("ExtractStructuredJSON() error = %v", err)
	}
	if result == nil {
		t.Fatalf("ExtractStructuredJSON() returned nil result")
	}
	if srv.requests != 2 {
		t.Fatalf("requests = %d, want 2", srv.requests)
	}
}

func TestExtractStructuredJSON_FailsAfterRetriesExhausted(t *testing.T) {
	srv := newStructuredOutputTestServer(t, []string{
		`{"topics":[{"lines":["1-2"]}]}`,
		`{"topics":[{"lines":["1-2"]}]}`,
	})
	defer srv.Close()

	client := &OpenAIJSONClient{
		BaseURL:    srv.URL(),
		APIKey:     "test-key",
		ModelName:  "gpt-test",
		HTTPClient: srv.Client(),
	}

	_, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{
		PromptText: "prompt",
		InputText:  "text",
	}, StructuredOutputContract{
		Name:       testTopicContract().Name,
		Schema:     testTopicContract().Schema,
		MaxRetries: 1,
	})
	if !strings.Contains(fmt.Sprint(err), ErrStructuredOutputRetriesExhausted.Error()) {
		t.Fatalf("error = %v, want retries exhausted", err)
	}
}

func TestExtractStructuredJSON_RepairSucceedsWithoutRetry(t *testing.T) {
	srv := newStructuredOutputTestServer(t, []string{
		`Here is the JSON:
{"topics":[{"topic_desc":"alarm requirements","lines":["1-2"]}]}`,
	})
	defer srv.Close()

	client := &OpenAIJSONClient{
		BaseURL:    srv.URL(),
		APIKey:     "test-key",
		ModelName:  "gpt-test",
		HTTPClient: srv.Client(),
	}

	result, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{
		PromptText: "prompt",
		InputText:  "text",
	}, StructuredOutputContract{
		Name:        testTopicContract().Name,
		Schema:      testTopicContract().Schema,
		AllowRepair: true,
	})
	if err != nil {
		t.Fatalf("ExtractStructuredJSON() error = %v", err)
	}
	if result == nil {
		t.Fatalf("ExtractStructuredJSON() returned nil result")
	}
	if srv.requests != 1 {
		t.Fatalf("requests = %d, want 1", srv.requests)
	}
}

func TestExtractStructuredJSON_LogsEveryFailedAttemptWithResponseAndContext(t *testing.T) {
	responses := []string{`{"topics":`, `{"topics":[{"lines":["1-2"]}]}`}
	srv := newStructuredOutputTestServer(t, responses)
	defer srv.Close()
	logger := &recordingLogger{}
	client := &OpenAIJSONClient{
		BaseURL: srv.URL(), APIKey: "secret-must-not-be-logged", ModelName: "default-model",
		Provider: ProviderOpenAICompatible, ProfileName: "primary-profile", HTTPClient: srv.Client(), logger: logger,
	}
	contract := testTopicContract()
	contract.MaxRetries = 1
	_, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{
		PromptName: "prompt-provisions-v8.md", PromptText: "prompt", InputText: "document",
		ModelName: "actual-model", RecordID: 224, RunID: 172, CallReason: "extract_provisions", CallLoc: "chunk",
		Metadata: map[string]any{"chunk_index": 4, "source_line_start": 10, "source_line_end": 20, "api_key": "metadata-secret"},
	}, contract)
	if err == nil {
		t.Fatal("expected exhausted validation retries")
	}
	var failures []logEntry
	for _, entry := range logger.Warnings() {
		if entry.message == "structured output attempt failed" {
			failures = append(failures, entry)
		}
	}
	if len(failures) != 2 {
		t.Fatalf("failed-attempt diagnostics = %d, want 2: %#v", len(failures), logger.Warnings())
	}
	for i, entry := range failures {
		fields := make(map[string]any)
		for j := 0; j+1 < len(entry.args); j += 2 {
			fields[entry.args[j].(string)] = entry.args[j+1]
		}
		for key, want := range map[string]any{
			"record_id": int64(224), "run_id": int64(172), "model_name": "actual-model",
			"provider": ProviderOpenAICompatible, "profile_name": "primary-profile",
			"prompt_name": "prompt-provisions-v8.md", "contract_name": contract.Name,
			"attempt": i + 1, "max_attempts": 2, "raw_response": responses[i],
			"chunk_index": 4, "source_line_start": 10, "source_line_end": 20,
		} {
			if fields[key] != want {
				t.Errorf("attempt %d field %s = %#v, want %#v", i+1, key, fields[key], want)
			}
		}
		if fields["error"] == nil || fields["schema_sha256"] == "" {
			t.Errorf("missing error/schema identity: %#v", fields)
		}
		if diagnostic := fmt.Sprint(entry.args); strings.Contains(diagnostic, "secret-must-not-be-logged") || strings.Contains(diagnostic, "metadata-secret") {
			t.Errorf("diagnostic exposes credentials: %s", diagnostic)
		}
	}
}

func TestExtractStructuredJSON_LogsProviderFailureWithContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"AllocationQuota.FreeTierOnly"}}`))
	}))
	defer srv.Close()
	logger := &recordingLogger{}
	client := &OpenAIJSONClient{BaseURL: srv.URL, APIKey: "test-key", ModelName: "fallback-model", HTTPClient: srv.Client(), logger: logger}
	_, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{
		PromptText: "prompt", RecordID: 224, RunID: 172,
	}, testTopicContract())
	if err == nil {
		t.Fatal("expected provider failure")
	}
	for _, entry := range logger.Warnings() {
		if entry.message == "structured output attempt failed" {
			if !strings.Contains(fmt.Sprint(entry.args), "AllocationQuota.FreeTierOnly") {
				t.Fatalf("provider diagnostic lacks quota error: %#v", entry)
			}
			return
		}
	}
	t.Fatal("no structured provider failure diagnostic")
}

type structuredOutputTestServer struct {
	server   *httptest.Server
	requests int
}

func newStructuredOutputTestServer(t *testing.T, responses []string) *structuredOutputTestServer {
	t.Helper()
	st := &structuredOutputTestServer{}
	idx := 0
	st.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if idx >= len(responses) {
			t.Fatalf("received unexpected request %d", idx+1)
		}
		st.requests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"choices":[{"message":{"content":%q}}]}`, responses[idx])))
		idx++
	}))
	return st
}

func (s *structuredOutputTestServer) Close() {
	s.server.Close()
}

func (s *structuredOutputTestServer) URL() string {
	return s.server.URL
}

func (s *structuredOutputTestServer) Client() *http.Client {
	return s.server.Client()
}

func testTopicContract() StructuredOutputContract {
	return StructuredOutputContract{
		Name: "topic_payload",
		Schema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"topics": {
					"type": "array",
					"items": {
						"type": "object",
						"properties": {
							"topic_desc": {"type": "string"},
							"lines": {
								"type": "array",
								"items": {"type": "string"}
							}
						},
						"required": ["topic_desc", "lines"],
						"additionalProperties": false
					}
				}
			},
			"required": ["topics"],
			"additionalProperties": false
		}`),
	}
}

func TestExtractStructuredJSON_CapturesOneEventPerRequest(t *testing.T) {
	valid := `{"topics":[{"topic_desc":"checks","lines":["1-2"]}]}`
	for _, tc := range []struct {
		name        string
		responses   []string
		check       func(map[string]any) error
		wantFailure []bool
	}{
		{"success", []string{valid}, nil, []bool{false}},
		{"parse failure", []string{`{"topics":`}, nil, []bool{true}},
		{"schema failure", []string{`{"topics":[{"lines":["1-2"]}]}`}, nil, []bool{true}},
		{"check failure", []string{valid}, func(map[string]any) error { return fmt.Errorf("line is absent") }, []bool{true}},
		{"retry recovers", []string{`{"topics":`, valid}, nil, []bool{true, false}},
		{"retry exhausted", []string{`{"topics":`, `{"topics":[{"lines":["1-2"]}]}`}, nil, []bool{true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := requests
				requests++
				if i >= len(tc.responses) {
					t.Errorf("unexpected request %d", i)
					w.WriteHeader(500)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"id":"request-%d","choices":[{"message":{"content":%q}}],"usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_cache_hit_tokens":60,"prompt_cache_miss_tokens":40}}`, i, tc.responses[i])
			}))
			defer srv.Close()
			sink := &testUsageCaptureSink{}
			withDefaultUsageCaptureSink(sink, func() {
				client := &OpenAIJSONClient{BaseURL: srv.URL, HTTPClient: srv.Client(), ModelName: "test-model"}
				contract := testTopicContract()
				contract.MaxRetries = len(tc.responses) - 1
				contract.CheckParsed = tc.check
				_, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{
					PromptText: "prompt", InputText: "document", UserID: "test-user", PromptName: "test-prompt",
					CallReason: "test-structured", CallLoc: "test-caller",
				}, contract)
				if (err != nil) != tc.wantFailure[len(tc.wantFailure)-1] {
					t.Fatalf("unexpected result error: %v", err)
				}
				usage := client.LastJSONUsage()
				if usage == nil || usage.EventID != fmt.Sprintf("test-event-%d", len(tc.responses)) || usage.InputTokens != 100 || usage.OutputTokens != 20 {
					t.Fatalf("last usage must identify the final request event: %+v", usage)
				}
			})
			records := sink.Records()
			if requests != len(tc.responses) || len(records) != requests {
				t.Fatalf("got %d usage events for %d requests; want %d requests and one event each", len(records), requests, len(tc.responses))
			}
			for i, record := range records {
				if (record.ErrorMessage != "") != tc.wantFailure[i] {
					t.Errorf("event %d error = %q", i, record.ErrorMessage)
				}
				if record.ProviderRequestID != fmt.Sprintf("request-%d", i) || record.InputTokens != 100 || record.OutputTokens != 20 || record.TotalTokens != 120 || record.PromptCacheHitTokens != 60 || record.PromptCacheMissTokens != 40 {
					t.Errorf("event %d lost provider usage: %+v", i, record)
				}
				if len(record.InputBody) == 0 || len(record.OutputBody) == 0 || !strings.Contains(string(record.OutputBody), fmt.Sprintf("request-%d", i)) {
					t.Errorf("event %d lacks its request/response bodies", i)
				}
				if tc.wantFailure[i] && record.RawResponse != tc.responses[i] {
					t.Errorf("event %d lost rejected raw response", i)
				}
				if record.CallReason != "test-structured" || record.CallLoc != "test-caller" {
					t.Errorf("event %d lost caller attribution", i)
				}
			}
		})
	}
}
