// Package backup provides AES-256-GCM encrypted database backups stored in S3.
//
// Two object formats exist, auto-detected on decrypt by the leading magic:
//
//   - legacy: [12-byte nonce][ciphertext + 16-byte GCM auth tag] — the whole
//     backup sealed as one blob (see Encrypt/Decrypt);
//   - streaming ("MEB1" magic): fixed-size chunks, each individually
//     authenticated (see EncryptToWriterStream/DecryptToPath) — peak memory
//     is one chunk regardless of backup size.
package backup

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
)

const NonceSize = 12 // AES-GCM standard nonce size (96 bits)

// Encrypt encrypts plaintext using AES-256-GCM with a random nonce.
// Returns data in the format [12-byte nonce][ciphertext + 16-byte auth tag].
// key must be exactly 32 bytes (256 bits).
func Encrypt(plaintext []byte, key []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("key must be 32 bytes, got %d", len(key))
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aes: %w", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}

	nonce := make([]byte, NonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}

	// Seal appends the ciphertext (with auth tag) to the nonce.
	// Result format: [nonce][ciphertext + auth tag]
	return aead.Seal(nonce, nonce, plaintext, nil), nil
}

// Decrypt decrypts data that was encrypted by Encrypt.
// Expects format [12-byte nonce][ciphertext + 16-byte auth tag].
// Returns an error if authentication fails (data was tampered with or key is wrong).
func Decrypt(data []byte, key []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("key must be 32 bytes, got %d", len(key))
	}
	if len(data) < NonceSize {
		return nil, fmt.Errorf("data too short: %d bytes (need at least %d)", len(data), NonceSize)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aes: %w", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}

	nonce := data[:NonceSize]
	ciphertext := data[NonceSize:]

	plaintext, err := aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt/authenticate: %w", err)
	}
	return plaintext, nil
}

// KeyFromHex decodes a hex-encoded 32-byte (64 hex character) AES-256 key.
func KeyFromHex(hexKey string) ([]byte, error) {
	key, err := hex.DecodeString(hexKey)
	if err != nil {
		return nil, fmt.Errorf("invalid hex key: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("key must be 32 bytes (64 hex chars), got %d bytes", len(key))
	}
	return key, nil
}

// GenerateKey creates a new random 256-bit AES key and returns its hex encoding.
func GenerateKey() (string, error) {
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return "", fmt.Errorf("generate key: %w", err)
	}
	return hex.EncodeToString(key), nil
}

// Streaming format (v2). The legacy format above seals the whole backup as
// one GCM blob, so both the plaintext and ciphertext must fit in RAM at
// once — a multi-gigabyte instance OOMs the backup job. The streaming
// format instead seals the plaintext in fixed-size chunks, each
// individually authenticated:
//
//	magic "MEB1" | version(1) | base nonce(12) | chunk plaintext len(4) | chunk ciphertext | ...
//
// The base nonce is part of the object (self-contained, unlike media's
// container whose nonce lives in the DB), and each chunk's nonce is the
// base nonce with the chunk index XOR-ed into its last 8 bytes. Peak
// memory is one chunk regardless of backup size.

const (
	streamMagic          = "MEB1"
	streamVersion   byte = 1
	streamChunkSize      = 4 << 20 // 4 MiB plaintext per chunk
)

// EncryptToWriterStream encrypts src into dst using the chunked streaming
// format.
func EncryptToWriterStream(src io.Reader, dst io.Writer, key []byte) error {
	if len(key) != 32 {
		return fmt.Errorf("key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return fmt.Errorf("aes: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("gcm: %w", err)
	}

	nonce := make([]byte, NonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return fmt.Errorf("generate nonce: %w", err)
	}

	header := make([]byte, 0, 4+1+NonceSize)
	header = append(header, streamMagic...)
	header = append(header, streamVersion)
	header = append(header, nonce...)
	if _, err := dst.Write(header); err != nil {
		return fmt.Errorf("write header: %w", err)
	}

	lenBuf := make([]byte, 4)
	plainBuf := make([]byte, streamChunkSize)
	for chunkIdx := uint64(0); ; chunkIdx++ {
		n, readErr := io.ReadFull(src, plainBuf)
		if n == 0 && readErr == io.EOF {
			break
		}
		if n > 0 {
			cipherChunk := aead.Seal(nil, chunkNonce(nonce, chunkIdx), plainBuf[:n], nil)
			binary.BigEndian.PutUint32(lenBuf, uint32(n))
			if _, err := dst.Write(lenBuf); err != nil {
				return fmt.Errorf("write chunk %d len: %w", chunkIdx, err)
			}
			if _, err := dst.Write(cipherChunk); err != nil {
				return fmt.Errorf("write chunk %d: %w", chunkIdx, err)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil && readErr != io.ErrUnexpectedEOF {
			return fmt.Errorf("read plaintext: %w", readErr)
		}
	}
	return nil
}

// DecryptToPath decrypts a downloaded backup object into dstPath,
// auto-detecting the format from the leading magic:
//   - "MEB1" — chunked streaming format, decrypted chunk-by-chunk;
//   - anything else — legacy one-shot format ([12-byte nonce][ciphertext +
//     GCM tag]), decrypted in memory (legacy objects are as large as the
//     backups that created them).
func DecryptToPath(ctx context.Context, src io.Reader, key []byte, dstPath string) error {
	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create decrypted temp: %w", err)
	}
	defer func() { _ = dst.Close() }()

	head := make([]byte, len(streamMagic))
	if _, err := io.ReadFull(src, head); err != nil {
		return fmt.Errorf("read backup header: %w", err)
	}
	if string(head) == streamMagic {
		if err := decryptStreamToWriter(ctx, io.MultiReader(bytes.NewReader(head), src), key, dst); err != nil {
			return err
		}
	} else {
		data, err := io.ReadAll(io.MultiReader(bytes.NewReader(head), src))
		if err != nil {
			return fmt.Errorf("read legacy backup: %w", err)
		}
		plaintext, err := Decrypt(data, key)
		if err != nil {
			return err
		}
		if _, err := dst.Write(plaintext); err != nil {
			return fmt.Errorf("write decrypted backup: %w", err)
		}
	}
	if err := dst.Sync(); err != nil {
		return fmt.Errorf("sync decrypted temp: %w", err)
	}
	return nil
}

// decryptStreamToWriter reads the chunked streaming format and writes the
// plaintext to dst. Chunks are authenticated before being written; ctx is
// checked before each chunk.
func decryptStreamToWriter(ctx context.Context, src io.Reader, key []byte, dst io.Writer) error {
	if len(key) != 32 {
		return fmt.Errorf("key must be 32 bytes, got %d", len(key))
	}
	header := make([]byte, 4+1+NonceSize)
	if _, err := io.ReadFull(src, header); err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	if string(header[:4]) != streamMagic {
		return fmt.Errorf("bad magic")
	}
	if header[4] != streamVersion {
		return fmt.Errorf("unsupported stream format version: %d", header[4])
	}
	nonce := header[5:]

	block, err := aes.NewCipher(key)
	if err != nil {
		return fmt.Errorf("aes: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("gcm: %w", err)
	}

	lenBuf := make([]byte, 4)
	for chunkIdx := uint64(0); ; chunkIdx++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w", err)
		}
		_, err := io.ReadFull(src, lenBuf)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read chunk %d len: %w", chunkIdx, err)
		}
		plainLen := binary.BigEndian.Uint32(lenBuf)
		if plainLen > streamChunkSize {
			return fmt.Errorf("chunk %d exceeds max size: %d", chunkIdx, plainLen)
		}
		cipherBuf := make([]byte, int(plainLen)+aead.Overhead())
		if _, err := io.ReadFull(src, cipherBuf); err != nil {
			return fmt.Errorf("read chunk %d ciphertext: %w", chunkIdx, err)
		}
		plainBuf, err := aead.Open(nil, chunkNonce(nonce, chunkIdx), cipherBuf, nil)
		if err != nil {
			return fmt.Errorf("decrypt/verify chunk %d: %w", chunkIdx, err)
		}
		if _, err := dst.Write(plainBuf); err != nil {
			return fmt.Errorf("write chunk %d plaintext: %w", chunkIdx, err)
		}
	}
}

// chunkNonce derives chunk chunkIdx's nonce from the base nonce by XOR-ing
// the index into its last 8 bytes.
func chunkNonce(base []byte, chunkIdx uint64) []byte {
	nonce := make([]byte, len(base))
	copy(nonce, base)
	for i := 0; i < 8; i++ {
		nonce[len(nonce)-8+i] ^= byte(chunkIdx >> (8 * i))
	}
	return nonce
}
