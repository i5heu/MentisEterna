package db

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for the vec0 runtime checksum verification (audit finding B.5
// residual): CI pins the committed lib/vec0.so digest, and the server now
// verifies the resolved extension against the same pin before loading it.

// covvecSha256File returns the hex sha256 of a file.
func covvecSha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestVerifyVecExtensionPinned(t *testing.T) {
	cases := map[string]struct {
		setup       func(t *testing.T) string // returns the dir to verify
		allowUnpin  bool
		wantErr     bool
		wantErrPart string
	}{
		// The audit vector: a tampered/swapped extension binary must be
		// refused by default — loading it would execute unverified native
		// code inside the server process.
		"tampered extension refused by default": {
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "vec0.so"), []byte("tampered-bytes"), 0o600); err != nil {
					t.Fatal(err)
				}
				return dir
			},
			wantErr:     true,
			wantErrPart: "does not match the pinned digest",
		},
		// The documented opt-in loads a self-built extension anyway.
		"tampered extension loaded with opt-in": {
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "vec0.so"), []byte("tampered-bytes"), 0o600); err != nil {
					t.Fatal(err)
				}
				return dir
			},
			allowUnpin: true,
			wantErr:    false,
		},
		// A directory without an extension is not an error: the load itself
		// fails and the caller keeps the graceful no-VSS fallback.
		"no extension file is not an error": {
			setup: func(t *testing.T) string {
				return t.TempDir()
			},
			wantErr: false,
		},
		// The committed blob must pass: this pins the constant to the real
		// lib/vec0.so so a repo update that changes the binary without
		// updating the pin fails here (and in CI's checksum step).
		"committed lib/vec0.so passes": {
			setup: func(t *testing.T) string {
				return filepath.Join("..", "..", "lib")
			},
			wantErr: false,
		},
	}
	for name, tc := range cases {
		// Map iteration order is randomized on purpose: no case may depend on
		// another case's filesystem layout.
		t.Run(name, func(t *testing.T) {
			dir := tc.setup(t)
			err := verifyVecExtensionPinned(dir, tc.allowUnpin)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrPart) {
					t.Fatalf("error = %v, want one containing %q", err, tc.wantErrPart)
				}
				return
			}
			if err != nil {
				t.Fatalf("verifyVecExtensionPinned(%q): %v", dir, err)
			}
		})
	}
}

func TestPinnedVec0SHA256MatchesCommittedBlob(t *testing.T) {
	// The constant must equal the digest of the committed lib/vec0.so — the
	// same digest CI checks — otherwise every load would be refused (or, if
	// the constant drifted to match a tampered blob, the pin would be
	// meaningless). The test binary runs with the package dir as CWD.
	got := covvecSha256File(t, filepath.Join("..", "..", "lib", "vec0.so"))
	if got != pinnedVec0SHA256 {
		t.Fatalf("lib/vec0.so sha256 = %s, pinned constant = %s; update the pin together with the binary", got, pinnedVec0SHA256)
	}
}
