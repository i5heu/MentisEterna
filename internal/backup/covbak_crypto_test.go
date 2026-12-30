package backup

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// covbakErrWriter fails once more than `remaining` bytes have been written,
// letting tests target a specific write in a multi-write stream.
type covbakErrWriter struct {
	remaining int
	err       error
}

func (w *covbakErrWriter) Write(p []byte) (int, error) {
	if len(p) <= w.remaining {
		w.remaining -= len(p)
		return len(p), nil
	}
	return 0, w.err
}

// covbakErrReader returns the remaining data and then a custom error.
type covbakErrReader struct {
	data []byte
	err  error
}

func (r *covbakErrReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func covbakTestKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func covbakStreamBytes(t *testing.T, key, plaintext []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := EncryptToWriterStream(bytes.NewReader(plaintext), &buf, key); err != nil {
		t.Fatalf("EncryptToWriterStream: %v", err)
	}
	return buf.Bytes()
}

func TestCovBAKEncryptToWriterStreamBadKey(t *testing.T) {
	var buf bytes.Buffer
	if err := EncryptToWriterStream(bytes.NewReader([]byte("x")), &buf, make([]byte, 16)); err == nil {
		t.Fatal("expected error for 16-byte key")
	}
}

func TestCovBAKEncryptToWriterStreamWriteErrors(t *testing.T) {
	key := covbakTestKey(1)
	plaintext := []byte("some plaintext to seal into a chunk")
	boom := errors.New("boom")

	// Header write fails (nothing may be written).
	if err := EncryptToWriterStream(bytes.NewReader(plaintext), &covbakErrWriter{remaining: 0, err: boom}, key); err == nil {
		t.Error("expected header write error")
	}
	// Chunk length write fails (header = 4 magic + 1 version + 12 nonce = 17 bytes).
	if err := EncryptToWriterStream(bytes.NewReader(plaintext), &covbakErrWriter{remaining: 17, err: boom}, key); err == nil {
		t.Error("expected chunk length write error")
	}
	// Chunk ciphertext write fails (header + 4-byte length).
	if err := EncryptToWriterStream(bytes.NewReader(plaintext), &covbakErrWriter{remaining: 21, err: boom}, key); err == nil {
		t.Error("expected chunk ciphertext write error")
	}
}

func TestCovBAKEncryptToWriterStreamReadError(t *testing.T) {
	key := covbakTestKey(2)
	boom := errors.New("read boom")
	src := &covbakErrReader{data: []byte("partial data"), err: boom}
	var buf bytes.Buffer
	err := EncryptToWriterStream(src, &buf, key)
	if err == nil {
		t.Fatal("expected read error")
	}
	if !strings.Contains(err.Error(), "read plaintext") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCovBAKEncryptToWriterStreamEmptyInput(t *testing.T) {
	// Boundary: empty plaintext produces a header and an authenticated final
	// marker, but no payload chunks.
	key := covbakTestKey(3)
	var buf bytes.Buffer
	if err := EncryptToWriterStream(bytes.NewReader(nil), &buf, key); err != nil {
		t.Fatalf("EncryptToWriterStream: %v", err)
	}
	wantLen := 4 + 1 + NonceSize + 4 + 16
	if buf.Len() != wantLen {
		t.Errorf("empty input produced %d bytes, want header + final marker (%d)", buf.Len(), wantLen)
	}
	// ... and decrypts back to empty.
	out := filepath.Join(t.TempDir(), "empty.bin")
	if err := DecryptToPath(context.Background(), bytes.NewReader(buf.Bytes()), key, out); err != nil {
		t.Fatalf("DecryptToPath: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("decrypted %d bytes, want 0", len(got))
	}
}

func TestCovBAKDecryptToPathCreateError(t *testing.T) {
	key := covbakTestKey(4)
	data := covbakStreamBytes(t, key, []byte("payload"))
	// Destination in a nonexistent directory.
	out := filepath.Join(t.TempDir(), "no-such-dir", "out.bin")
	if err := DecryptToPath(context.Background(), bytes.NewReader(data), key, out); err == nil {
		t.Fatal("expected create error for destination in missing directory")
	}
}

func TestCovBAKDecryptToPathHeaderReadError(t *testing.T) {
	key := covbakTestKey(5)
	out := filepath.Join(t.TempDir(), "out.bin")
	// Empty source: not even the 4-byte magic can be read.
	if err := DecryptToPath(context.Background(), bytes.NewReader(nil), key, out); err == nil {
		t.Fatal("expected header read error for empty source")
	}
	// Source that errors mid-header.
	boom := errors.New("boom")
	src := &covbakErrReader{data: []byte("AB"), err: boom}
	if err := DecryptToPath(context.Background(), src, key, out); err == nil {
		t.Fatal("expected header read error for failing source")
	}
}

func TestCovBAKDecryptToPathLegacyErrors(t *testing.T) {
	key := covbakTestKey(6)
	out := filepath.Join(t.TempDir(), "out.bin")

	// Legacy object encrypted with a different key: the Decrypt error
	// propagates unchanged.
	otherKey := covbakTestKey(7)
	legacy, err := Encrypt([]byte("legacy payload"), otherKey)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if err := DecryptToPath(context.Background(), bytes.NewReader(legacy), key, out); err == nil {
		t.Fatal("expected authentication error for wrong key on legacy object")
	}

	// Legacy source that fails during the body read.
	boom := errors.New("boom")
	src := &covbakErrReader{data: []byte("ABCD"), err: boom} // "ABCD" != streamMagic
	if err := DecryptToPath(context.Background(), src, key, out); err == nil {
		t.Fatal("expected legacy body read error")
	}
}

func TestCovBAKDecryptToPathStreamWrongKey(t *testing.T) {
	key := covbakTestKey(8)
	data := covbakStreamBytes(t, key, []byte("stream payload"))
	out := filepath.Join(t.TempDir(), "out.bin")
	if err := DecryptToPath(context.Background(), bytes.NewReader(data), covbakTestKey(9), out); err == nil {
		t.Fatal("expected authentication error for wrong key on stream")
	}
}

// covbakStreamHeader builds a raw stream header with a chosen version.
func covbakStreamHeader(version byte) []byte {
	h := []byte(streamMagic)
	h = append(h, version)
	h = append(h, make([]byte, NonceSize)...)
	return h
}

func TestCovBAKDecryptStreamToWriterHeaderErrors(t *testing.T) {
	key := covbakTestKey(10)
	var dst bytes.Buffer

	// Bad key size.
	if err := decryptStreamToWriter(context.Background(), bytes.NewReader(nil), make([]byte, 16), &dst); err == nil {
		t.Error("expected error for 16-byte key")
	}
	// Truncated header.
	if err := decryptStreamToWriter(context.Background(), bytes.NewReader([]byte("ME")), key, &dst); err == nil {
		t.Error("expected error for truncated header")
	}
	// Bad magic.
	bad := covbakStreamHeader(streamVersion)
	copy(bad, "XXXX")
	if err := decryptStreamToWriter(context.Background(), bytes.NewReader(bad), key, &dst); err == nil {
		t.Error("expected error for bad magic")
	} else if !strings.Contains(err.Error(), "magic") {
		t.Errorf("unexpected error: %v", err)
	}
	// Unsupported version.
	if err := decryptStreamToWriter(context.Background(), bytes.NewReader(covbakStreamHeader(0xff)), key, &dst); err == nil {
		t.Error("expected error for unsupported version")
	} else if !strings.Contains(err.Error(), "version") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCovBAKDecryptStreamToWriterCancelledContext(t *testing.T) {
	key := covbakTestKey(11)
	data := covbakStreamBytes(t, key, []byte("payload"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var dst bytes.Buffer
	err := decryptStreamToWriter(ctx, bytes.NewReader(data), key, &dst)
	if err == nil {
		t.Fatal("expected context error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}

func TestCovBAKDecryptStreamToWriterChunkErrors(t *testing.T) {
	key := covbakTestKey(12)
	valid := covbakStreamBytes(t, key, []byte("chunk payload"))
	headerLen := 4 + 1 + NonceSize

	t.Run("truncated chunk length", func(t *testing.T) {
		// Header plus only 2 of the 4 length bytes.
		data := append([]byte{}, valid[:headerLen+2]...)
		var dst bytes.Buffer
		if err := decryptStreamToWriter(context.Background(), bytes.NewReader(data), key, &dst); err == nil {
			t.Fatal("expected chunk length read error")
		}
	})

	t.Run("chunk exceeds max size", func(t *testing.T) {
		data := append([]byte{}, valid[:headerLen]...)
		lenBuf := make([]byte, 4)
		binary.BigEndian.PutUint32(lenBuf, streamChunkSize+1)
		data = append(data, lenBuf...)
		var dst bytes.Buffer
		err := decryptStreamToWriter(context.Background(), bytes.NewReader(data), key, &dst)
		if err == nil {
			t.Fatal("expected max-size error")
		}
		if !strings.Contains(err.Error(), "exceeds max size") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("truncated chunk ciphertext", func(t *testing.T) {
		// Length says 100 bytes of plaintext, but the stream ends early.
		data := append([]byte{}, valid[:headerLen]...)
		lenBuf := make([]byte, 4)
		binary.BigEndian.PutUint32(lenBuf, 100)
		data = append(data, lenBuf...)
		data = append(data, []byte("short")...)
		var dst bytes.Buffer
		if err := decryptStreamToWriter(context.Background(), bytes.NewReader(data), key, &dst); err == nil {
			t.Fatal("expected ciphertext read error")
		}
	})

	t.Run("tampered chunk ciphertext", func(t *testing.T) {
		data := append([]byte{}, valid...)
		data[headerLen+4] ^= 0xFF // first ciphertext byte, before the final marker
		var dst bytes.Buffer
		if err := decryptStreamToWriter(context.Background(), bytes.NewReader(data), key, &dst); err == nil {
			t.Fatal("expected authentication error")
		}
	})

	t.Run("plaintext write error", func(t *testing.T) {
		boom := errors.New("boom")
		w := &covbakErrWriter{remaining: 0, err: boom}
		if err := decryptStreamToWriter(context.Background(), bytes.NewReader(valid), key, w); err == nil {
			t.Fatal("expected plaintext write error")
		}
	})
}

func TestCovBAKDecryptStreamToWriterMultiChunk(t *testing.T) {
	key := covbakTestKey(13)
	sizes := map[string]int{
		// A partial final chunk must not be dropped at the read boundary.
		"one byte below one chunk": streamChunkSize - 1,
		// An exact chunk boundary must not create a spurious empty data chunk.
		"exactly one chunk": streamChunkSize,
		// One byte over forces a second, partial chunk.
		"one byte above one chunk": streamChunkSize + 1,
		// Multiple exact chunks pin the final-marker chunk count at 2.
		"exactly two chunks": 2 * streamChunkSize,
	}
	for name, size := range sizes {
		t.Run(name, func(t *testing.T) {
			plaintext := bytes.Repeat([]byte("x"), size)
			data := covbakStreamBytes(t, key, plaintext)
			var dst bytes.Buffer
			if err := decryptStreamToWriter(context.Background(), bytes.NewReader(data), key, &dst); err != nil {
				t.Fatalf("size %d: %v", size, err)
			}
			if diff := cmp.Diff(plaintext, dst.Bytes()); diff != "" {
				t.Errorf("size %d: round trip mismatch (-want +got):\n%s", size, diff)
			}
		})
	}
}

func TestCovBAKChunkNonce(t *testing.T) {
	base := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}

	// Index 0 leaves the base nonce unchanged.
	if got := chunkNonce(base, 0); !bytes.Equal(got, base) {
		t.Errorf("chunkNonce(base, 0) = %v, want %v", got, base)
	}
	// Distinct indices give distinct nonces, differing only in the last 8 bytes.
	seen := map[string]bool{}
	for idx := uint64(0); idx < 16; idx++ {
		n := chunkNonce(base, idx)
		if !bytes.Equal(n[:4], base[:4]) {
			t.Errorf("index %d: prefix mutated: %v", idx, n)
		}
		if seen[string(n)] {
			t.Errorf("index %d: duplicate nonce", idx)
		}
		seen[string(n)] = true
	}
	// The base nonce is not mutated by derivation.
	if !bytes.Equal(base, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}) {
		t.Error("chunkNonce mutated its base argument")
	}
	// Large indices still derive deterministically.
	if !bytes.Equal(chunkNonce(base, 1<<40), chunkNonce(base, 1<<40)) {
		t.Error("chunkNonce not deterministic")
	}
}

// Ensure the io import is used even if helpers change (guards against
// accidental removal of the interface assertions below).
var _ io.Writer = (*covbakErrWriter)(nil)
var _ io.Reader = (*covbakErrReader)(nil)
