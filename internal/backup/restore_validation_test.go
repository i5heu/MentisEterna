package backup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestRestorePayloadRejectsInvalidDatabaseWithoutReplacingOutput(t *testing.T) {
	validDBPath := covbakDBPath(t,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT NOT NULL)`,
		`INSERT INTO notes (id, title) VALUES (1, 'valid')`,
	)
	validDB, err := os.ReadFile(validDBPath)
	if err != nil {
		t.Fatalf("read valid db: %v", err)
	}
	cases := map[string]struct {
		payload []byte
		why     string
	}{
		// Empty input must not become an empty SQLite database at the destination.
		"empty legacy payload": {payload: nil, why: "empty payload was installed"},
		// Arbitrary bytes are not a recoverable database, even if nonempty.
		"garbage legacy payload": {payload: []byte("not a sqlite database"), why: "garbage payload was installed"},
		// A SQLite header alone is insufficient; the full integrity check must pass.
		"truncated legacy database": {payload: validDB[:len(validDB)/2], why: "truncated database was installed"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			outputPath := filepath.Join(t.TempDir(), "restored.db")
			old := []byte("existing output must survive")
			if err := os.WriteFile(outputPath, old, 0o600); err != nil {
				t.Fatalf("write old output: %v", err)
			}
			_, err := RestorePayload(context.Background(), bytes.NewReader(tc.payload), outputPath, newFakeBackupStore(), backupTestEndpoints())
			if err == nil {
				t.Fatalf("RestorePayload succeeded: %s", tc.why)
			}
			got, readErr := os.ReadFile(outputPath)
			if readErr != nil {
				t.Fatalf("read output: %v", readErr)
			}
			if diff := cmp.Diff(old, got); diff != "" {
				t.Errorf("invalid restore replaced output (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRestorePayloadValidatesMediaLessBundleBeforeRename(t *testing.T) {
	manifest := covbakManifestJSON(t, bundleManifest{Version: bundleVersion, DBPath: bundleDBPath})
	payload := covbakBundleBytes(t,
		covbakTarEntry{bundleManifestPath, manifest},
		covbakTarEntry{bundleDBPath, []byte("invalid bundled database")},
	)
	outputPath := filepath.Join(t.TempDir(), "restored.db")
	old := []byte("existing output must survive")
	if err := os.WriteFile(outputPath, old, 0o600); err != nil {
		t.Fatalf("write old output: %v", err)
	}

	// With no media entries, replica normalization returns early; the explicit
	// integrity check must still reject the bundled DB before atomic rename.
	_, err := RestorePayload(context.Background(), bytes.NewReader(payload), outputPath, newFakeBackupStore(), backupTestEndpoints())
	if err == nil {
		t.Fatal("media-less bundle with invalid DB restored successfully")
	}
	got, readErr := os.ReadFile(outputPath)
	if readErr != nil {
		t.Fatalf("read output: %v", readErr)
	}
	if diff := cmp.Diff(old, got); diff != "" {
		t.Errorf("invalid bundle replaced output (-want +got):\n%s", diff)
	}
}
