package media

// Coverage tests for crypto.go error paths not exercised by crypto_test.go:
// key/nonce validation, header write failures, plaintext read failures, and
// decrypt-side validation.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCovmediaEncryptToFileKeyNonceValidation(t *testing.T) {
	dst, err := os.CreateTemp(t.TempDir(), "enc-*.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dst.Close() }()

	key := make([]byte, 32)
	nonce := make([]byte, nonceSize)

	if _, _, _, err := EncryptToFile(strings.NewReader("x"), dst, make([]byte, 16), nonce); err == nil ||
		!strings.Contains(err.Error(), "key must be 32 bytes") {
		t.Errorf("short key: err = %v", err)
	}
	if _, _, _, err := EncryptToFile(strings.NewReader("x"), dst, key, make([]byte, 8)); err == nil ||
		!strings.Contains(err.Error(), "base nonce must be at least") {
		t.Errorf("short nonce: err = %v", err)
	}
}

func TestCovmediaEncryptToFileHeaderWriteFailure(t *testing.T) {
	// A read-only *os.File fails every Write.
	path := filepath.Join(t.TempDir(), "ro.bin")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ro, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()

	key := make([]byte, 32)
	nonce := make([]byte, nonceSize)
	_, _, _, err = EncryptToFile(strings.NewReader("x"), ro, key, nonce)
	if err == nil || !strings.Contains(err.Error(), "write header") {
		t.Errorf("err = %v, want 'write header'", err)
	}
}

func TestCovmediaEncryptToFilePlaintextReadFailure(t *testing.T) {
	dst, err := os.CreateTemp(t.TempDir(), "enc-*.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dst.Close() }()

	key := make([]byte, 32)
	nonce := make([]byte, nonceSize)
	_, _, _, err = EncryptToFile(&covmediaErrReader{err: errors.New("source exploded")}, dst, key, nonce)
	if err == nil || !strings.Contains(err.Error(), "read plaintext") {
		t.Errorf("err = %v, want 'read plaintext'", err)
	}
}

func TestCovmediaDecryptToWriterValidation(t *testing.T) {
	key := make([]byte, 32)
	nonce := make([]byte, nonceSize)

	if err := DecryptToWriter(context.Background(), strings.NewReader(""), io.Discard, make([]byte, 16), nonce); err == nil ||
		!strings.Contains(err.Error(), "key must be 32 bytes") {
		t.Errorf("short key: err = %v", err)
	}
	if err := DecryptToWriter(context.Background(), strings.NewReader(""), io.Discard, key, make([]byte, 4)); err == nil ||
		!strings.Contains(err.Error(), "base nonce must be at least") {
		t.Errorf("short nonce: err = %v", err)
	}
	// Empty source: header read fails.
	if err := DecryptToWriter(context.Background(), strings.NewReader(""), io.Discard, key, nonce); err == nil ||
		!strings.Contains(err.Error(), "read header") {
		t.Errorf("empty source: err = %v, want 'read header'", err)
	}
}

func TestCovmediaDecryptToWriterWrongKey(t *testing.T) {
	key1, _ := GenerateFileKey()
	key2, _ := GenerateFileKey()
	nonce, _ := GenerateBaseNonce()

	var buf bytes.Buffer
	f, err := os.CreateTemp(t.TempDir(), "enc-*.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := EncryptToFile(strings.NewReader("secret plaintext"), f, key1, nonce); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	_ = buf

	err = DecryptToWriter(context.Background(), bytes.NewReader(data), io.Discard, key2, nonce)
	if err == nil || !strings.Contains(err.Error(), "decrypt/verify chunk 0") {
		t.Errorf("err = %v, want 'decrypt/verify chunk 0'", err)
	}
}

func TestCovmediaDecryptToWriterTruncatedChunkCiphertext(t *testing.T) {
	key, _ := GenerateFileKey()
	nonce, _ := GenerateBaseNonce()

	f, err := os.CreateTemp(t.TempDir(), "enc-*.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := EncryptToFile(strings.NewReader("hello"), f, key, nonce); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}

	// Header (9) + chunk len (4) + only part of the ciphertext.
	truncated := data[:9+4+10]
	err = DecryptToWriter(context.Background(), bytes.NewReader(truncated), io.Discard, key, nonce)
	if err == nil || !strings.Contains(err.Error(), "read chunk 0 ciphertext") {
		t.Errorf("err = %v, want 'read chunk 0 ciphertext'", err)
	}

	// Header + partial chunk-length prefix.
	truncatedLen := data[:9+2]
	err = DecryptToWriter(context.Background(), bytes.NewReader(truncatedLen), io.Discard, key, nonce)
	if err == nil || !strings.Contains(err.Error(), "read chunk 0 len") {
		t.Errorf("err = %v, want 'read chunk 0 len'", err)
	}
}

func TestCovmediaGenerateKeyAndNonce(t *testing.T) {
	k1, err := GenerateFileKey()
	if err != nil {
		t.Fatal(err)
	}
	k2, err := GenerateFileKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(k1) != 32 || len(k2) != 32 {
		t.Errorf("key lengths = %d, %d, want 32", len(k1), len(k2))
	}
	if bytes.Equal(k1, k2) {
		t.Error("two generated keys must differ")
	}

	n1, err := GenerateBaseNonce()
	if err != nil {
		t.Fatal(err)
	}
	n2, err := GenerateBaseNonce()
	if err != nil {
		t.Fatal(err)
	}
	if len(n1) != nonceSize || len(n2) != nonceSize {
		t.Errorf("nonce lengths = %d, %d, want %d", len(n1), len(n2), nonceSize)
	}
	if bytes.Equal(n1, n2) {
		t.Error("two generated nonces must differ")
	}
}

func TestCovmediaDeriveChunkNonceLongBase(t *testing.T) {
	// A base nonce longer than nonceSize is truncated to its first 12 bytes.
	base := make([]byte, 16)
	for i := range base {
		base[i] = byte(i + 1)
	}
	n0 := deriveChunkNonce(base, 0)
	if !bytes.Equal(n0, base[:nonceSize]) {
		t.Errorf("chunk 0 nonce = %x, want base prefix %x", n0, base[:nonceSize])
	}
	n1 := deriveChunkNonce(base, 1)
	if bytes.Equal(n0, n1) {
		t.Error("chunk 1 nonce must differ from chunk 0")
	}
	// Only the last 8 bytes carry the chunk index.
	if !bytes.Equal(n0[:4], n1[:4]) {
		t.Error("first 4 bytes must be identical across chunk nonces")
	}
}
