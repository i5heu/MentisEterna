package printer

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/i5heu/MentisEterna/internal/config"
)

// covprShortWriter reports a short write without an error, exercising the
// io.ErrShortWrite detection in writeThrottled's chunk loop.
type covprShortWriter struct {
	writes [][]byte
}

func (m *covprShortWriter) Write(data []byte) (int, error) {
	m.writes = append(m.writes, append([]byte(nil), data...))
	if len(data) == 0 {
		return 0, nil
	}
	return len(data) - 1, nil // short write, no error
}

func (m *covprShortWriter) Close() error { return nil }

// covprFailAfterWriter fails on the writeNth call (1-based) with err, after
// successfully writing all previous chunks.
type covprFailAfterWriter struct {
	writes   [][]byte
	failOn   int
	err      error
	calls    int
	closed   bool
	closeErr error
}

func (m *covprFailAfterWriter) Write(data []byte) (int, error) {
	m.calls++
	if m.calls == m.failOn {
		return 0, m.err
	}
	m.writes = append(m.writes, append([]byte(nil), data...))
	return len(data), nil
}

func (m *covprFailAfterWriter) Close() error {
	m.closed = true
	return m.closeErr
}

// covprSetupWriteConfig points the throttling config at deterministic values.
func covprSetupWriteConfig(t *testing.T, chunkBytes, delayMS int) {
	t.Helper()
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Printer.WriteChunkBytes = chunkBytes
	config.Get().Printer.WriteDelayMS = delayMS
}

// TestCovprConfiguredWriteChunkBytes pins the fallback: non-positive values
// mean "use the conservative default", positive values pass through.
func TestCovprConfiguredWriteChunkBytes(t *testing.T) {
	tests := map[string]struct {
		configured int
		want       int
	}{
		"zero means default":      {configured: 0, want: defaultWriteChunkBytes},
		"negative means default":  {configured: -10, want: defaultWriteChunkBytes},
		"positive passes through": {configured: 128, want: 128},
		"one passes through":      {configured: 1, want: 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			covprSetupWriteConfig(t, tt.configured, 0)
			if got := configuredWriteChunkBytes(); got != tt.want {
				t.Errorf("configuredWriteChunkBytes() = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestCovprConfiguredWriteDelay pins the delay fallback: zero and negative
// values both mean "use the default", positive values are milliseconds.
func TestCovprConfiguredWriteDelay(t *testing.T) {
	tests := map[string]struct {
		configured int
		want       time.Duration
	}{
		"zero means default":       {configured: 0, want: defaultWriteDelayMS * time.Millisecond},
		"negative means default":   {configured: -5, want: defaultWriteDelayMS * time.Millisecond},
		"positive is milliseconds": {configured: 25, want: 25 * time.Millisecond},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			covprSetupWriteConfig(t, 512, tt.configured)
			if got := configuredWriteDelay(); got != tt.want {
				t.Errorf("configuredWriteDelay() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCovprWriteThrottledEmpty verifies that empty input is a no-op that never
// touches the printer — important because Send is called with possibly-empty
// buffers.
func TestCovprWriteThrottledEmpty(t *testing.T) {
	covprSetupWriteConfig(t, 4, 0)
	pr := &mockPrinter{}
	n, err := writeThrottled(pr, nil)
	if err != nil {
		t.Fatalf("writeThrottled(nil) returned error: %v", err)
	}
	if n != 0 {
		t.Errorf("writeThrottled(nil) wrote %d bytes, want 0", n)
	}
	if len(pr.writes) != 0 {
		t.Errorf("writeThrottled(nil) performed %d writes, want 0", len(pr.writes))
	}
}

// TestCovprWriteThrottledChunkBoundaries pins the chunking contract: input
// smaller than or equal to one chunk is a single write; larger input is split
// into chunk-sized writes with a final remainder.
func TestCovprWriteThrottledChunkBoundaries(t *testing.T) {
	tests := map[string]struct {
		data       []byte
		chunk      int
		wantChunks [][]byte
	}{
		"smaller than chunk": {
			data: []byte("abc"), chunk: 4,
			wantChunks: [][]byte{[]byte("abc")},
		},
		"exactly one chunk": {
			data: []byte("abcd"), chunk: 4,
			wantChunks: [][]byte{[]byte("abcd")},
		},
		"chunk plus remainder": {
			data: []byte("abcdefghij"), chunk: 4,
			wantChunks: [][]byte{[]byte("abcd"), []byte("efgh"), []byte("ij")},
		},
		"exact multiple of chunk": {
			data: []byte("abcdefgh"), chunk: 4,
			wantChunks: [][]byte{[]byte("abcd"), []byte("efgh")},
		},
		"chunk size one": {
			data: []byte("ab"), chunk: 1,
			wantChunks: [][]byte{[]byte("a"), []byte("b")},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			// Delay of 1ms keeps the inter-chunk sleep branch covered while
			// staying fast and deterministic (no synchronization relies on it).
			covprSetupWriteConfig(t, tt.chunk, 1)
			pr := &mockPrinter{}
			n, err := writeThrottled(pr, tt.data)
			if err != nil {
				t.Fatalf("writeThrottled returned error: %v", err)
			}
			if n != len(tt.data) {
				t.Errorf("writeThrottled wrote %d bytes, want %d", n, len(tt.data))
			}
			if !cmp.Equal(pr.writes, tt.wantChunks) {
				t.Errorf("chunks = %q, want %q", pr.writes, tt.wantChunks)
			}
			if joined := bytes.Join(pr.writes, nil); !bytes.Equal(joined, tt.data) {
				t.Errorf("joined chunks %q differ from input %q", joined, tt.data)
			}
		})
	}
}

// TestCovprWriteThrottledDefaultChunkSize verifies that an unset
// (non-positive) write_chunk_bytes config falls back to the 512-byte default
// when actually writing.
func TestCovprWriteThrottledDefaultChunkSize(t *testing.T) {
	covprSetupWriteConfig(t, 0, 1) // 0 -> default 512 bytes, 1ms delay
	data := make([]byte, defaultWriteChunkBytes+88)
	for i := range data {
		data[i] = byte(i % 251)
	}
	pr := &mockPrinter{}
	n, err := writeThrottled(pr, data)
	if err != nil {
		t.Fatalf("writeThrottled returned error: %v", err)
	}
	if n != len(data) {
		t.Fatalf("wrote %d bytes, want %d", n, len(data))
	}
	if len(pr.writes) != 2 {
		t.Fatalf("got %d chunks, want 2 (512 + 88)", len(pr.writes))
	}
	if len(pr.writes[0]) != defaultWriteChunkBytes || len(pr.writes[1]) != 88 {
		t.Errorf("chunk sizes = %d, %d; want %d, 88",
			len(pr.writes[0]), len(pr.writes[1]), defaultWriteChunkBytes)
	}
}

// TestCovprWriteThrottledShortWrite verifies that a short write without an
// error inside the chunk loop is converted to io.ErrShortWrite — silently
// accepting it would truncate receipts.
func TestCovprWriteThrottledShortWrite(t *testing.T) {
	covprSetupWriteConfig(t, 2, 1)
	pr := &covprShortWriter{}
	_, err := writeThrottled(pr, []byte("abcdef")) // 3 chunks of 2
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("writeThrottled error = %v, want io.ErrShortWrite", err)
	}
}

// TestCovprWriteThrottledMidLoopError verifies that a write failure after a
// successful chunk returns the error together with the byte count written so
// far, so callers can report how much reached the printer.
func TestCovprWriteThrottledMidLoopError(t *testing.T) {
	covprSetupWriteConfig(t, 2, 1)
	writeErr := errors.New("usb bulk transfer failed")
	pr := &covprFailAfterWriter{failOn: 2, err: writeErr}
	n, err := writeThrottled(pr, []byte("abcdef")) // chunks: ab, cd, ef
	if !errors.Is(err, writeErr) {
		t.Fatalf("writeThrottled error = %v, want %v", err, writeErr)
	}
	if n != 2 {
		t.Errorf("writeThrottled reported %d bytes written, want 2 (first chunk only)", n)
	}
	if len(pr.writes) != 1 {
		t.Errorf("got %d successful writes, want 1", len(pr.writes))
	}
}

// TestCovprSendWriteError pins that Send propagates printer write failures.
func TestCovprSendWriteError(t *testing.T) {
	covprSetupWriteConfig(t, 512, 0)
	writeErr := errors.New("device gone")
	pr := &mockPrinter{writeErr: writeErr}
	buf := new(Buf)
	buf.Text("hello")
	if err := Send(pr, buf); !errors.Is(err, writeErr) {
		t.Fatalf("Send error = %v, want %v", err, writeErr)
	}
	if pr.closed {
		t.Error("Send must not close the printer, even on error")
	}
}

// TestCovprSendEmptyBuffer verifies Send with an empty buffer succeeds without
// writing anything.
func TestCovprSendEmptyBuffer(t *testing.T) {
	covprSetupWriteConfig(t, 512, 0)
	pr := &mockPrinter{}
	if err := Send(pr, new(Buf)); err != nil {
		t.Fatalf("Send(empty) returned error: %v", err)
	}
	if len(pr.writes) != 0 {
		t.Errorf("Send(empty) performed %d writes, want 0", len(pr.writes))
	}
}

// TestCovprSendAndCutWriteError verifies that a write failure is returned and
// the printer is still closed (the close must not be skipped on error).
func TestCovprSendAndCutWriteError(t *testing.T) {
	covprSetupWriteConfig(t, 512, 0)
	writeErr := errors.New("write failed")
	pr := &mockPrinter{writeErr: writeErr}
	buf := new(Buf)
	buf.Text("hello")
	err := SendAndCut(pr, buf)
	if !errors.Is(err, writeErr) {
		t.Fatalf("SendAndCut error = %v, want %v", err, writeErr)
	}
	if !pr.closed {
		t.Error("SendAndCut must close the printer even when the write fails")
	}
}

// TestCovprSendAndCutWriteAndCloseError verifies error precedence: when both
// the write and the close fail, the write error wins (it is the primary
// failure); the close error must not mask it.
func TestCovprSendAndCutWriteAndCloseError(t *testing.T) {
	covprSetupWriteConfig(t, 512, 0)
	writeErr := errors.New("write failed")
	closeErr := errors.New("close failed")
	pr := &mockPrinter{writeErr: writeErr, closeErr: closeErr}
	buf := new(Buf)
	buf.Text("hello")
	err := SendAndCut(pr, buf)
	if !errors.Is(err, writeErr) {
		t.Fatalf("SendAndCut error = %v, want write error %v", err, writeErr)
	}
	if errors.Is(err, closeErr) {
		t.Errorf("SendAndCut error = %v must not be the close error", err)
	}
}

// TestCovprSendAndCutAppendsFeedAndCut pins the exact trailer SendAndCut adds:
// four blank lines, a line feed, then the partial-cut command.
func TestCovprSendAndCutAppendsFeedAndCut(t *testing.T) {
	covprSetupWriteConfig(t, 512, 0)
	pr := &mockPrinter{}
	buf := new(Buf)
	buf.Text("x")
	if err := SendAndCut(pr, buf); err != nil {
		t.Fatalf("SendAndCut returned error: %v", err)
	}
	want := []byte{'x', ESC, 'd', 4, '\n', GS, 'V', 1}
	if len(pr.writes) != 1 || !cmp.Equal(pr.writes[0], want) {
		t.Errorf("SendAndCut wrote %v, want single write %v", pr.writes, want)
	}
}

// TestCovprNewFilePrinterRoundTrip covers FilePrinter end to end against a
// real (temporary) file: open, write, close, and verify the bytes landed.
func TestCovprNewFilePrinterRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lp0")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pr, err := NewFilePrinter(path)
	if err != nil {
		t.Fatalf("NewFilePrinter returned error: %v", err)
	}
	payload := []byte{ESC, '@', 'h', 'i', '\n'}
	n, err := pr.Write(payload)
	if err != nil {
		t.Fatalf("FilePrinter.Write returned error: %v", err)
	}
	if n != len(payload) {
		t.Errorf("FilePrinter.Write wrote %d bytes, want %d", n, len(payload))
	}
	if err := pr.Close(); err != nil {
		t.Fatalf("FilePrinter.Close returned error: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cmp.Equal(got, payload) {
		t.Errorf("file content = %v, want %v", got, payload)
	}
}

// TestCovprNewFilePrinterErrors pins the open-failure contract: a missing
// device node must return a wrapped error matching os.ErrNotExist and a nil
// printer, so FindPrinter can fall through to the next strategy.
func TestCovprNewFilePrinterErrors(t *testing.T) {
	tests := map[string]string{
		"missing device node": filepath.Join(t.TempDir(), "does-not-exist"),
		"missing parent dir":  filepath.Join(t.TempDir(), "no-such-dir", "lp0"),
	}
	for name, path := range tests {
		t.Run(name, func(t *testing.T) {
			pr, err := NewFilePrinter(path)
			if err == nil {
				t.Fatal("NewFilePrinter should fail for a nonexistent device")
			}
			if pr != nil {
				t.Errorf("NewFilePrinter returned non-nil printer %v on error", pr)
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("NewFilePrinter error = %v, want wrapped os.ErrNotExist", err)
			}
		})
	}
}
