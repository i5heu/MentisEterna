package backup

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for the MEB1 v1 residual (audit finding): version 1 has no
// authenticated end marker, so a multi-chunk v1 object truncated to exactly
// a chunk boundary is byte-identical to a legitimate single-chunk v1 object
// and the truncation is undetectable. The fix warns loudly on every v1
// restore and lets operators refuse v1 entirely via accept_legacy_v1.

// covv1CaptureLog redirects the package logger into a buffer for the
// duration of a test (the v1 warning is emitted through log.Printf).
func covv1CaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

// covv1SetAcceptLegacyV1 flips the package policy for a test and restores
// it afterwards, so the process-wide var cannot leak between tests.
func covv1SetAcceptLegacyV1(t *testing.T, v bool) {
	t.Helper()
	old := AcceptLegacyV1
	AcceptLegacyV1 = v
	t.Cleanup(func() { AcceptLegacyV1 = old })
}

func TestV1RestoreWarnsLoudly(t *testing.T) {
	// Any accepted v1 restore must leave a prominent warning: single-chunk
	// v1 objects are byte-identical to truncated multi-chunk ones, so the
	// operator must know the restore cannot prove completeness.
	covv1SetAcceptLegacyV1(t, true)
	logs := covv1CaptureLog(t)
	key := covbakTestKey(0x31)
	plaintext := bytes.Repeat([]byte("legacy-payload-"), 100)
	encrypted := encryptStreamVersionForTest(t, streamVersion1, plaintext, key)

	dst := filepath.Join(t.TempDir(), "decrypted.bin")
	if err := DecryptToPath(context.Background(), bytes.NewReader(encrypted), key, dst); err != nil {
		t.Fatalf("DecryptToPath v1: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, plaintext) {
		t.Fatalf("decrypted payload mismatch: err=%v", err)
	}
	if !strings.Contains(logs.String(), "MEB1 v1") || !strings.Contains(logs.String(), "truncation") {
		t.Fatalf("v1 restore emitted no prominent warning, log = %q", logs.String())
	}
}

func TestV2RestoreDoesNotWarn(t *testing.T) {
	// The warning is scoped to the legacy format; current-format restores
	// must stay quiet so operators actually notice the v1 warning.
	covv1SetAcceptLegacyV1(t, true)
	logs := covv1CaptureLog(t)
	key := covbakTestKey(0x32)
	plaintext := bytes.Repeat([]byte("current-payload-"), 100)
	encrypted := encryptStreamVersionForTest(t, streamVersion, plaintext, key)

	dst := filepath.Join(t.TempDir(), "decrypted.bin")
	if err := DecryptToPath(context.Background(), bytes.NewReader(encrypted), key, dst); err != nil {
		t.Fatalf("DecryptToPath v2: %v", err)
	}
	if strings.Contains(logs.String(), "MEB1 v1") {
		t.Fatalf("v2 restore emitted the legacy v1 warning: %q", logs.String())
	}
}

func TestAcceptLegacyV1FalseRefusesV1ButKeepsV2(t *testing.T) {
	// With accept_legacy_v1=false every v1 object is refused up front (not
	// just multi-chunk ones), while the current format keeps restoring.
	covv1SetAcceptLegacyV1(t, false)
	key := covbakTestKey(0x33)
	plaintext := bytes.Repeat([]byte("payload-"), 100)

	cases := map[string]struct {
		version   byte
		wantError string
	}{
		// Refusing only multi-chunk v1 would leave the single-chunk
		// truncation ambiguity open; the opt-out must refuse all v1.
		"single-chunk v1 refused": {version: streamVersion1, wantError: "accept_legacy_v1"},
		"v2 still restores":       {version: streamVersion, wantError: ""},
	}
	for name, tc := range cases {
		// Map iteration order is randomized on purpose: the policy var is
		// process-wide and no case may depend on another case having run.
		t.Run(name, func(t *testing.T) {
			encrypted := encryptStreamVersionForTest(t, tc.version, plaintext, key)
			dst := filepath.Join(t.TempDir(), "decrypted.bin")
			err := DecryptToPath(context.Background(), bytes.NewReader(encrypted), key, dst)
			if tc.wantError == "" {
				if err != nil {
					t.Fatalf("DecryptToPath: %v", err)
				}
				if got, rerr := os.ReadFile(dst); rerr != nil || !bytes.Equal(got, plaintext) {
					t.Fatalf("decrypted payload mismatch: err=%v", rerr)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("error = %v, want one containing %q", err, tc.wantError)
			}
		})
	}
}

func TestApplyConfigFileWiresAcceptLegacyV1(t *testing.T) {
	// The [backup] accept_legacy_v1 TOML key is the operator-facing config
	// surface for the v1 refusal; absent keys must leave the policy alone.
	covv1SetAcceptLegacyV1(t, true)

	dir := t.TempDir()
	offPath := filepath.Join(dir, "off.toml")
	if err := os.WriteFile(offPath, []byte("[backup]\naccept_legacy_v1 = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyConfigFile(offPath); err != nil {
		t.Fatalf("ApplyConfigFile: %v", err)
	}
	if AcceptLegacyV1 {
		t.Fatal("accept_legacy_v1 = false did not disable legacy v1 restores")
	}

	// A config without the key (or without a [backup] section) must not
	// reset the policy behind the operator's back.
	otherPath := filepath.Join(dir, "other.toml")
	if err := os.WriteFile(otherPath, []byte("[server]\naddr = \":8080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyConfigFile(otherPath); err != nil {
		t.Fatalf("ApplyConfigFile: %v", err)
	}
	if AcceptLegacyV1 {
		t.Fatal("a config without [backup] accept_legacy_v1 reset the policy")
	}

	onPath := filepath.Join(dir, "on.toml")
	if err := os.WriteFile(onPath, []byte("[backup]\naccept_legacy_v1 = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyConfigFile(onPath); err != nil {
		t.Fatalf("ApplyConfigFile: %v", err)
	}
	if !AcceptLegacyV1 {
		t.Fatal("accept_legacy_v1 = true did not re-enable legacy v1 restores")
	}
}

func TestParseBackupTimeExportedWrapper(t *testing.T) {
	// cmd/restore binds the requested key to the manifest through this
	// wrapper; pin its contract here (key format from backupObjectKey).
	cases := map[string]struct {
		key     string
		wantErr bool
	}{
		"bundle key parses":      {key: "backups/mentis-2026-05-12T03-00-00.bundle.enc", wantErr: false},
		"legacy key parses":      {key: "backups/mentis-2026-05-12T03-00-00.db.enc", wantErr: false},
		"foreign key refused":    {key: "remote-key", wantErr: true},
		"wrong prefix refused":   {key: "other/mentis-2026-05-12T03-00-00.bundle.enc", wantErr: true},
		"bad timestamp refused":  {key: "backups/mentis-not-a-time.bundle.enc", wantErr: true},
		"unknown suffix refused": {key: "backups/mentis-2026-05-12T03-00-00.tar.enc", wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tm, err := ParseBackupTime(tc.key)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseBackupTime(%q) = %v, want error", tc.key, tm)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseBackupTime(%q): %v", tc.key, err)
			}
			if tm.UTC().Format("2006-01-02T15-04-05") != "2026-05-12T03-00-00" {
				t.Fatalf("ParseBackupTime(%q) = %v, want 2026-05-12T03-00-00Z", tc.key, tm)
			}
		})
	}
}
