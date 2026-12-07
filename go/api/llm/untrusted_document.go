package llm

import (
	"context"
	_ "embed"
)

type untrustedDocumentKey struct{}

//go:embed prompts/prompt-untrusted-document-v1.txt
var untrustedDocumentInstruction string

// WithUntrustedDocument marks source input for the JSON/text extraction client
// as untrusted document content. The policy follows derived contexts, including
// structured corrections and fallback model calls, and cannot be disabled by a
// per-request document-first setting. Callers must keep source content in
// JSONExtractionInput.InputText rather than interpolating it into PromptText.
func WithUntrustedDocument(ctx context.Context) context.Context {
	return context.WithValue(ctx, untrustedDocumentKey{}, true)
}

// UntrustedDocumentFromContext reports whether extraction must keep source text
// exclusively in the user message. The default preserves existing layouts.
func UntrustedDocumentFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	untrusted, _ := ctx.Value(untrustedDocumentKey{}).(bool)
	return untrusted
}
