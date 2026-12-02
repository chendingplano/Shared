// Package imagedescription describes raster images using an injected vision client.
package imagedescription

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"

	"github.com/chendingplano/shared/go/api/llm"
	"github.com/chendingplano/shared/go/api/loggerutil"
)

const MaxBytes = 20 << 20

// Describe preserves the caller's model, usage attribution and prompt reference.
// Prompt wording belongs to the caller's versioned prompt file.
func Describe(ctx context.Context, client llm.Client, req llm.Request, data []byte, prompt string) (string, error) {
	logger := loggerutil.CreateDefaultLogger("20261202-483")
	if client == nil || strings.TrimSpace(req.Model) == "" || strings.TrimSpace(prompt) == "" {
		return "", fmt.Errorf("image description requires a client, model and prompt (MID-20261202-22)")
	}
	if len(data) == 0 || len(data) > MaxBytes {
		return "", fmt.Errorf("image must contain 1 to 20971520 bytes (MID-20261202-25)")
	}
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return "", fmt.Errorf("unsupported image content type %q (MID-20261202-31)", mime)
	}
	req.Messages = []llm.Message{{Role: llm.RoleUser, Parts: []llm.ContentPart{
		{Type: "text", Text: prompt}, {Type: "image_b64", MIME: mime, ImageB64: base64.StdEncoding.EncodeToString(data)},
	}}}
	logger.Info("describing image", "bytes", len(data), "record_id", req.RecordID)
	response, err := client.Complete(ctx, req)
	if err != nil {
		return "", err
	}
	if response == nil || strings.TrimSpace(response.Content) == "" {
		return "", fmt.Errorf("vision model returned an empty description (MID-20261202-42)")
	}
	logger.Info("image described", "record_id", req.RecordID)
	return strings.TrimSpace(response.Content), nil
}
