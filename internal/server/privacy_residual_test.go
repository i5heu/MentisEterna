package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/internal/searchindex"
)

// Regression tests for the residual privacy findings: ingest OCR/STT task
// guards, recipe ingredient classification filtering, the auto-tag knownTags
// vocabulary leak, and ancestor titles in embeddings.

// insertPrivateFileWithRef inserts a note (optionally high_private), a file
// row, and a files_refs edge from the note to the file.
func insertPrivateFileWithRef(t *testing.T, s *Server, highPrivate bool) (noteID, fileID int64) {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO notes (title, type, high_private) VALUES ('n', 'standard', ?)`, map[bool]int{true: 1, false: 0}[highPrivate])
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, _ = res.LastInsertId()
	res, err = s.db.Exec(`INSERT INTO files (storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce)
		VALUES (?, 'a.wav', 'audio/wav', 100, 'sha', x'00', x'00')`, "key-"+strings.TrimSpace(strings.ReplaceAll(t.Name(), "/", "-")))
	if err != nil {
		t.Fatalf("insert file: %v", err)
	}
	fileID, _ = res.LastInsertId()
	if _, err := s.db.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, noteID, fileID); err != nil {
		t.Fatalf("insert file ref: %v", err)
	}
	return noteID, fileID
}

// The ingest STT task must skip a private-referenced file when the STT
// endpoint is remote — before any media work or network I/O.
func TestIngestSTTToNoteTaskSkipsPrivateFileRemoteEndpoint(t *testing.T) {
	s, d := newTestServerWithMedia(t)
	s.sttClient = llm.NewSTTClient("https://api.example.com/v1", "m", "")
	noteID, fileID := insertPrivateFileWithRef(t, s, true)

	payload, _ := json.Marshal(map[string]any{"file_id": fileID, "note_id": noteID})
	res, err := s.ingestSTTToNoteTask(context.Background(), &jobs.RunContext{DB: d.DB, Payload: payload})
	if err != nil {
		t.Fatalf("ingestSTTToNoteTask: %v", err)
	}
	if !strings.Contains(res, "Skipped STT") {
		t.Fatalf("expected a skip result, got %q", res)
	}
}

// The ingest OCR task must skip a private-referenced file when the OCR
// endpoint is remote.
func TestIngestOCRToNoteTaskSkipsPrivateFileRemoteEndpoint(t *testing.T) {
	s, d := newTestServerWithMedia(t)
	s.ocrClient = llm.NewOCRClient("https://api.example.com/v1", "m")
	noteID, fileID := insertPrivateFileWithRef(t, s, true)

	payload, _ := json.Marshal(map[string]any{"file_id": fileID, "note_id": noteID})
	res, err := s.ingestOCRToNoteTask(context.Background(), &jobs.RunContext{DB: d.DB, Payload: payload})
	if err != nil {
		t.Fatalf("ingestOCRToNoteTask: %v", err)
	}
	if !strings.Contains(res, "Skipped OCR") {
		t.Fatalf("expected a skip result, got %q", res)
	}
}

// Local clients are not blocked: the guard passes and the task proceeds into
// the media layer (which then fails on the missing store object — a
// non-skip outcome that proves the guard did not fire).
func TestIngestTasksLocalClientNotBlocked(t *testing.T) {
	s, d := newTestServerWithMedia(t)
	noteID, fileID := insertPrivateFileWithRef(t, s, true)
	ctx := context.Background()

	if s.fileContentBlockedFromClient(ctx, d.DB, fileID, mockSTT{}) {
		t.Fatal("mock (local) STT client must not be blocked")
	}
	s.sttClient = mockSTT{text: "hello"}
	payload, _ := json.Marshal(map[string]any{"file_id": fileID, "note_id": noteID})
	res, err := s.ingestSTTToNoteTask(ctx, &jobs.RunContext{DB: d.DB, Payload: payload})
	if err == nil && strings.Contains(res, "Skipped") {
		t.Fatalf("local client must not be skipped, got %q", res)
	}
}

// Recipe ingredient classification filters high_private notes out of the
// batch when the endpoint is remote; local clients keep the full list.
func TestFilterPrivateRecipeNotes(t *testing.T) {
	s := newTestServer(t)
	ctx := context.Background()
	privateID := privacyInsertNote(t, s, "private", "body", 1)
	publicID := privacyInsertNote(t, s, "public", "body", 0)
	ids := []int64{privateID, publicID}

	kept := s.filterPrivateRecipeNotes(ctx, s.db.DB, ids, remoteChatClient())
	if len(kept) != 1 || kept[0] != publicID {
		t.Fatalf("remote client: kept = %v, want only the public note %d", kept, publicID)
	}
	kept = s.filterPrivateRecipeNotes(ctx, s.db.DB, ids, struct{}{})
	if len(kept) != 2 {
		t.Fatalf("local client: kept = %v, want both notes", kept)
	}
}

// The classify_recipe_ingredients job skips entirely when every listed note
// is high_private and the endpoint is remote (no LLM call happens).
func TestClassifyRecipeIngredientsTaskSkipsAllPrivateRemote(t *testing.T) {
	s := newTestServer(t)
	s.llm = llm.NewEmbeddingClient()
	s.llm.(*llm.EmbeddingClient).BaseURL = "https://api.example.com/v1"
	privateID := privacyInsertNote(t, s, "private", "body", 1)

	payload, _ := json.Marshal(map[string]any{"note_ids": []int64{privateID}})
	res, err := s.classifyRecipeIngredientsTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload})
	if err != nil {
		t.Fatalf("classifyRecipeIngredientsTask: %v", err)
	}
	if !strings.Contains(res, "Skipped") {
		t.Fatalf("expected a skip result, got %q", res)
	}
}

// The auto-tag knownTags vocabulary must not leak tag names used only by
// high_private notes when the auto-tag endpoint is remote; tags shared with
// non-private notes stay, and local endpoints keep the full vocabulary.
func TestLoadAllKnownTagsForClientExcludesPrivateOnlyTags(t *testing.T) {
	s := newTestServer(t)
	ctx := context.Background()
	privateID := privacyInsertNote(t, s, "private", "body", 1)
	publicID := privacyInsertNote(t, s, "public", "body", 0)

	tagID := func(name string) int64 {
		res, err := s.db.Exec(`INSERT INTO tags (name) VALUES (?)`, name)
		if err != nil {
			t.Fatalf("insert tag %q: %v", name, err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	ref := func(table string, noteID, tagID int64) {
		if _, err := s.db.Exec(`INSERT INTO `+table+` (note_id, tag_id) VALUES (?, ?)`, noteID, tagID); err != nil {
			t.Fatalf("insert %s ref: %v", table, err)
		}
	}
	privOnly := tagID("private-only-tag")
	pubOnly := tagID("public-only-tag")
	shared := tagID("shared-tag")
	privAuto := tagID("private-auto-tag")
	ref("tags_refs", privateID, privOnly)
	ref("tags_refs", publicID, pubOnly)
	ref("tags_refs", privateID, shared)
	ref("tags_refs", publicID, shared)
	ref("auto_tags_refs", privateID, privAuto)

	remote, err := loadAllKnownTagsForClient(ctx, s.db.DB, remoteChatClient())
	if err != nil {
		t.Fatalf("remote load: %v", err)
	}
	joined := strings.Join(remote, ",")
	if strings.Contains(joined, "private-only-tag") || strings.Contains(joined, "private-auto-tag") {
		t.Fatalf("remote vocabulary leaks private-only tags: %v", remote)
	}
	if !strings.Contains(joined, "public-only-tag") || !strings.Contains(joined, "shared-tag") {
		t.Fatalf("remote vocabulary must keep public and shared tags: %v", remote)
	}

	local, err := loadAllKnownTagsForClient(ctx, s.db.DB, struct{}{})
	if err != nil {
		t.Fatalf("local load: %v", err)
	}
	if len(local) != 4 {
		t.Fatalf("local vocabulary = %v, want all 4 tags", local)
	}
}

// Ancestor titles: with a remote embedding endpoint, a high_private parent's
// title is absent from a public child's document text; with a local endpoint
// it is present (nil filter).
func TestAncestorFilterForEmbeddingRemoteVsLocal(t *testing.T) {
	s := newTestServer(t)
	ctx := context.Background()

	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('Root', 'standard')`)
	if err != nil {
		t.Fatalf("insert root: %v", err)
	}
	rootID, _ := res.LastInsertId()
	res, err = s.db.Exec(`INSERT INTO notes (title, type, parent_id, high_private) VALUES ('SecretParentTitle', 'standard', ?, 1)`, rootID)
	if err != nil {
		t.Fatalf("insert parent: %v", err)
	}
	parentID, _ := res.LastInsertId()
	res, err = s.db.Exec(`INSERT INTO notes (title, type, parent_id) VALUES ('Child', 'standard', ?)`, parentID)
	if err != nil {
		t.Fatalf("insert child: %v", err)
	}
	childID, _ := res.LastInsertId()

	// Remote endpoint: the filter omits the private ancestor's title.
	s.llm = llm.NewEmbeddingClient()
	s.llm.(*llm.EmbeddingClient).BaseURL = "https://api.example.com/v1"
	filter := s.ancestorFilterForEmbedding(ctx, s.db.DB)
	if filter == nil {
		t.Fatal("remote endpoint must produce a non-nil ancestor filter")
	}
	doc, err := searchindex.LoadDocumentContextFiltered(ctx, s.db.DB, childID, filter)
	if err != nil {
		t.Fatalf("load filtered: %v", err)
	}
	if got := doc.SearchPathText(); strings.Contains(got, "SecretParentTitle") {
		t.Fatalf("remote document path = %q, private ancestor title must be absent", got)
	} else if !strings.Contains(got, "Root") || !strings.Contains(got, "Child") {
		t.Fatalf("remote document path = %q, want Root and Child", got)
	}

	// Local endpoint: nil filter, full chain (historical behavior).
	s.llm = newMockEmbedder()
	if filter := s.ancestorFilterForEmbedding(ctx, s.db.DB); filter != nil {
		t.Fatal("local endpoint must produce a nil ancestor filter")
	}
	doc, err = searchindex.LoadDocumentContextFiltered(ctx, s.db.DB, childID, nil)
	if err != nil {
		t.Fatalf("load unfiltered: %v", err)
	}
	if got := doc.SearchPathText(); !strings.Contains(got, "SecretParentTitle") {
		t.Fatalf("local document path = %q, want the parent title present", got)
	}
}
