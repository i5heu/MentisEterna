// Package backup provides AES-256-GCM encrypted database backups stored in S3.
//
// Two object formats exist, auto-detected on decrypt by the leading magic:
//
//   - legacy: [12-byte nonce][ciphertext + 16-byte GCM auth tag] — the whole
//     backup sealed as one blob (see Encrypt/Decrypt). Compatibility decoding
//     of this format necessarily buffers the one-shot object.
//   - streaming ("MEB1" magic): fixed-size chunks, each individually
//     authenticated (see EncryptToWriterStreamContext/DecryptToPath). Current
//     backup bundles also spool database and media entries through temp files,
//     so their memory use is bounded by metadata and fixed-size I/O buffers.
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
	"log"
	"os"

	"github.com/BurntSushi/toml"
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

// Chunked streaming format (MEB1). The legacy format above seals the whole
// backup as one GCM blob, so both the plaintext and ciphertext must fit in RAM
// at once. The streaming format instead seals the plaintext in fixed-size
// chunks, each individually authenticated:
//
//	magic "MEB1" | version | base nonce(12) | chunk plaintext len(4) | chunk ciphertext | ...
//
// Version 1 ends at EOF. Version 2, written for all new backups, ends with an
// authenticated zero-length final marker binding the chunk count; decryption
// rejects a missing marker and trailing bytes. Version 1 objects stay readable
// for backward compatibility ONLY when they consist of a single chunk: v1 has
// no final marker, so a multi-chunk v1 object is indistinguishable from its
// own truncation and every strict prefix ending on a chunk boundary would
// restore "successfully" with the tail silently gone. Ambiguous header-only
// v1 payloads are rejected because real backups are never empty. The base
// nonce is part of the object (self-contained, unlike media's container whose
// nonce lives in the DB), and each chunk's nonce is the base nonce with the
// chunk index XOR-ed into its last 8 bytes. Memory use is bounded by a fixed
// number of chunk buffers, independent of backup size.

const (
	streamMagic          = "MEB1"
	streamVersion1  byte = 1
	streamVersion   byte = 2       // current write format; version 1 remains readable
	streamChunkSize      = 4 << 20 // 4 MiB plaintext per chunk

	streamChunkLabel = "mentis-eterna-backup-stream-chunk"
	streamFinalLabel = "mentis-eterna-backup-stream-final-v2"

	// maxLegacyOneShotBytes bounds the in-memory read of the legacy one-shot
	// format, whose single authentication tag covers the whole object and
	// therefore requires the complete ciphertext in RAM. Current backups use
	// the chunked streaming format; this cap only guards legacy restores
	// against unbounded allocation.
	maxLegacyOneShotBytes = 512 << 20
)

// AcceptLegacyV1 controls whether legacy MEB1 version-1 stream objects may
// be restored. The default (true) keeps old backups readable. Version 1 has
// no authenticated end marker, so a multi-chunk v1 object truncated to a
// chunk boundary is byte-identical to a legitimate shorter v1 object —
// truncation at a chunk boundary is undetectable (audit finding, MEB1 v1
// residual). Operators who want truncation-proof restores only can refuse
// v1 entirely with [backup] accept_legacy_v1 = false in config.toml (the
// restore tool applies it via ApplyConfigFile) or
// MENTIS_BACKUP_ACCEPT_LEGACY_V1=0 in the environment.
//
// This is a package-level policy var (mirroring llm.AllowPrivateHosts)
// because internal/backup deliberately does not depend on internal/config.
var AcceptLegacyV1 = true

func init() {
	if os.Getenv("MENTIS_BACKUP_ACCEPT_LEGACY_V1") == "0" {
		AcceptLegacyV1 = false
	}
}

// backupFileConfig mirrors the [backup] section of config.toml. It lives
// here rather than in internal/config so the restore policy can be wired
// without a config-package dependency; unknown keys are ignored.
type backupFileConfig struct {
	Backup struct {
		AcceptLegacyV1 *bool `toml:"accept_legacy_v1"`
	} `toml:"backup"`
}

// ApplyConfigFile reads the [backup] section of the TOML config file at path
// and applies it to the package restore policy. Absent keys leave the
// current policy unchanged, so a config without a [backup] section keeps
// the defaults. The process-wide policy is intended to be set once at
// startup (the restore CLI calls this right after loading its config).
func ApplyConfigFile(path string) error {
	var fc backupFileConfig
	if _, err := toml.DecodeFile(path, &fc); err != nil {
		return fmt.Errorf("decode backup config %s: %w", path, err)
	}
	if fc.Backup.AcceptLegacyV1 != nil {
		AcceptLegacyV1 = *fc.Backup.AcceptLegacyV1
	}
	return nil
}

// EncryptToWriterStream encrypts src into dst using the chunked streaming
// format. It is the background-context compatibility wrapper; use
// EncryptToWriterStreamContext when the operation has a cancellation scope.
func EncryptToWriterStream(src io.Reader, dst io.Writer, key []byte) error {
	return EncryptToWriterStreamContext(context.Background(), src, dst, key)
}

// EncryptToWriterStreamContext encrypts src into dst using the chunked
// streaming format. Cancellation is checked before every source read,
// destination write, and chunk; the input and output must still unblock their
// own blocked I/O.
func EncryptToWriterStreamContext(ctx context.Context, src io.Reader, dst io.Writer, key []byte) error {
	return encryptToWriterStreamVersion(ctx, src, dst, key, streamVersion)
}

// encryptToWriterStreamVersion writes a specific stream version. Version 1 is
// retained for compatibility fixtures; production callers use streamVersion.
func encryptToWriterStreamVersion(ctx context.Context, src io.Reader, dst io.Writer, key []byte, version byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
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

	src = &contextReader{ctx: ctx, reader: src}
	dst = &contextWriter{ctx: ctx, writer: dst}
	header := make([]byte, 0, 4+1+NonceSize)
	header = append(header, streamMagic...)
	header = append(header, version)
	header = append(header, nonce...)
	if _, err := dst.Write(header); err != nil {
		return fmt.Errorf("write header: %w", err)
	}

	lenBuf := make([]byte, 4)
	plainBuf := make([]byte, streamChunkSize)
	var chunkIdx uint64
	for ; ; chunkIdx++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := io.ReadFull(src, plainBuf)
		if n == 0 && readErr == io.EOF {
			break
		}
		if n > 0 {
			cipherChunk := aead.Seal(nil, chunkNonce(nonce, chunkIdx), plainBuf[:n], streamChunkAAD(version, chunkIdx))
			binary.BigEndian.PutUint32(lenBuf, uint32(n))
			if _, err := dst.Write(lenBuf); err != nil {
				return fmt.Errorf("write chunk %d len: %w", chunkIdx, err)
			}
			if _, err := dst.Write(cipherChunk); err != nil {
				return fmt.Errorf("write chunk %d: %w", chunkIdx, err)
			}
		}
		if readErr != nil && readErr != io.ErrUnexpectedEOF {
			return fmt.Errorf("read plaintext: %w", readErr)
		}
	}
	if version == streamVersion {
		// The final marker uses the next chunk index and a domain-separated
		// AAD value, authenticating both the chunk count and the end of input.
		if err := ctx.Err(); err != nil {
			return err
		}
		binary.BigEndian.PutUint32(lenBuf, 0)
		if _, err := dst.Write(lenBuf); err != nil {
			return fmt.Errorf("write final marker len: %w", err)
		}
		finalTag := aead.Seal(nil, chunkNonce(nonce, chunkIdx), nil, streamFinalAAD(chunkIdx))
		if _, err := dst.Write(finalTag); err != nil {
			return fmt.Errorf("write final marker: %w", err)
		}
	}
	return ctx.Err()
}

func streamChunkAAD(version byte, chunkIdx uint64) []byte {
	if version == streamVersion1 {
		return nil // historical v1 chunks authenticated with empty AAD
	}
	aad := make([]byte, 0, len(streamChunkLabel)+1+8)
	aad = append(aad, streamChunkLabel...)
	aad = append(aad, version)
	var index [8]byte
	binary.BigEndian.PutUint64(index[:], chunkIdx)
	return append(aad, index[:]...)
}

func streamFinalAAD(chunkCount uint64) []byte {
	aad := make([]byte, 0, len(streamFinalLabel)+8)
	aad = append(aad, streamFinalLabel...)
	var count [8]byte
	binary.BigEndian.PutUint64(count[:], chunkCount)
	return append(aad, count[:]...)
}

// DecryptToPath decrypts a downloaded backup object into dstPath,
// auto-detecting the format from the leading magic:
//   - "MEB1" — chunked streaming format, decrypted chunk-by-chunk with
//     fixed-size buffers;
//   - anything else — legacy one-shot format ([12-byte nonce][ciphertext +
//     GCM tag]), decrypted in memory because its single authentication tag
//     covers the whole object. The caller owns dstPath on every return.
func DecryptToPath(ctx context.Context, src io.Reader, key []byte, dstPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create decrypted temp: %w", err)
	}
	defer func() { _ = dst.Close() }()
	dstWriter := &contextWriter{ctx: ctx, writer: dst}

	head := make([]byte, len(streamMagic))
	if _, err := io.ReadFull(&contextReader{ctx: ctx, reader: src}, head); err != nil {
		return fmt.Errorf("read backup header: %w", err)
	}
	if string(head) == streamMagic {
		if err := decryptStreamToWriter(ctx, io.MultiReader(bytes.NewReader(head), src), key, dstWriter); err != nil {
			return err
		}
	} else {
		// The legacy one-shot tag covers the whole object, so the complete
		// ciphertext must be read before authentication.
		data, err := readLegacyOneShot(ctx, io.MultiReader(bytes.NewReader(head), src), maxLegacyOneShotBytes)
		if err != nil {
			return err
		}
		plaintext, err := Decrypt(data, key)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := dstWriter.Write(plaintext); err != nil {
			return fmt.Errorf("write decrypted backup: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := dst.Sync(); err != nil {
		return fmt.Errorf("sync decrypted temp: %w", err)
	}
	return nil
}

// readLegacyOneShot reads a legacy one-shot backup object in full, bounded by
// limit: the format's single authentication tag covers the whole object, so
// the complete ciphertext must be in memory before it can be verified. The
// bound prevents a hostile or corrupt object from forcing an unbounded
// allocation during a legacy restore.
func readLegacyOneShot(ctx context.Context, src io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(&contextReader{ctx: ctx, reader: io.LimitReader(src, limit+1)})
	if err != nil {
		return nil, fmt.Errorf("read legacy backup: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("legacy one-shot backup exceeds size limit %d bytes", limit)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}

// decryptStreamToWriter reads the chunked streaming format and writes the
// plaintext to dst. Chunks are authenticated before being written; version 2
// also verifies the final chunk-count marker and rejects trailing data, while
// version 1 is accepted only as a single chunk (multi-chunk v1 truncation is
// undetectable). ctx is checked before each chunk.
func decryptStreamToWriter(ctx context.Context, src io.Reader, key []byte, dst io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(key) != 32 {
		return fmt.Errorf("key must be 32 bytes, got %d", len(key))
	}
	src = &contextReader{ctx: ctx, reader: src}
	dst = &contextWriter{ctx: ctx, writer: dst}
	header := make([]byte, 4+1+NonceSize)
	if _, err := io.ReadFull(src, header); err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	if string(header[:4]) != streamMagic {
		return fmt.Errorf("bad magic")
	}
	version := header[4]
	if version != streamVersion1 && version != streamVersion {
		return fmt.Errorf("unsupported stream format version: %d", version)
	}
	if version == streamVersion1 {
		// Audit finding (MEB1 v1 residual): version 1 ends at EOF with no
		// authenticated final marker, so a multi-chunk v1 object truncated
		// to exactly a chunk boundary is byte-identical to a legitimate
		// shorter v1 object — the truncation is undetectable. Warn loudly on
		// EVERY v1 restore, and refuse v1 outright when the operator has
		// disabled legacy restores.
		log.Printf("SECURITY WARNING: restoring legacy MEB1 v1 backup object: the v1 format has no authenticated end marker, so truncation at a chunk boundary is undetectable; verify the restored data carefully and re-encrypt old backups in the current format")
		if !AcceptLegacyV1 {
			return fmt.Errorf("version 1 stream refused: legacy v1 restores are disabled (accept_legacy_v1 is false; set [backup] accept_legacy_v1 = true in config.toml or unset MENTIS_BACKUP_ACCEPT_LEGACY_V1 to allow them)")
		}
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
			if version == streamVersion1 {
				if chunkIdx == 0 {
					// A header-only v1 object is indistinguishable from a v2
					// object truncated and downgraded to v1. Real backup payloads
					// are never empty, so reject this ambiguous legacy shape.
					return fmt.Errorf("empty version 1 stream: %w", io.ErrUnexpectedEOF)
				}
				// A single-chunk version 1 object is complete at EOF; retain
				// its historical behavior for backward-compatible restores.
				return nil
			}
			return fmt.Errorf("read final marker after chunk %d: %w", chunkIdx, io.ErrUnexpectedEOF)
		}
		if err != nil {
			return fmt.Errorf("read chunk %d len: %w", chunkIdx, err)
		}
		if version == streamVersion1 && chunkIdx > 0 {
			// Version 1 has no final chunk-count marker, so a multi-chunk v1
			// object cannot be distinguished from its own truncation: every
			// strict prefix ending on a chunk boundary would restore
			// "successfully" with the tail silently gone. Accept single-chunk
			// v1 objects only; larger legacy payloads must be re-encrypted in
			// the current format before they can be restored.
			return fmt.Errorf("multi-chunk version 1 stream refused after chunk %d: truncation is undetectable without a final marker", chunkIdx)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		plainLen := binary.BigEndian.Uint32(lenBuf)
		if plainLen > streamChunkSize {
			return fmt.Errorf("chunk %d exceeds max size: %d", chunkIdx, plainLen)
		}
		if version == streamVersion && plainLen == 0 {
			finalTag := make([]byte, aead.Overhead())
			if _, err := io.ReadFull(src, finalTag); err != nil {
				return fmt.Errorf("read final marker: %w", err)
			}
			if _, err := aead.Open(nil, chunkNonce(nonce, chunkIdx), finalTag, streamFinalAAD(chunkIdx)); err != nil {
				return fmt.Errorf("verify final marker after chunk %d: %w", chunkIdx, err)
			}
			var trailing [1]byte
			n, err := io.ReadFull(src, trailing[:])
			if n != 0 {
				return fmt.Errorf("trailing data after final marker")
			}
			if err != io.EOF {
				return fmt.Errorf("read after final marker: %w", err)
			}
			return ctx.Err()
		}
		cipherBuf := make([]byte, int(plainLen)+aead.Overhead())
		if _, err := io.ReadFull(src, cipherBuf); err != nil {
			return fmt.Errorf("read chunk %d ciphertext: %w", chunkIdx, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		plainBuf, err := aead.Open(nil, chunkNonce(nonce, chunkIdx), cipherBuf, streamChunkAAD(version, chunkIdx))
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
