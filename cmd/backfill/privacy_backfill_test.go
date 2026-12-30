package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/internal/searchindex"
)

// Regression tests for the backfill privacy guard: with a remote embedding
// endpoint, high_private notes are skipped (and counted in the log) unless
// --include-private is passed; local/loopback endpoints embed everything.

// bfEndpointEmbedder is an llm.Embedder that exposes its endpoint base URL,
// so llm.ClientEndpointIsRemote can classify it (remote vs local).
type bfEndpointEmbedder struct{ baseURL string }

func (e *bfEndpointEmbedder) GenerateEmbedding(text string) ([]float64, error) {
	return make([]float64, 2560), nil
}
func (e *bfEndpointEmbedder) EndpointBaseURL() string { return e.baseURL }

// bfPrivacyEnv builds a backfill environment that does not depend on the
// vec0 extension: VSS is stubbed available and the document load / index
// write are fakes recording which notes got indexed.
func bfPrivacyEnv(t *testing.T, baseURL string) (*covbfEnv, map[int64]bool) {
	t.Helper()
	env := covbfNewEnv(t)
	indexed := map[int64]bool{}
	env.deps.vssAvailable = func(d *db.DB) bool { return true }
	env.deps.newEmbedder = func() llm.Embedder { return &bfEndpointEmbedder{baseURL: baseURL} }
	env.deps.loadDocument = func(_ context.Context, _ *sql.DB, noteID int64) (searchindex.Document, error) {
		return searchindex.Document{NoteID: noteID, Title: "t"}, nil
	}
	env.deps.replaceIndex = func(_ context.Context, _ *sql.DB, _ llm.Embedder, doc searchindex.Document) (int, error) {
		indexed[doc.NoteID] = true
		return 1, nil
	}
	return env, indexed
}

func bfInsertPrivateNote(t *testing.T, d *db.DB, title string, highPrivate bool) int64 {
	t.Helper()
	id := covbfInsertNote(t, d, title, "body")
	if highPrivate {
		if _, err := d.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, id); err != nil {
			t.Fatalf("flag note: %v", err)
		}
	}
	return id
}

// A remote embedding endpoint must not receive high_private note content:
// private notes are skipped, public notes are indexed, and the skip is
// logged with the count.
func TestBackfillRemoteEndpointSkipsHighPrivateNotes(t *testing.T) {
	env, indexed := bfPrivacyEnv(t, "https://api.example.com/v1")
	publicID := bfInsertPrivateNote(t, env.db, "Public", false)
	privateID := bfInsertPrivateNote(t, env.db, "Private", true)

	if code := runBackfill(context.Background(), nil, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
	}
	if !indexed[publicID] {
		t.Fatal("public note must be indexed")
	}
	if indexed[privateID] {
		t.Fatal("high_private note must NOT be indexed with a remote endpoint")
	}
	if !env.log.contains("skipping 1 high_private note") {
		t.Fatalf("expected the skipped-count log, got %v", env.log.messages)
	}
}

// A loopback (local trust zone) endpoint keeps embedding everything,
// including high_private notes — matching the server guard's semantics.
func TestBackfillLoopbackEndpointEmbedsEverything(t *testing.T) {
	env, indexed := bfPrivacyEnv(t, "http://127.0.0.1:8080/v1")
	publicID := bfInsertPrivateNote(t, env.db, "Public", false)
	privateID := bfInsertPrivateNote(t, env.db, "Private", true)

	if code := runBackfill(context.Background(), nil, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
	}
	if !indexed[publicID] || !indexed[privateID] {
		t.Fatalf("local endpoint must index every note, indexed: %v", indexed)
	}
	if env.log.contains("skipping") {
		t.Fatalf("no skip log expected for a local endpoint, got %v", env.log.messages)
	}
}

// --include-private explicitly overrides the remote-endpoint skip (the
// operator accepts that private content leaves the machine).
func TestBackfillIncludePrivateFlagOverrides(t *testing.T) {
	env, indexed := bfPrivacyEnv(t, "https://api.example.com/v1")
	privateID := bfInsertPrivateNote(t, env.db, "Private", true)

	if code := runBackfill(context.Background(), []string{"--include-private"}, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
	}
	if !indexed[privateID] {
		t.Fatal("--include-private must embed high_private notes even with a remote endpoint")
	}
	if env.log.contains("skipping") {
		t.Fatalf("no skip log expected with --include-private, got %v", env.log.messages)
	}
}

// When every remaining unindexed note is private and the endpoint is remote,
// the run reports the privacy skip instead of the generic nothing-to-do
// message.
func TestBackfillRemoteEndpointAllPrivateReportsSkip(t *testing.T) {
	env, indexed := bfPrivacyEnv(t, "https://api.example.com/v1")
	bfInsertPrivateNote(t, env.db, "Private", true)

	if code := runBackfill(context.Background(), nil, env.deps); code != 0 {
		t.Fatalf("exit code = %d, want 0 (log: %v)", code, env.log.messages)
	}
	if len(indexed) != 0 {
		t.Fatalf("nothing must be indexed, got %v", indexed)
	}
	out := env.stdout.String()
	if !strings.Contains(out, "high_private") {
		t.Fatalf("expected the privacy-aware nothing-to-do message, got %q", out)
	}
	if strings.Contains(out, "All notes already have search embeddings") {
		t.Fatalf("generic message must not misreport a privacy skip, got %q", out)
	}
}
