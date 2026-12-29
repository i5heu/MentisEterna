package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
)

func TestSearchContentResultsBodyLifecycle(t *testing.T) {
	s := newTestServer(t)
	note := helperCreateNoteRaw(t, s, `{"title":"Body note","body":"initial body"}`)

	results, err := s.searchContentResults("initial", nil, nil, 10)
	if err != nil {
		t.Fatalf("search initial body: %v", err)
	}
	if !contentResultHas(results, note.ID) {
		t.Fatalf("initial body not found: %v", covnotesResultIDs(results))
	}

	if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, 'latest needle')`, note.ID); err != nil {
		t.Fatal(err)
	}
	results, err = s.searchContentResults("initial", nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if contentResultHas(results, note.ID) {
		t.Fatalf("stale body still found: %v", covnotesResultIDs(results))
	}
	results, err = s.searchContentResults("latest", nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !contentResultHas(results, note.ID) {
		t.Fatalf("latest body not found: %v", covnotesResultIDs(results))
	}

	if _, err := s.db.Exec(`DELETE FROM notes WHERE id = ?`, note.ID); err != nil {
		t.Fatal(err)
	}
	results, err = s.searchContentResults("latest", nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if contentResultHas(results, note.ID) {
		t.Fatalf("deleted note still found: %v", covnotesResultIDs(results))
	}
}

func TestSearchContentResultsAttachments(t *testing.T) {
	s := newTestServer(t)
	standard := helperCreateNoteRaw(t, s, `{"title":"Standard","body":"b"}`)
	recipe := helperCreateNoteRaw(t, s, `{"title":"Recipe","body":"b"}`)
	if _, err := s.db.Exec(`UPDATE notes SET type = 'recipe' WHERE id = ?`, recipe.ID); err != nil {
		t.Fatal(err)
	}

	sharedFile := covnotesInsertFileRow(t, s, standard.ID, "shared-ocr")
	if _, err := s.db.Exec(`INSERT INTO files_ocr (file_id, ocr_text, model) VALUES (?, 'ocrneedle', 'test')`, sharedFile); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, recipe.ID, sharedFile); err != nil {
		t.Fatal(err)
	}

	results, err := s.searchContentResults("ocrneedle", nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !contentResultHas(results, standard.ID) || !contentResultHas(results, recipe.ID) {
		t.Fatalf("shared attachment did not map to both notes: %v", covnotesResultIDs(results))
	}
	results, err = s.searchContentResults("ocrneedle", []string{"recipe"}, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].ID != recipe.ID {
		t.Fatalf("type-filtered attachment results = %v, want only recipe %d", covnotesResultIDs(results), recipe.ID)
	}

	sttFile := covnotesInsertFileRow(t, s, recipe.ID, "recipe-stt")
	if _, err := s.db.Exec(`INSERT INTO files_stt (file_id, stt_text, model) VALUES (?, 'transcriptneedle', 'test')`, sttFile); err != nil {
		t.Fatal(err)
	}
	results, err = s.searchContentResults("transcriptneedle", []string{"recipe"}, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !contentResultHas(results, recipe.ID) {
		t.Fatalf("STT attachment not found: %v", covnotesResultIDs(results))
	}
	results, err = s.searchContentResults("transcriptneedle", []string{"standard"}, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if contentResultHas(results, recipe.ID) {
		t.Fatalf("recipe STT hit leaked into standard filter: %v", covnotesResultIDs(results))
	}

	if _, err := s.db.Exec(`UPDATE files SET deleted_at = '2026-01-01T00:00:00.000Z' WHERE id = ?`, sharedFile); err != nil {
		t.Fatal(err)
	}
	results, err = s.searchContentResults("ocrneedle", nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("soft-deleted attachment still found: %v", covnotesResultIDs(results))
	}
}

func TestSearchStreamIncludesContentWithoutEmbedder(t *testing.T) {
	s := newTestServer(t)
	note := helperCreateNoteRaw(t, s, `{"title":"No title hit","body":"bodyneedle"}`)
	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q=bodyneedle&stream=1"))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	events := covnotesDecodeStream(t, w)
	found := false
	for _, event := range events {
		if event.Type == "section" && event.Section != nil && event.Section.Key == "content" {
			found = contentResultHas(event.Section.Results, note.ID)
		}
	}
	if !found {
		t.Fatalf("content section missing note %d: %+v", note.ID, events)
	}
}

func TestSearchNotesNonStreamedIncludesExactContent(t *testing.T) {
	s := newTestServerWithEmbedder(t)
	note := helperCreateNoteSync(t, s, "Exact content", "unique body needle", nil)
	// Remove semantic vectors so this response can only come from exact FTS.
	if _, err := s.db.Exec(`DELETE FROM vss_note_search WHERE rowid IN (SELECT id FROM note_search_chunks WHERE note_id = ?)`, note.ID); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q=unique+body+needle"))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	results := covnotesDecodeResults(t, w)
	if !contentResultHas(results, note.ID) {
		t.Fatalf("exact-only note missing from non-streamed results: %v", covnotesResultIDs(results))
	}
}

func TestPlainTextExtractionFeedsAttachmentSemanticIndex(t *testing.T) {
	s := newTestServerWithEmbedder(t)
	svc := covnotesWireMedia(t, s)
	note := helperCreateNoteRaw(t, s, `{"title":"Text attachment","body":"b"}`)
	const text = "semantic attachment needle"
	rec, _, err := svc.CreateAttachment(context.Background(), note.ID, "notes.txt", "text/plain", strings.NewReader(text))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	result, err := s.ocrFileTask(context.Background(), &jobs.RunContext{
		DB: s.db.DB, Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, rec.ID)),
	})
	if err != nil {
		t.Fatalf("ocrFileTask: %v", err)
	}
	if strings.Contains(result, "completed with error") {
		t.Fatalf("extraction failed: %s", result)
	}
	payload, err := json.Marshal(map[string]any{"file_id": rec.ID, "ocr_text": text})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.syncOCREmbeddingTask(context.Background(), &jobs.RunContext{DB: s.db.DB, Payload: payload}); err != nil {
		t.Fatalf("syncOCREmbeddingTask: %v", err)
	}

	vec, err := s.llm.GenerateEmbedding(text)
	if err != nil {
		t.Fatal(err)
	}
	scores := map[int64]*noteSearchScore{}
	if err := s.mergeAttachmentSearchHits(scores, llm.EmbeddingToJSON(vec), "vss_files_ocr", "ocr_embedding", nil); err != nil {
		t.Fatalf("mergeAttachmentSearchHits: %v", err)
	}
	if scores[note.ID] == nil {
		t.Fatalf("extracted text did not produce a semantic hit for note %d", note.ID)
	}
}

func TestSearchContentResultsRanksBeforeLimiting(t *testing.T) {
	s := newTestServer(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var exactID int64
	for i := 0; i < 101; i++ {
		body := "needle filler"
		if i == 0 {
			body = "needle"
		}
		stamp := base.Add(time.Duration(i) * time.Minute).Format("2006-01-02T15:04:05.000Z")
		res, err := s.db.Exec(`INSERT INTO notes (title, created_at) VALUES (?, ?)`, fmt.Sprintf("note-%d", i), stamp)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		if i == 0 {
			exactID = id
		}
		if _, err := s.db.Exec(`INSERT INTO updates (note_id, body, created_at) VALUES (?, ?, ?)`, id, body, stamp); err != nil {
			t.Fatal(err)
		}
	}

	results, err := s.searchContentResults("needle", nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 10 {
		t.Fatalf("result count = %d, want final limit 10", len(results))
	}
	if results[0].ID != exactID {
		t.Fatalf("exact body match note %d did not rank first; results=%v", exactID, covnotesResultIDs(results))
	}
}

func TestSearchContentResultsAttachmentRanksBeforeLimiting(t *testing.T) {
	s := newTestServer(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var exactID int64
	for i := 0; i < 101; i++ {
		stamp := base.Add(time.Duration(i) * time.Minute).Format("2006-01-02T15:04:05.000Z")
		res, err := s.db.Exec(`INSERT INTO notes (title, created_at) VALUES (?, ?)`, fmt.Sprintf("attachment-note-%d", i), stamp)
		if err != nil {
			t.Fatal(err)
		}
		noteID, _ := res.LastInsertId()
		if i == 0 {
			exactID = noteID
		}
		if _, err := s.db.Exec(`INSERT INTO updates (note_id, body, created_at) VALUES (?, '', ?)`, noteID, stamp); err != nil {
			t.Fatal(err)
		}
		fileID := covnotesInsertFileRow(t, s, noteID, fmt.Sprintf("ranking-%d", i))
		text := "needle filler"
		if i == 0 {
			text = "needle"
		}
		if _, err := s.db.Exec(`INSERT INTO files_ocr (file_id, ocr_text, model) VALUES (?, ?, 'test')`, fileID, text); err != nil {
			t.Fatal(err)
		}
	}

	results, err := s.searchContentResults("needle", nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 10 {
		t.Fatalf("result count = %d, want final limit 10", len(results))
	}
	if results[0].ID != exactID {
		t.Fatalf("exact attachment match note %d did not rank first; results=%v", exactID, covnotesResultIDs(results))
	}
}

func contentResultHas(results []SearchResult, noteID int64) bool {
	for _, result := range results {
		if result.ID == noteID {
			return true
		}
	}
	return false
}
