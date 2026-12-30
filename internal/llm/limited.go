package llm

import (
	"fmt"
	"io"
)

const (
	maxMediaResponseBytes      int64 = 2 << 20
	maxMediaErrorResponseBytes int64 = 64 << 10

	// maxChatResponseBytes bounds one chat completion response body, streamed
	// or not. Legitimate answers are orders of magnitude smaller; the cap
	// stops a hostile provider from streaming unbounded bytes into memory
	// (M-14). Error bodies use the much smaller readErrorPreview bound.
	maxChatResponseBytes int64 = 32 << 20
)

func readLimitedMediaResponse(body io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("response body limit must be positive")
	}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response body exceeds limit of %d bytes", limit)
	}
	return data, nil
}

// readErrorPreview reads a bounded prefix of an error response body for
// inclusion in an error message. Oversized bodies are silently truncated:
// a hostile provider must not be able to force an unbounded read through an
// error path.
func readErrorPreview(body io.Reader) []byte {
	data, _ := io.ReadAll(io.LimitReader(body, maxMediaErrorResponseBytes))
	return data
}

// maxEmbeddingResponseBytes bounds one embedding response body BEFORE it is
// decoded (M-14 residual): a hostile provider must not be able to force an
// unbounded read ahead of the dimension check. Legitimate embeddings are
// orders of magnitude smaller (2560 float64s ≈ 50 KB as JSON). It is a
// variable so tests can lower it.
var maxEmbeddingResponseBytes int64 = 8 << 20
