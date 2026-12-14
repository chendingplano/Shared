package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
		if strings.Contains(record.Message, "ChenWeb#117") || record.Message == "client warning" {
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
	if len(alerts) != 2 {
		t.Fatalf("got %d alerts, want one outcome and one client warning", len(alerts))
	}
	if got := alerts[0]; got.Loc != got.Attrs["call_loc"] || !strings.HasPrefix(got.Loc, "MID-20261214-") || got.ReqID != alerts[1].ReqID {
		t.Errorf("outcome lost its location or request: %#v", got)
	}
	if alerts[1].Loc != "client-location" {
		t.Errorf("summary changed client location: %#v", alerts[1])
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

func TestExtractStructuredJSON_AlertsOnlyAfterRetryOutcome(t *testing.T) {
	valid := `{"topics":[{"topic_desc":"alarm","lines":["1"]}]}`
	for _, tc := range []struct {
		name      string
		responses []string
		outcome   string
	}{
		{"immediate success", []string{valid}, ""},
		{"corrected", []string{`{"topics":`, valid}, "recovered"},
		{"schema corrected", []string{`{"topics":[{"lines":["1"]}]}`, valid}, "recovered"},
		{"check corrected", []string{`{"topics":[{"topic_desc":"reject","lines":["1"]}]}`, valid}, "recovered"},
		{"exhausted", []string{`{"topics":`, `{"topics":`}, "exhausted"},
		{"two corrections", []string{`{"topics":`, `{"topics":`, valid}, "recovered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger := &recordingLogger{}
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if len(logger.Warnings())+len(logger.Errors()) != 0 {
					t.Error("alert emitted before the retry outcome")
				}
				var body struct{ Messages []struct{ Content string } }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if requests > 0 && !strings.Contains(body.Messages[len(body.Messages)-1].Content, "Validation issue:") {
					t.Error("retry omitted correction")
				}
				fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, tc.responses[requests])
				requests++
			}))
			defer srv.Close()
			client := &OpenAIJSONClient{BaseURL: srv.URL, HTTPClient: srv.Client(), ModelName: "test-model", logger: logger}
			contract := testTopicContract()
			contract.MaxRetries = len(tc.responses) - 1
			contract.DescribeFailure = func(map[string]any) string { return "Task-specific field explanation." }
			contract.CheckParsed = func(parsed map[string]any) error {
				if parsed["topics"].([]any)[0].(map[string]any)["topic_desc"] == "reject" {
					return errors.New("use the supported topic description")
				}
				return nil
			}
			_, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{PromptText: "prompt", InputText: "document", RecordID: 12, RunID: 34, PromptName: "test", CallReason: "test", CallLoc: "test", UserID: "test-user"}, contract)
			if (err != nil) != (tc.outcome == "exhausted") {
				t.Fatalf("unexpected error: %v", err)
			}
			entries := append(logger.Warnings(), logger.Errors()...)
			if tc.outcome == "" {
				if len(entries) != 0 {
					t.Fatalf("immediate success raised an alert: %v", entries)
				}
				return
			}
			if len(entries) != 1 {
				t.Fatalf("got %d alerts, want one final outcome", len(entries))
			}
			if !strings.Contains(entries[0].message, "Task-specific field explanation.") {
				t.Error("final outcome omitted task-specific failure explanation")
			}
			fields := map[string]any{}
			for i := 0; i+1 < len(entries[0].args); i += 2 {
				fields[entries[0].args[i].(string)] = entries[0].args[i+1]
			}
			if fields["retry_outcome"] != tc.outcome || fields["attempt"] != len(tc.responses) {
				t.Fatalf("missing final outcome: %#v", fields)
			}
			if tc.outcome == "recovered" && !strings.Contains(entries[0].message, fmt.Sprintf("Attempt %d succeeded.", len(tc.responses))) {
				t.Fatalf("missing accepted attempt: %s", entries[0].message)
			}
			if strings.Contains(entries[0].message, "Retry instructions:") || strings.Contains(entries[0].message, "Validation issue:") {
				t.Errorf("alert repeated correction text: %s", entries[0].message)
			}
			if !strings.Contains(fmt.Sprint(fields["failure_history"]), "Retry instructions:") {
				t.Fatalf("correction history missing: %#v", fields)
			}
			if tc.outcome == "recovered" && (strings.Contains(entries[0].message, "No action is needed") || strings.Contains(entries[0].message, "human accuracy")) {
				t.Errorf("recovered alert includes boilerplate: %s", entries[0].message)
			}
			if tc.outcome == "recovered" && fields["accepted_response"] != valid {
				t.Fatalf("accepted response missing: %#v", fields)
			}
			if tc.outcome == "exhausted" && !strings.Contains(entries[0].message, "Inspect the rejected answers and correction instructions") {
				t.Error("exhausted alert omitted next action")
			}
			if tc.outcome == "exhausted" && len(logger.Errors()) != 1 {
				t.Fatal("exhausted retries must raise an error")
			}
		})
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

func TestExtractStructuredJSON_PreservesFailureHistoryWithContext(t *testing.T) {
	responses := []string{`{"topics":`, `{"topics":[{"lines":["1-2"]}]}`}
	srv := newStructuredOutputTestServer(t, responses)
	defer srv.Close()
	logger := &recordingLogger{}
	client := &OpenAIJSONClient{BaseURL: srv.URL(), HTTPClient: srv.Client(), ModelName: "actual-model", APIKey: "secret-must-not-be-logged", logger: logger}
	contract := testTopicContract()
	contract.MaxRetries = 1
	_, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{
		PromptName: "prompt-test.md", PromptText: "prompt", InputText: "document", RecordID: 224, RunID: 172,
		CallReason: "extract", CallLoc: "chunk", UserID: "test-user",
		Metadata: map[string]any{"chunk_index": 4, "source_line_start": 10, "source_line_end": 20, "api_key": "metadata-secret"},
	}, contract)
	if err == nil {
		t.Fatal("expected exhausted retries")
	}
	entries := logger.Errors()
	if len(entries) != 1 {
		t.Fatalf("want one error, got %#v", entries)
	}
	fields := map[string]any{}
	for i := 0; i+1 < len(entries[0].args); i += 2 {
		fields[entries[0].args[i].(string)] = entries[0].args[i+1]
	}
	for key, want := range map[string]any{"record_id": int64(224), "run_id": int64(172), "chunk_index": 4, "source_line_start": 10, "source_line_end": 20, "attempt": 2, "max_attempts": 2, "model_name": "actual-model", "prompt_name": "prompt-test.md"} {
		if fields[key] != want {
			t.Errorf("%s=%v, want %v", key, fields[key], want)
		}
	}
	var history []struct {
		Attempt int    `json:"attempt"`
		Raw     string `json:"raw_response"`
		Stage   string `json:"failure_stage"`
	}
	if err := json.Unmarshal([]byte(fields["failure_history"].(string)), &history); err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 {
		t.Fatalf("history=%#v", history)
	}
	for i, failure := range history {
		if failure.Attempt != i+1 || failure.Raw != responses[i] {
			t.Errorf("lost failure: %#v", failure)
		}
	}
	if history[0].Stage != "parse" || history[1].Stage != "schema_validation" {
		t.Fatalf("lost stages: %#v", history)
	}
	if diagnostic := fmt.Sprint(entries); strings.Contains(diagnostic, "secret-must-not-be-logged") || strings.Contains(diagnostic, "metadata-secret") {
		t.Fatal("credentials exposed")
	}
}

func TestExtractStructuredJSON_RecoveredWarningStatesCauseAndAcceptedAttempt(t *testing.T) {
	srv := newStructuredOutputTestServer(t, []string{`{"topics":`, `{"topics":[{"topic_desc":"x","lines":["1-2"]}]}`})
	defer srv.Close()
	logger := &recordingLogger{}
	client := &OpenAIJSONClient{BaseURL: srv.URL(), HTTPClient: srv.Client(), ModelName: "actual-model", APIKey: "k", logger: logger}
	contract := testTopicContract()
	contract.MaxRetries = 2
	if _, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{PromptText: "prompt", InputText: "doc"}, contract); err != nil {
		t.Fatal(err)
	}
	for _, entry := range logger.Warnings() {
		if strings.Contains(entry.message, "ChenWeb#117") {
			if !strings.HasPrefix(entry.message, "The model returned invalid JSON: unexpected end of JSON input. Attempt 2 succeeded.") {
				t.Fatalf("outcome not at start: %q", entry.message)
			}
			return
		}
	}
	t.Fatal("no recovered warning")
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
	for _, entry := range logger.Errors() {
		if strings.Contains(entry.message, "ChenWeb#117") {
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
		{"two retries recover", []string{`{"topics":`, `{"topics":`, valid}, nil, []bool{true, true, false}},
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
			logger := &recordingLogger{}
			withDefaultUsageCaptureSink(sink, func() {
				client := &OpenAIJSONClient{BaseURL: srv.URL, HTTPClient: srv.Client(), ModelName: "test-model", logger: logger}
				contract := testTopicContract()
				contract.MaxRetries = len(tc.responses) - 1
				contract.DescribeFailure = func(map[string]any) string { return "Task-specific field explanation." }
				contract.CheckParsed = func(parsed map[string]any) error {
					if parsed["topics"].([]any)[0].(map[string]any)["topic_desc"] == "reject" {
						return errors.New("use the supported topic description")
					}
					return nil
				}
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
			entries := append(logger.Warnings(), logger.Errors()...)
			if len(tc.responses) > 1 || tc.wantFailure[0] {
				if len(entries) != 1 {
					t.Fatalf("got %d outcome alerts, want 1", len(entries))
				}
				for i := range tc.responses {
					id := fmt.Sprintf("public.llm_usage_event.id: test-event-%d", i+1)
					if fields := fmt.Sprint(entries[0].args); !strings.Contains(fields, fmt.Sprintf("test-event-%d", i+1)) {
						t.Errorf("alert omitted %s: %s", id, entries[0].message)
					}
				}
			}
			records := sink.Records()
			if requests != len(tc.responses) || len(records) != requests {
				t.Fatalf("got %d usage events for %d requests; want %d requests and one event each", len(records), requests, len(tc.responses))
			}
			for i, record := range records {
				if (record.ErrorMessage != "" && !strings.HasPrefix(record.ErrorMessage, "correcting call: ")) != tc.wantFailure[i] {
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
				if i > 0 {
					note := fmt.Sprintf("correcting call: test-event-%d", i)
					if !strings.HasSuffix(record.ErrorMessage, note) || record.Metadata["correcting_call_id"] != fmt.Sprintf("test-event-%d", i) {
						t.Errorf("event %d lost its retry link: %q", i, record.ErrorMessage)
					}
				}
				if record.CallReason != "test-structured" || record.CallLoc != "test-caller" {
					t.Errorf("event %d lost caller attribution", i)
				}
			}
		})
	}
}

func TestExtractStructuredJSON_CorrectionNotePreservesOutcome(t *testing.T) {
	for _, valid := range []bool{true, false} {
		t.Run(fmt.Sprint(valid), func(t *testing.T) {
			answer := `{"topics":[]}`
			if !valid {
				answer = `{"topics":`
			}
			srv := newStructuredOutputTestServer(t, []string{answer})
			defer srv.Close()
			sink := &testUsageCaptureSink{}
			withDefaultUsageCaptureSink(sink, func() {
				client := &OpenAIJSONClient{BaseURL: srv.URL(), HTTPClient: srv.Client(), ModelName: "test-model"}
				_, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{
					PromptText: "prompt", InputText: "block", UserID: "test-user",
					Metadata: map[string]any{"correcting_call_id": "llm-first"},
				}, testTopicContract())
				if (err == nil) != valid {
					t.Fatalf("unexpected outcome: %v", err)
				}
			})
			records := sink.Records()
			if len(records) != 1 {
				t.Fatalf("got %d events", len(records))
			}
			r := records[0]
			note := "correcting call: llm-first"
			if valid {
				if r.ErrorMessage != note || r.RawResponse != "" {
					t.Fatalf("successful correction = %+v", r)
				}
			} else {
				if !strings.HasSuffix(r.ErrorMessage, "\n"+note) || !strings.Contains(r.ErrorMessage, "structured output retries exhausted") || r.RawResponse != answer {
					t.Fatalf("failed correction lost error or note: %+v", r)
				}
			}
		})
	}
}

func TestExtractStructuredJSON_EventIDsArePerInvocation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		label := body.Messages[len(body.Messages)-1].Content
		answer := `{"topics":[]}`
		if strings.HasPrefix(label, "fail") {
			answer = `{"topics":`
		}
		fmt.Fprintf(w, `{"id":%q,"choices":[{"message":{"content":%q}}]}`, label, answer)
	}))
	defer srv.Close()
	sink := &testUsageCaptureSink{}
	withDefaultUsageCaptureSink(sink, func() {
		client := &OpenAIJSONClient{BaseURL: srv.URL, HTTPClient: srv.Client(), ModelName: "test-model"}
		// Initialize the test client's lazy logger before sharing it, as the
		// production client constructor does.
		client.ensureLogger()
		const n = 12
		ids := make([]string, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				label := fmt.Sprintf("ok-%d", i)
				if i%2 == 0 {
					label = fmt.Sprintf("fail-%d", i)
				}
				res, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{PromptText: "prompt", InputText: label, UserID: "test-user", RecordID: int64(i + 1)}, testTopicContract())
				if i%2 == 0 {
					var failure *StructuredOutputError
					if !errors.As(err, &failure) {
						t.Errorf("expected structured failure, got %v", err)
						return
					}
					ids[i] = failure.EventID
				} else {
					if err != nil {
						t.Error(err)
						return
					}
					ids[i] = res.EventID
				}
			}(i)
		}
		wg.Wait()
		records := sink.Records()
		if len(records) != n {
			t.Fatalf("got %d events", len(records))
		}
		for i, record := range records {
			if got := ids[record.RecordID-1]; got != fmt.Sprintf("test-event-%d", i+1) {
				t.Errorf("record %d returned event %q for another invocation", record.RecordID, got)
			}
		}
	})
}

func TestExtractStructuredJSON_ProviderFailureReturnsItsEventID(t *testing.T) {
	for _, truncated := range []bool{false, true} {
		t.Run(fmt.Sprint(truncated), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if truncated {
					fmt.Fprint(w, `{"choices":[{"finish_reason":"length","message":{"content":"partial"}}]}`)
				} else {
					w.WriteHeader(503)
					fmt.Fprint(w, `{"error":"unavailable"}`)
				}
			}))
			defer srv.Close()
			sink := &testUsageCaptureSink{}
			withDefaultUsageCaptureSink(sink, func() {
				client := &OpenAIJSONClient{BaseURL: srv.URL, HTTPClient: srv.Client(), ModelName: "test-model"}
				_, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{PromptText: "prompt", InputText: "block", UserID: "test-user", Metadata: map[string]any{"correcting_call_id": "llm-first"}}, testTopicContract())
				var failure *StructuredOutputError
				if !errors.As(err, &failure) || failure.EventID != "test-event-1" || !strings.Contains(err.Error(), "public.llm_usage_event.id: test-event-1") {
					t.Fatalf("missing failed invocation event ID: %+v", err)
				}
			})
			records := sink.Records()
			if len(records) != 1 || !strings.HasSuffix(records[0].ErrorMessage, "\ncorrecting call: llm-first") {
				t.Fatal("provider failure lost retry note or created extra event")
			}
		})
	}
}

func TestRecoveredMessageUsesConcreteCauseWithoutBoilerplate(t *testing.T) {
	logger := &recordingLogger{}
	client := &OpenAIJSONClient{logger: logger}
	contract := testTopicContract()
	const reason = `For reference 5, the model returned source line 117 instead of an array such as ["117"]`
	contract.DescribeFailure = func(map[string]any) string { return reason }
	failures := []structuredOutputFailure{{Attempt: 1, Stage: "check", Error: "Reference 5 has no source lines", Raw: "original response", Correction: "full retry instructions", EventID: "failed-id"}}
	client.logStructuredOutputOutcome(context.Background(), JSONExtractionInput{}, contract, "test-model", 2, 3, failures, &StructuredOutputResult{Parsed: map[string]any{}, Raw: "accepted response", EventID: "accepted-id"}, nil)
	entries := logger.Warnings()
	if len(entries) != 1 {
		t.Fatalf("got %d alerts", len(entries))
	}
	if !strings.HasPrefix(entries[0].message, reason+". Attempt 2 succeeded. (ChenWeb#117)") {
		t.Fatalf("unexpected message: %s", entries[0].message)
	}
	for _, text := range []string{"No action", "Details:", "human accuracy", "Retry instructions", "response schema"} {
		if strings.Contains(entries[0].message, text) {
			t.Fatalf("unwanted boilerplate %q", text)
		}
	}
	fields := fmt.Sprint(entries[0].args)
	for _, text := range []string{"original response", "full retry instructions", "accepted response", "failed-id", "accepted-id"} {
		if !strings.Contains(fields, text) {
			t.Fatalf("lost diagnostic %q", text)
		}
	}
}

func TestStructuredProviderAlertStartsWithResponseMessage(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body, prefix string
	}{
		{"busy", 503, `{"error":{"message":"Service is too busy. Try later.","type":"service_unavailable_error"}}`, "Service is too busy. Try later. The provider request failed with HTTP 503"},
		{"internal", 500, `{"error":{"message":"Internal Server Error"}}`, "Internal Server Error. The provider request failed with HTTP 500"},
		{"empty", 522, ``, "The provider response contained no error message. The provider request failed with HTTP 522"},
		{"no message", 403, `{"error":{"code":"quota"}}`, "The provider response contained no error message. The provider request failed with HTTP 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			logger := &recordingLogger{}
			client := &OpenAIJSONClient{BaseURL: srv.URL, APIKey: "test-key", ModelName: "test-model", HTTPClient: srv.Client(), logger: logger}
			_, err := client.ExtractStructuredJSON(context.Background(), JSONExtractionInput{PromptText: "prompt"}, testTopicContract())
			if err == nil {
				t.Fatal("expected provider error")
			}
			for _, entry := range logger.Errors() {
				if strings.Contains(entry.message, "ChenWeb#117") {
					if !strings.HasPrefix(entry.message, tc.prefix) {
						t.Fatalf("alert = %q; want prefix %q", entry.message, tc.prefix)
					}
					if !strings.Contains(fmt.Sprint(entry.args), tc.body) {
						t.Fatalf("provider diagnostics missing: %#v", entry.args)
					}
					return
				}
			}
			t.Fatal("missing provider alert")
		})
	}
}
