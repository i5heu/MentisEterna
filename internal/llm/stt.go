package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
)

// STTer defines the interface for Speech-to-Text transcription on audio files.
// This allows mocking in tests without requiring a running LocalAI instance.
type STTer interface {
	RunSTT(audioData []byte, filename string) (string, error)
}

// ContextSTTer is implemented by STT clients whose transcription honors a
// context (the production *STTClient does). RunSTTWithContext prefers it so a
// canceled run aborts the in-flight HTTP request; plain STTer mocks fall back
// to the pre-context method.
type ContextSTTer interface {
	RunSTTContext(ctx context.Context, audioData []byte, filename string) (string, error)
}

// RunSTTWithContext transcribes audioData honoring ctx when the client
// supports it (see ContextSTTer), falling back to the plain STTer method
// otherwise. Callers that hold a context (job runs) should use this instead
// of calling STTer.RunSTT directly.
func RunSTTWithContext(ctx context.Context, c STTer, audioData []byte, filename string) (string, error) {
	if cc, ok := c.(ContextSTTer); ok {
		return cc.RunSTTContext(ctx, audioData, filename)
	}
	return c.RunSTT(audioData, filename)
}

// STTClient communicates with an OpenAI-compatible /v1/audio/transcriptions
// endpoint — either a local LocalAI instance or an external hosted provider —
// to transcribe audio with a whisper-class model.
type STTClient struct {
	BaseURL string
	Model   string
	// APIKey is optional. When set, requests carry an Authorization: Bearer
	// header for external hosted providers (OpenAI, Groq, ...). Empty means no
	// auth header, as local unauthenticated backends need.
	APIKey string
	http   *http.Client
}

// NewSTTClient creates an STT client for the given base URL and model. apiKey
// may be empty for unauthenticated (local) backends.
func NewSTTClient(baseURL, model, apiKey string) *STTClient {
	return &STTClient{
		BaseURL: baseURL,
		Model:   model,
		APIKey:  apiKey,
		http:    newLLMHTTPClientFor(baseURL),
	}
}

// OpenAI-compatible transcription response type.
type transcriptionResponse struct {
	Text string `json:"text"`
}

// safeExtPattern allowlists audio file extensions derived from client-
// controlled filenames. mime/multipart's CreateFormFile escapes quotes and
// backslashes but NOT CR/LF, so a filename whose extension carries control
// characters would inject headers into the multipart request sent to the
// speech backend; the extension also lands in a temp-file path.
var safeExtPattern = regexp.MustCompile(`^\.[A-Za-z0-9]{1,12}$`)

// SafeAudioExt returns the filename's extension when it is a plain
// alphanumeric extension (".wav", ".mp3", ...), otherwise fallback. The
// result is safe for both multipart part names and temp-file paths.
func SafeAudioExt(filename, fallback string) string {
	ext := filepath.Ext(strings.TrimSpace(filename))
	if safeExtPattern.MatchString(ext) {
		return ext
	}
	return fallback
}

// RunSTT sends audio bytes to the LocalAI /v1/audio/transcriptions endpoint
// as a multipart form upload and returns the transcribed text.
// It is the pre-context compatibility wrapper; callers that hold a context
// should use RunSTTContext (or RunSTTWithContext) so a canceled run aborts
// the in-flight request.
func (c *STTClient) RunSTT(audioData []byte, filename string) (string, error) {
	return c.RunSTTContext(context.Background(), audioData, filename)
}

// RunSTTContext is the context-aware variant of RunSTT: the request is built
// with http.NewRequestWithContext, so canceling ctx aborts the in-flight
// transcription (the throttled transport honors req.Context() for cooldown
// waits, concurrency-slot waits, and retries).
func (c *STTClient) RunSTTContext(ctx context.Context, audioData []byte, filename string) (string, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	// Add the file part.
	ext := SafeAudioExt(filename, ".wav")
	part, err := writer.CreateFormFile("file", "audio"+ext)
	if err != nil {
		return "", fmt.Errorf("create form file: %w", err)
	}
	if _, err := part.Write(audioData); err != nil {
		return "", fmt.Errorf("write audio data: %w", err)
	}

	// Add the model part.
	if err := writer.WriteField("model", c.Model); err != nil {
		return "", fmt.Errorf("write model field: %w", err)
	}

	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("close multipart writer: %w", err)
	}

	url := OpenAIEndpoint(c.BaseURL, "audio/transcriptions")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &buf)
	if err != nil {
		return "", fmt.Errorf("create STT request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("localai STT request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, err := readLimitedMediaResponse(resp.Body, maxMediaErrorResponseBytes)
		if err != nil {
			return "", fmt.Errorf("localai STT returned %d: %w", resp.StatusCode, err)
		}
		return "", fmt.Errorf("localai STT returned %d: %s", resp.StatusCode, string(body))
	}

	body, err := readLimitedMediaResponse(resp.Body, maxMediaResponseBytes)
	if err != nil {
		return "", fmt.Errorf("decode STT response: %w", err)
	}
	var tr transcriptionResponse
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&tr); err != nil {
		return "", fmt.Errorf("decode STT response: %w", err)
	}

	return tr.Text, nil
}
