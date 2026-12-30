package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
)

// remoteChatClient returns a real ChatClient whose endpoint is remote. The
// privacy guards fire before any HTTP request, so no network I/O happens.
func remoteChatClient() *llm.ChatClient {
	return llm.NewChatClient("https://api.example.com/v1", "test-model")
}

func privacyInsertNote(t *testing.T, s *Server, title, body string, highPrivate int) int64 {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO notes (title, type, high_private) VALUES (?, 'standard', ?)`, title, highPrivate)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	id, _ := res.LastInsertId()
	if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, id, body); err != nil {
		t.Fatalf("insert body: %v", err)
	}
	return id
}

// Regression (security H-3): a high_private note's content must not reach a
// remote LLM endpoint through the auxiliary jobs (title, auto-tags,
// subtasks, embeddings). Local/LAN endpoints stay unaffected.
func TestPrivacyGuardNoteContentBlockedFromClient(t *testing.T) {
	s := newTestServer(t)
	ctx := context.Background()

	privateID := privacyInsertNote(t, s, "private", "secret body", 1)
	normalID := privacyInsertNote(t, s, "normal", "public body", 0)
	remote := remoteChatClient()
	local := llm.NewChatClient("http://127.0.0.1:8080/v1", "m")

	if !s.noteContentBlockedFromClient(ctx, s.db.DB, privateID, remote) {
		t.Error("high_private note + remote client must be blocked")
	}
	if s.noteContentBlockedFromClient(ctx, s.db.DB, privateID, local) {
		t.Error("high_private note + local client must NOT be blocked (flag guards remote egress only)")
	}
	if s.noteContentBlockedFromClient(ctx, s.db.DB, normalID, remote) {
		t.Error("normal note + remote client must NOT be blocked")
	}
	if s.noteContentBlockedFromClient(ctx, s.db.DB, 999999, remote) {
		t.Error("missing note must not be blocked (callers handle missing separately)")
	}
	// Mocks (no endpoint exposure) are treated as local.
	if s.noteContentBlockedFromClient(ctx, s.db.DB, privateID, struct{}{}) {
		t.Error("non-exposing client must be treated as local")
	}
}

// The title job must skip high_private notes when the title endpoint is
// remote — and must not call the model at all.
func TestPrivacyGuardGenerateTitleTaskSkipsPrivateNoteRemoteEndpoint(t *testing.T) {
	s := newTestServer(t)
	s.titleClient = remoteChatClient()
	noteID := privacyInsertNote(t, s, "Untitled", "TOP-SECRET-BODY-MARKER", 1)

	payload, _ := json.Marshal(map[string]any{"note_id": noteID})
	res, err := s.generateTitleTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
	if err != nil {
		t.Fatalf("generateTitleTask: %v", err)
	}
	if !strings.Contains(res, "Skipped") || !strings.Contains(res, "high_private") {
		t.Fatalf("expected skip result, got %q", res)
	}
	// The title must be untouched (no model call happened — a real remote
	// client would have failed the task with a network error otherwise).
	var title string
	if err := s.db.QueryRow(`SELECT title FROM notes WHERE id = ?`, noteID).Scan(&title); err != nil {
		t.Fatalf("load title: %v", err)
	}
	if title != "Untitled" {
		t.Fatalf("title changed to %q — the model must not have run", title)
	}
}

// The title task loads the body from the DB (payload carries only note_id),
// so note content no longer sits in job_runs / the jobs API / log previews.
func TestPrivacyGuardGenerateTitleTaskLoadsBodyFromDB(t *testing.T) {
	s := newTestServer(t)
	var seenBody string
	s.titleClient = covinfraGeneratorFunc(func(body string) (string, error) {
		seenBody = body
		return "Generated Title", nil
	})
	noteID := privacyInsertNote(t, s, "Untitled", "body-from-database", 0)

	// Payload WITHOUT a body field — the old format embedded the full body.
	payload, _ := json.Marshal(map[string]any{"note_id": noteID})
	res, err := s.generateTitleTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
	if err != nil {
		t.Fatalf("generateTitleTask: %v", err)
	}
	if !strings.Contains(res, "Generated title") {
		t.Fatalf("expected generation, got %q", res)
	}
	if seenBody != "body-from-database" {
		t.Fatalf("model saw %q, want the body loaded from the DB", seenBody)
	}
	var title string
	if err := s.db.QueryRow(`SELECT title FROM notes WHERE id = ?`, noteID).Scan(&title); err != nil {
		t.Fatalf("load title: %v", err)
	}
	if title != "Generated Title" {
		t.Fatalf("title = %q", title)
	}
}

// The auto-tags helper refuses high_private notes on remote endpoints.
func TestPrivacyGuardAutoTagsSkipPrivateNoteRemoteEndpoint(t *testing.T) {
	s := newTestServer(t)
	s.autoTagger = remoteChatClient()
	noteID := privacyInsertNote(t, s, "private", "secret", 1)

	_, err := s.generateAndPersistAutoTags(context.Background(), s.db.DB, noteID)
	if err != errPrivateNoteRemoteEndpoint {
		t.Fatalf("err = %v, want errPrivateNoteRemoteEndpoint", err)
	}
}

// The embedding task skips high_private notes on remote embedders.
func TestPrivacyGuardSyncEmbeddingTaskSkipsPrivateNoteRemoteEndpoint(t *testing.T) {
	s := newTestServer(t)
	s.llm = llm.NewEmbeddingClient()
	// Point the embedder at a remote endpoint without any network I/O: the
	// guard fires before the first request.
	s.llm.(*llm.EmbeddingClient).BaseURL = "https://api.example.com/v1"
	noteID := privacyInsertNote(t, s, "private", "secret", 1)

	payload, _ := json.Marshal(map[string]any{"note_id": noteID})
	res, err := s.syncEmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
	if err != nil {
		t.Fatalf("syncEmbeddingTask: %v", err)
	}
	if !strings.Contains(res, "Skipped") {
		t.Fatalf("expected skip result, got %q", res)
	}
}
