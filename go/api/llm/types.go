// Package llm provides a provider-agnostic client for calling language model
// APIs (OpenAI, Anthropic, Gemini, Jev, and OpenAI-compatible endpoints such
// as Ollama or DeepSeek). Jev is a structured decision API; callers supply
// typed questions on Request.JevQuestions, and it does not support streaming.
// ProviderJevEmulated answers the same questions with any OpenAI-compatible
// chat model by reading token logprobs, so no Jev account is required.
// Each adapter speaks the provider's REST API directly using net/http and
// encoding/json; no heavy vendor SDKs are pulled into the shared library.
//
// A typical caller looks like:
//
//	client, err := llm.NewClient(llm.ProviderConfig{
//	    ID:     llm.ProviderOpenAI,
//	    APIKey: key,
//	})
//	if err != nil { ... }
//	err = client.Stream(ctx, req, func(c llm.StreamChunk) error {
//	    fmt.Print(c.Delta)
//	    return nil
//	})
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// ProviderID enumerates supported providers.
type ProviderID string

const (
	ProviderOpenAI           ProviderID = "openai"
	ProviderAnthropic        ProviderID = "anthropic"
	ProviderGemini           ProviderID = "gemini"
	ProviderOpenAICompatible ProviderID = "openai_compatible"
	ProviderJevCompatible    ProviderID = "jev_compatible"
	// ProviderJevEmulated answers Jev questions with any OpenAI-compatible chat
	// model by reading its option-letter logprobs (see jev_emulated.go).
	// BaseURL is required; APIKey may be empty for local servers.
	ProviderJevEmulated ProviderID = "jev_emulated"
	// ProviderJev is retained as a source-compatible alias.
	ProviderJev ProviderID = ProviderJevCompatible
)

// ProviderConfig is the input to NewClient.
type ProviderConfig struct {
	ID          ProviderID
	BaseURL     string            // empty → adapter default
	APIKey      string            // plaintext; never logged
	ProfileName string            // logical name for usage capture resolution
	HTTPClient  *http.Client      // optional injection for tests
	Extra       map[string]string // provider-specific knobs; stream_reasoning=true emits ReasoningDelta for OpenAI-compatible streams
}

// Role identifies the author of a chat message.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// ContentPart represents one segment of a multimodal message.
type ContentPart struct {
	Type     string // "text" | "image_url" | "image_b64"
	Text     string
	ImageURL string
	ImageB64 string
	MIME     string
}

// ToolCall is the adapter-neutral view of an assistant tool invocation.
type ToolCall struct {
	ID        string
	Name      string
	Arguments string // JSON string
}

// ToolDef describes a tool that the model may call.
type ToolDef struct {
	Name        string
	Description string
	Parameters  json.RawMessage // JSON Schema fragment
}

// Message is one entry in a chat conversation.
type Message struct {
	Role       Role
	Content    string        // preferred for plain text
	Parts      []ContentPart // optional multimodal parts
	ToolCalls  []ToolCall    // assistant-emitted
	ToolCallID string        // tool-role reply correlation
}

// Usage carries token-count accounting when a provider supplies it.
type Usage struct {
	InputTokens           int
	OutputTokens          int
	TotalTokens           int
	PromptCacheHitTokens  int
	PromptCacheMissTokens int
	// EventID is the public.llm_usage_event.id row this call was persisted as
	// (empty when the capture sink is unset or the row was not persisted).
	EventID string
	// EventIDs collects EventID across every call folded into an aggregated
	// Usage (e.g. a multi-turn tool-use conversation); unused on a per-call Usage.
	EventIDs []string
}

// Request describes one inference call. RunID correlates an application
// execution: allocate it once from idmanager's "llm_run_id" sequence and reuse
// it for all calls, retries and tool turns. It is separate from the execution
// table's primary key. Zero means unavailable; allocation belongs to the caller.
type Request struct {
	UserID      string
	Model       string
	PromptName  string
	RecordID    int64
	RunID       int64
	CallReason  string
	CallLoc     string
	Metadata    map[string]any
	Messages    []Message
	Capture     *RequestCapture
	Temperature *float64
	MaxTokens   *int
	TopP        *float64
	Stream      bool
	Tools       []ToolDef
	ToolChoice  string
	// JevQuestions supplies Jev's typed decisions, keyed by question ID. Jev
	// takes the last user message's Content as state; it does not use chat history.
	JevQuestions JevQuestions
}

// Response is the result of a non-streaming call.
type Response struct {
	Content   string
	ToolCalls []ToolCall
	Raw       json.RawMessage // raw provider body for debugging
	Usage     *Usage
}

// StreamChunk is one incremental event emitted during a streaming call.
// At end of stream the adapter emits a final chunk with Done == true.
type StreamChunk struct {
	Delta          string
	ReasoningDelta string // Provider reasoning, emitted only when stream_reasoning is enabled.
	ToolCall       *ToolCall
	Done           bool
	FinishReason   string
	Usage          *Usage
}

// StreamHandler is the callback shape for Client.Stream. Returning an error
// cancels the stream and propagates the error to the caller.
type StreamHandler func(StreamChunk) error

// Client is the adapter-neutral interface used by callers.
type Client interface {
	Complete(ctx context.Context, req Request) (*Response, error)
	Stream(ctx context.Context, req Request, on StreamHandler) error
}

// StructuredOutputContract declares the machine-readable output shape expected
// from a JSON-producing LLM call.
type StructuredOutputContract struct {
	Name              string
	Schema            json.RawMessage
	AllowRepair       bool
	MaxRetries        int
	DisallowExtraKeys bool
	// CheckParsed, when set, runs after the schema passes and checks what a
	// schema cannot, such as evidence spans against the lines the call sent.
	// A non-nil error is retried like a schema failure, with the error text in
	// the retry input. It must not modify parsed.
	CheckParsed func(parsed map[string]any) error
	// DescribeCorrection optionally explains changes from a rejected parsed
	// answer to the accepted answer in the final alert. It must not modify
	// either map. It is not called for parse failures or unsuccessful calls.
	DescribeCorrection func(rejected, accepted map[string]any) string
	// DescribeFailure adds task-specific field meanings to each rejected answer
	// in the final outcome alert, including exhausted calls. A parse failure
	// supplies nil. It must not modify the answer or change retry instructions.
	DescribeFailure func(rejected map[string]any) string
}

// Validate ensures the contract has the minimum fields required to enforce a
// structured JSON response.
func (c StructuredOutputContract) Validate() error {
	if strings.TrimSpace(c.Name) == "" {
		return errors.Join(ErrStructuredOutputInvalidContract, errors.New("structured output contract name is required"))
	}
	if len(c.Schema) == 0 {
		return errors.Join(ErrStructuredOutputInvalidContract, errors.New("structured output contract schema is required"))
	}
	return nil
}

// StructuredOutputResult is the parsed result plus raw model content used to
// produce it.
type StructuredOutputResult struct {
	// EventID identifies this accepted request in the usage log.
	EventID string
	Parsed  map[string]any
	Raw     string
}

func legacyJSONObjectContract() StructuredOutputContract {
	return StructuredOutputContract{
		Name:        "legacy_json_object",
		Schema:      json.RawMessage(`{"type":"object"}`),
		AllowRepair: true,
		MaxRetries:  1,
	}
}
