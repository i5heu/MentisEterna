package llm

import (
	"fmt"
	"io"
)

const (
	maxMediaResponseBytes      int64 = 2 << 20
	maxMediaErrorResponseBytes int64 = 64 << 10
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
