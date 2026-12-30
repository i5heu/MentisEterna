package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
)

// OCRer defines the interface for OCR (optical character recognition) on images.
// This allows mocking in tests without requiring a running LocalAI instance.
type OCRer interface {
	RunOCR(imageData []byte) (string, error)
}

// ContextOCRer is implemented by OCR clients whose recognition honors a
// context (the production *OCRClient does). RunOCRWithContext prefers it so a
// canceled run aborts the in-flight HTTP request; plain OCRer mocks fall back
// to the pre-context method.
type ContextOCRer interface {
	RunOCRContext(ctx context.Context, imageData []byte) (string, error)
}

// RunOCRWithContext runs OCR honoring ctx when the client supports it (see
// ContextOCRer), falling back to the plain OCRer method otherwise. Callers
// that hold a context (job runs) should use this instead of calling
// OCRer.RunOCR directly.
func RunOCRWithContext(ctx context.Context, c OCRer, imageData []byte) (string, error) {
	if cc, ok := c.(ContextOCRer); ok {
		return cc.RunOCRContext(ctx, imageData)
	}
	return c.RunOCR(imageData)
}

// OCRClient communicates with a LocalAI instance to perform OCR using
// a multimodal vision model via the OpenAI-compatible /v1/chat/completions endpoint.
type OCRClient struct {
	BaseURL string
	Model   string
	http    *http.Client
}

// NewOCRClient creates an OCR client for the given base URL and model.
func NewOCRClient(baseURL, model string) *OCRClient {
	return &OCRClient{
		BaseURL: baseURL,
		Model:   model,
		http:    newLLMHTTPClientFor(baseURL),
	}
}

// --- OpenAI-compatible multimodal vision types ---

type visionMessage struct {
	Role    string       `json:"role"`
	Content []visionPart `json:"content"`
}

type visionPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageURL *visionImageURL `json:"image_url,omitempty"`
}

type visionImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type visionCompletionRequest struct {
	Model           string          `json:"model"`
	Messages        []visionMessage `json:"messages"`
	Stream          bool            `json:"stream"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
}

type visionCompletionResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// RunOCR sends image bytes (PNG, JPEG, etc.) to the LocalAI
// /v1/chat/completions endpoint as a base64 data URL in a multimodal
// content array and returns the recognized text.
// It is the pre-context compatibility wrapper; callers that hold a context
// should use RunOCRContext (or RunOCRWithContext) so a canceled run aborts
// the in-flight request.
func (c *OCRClient) RunOCR(imageData []byte) (string, error) {
	return c.RunOCRContext(context.Background(), imageData)
}

// RunOCRContext is the context-aware variant of RunOCR: the request is built
// with http.NewRequestWithContext, so canceling ctx aborts the in-flight
// recognition (the throttled transport honors req.Context() for cooldown
// waits, concurrency-slot waits, and retries).
func (c *OCRClient) RunOCRContext(ctx context.Context, imageData []byte) (string, error) {
	// Detect MIME type from image header bytes
	mime := detectImageMIME(imageData)
	dataURL := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(imageData)

	reqBody := visionCompletionRequest{
		Model:           c.Model,
		ReasoningEffort: "low",
		Stream:          false,
		Messages: []visionMessage{
			{
				Role: "user",
				Content: []visionPart{
					{
						Type: "text",
						Text: "Please extract the information from this image. Return only the extracted text as markdown, with table (etc) formatting if applicable.",
					},
					{
						Type: "image_url",
						ImageURL: &visionImageURL{
							URL:    dataURL,
							Detail: "original",
						},
					},
				},
			},
		},
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("marshal OCR request: %w", err)
	}

	url := OpenAIEndpoint(c.BaseURL, "chat/completions")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("create OCR request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("localai OCR request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, err := readLimitedMediaResponse(resp.Body, maxMediaErrorResponseBytes)
		if err != nil {
			return "", fmt.Errorf("localai OCR returned %d: %w", resp.StatusCode, err)
		}
		return "", fmt.Errorf("localai OCR returned %d: %s", resp.StatusCode, string(body))
	}

	body, err := readLimitedMediaResponse(resp.Body, maxMediaResponseBytes)
	if err != nil {
		return "", fmt.Errorf("decode OCR response: %w", err)
	}
	var cr visionCompletionResponse
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&cr); err != nil {
		return "", fmt.Errorf("decode OCR response: %w", err)
	}

	if len(cr.Choices) == 0 {
		return "", fmt.Errorf("localai returned no choices for OCR")
	}

	return cr.Choices[0].Message.Content, nil
}

// detectImageMIME inspects the first few bytes to determine the image MIME type.
func detectImageMIME(data []byte) string {
	if len(data) < 4 {
		return "image/png" // default fallback
	}
	// PNG: \x89PNG
	if data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4E && data[3] == 0x47 {
		return "image/png"
	}
	// JPEG: \xFF\xD8\xFF
	if data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}
	// GIF: GIF8
	if data[0] == 0x47 && data[1] == 0x49 && data[2] == 0x46 && data[3] == 0x38 {
		return "image/gif"
	}
	// WebP: RIFF....WEBP
	if data[0] == 0x52 && data[1] == 0x49 && data[2] == 0x46 && data[3] == 0x46 &&
		len(data) > 11 &&
		data[8] == 0x57 && data[9] == 0x45 && data[10] == 0x42 && data[11] == 0x50 {
		return "image/webp"
	}
	// BMP: BM
	if data[0] == 0x42 && data[1] == 0x4D {
		return "image/bmp"
	}
	return "image/png" // default fallback
}

// envOr is defined in the llm package and shared across its files.
