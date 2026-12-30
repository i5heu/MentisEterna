package main

import (
	"archive/tar"
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for the backup object-substitution detection (audit M10 residual):
// the MEB1 AAD binds label+version+chunk index but not the object key, so a
// malicious endpoint can serve an older valid object for a requested key.
// The restore tool binds the requested key's embedded timestamp to the
// restored manifest's created_at and fails loudly on any disagreement.
// Helpers carry the covsub_ prefix.

// covsubBuildBundle crafts an encrypted bundle whose manifest created_at is
// caller-chosen (covrsBuildBundle pins one fixed timestamp).
func covsubBuildBundle(t *testing.T, dbBytes []byte, createdAt string) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString(covrsBundleMagic)
	tw := tar.NewWriter(&buf)
	manifest := fmt.Sprintf(`{"version":1,"created_at":%q,"db_path":"db.sqlite3","media":[]}`, createdAt)
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(manifest))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(manifest)); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "db.sqlite3", Mode: 0o600, Size: int64(len(dbBytes))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(dbBytes); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return covrsEncrypt(t, buf.Bytes())
}

func TestCovsubObjectIdentityCheck(t *testing.T) {
	cases := map[string]struct {
		// key is the requested object key; createdAt is the manifest
		// timestamp of the object the endpoint actually served.
		key       string
		createdAt string
		wantCode  int
		wantErr   string
	}{
		// A matching key and manifest is the legitimate case: same backup
		// run wrote both timestamps.
		"matching key and manifest succeeds": {
			key:       "backups/mentis-2026-05-12T03-00-00.bundle.enc",
			createdAt: "2026-05-12T03:00:00Z",
			wantCode:  0,
		},
		// Small skew stays inside the tolerance: the key is written at
		// upload time, after the manifest was built.
		"skew within tolerance succeeds": {
			key:       "backups/mentis-2026-05-12T03-30-00.bundle.enc",
			createdAt: "2026-05-12T03:00:00Z",
			wantCode:  0,
		},
		// The substitution vector: the endpoint answers a request for the
		// 2026-05-12 backup with the (valid, correctly encrypted) 2020
		// object. Per-chunk tags all verify; only the key/manifest binding
		// catches it.
		"older object served for requested key fails loudly": {
			key:       "backups/mentis-2026-05-12T03-00-00.bundle.enc",
			createdAt: "2020-01-01T00:00:00Z",
			wantCode:  1,
			wantErr:   "MISMATCH",
		},
		// The reverse substitution: a newer object served for an older key.
		"newer object served for requested key fails loudly": {
			key:       "backups/mentis-2020-01-01T00-00-00.bundle.enc",
			createdAt: "2026-05-12T03:00:00Z",
			wantCode:  1,
			wantErr:   "MISMATCH",
		},
		// A key outside the backup naming scheme cannot be bound to the
		// manifest; accepting it would leave the substitution door open.
		"unparseable key with manifest timestamp fails": {
			key:       "remote-key",
			createdAt: "2026-05-12T03:00:00Z",
			wantCode:  1,
			wantErr:   "identity check",
		},
		// A hostile manifest with a garbage created_at must not slip past
		// the binding either.
		"unparseable manifest created_at fails": {
			key:       "backups/mentis-2026-05-12T03-00-00.bundle.enc",
			createdAt: "not-a-timestamp",
			wantCode:  1,
			wantErr:   "identity check",
		},
	}
	for name, tc := range cases {
		// Map iteration order is randomized on purpose: each case is
		// independent and no case may rely on another case's side effects.
		t.Run(name, func(t *testing.T) {
			env := covrsNewEnv(t)
			env.store.getData = covsubBuildBundle(t, covrsDBBytes(t), tc.createdAt)
			outputPath := filepath.Join(t.TempDir(), "restored.db")
			if code := runRestore([]string{tc.key, outputPath}, env.deps); code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d (stderr: %q)", code, tc.wantCode, env.stderr.String())
			}
			if tc.wantErr != "" && !strings.Contains(env.stderr.String(), tc.wantErr) {
				t.Fatalf("stderr = %q, want it to contain %q", env.stderr.String(), tc.wantErr)
			}
		})
	}
}

func TestCovsubLegacyPayloadSkipsIdentityCheck(t *testing.T) {
	// Legacy bare-database payloads carry no manifest created_at, so there
	// is nothing to bind the key to; they must keep restoring under any key
	// (backward compatibility), unlike bundle payloads.
	env := covrsNewEnv(t)
	env.store.getData = covrsEncrypt(t, covrsDBBytes(t))
	outputPath := filepath.Join(t.TempDir(), "restored.db")
	if code := runRestore([]string{"remote-key", outputPath}, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, env.stderr.String())
	}
}
