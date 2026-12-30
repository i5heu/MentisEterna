package media

import (
	"context"
	"fmt"
	"io"
	"os"
)

const (
	// MaxOCRImageBytes bounds the plaintext image read and the copies made by
	// the vision request encoder. Larger images fail explicitly instead of
	// being truncated into a different image.
	MaxOCRImageBytes int64 = 16 << 20
	// MaxSTTWholeFileBytes bounds the fallback used when ffmpeg chunking is
	// unavailable or fails. Larger audio can still use the chunked path.
	MaxSTTWholeFileBytes int64 = 64 << 20
	// MaxSTTChunkBytes is a defensive bound for every ffmpeg-produced chunk.
	MaxSTTChunkBytes int64 = 8 << 20
	// maxSTTChunkIterations caps the chunked-transcription loop: each
	// iteration is one ffmpeg exec plus one STT request.
	maxSTTChunkIterations = 2000
)

func checkPlaintextSize(size, limit int64, kind string) error {
	if limit <= 0 {
		return fmt.Errorf("%s limit must be positive", kind)
	}
	if size > limit {
		return fmt.Errorf("%s size %d exceeds limit of %d bytes", kind, size, limit)
	}
	return nil
}

// openPlaintextTemp decrypts through ReadFile so cache poisoning checks and
// replica hash verification are shared with every other media consumer. The
// returned file is seeked to the start; cleanup closes and removes it.
func (s *Service) openPlaintextTemp(ctx context.Context, fileID int64, pattern string) (*os.File, func(), error) {
	tmp, err := os.CreateTemp("", pattern)
	if err != nil {
		return nil, nil, fmt.Errorf("create plaintext temp: %w", err)
	}
	path := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(path)
	}
	if _, err := s.ReadFile(ctx, fileID, tmp); err != nil {
		cleanup()
		return nil, nil, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("seek plaintext temp: %w", err)
	}
	return tmp, cleanup, nil
}

// readPlaintextPrefix reads at most maxBytes and rejects larger content. The
// stat check avoids the allocation for known-large files; the limited read and
// second check also cover files that grow or have incorrect metadata.
func readPlaintextPrefix(file *os.File, maxBytes int64, kind string) ([]byte, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", kind, err)
	}
	if err := checkPlaintextSize(info.Size(), maxBytes, kind); err != nil {
		return nil, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek %s: %w", kind, err)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", kind, err)
	}
	if err := checkPlaintextSize(int64(len(data)), maxBytes, kind); err != nil {
		return nil, err
	}
	return data, nil
}

func readPlaintextPathPrefix(path string, maxBytes int64, kind string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return readPlaintextPrefix(file, maxBytes, kind)
}
