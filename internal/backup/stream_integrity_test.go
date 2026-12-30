package backup

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"pgregory.net/rapid"
)

func encryptStreamVersionForTest(t *testing.T, version byte, plaintext, key []byte) []byte {
	t.Helper()
	var encrypted bytes.Buffer
	if err := encryptToWriterStreamVersion(context.Background(), bytes.NewReader(plaintext), &encrypted, key, version); err != nil {
		t.Fatalf("encrypt stream version %d: %v", version, err)
	}
	return encrypted.Bytes()
}

func drawStreamPlaintext(rt *rapid.T) []byte {
	plaintext := rapid.SliceOfN(rapid.Byte(), 0, 64*1024).Draw(rt, "plaintext suffix")
	if rapid.Bool().Draw(rt, "multi-chunk") {
		// Half of the generated cases cross the 4 MiB chunk boundary instead
		// of exercising only the single-chunk fast path.
		plaintext = append(bytes.Repeat([]byte{0xa5}, streamChunkSize), plaintext...)
	}
	return plaintext
}

func TestStreamVersion1GoldenFixture(t *testing.T) {
	// Independently generated with the historical v1 layout, fixed key
	// 0x42×32, base nonce 00..0b, and one GCM-sealed chunk with empty AAD.
	// Unlike a writer→reader round trip, this golden object cannot drift when
	// the current encoder changes.
	const fixtureHex = "4d45423101000102030405060708090a0b0000001f48bbffa9d85fb77ff8742a72f1ab6a1b55f2a20ec527e29972e04c48fb70b7d40fe36ba3900c990fbcc346e67c3e62"
	encrypted, err := hex.DecodeString(fixtureHex)
	if err != nil {
		t.Fatalf("decode golden fixture: %v", err)
	}
	var decrypted bytes.Buffer
	if err := decryptStreamToWriter(context.Background(), bytes.NewReader(encrypted), covbakTestKey(0x42), &decrypted); err != nil {
		t.Fatalf("decrypt golden v1 fixture: %v", err)
	}
	want := []byte("MentisEterna v1 golden\x00payload\n")
	if diff := cmp.Diff(want, decrypted.Bytes()); diff != "" {
		t.Errorf("golden v1 plaintext mismatch (-want +got):\n%s", diff)
	}
}

func TestStreamVersion1RemainsReadable(t *testing.T) {
	key := covbakTestKey(0x71)
	t.Run("single chunk", func(t *testing.T) {
		plaintext := bytes.Repeat([]byte("legacy-stream-"), 1000)
		encrypted := encryptStreamVersionForTest(t, streamVersion1, plaintext, key)
		var decrypted bytes.Buffer
		if err := decryptStreamToWriter(context.Background(), bytes.NewReader(encrypted), key, &decrypted); err != nil {
			t.Fatalf("decrypt v1: %v", err)
		}
		if diff := cmp.Diff(plaintext, decrypted.Bytes(), cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("v1 round trip mismatch (-want +got):\n%s", diff)
		}
	})
	t.Run("multiple chunks refused", func(t *testing.T) {
		// V1 has no final chunk-count marker, so a multi-chunk v1 object is
		// indistinguishable from its own truncation. Only single-chunk v1
		// objects remain restorable.
		plaintext := bytes.Repeat([]byte("legacy-stream-"), streamChunkSize/14+1)
		encrypted := encryptStreamVersionForTest(t, streamVersion1, plaintext, key)
		var decrypted bytes.Buffer
		err := decryptStreamToWriter(context.Background(), bytes.NewReader(encrypted), key, &decrypted)
		if err == nil {
			t.Fatal("multi-chunk v1 stream decrypted successfully")
		}
		if !strings.Contains(err.Error(), "multi-chunk version 1") {
			t.Errorf("multi-chunk v1 error = %v, want a multi-chunk refusal", err)
		}
	})
}

func TestStreamVersion1RejectsAmbiguousEmptyPayload(t *testing.T) {
	// A header-only v1 object could also be a downgraded, truncated v2 object.
	// Real backups always contain a bundle or SQLite payload, never zero bytes.
	encrypted := encryptStreamVersionForTest(t, streamVersion1, nil, covbakTestKey(0x76))
	var decrypted bytes.Buffer
	err := decryptStreamToWriter(context.Background(), bytes.NewReader(encrypted), covbakTestKey(0x76), &decrypted)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("empty v1 error = %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestStreamV2RejectsTruncationAtChunkBoundaries(t *testing.T) {
	key := covbakTestKey(0x72)
	plaintext := bytes.Repeat([]byte("x"), 2*streamChunkSize)
	valid := encryptStreamVersionForTest(t, streamVersion, plaintext, key)
	headerLen := 4 + 1 + NonceSize
	firstChunkEnd := headerLen + 4 + streamChunkSize + 16
	secondChunkEnd := firstChunkEnd + 4 + streamChunkSize + 16
	cases := map[string]struct {
		data    []byte
		wantErr error
		why     string
	}{
		// A header-only prefix must not decrypt as an empty backup.
		"header only": {data: valid[:headerLen], wantErr: io.ErrUnexpectedEOF, why: "missing payload and final marker were accepted"},
		// These are the former v1 blind spots: EOF exactly after either complete chunk.
		"after first chunk without final marker":  {data: valid[:firstChunkEnd], wantErr: io.ErrUnexpectedEOF, why: "first-chunk-boundary truncation was accepted"},
		"after second chunk without final marker": {data: valid[:secondChunkEnd], wantErr: io.ErrUnexpectedEOF, why: "second-chunk-boundary truncation was accepted"},
		// A partially written authentication tag must also fail closed.
		"partial final marker": {data: valid[:len(valid)-1], wantErr: io.ErrUnexpectedEOF, why: "partial final authentication tag was accepted"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var decrypted bytes.Buffer
			err := decryptStreamToWriter(context.Background(), bytes.NewReader(tc.data), key, &decrypted)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("decrypt error = %v, want %v: %s", err, tc.wantErr, tc.why)
			}
		})
	}
}

func TestStreamVersionTamperFailsClosed(t *testing.T) {
	key := covbakTestKey(0x75)
	plaintext := bytes.Repeat([]byte("version-bound-"), streamChunkSize/len("version-bound-")+1)
	headerLen := 4 + 1 + NonceSize
	firstChunkEnd := headerLen + 4 + streamChunkSize + 16

	v2 := encryptStreamVersionForTest(t, streamVersion, plaintext, key)
	downgraded := append([]byte{}, v2[:firstChunkEnd]...)
	downgraded[4] = streamVersion1 // delete the marker by downgrading at a chunk boundary

	v1 := encryptStreamVersionForTest(t, streamVersion1, plaintext, key)
	upgraded := append([]byte{}, v1...)
	upgraded[4] = streamVersion

	cases := map[string]struct {
		data []byte
		why  string
	}{
		// Flipping v2 to v1 must invalidate the data chunks themselves; otherwise
		// deleting the final marker would bypass the new truncation guarantee.
		"v2 downgraded to v1 at chunk boundary": {data: downgraded, why: "version downgrade bypassed chunk authentication"},
		// The reverse flip must not make a historical object look like v2.
		"v1 upgraded to v2": {data: upgraded, why: "version upgrade bypassed chunk authentication"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var decrypted bytes.Buffer
			if err := decryptStreamToWriter(context.Background(), bytes.NewReader(tc.data), key, &decrypted); err == nil {
				t.Fatalf("tampered stream decrypted successfully: %s", tc.why)
			}
		})
	}
}

func TestStreamV2RejectsTrailingData(t *testing.T) {
	key := covbakTestKey(0x73)
	valid := encryptStreamVersionForTest(t, streamVersion, []byte("payload"), key)
	withTrailing := append(append([]byte{}, valid...), 0)
	var decrypted bytes.Buffer
	// Appended bytes could otherwise smuggle a second payload past the final
	// marker while leaving every authenticated chunk untouched.
	if err := decryptStreamToWriter(context.Background(), bytes.NewReader(withTrailing), key, &decrypted); err == nil {
		t.Fatal("stream with trailing data decrypted successfully")
	}
}

func TestStreamV2RejectsEveryStrictPrefixProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Integrity invariant: every strict prefix of a valid v2 object is
		// incomplete and must fail authentication/framing, including prefixes
		// ending between chunks and prefixes whose version byte was downgraded.
		plaintext := drawStreamPlaintext(rt)
		key := covbakTestKey(0x74)
		var encrypted bytes.Buffer
		if err := EncryptToWriterStream(bytes.NewReader(plaintext), &encrypted, key); err != nil {
			rt.Fatalf("encrypt: %v", err)
		}
		data := append([]byte{}, encrypted.Bytes()...)
		downgrade := rapid.Bool().Draw(rt, "downgrade version")
		if downgrade {
			data[4] = streamVersion1
		}
		prefixLen := rapid.IntRange(0, len(data)-1).Draw(rt, "prefix length")
		var decrypted bytes.Buffer
		if err := decryptStreamToWriter(context.Background(), bytes.NewReader(data[:prefixLen]), key, &decrypted); err == nil {
			rt.Fatalf("strict prefix %d/%d (downgrade=%v) decrypted successfully", prefixLen, len(data), downgrade)
		}
	})
}
