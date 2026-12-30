package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

func patchNoteContent(s *Server, id int64, payload string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/notes/%d", id), strings.NewReader(payload))
	w := httptest.NewRecorder()
	s.updateNoteContent(w, r)
	return w
}

func decodeContentDetail(t *testing.T, w *httptest.ResponseRecorder) NoteDetail {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("updateNoteContent: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var detail NoteDetail
	if err := json.NewDecoder(w.Body).Decode(&detail); err != nil {
		t.Fatalf("decode content update: %v", err)
	}
	return detail
}

func TestUpdateNoteContentPreservesConcurrentMetadata(t *testing.T) {
	s := newTestServer(t)
	initPluginSchemas(t, s)
	oldParent := helperCreateNote(t, s, "Old parent", "", nil)
	newParent := helperCreateNote(t, s, "New parent", "", nil)
	created := helperCreateNoteRaw(t, s, fmt.Sprintf(
		`{"title":"Draft title","body":"Draft body","parent_id":%d,"tags":["old-tag"]}`,
		oldParent.ID,
	))

	// This is the concurrent metadata edit that happens after the inline draft
	// has hydrated but before its title/body save reaches the server.
	metadataPayload := fmt.Sprintf(`{"title":"Concurrent metadata","body":"concurrent body","parent_id":%d,"type":"table","custom_data":{"columns":[{"key":"c1","name":"New"}],"rows":[{"key":"r1","cells":{"c1":"new-cell"}}]},"tags":["new-tag"],"high_private":true}`, newParent.ID)
	r := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", created.ID), strings.NewReader(metadataPayload))
	w := httptest.NewRecorder()
	s.updateNote(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("concurrent metadata update: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var historyBefore int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM updates WHERE note_id = ?`, created.ID).Scan(&historyBefore); err != nil {
		t.Fatalf("count history before PATCH: %v", err)
	}

	// Include the stale metadata as well as the content. Even a caller that
	// mistakenly sends the old full shape must not be able to revert the edit.
	patchPayload := fmt.Sprintf(`{"title":"Inline title","body":"Inline body","parent_id":%d,"type":"standard","custom_data":null,"tags":["old-tag"],"high_private":false}`, oldParent.ID)
	updated := decodeContentDetail(t, patchNoteContent(s, created.ID, patchPayload))

	if updated.Title != "Inline title" || updated.Body != "Inline body" {
		t.Fatalf("content = %q / %q, want the inline draft", updated.Title, updated.Body)
	}
	if updated.ParentID == nil || *updated.ParentID != newParent.ID {
		t.Errorf("parent_id = %v, want concurrent parent %d", updated.ParentID, newParent.ID)
	}
	if updated.Type != "table" {
		t.Errorf("type = %q, want concurrent type table", updated.Type)
	}
	if !updated.HighPrivate {
		t.Error("high_private was reverted by the stale content save")
	}
	if !reflect.DeepEqual(updated.Tags, []string{"new-tag"}) {
		t.Errorf("tags = %#v, want concurrent tags", updated.Tags)
	}
	if updated.Plugin == nil || updated.Plugin.Type != "table" {
		t.Fatalf("plugin detail = %#v, want latest table detail", updated.Plugin)
	}
	config, _ := json.Marshal(updated.Plugin.Config)
	if !strings.Contains(string(config), "new-cell") {
		t.Errorf("plugin config = %s, want concurrent config", config)
	}

	var historyAfter int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM updates WHERE note_id = ?`, created.ID).Scan(&historyAfter); err != nil {
		t.Fatalf("count history after PATCH: %v", err)
	}
	if historyAfter != historyBefore+1 {
		t.Errorf("history count = %d, want %d", historyAfter, historyBefore+1)
	}
	var latestBody string
	if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, created.ID).Scan(&latestBody); err != nil {
		t.Fatalf("load latest history: %v", err)
	}
	if latestBody != "Inline body" {
		t.Errorf("latest history body = %q, want Inline body", latestBody)
	}

	s.liveHub.logMu.Lock()
	if len(s.liveHub.logRing) == 0 {
		s.liveHub.logMu.Unlock()
		t.Fatal("content update emitted no live event")
	}
	event := s.liveHub.logRing[len(s.liveHub.logRing)-1].msg
	s.liveHub.logMu.Unlock()
	if event.Type != liveTypeNotesChange || event.Reason != "updated" {
		t.Errorf("live event = %#v, want notes.changed/updated", event)
	}
	if want := []int64{created.ID, newParent.ID}; !reflect.DeepEqual(event.NoteIDs, want) {
		t.Errorf("live note ids = %v, want latest note and parent %v", event.NoteIDs, want)
	}
}

func TestUpdateNoteContentValidatesInput(t *testing.T) {
	s := newTestServer(t)
	created := helperCreateNote(t, s, "Original", "original body", nil)

	t.Run("missing note", func(t *testing.T) {
		w := patchNoteContent(s, 99999, `{"title":"X","body":"Y"}`)
		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", w.Code)
		}
	})

	t.Run("malformed JSON does not mutate content", func(t *testing.T) {
		w := patchNoteContent(s, created.ID, "notjson")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
		var title, body string
		if err := s.db.QueryRow(`SELECT n.title, u.body FROM notes n JOIN updates u ON u.note_id = n.id WHERE n.id = ? ORDER BY u.id DESC LIMIT 1`, created.ID).Scan(&title, &body); err != nil {
			t.Fatalf("load unchanged note: %v", err)
		}
		if title != "Original" || body != "original body" {
			t.Errorf("content changed after malformed PATCH: %q / %q", title, body)
		}
	})
}

func TestUpdateNoteContentBlankTitleEnqueuesJobs(t *testing.T) {
	s := newTestServer(t)
	created := helperCreateNote(t, s, "Original", "old body", nil)
	generator := &stubAutoTagGenerator{title: "Generated"}
	s.titleClient = generator
	s.autoTagger = generator
	if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{
		{Name: "generate_title", Task: s.generateTitleTask},
		{Name: "generate_auto_tags", Task: s.generateAutoTagsTask},
	}); err != nil {
		t.Fatalf("register jobs: %v", err)
	}

	updated := decodeContentDetail(t, patchNoteContent(s, created.ID, `{"title":"   ","body":"new body"}`))
	if updated.Title != "Untitled" {
		t.Errorf("title = %q, want Untitled", updated.Title)
	}
	for _, name := range []string{"generate_title", "generate_auto_tags"} {
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = ?`, name).Scan(&count); err != nil {
			t.Fatalf("count %s jobs: %v", name, err)
		}
		if count != 1 {
			t.Errorf("%s jobs = %d, want 1", name, count)
		}
	}
	var payload string
	if err := s.db.QueryRow(`SELECT jr.payload FROM job_runs jr JOIN job_definitions jd ON jd.id = jr.job_id WHERE jd.name = 'generate_title'`).Scan(&payload); err != nil {
		t.Fatalf("load title job payload: %v", err)
	}
	var titleJob struct {
		NoteID int64  `json:"note_id"`
		Body   string `json:"body"`
	}
	if err := json.Unmarshal([]byte(payload), &titleJob); err != nil {
		t.Fatalf("decode title job payload: %v", err)
	}
	// Security (L-17/H-3): the payload must carry ONLY the note id — the task
	// loads the body from the DB itself, so note content never sits in
	// job_runs, the GET /jobs API, or log previews.
	if titleJob.NoteID != created.ID {
		t.Errorf("title job payload = %s, want note %d", payload, created.ID)
	}
	if titleJob.Body != "" {
		t.Errorf("title job payload embeds the note body (%q) — content must not be persisted in job_runs", titleJob.Body)
	}
	if strings.Contains(payload, "new body") {
		t.Errorf("title job payload leaks note content: %s", payload)
	}
}

func TestUpdateNoteContentResolvesInlineUploads(t *testing.T) {
	s := newTestServerWithMediaForNotes(t)
	created := helperCreateNote(t, s, "Inline upload", "old body", nil)
	rec, _, err := s.mediaService.CreatePendingInline(context.Background(), created.ID, "movie.webm", "video/webm", strings.NewReader("movie bytes"))
	if err != nil {
		t.Fatalf("CreatePendingInline: %v", err)
	}
	finishResult := fmt.Sprintf(`{"file":{"id":%d,"filename":"movie.webm","url":"/file/%d/%d","mime_type":"video/webm","size_bytes":%d,"is_image":false,"is_audio":false,"is_video":true},"markdown":"![movie.webm](/file/%d/%d)","results":[]}`,
		rec.ID, created.ID, rec.ID, rec.SizeBytes, created.ID, rec.ID)
	if _, err := s.db.Exec(`
		INSERT INTO upload_sessions (upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, inline, placeholder_token, status, finish_result, expires_at)
		VALUES ('content-upload', ?, 'movie.webm', 'video/webm', ?, 1048576, 1, 1, 'content-token', 'done', ?, datetime('now', '+1 day'))`,
		created.ID, rec.SizeBytes, finishResult); err != nil {
		t.Fatalf("insert upload session: %v", err)
	}

	payload, _ := json.Marshal(map[string]string{
		"title": "Inline upload",
		"body":  "before ![movie.webm](__upload__:content-token) after",
	})
	updated := decodeContentDetail(t, patchNoteContent(s, created.ID, string(payload)))
	wantBody := fmt.Sprintf("before ![movie.webm](/file/%d/%d) after", created.ID, rec.ID)
	if updated.Body != wantBody {
		t.Errorf("body = %q, want resolved body %q", updated.Body, wantBody)
	}
	var storedBody string
	if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, created.ID).Scan(&storedBody); err != nil {
		t.Fatalf("load stored body: %v", err)
	}
	if storedBody != wantBody {
		t.Errorf("stored body = %q, want %q", storedBody, wantBody)
	}
	var refCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files_refs WHERE note_id = ? AND file_id = ? AND ref_kind = 'inline'`, created.ID, rec.ID).Scan(&refCount); err != nil {
		t.Fatalf("count inline refs: %v", err)
	}
	if refCount != 1 {
		t.Errorf("inline refs = %d, want 1", refCount)
	}
	var pendingOwner *int64
	if err := s.db.QueryRow(`SELECT pending_inline_note_id FROM files WHERE id = ?`, rec.ID).Scan(&pendingOwner); err != nil {
		t.Fatalf("load pending owner: %v", err)
	}
	if pendingOwner != nil {
		t.Errorf("pending owner = %v, want nil", *pendingOwner)
	}
}

// TestUpdateNotePutOmissionPreserves pins the presence-based PUT semantics:
// an omitted field keeps its current value (a partial send must not detach
// parents, reset types, wipe tags, or append empty revisions), while an
// explicit null still clears deliberately.
func TestUpdateNotePutOmissionPreserves(t *testing.T) {
	s := newTestServer(t)
	initPluginSchemas(t, s)
	parent := helperCreateNote(t, s, "Parent", "", nil)
	created := helperCreateNoteRaw(t, s, fmt.Sprintf(
		`{"title":"Full update","body":"old","parent_id":%d,"type":"table","tags":["keep"],"high_private":true}`,
		parent.ID,
	))

	put := func(payload string) NoteDetail {
		t.Helper()
		r := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", created.ID), strings.NewReader(payload))
		w := httptest.NewRecorder()
		s.updateNote(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT: expected 200, got %d: %s", w.Code, w.Body.String())
		}
		var updated NoteDetail
		if err := json.NewDecoder(w.Body).Decode(&updated); err != nil {
			t.Fatalf("decode PUT response: %v", err)
		}
		return updated
	}
	revisionCount := func() int {
		t.Helper()
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM updates WHERE note_id = ?`, created.ID).Scan(&n); err != nil {
			t.Fatalf("count revisions: %v", err)
		}
		return n
	}

	// Omitted parent_id/type/tags preserve; title/body update.
	updated := put(`{"title":"PUT title","body":"PUT body"}`)
	if updated.ParentID == nil || *updated.ParentID != parent.ID {
		t.Errorf("omitted parent_id = %v, want preserved parent %d", updated.ParentID, parent.ID)
	}
	if updated.Type != "table" {
		t.Errorf("omitted type = %q, want preserved table", updated.Type)
	}
	if !reflect.DeepEqual(updated.Tags, []string{"keep"}) {
		t.Errorf("omitted tags = %v, want preserved [keep]", updated.Tags)
	}
	if !updated.HighPrivate {
		t.Error("omitted high_private should remain preserved")
	}
	if updated.Title != "PUT title" || updated.Body != "PUT body" {
		t.Errorf("present fields = title %q body %q, want the PUT values", updated.Title, updated.Body)
	}
	if got := revisionCount(); got != 2 {
		t.Errorf("revisions after changed body = %d, want 2 (create + one new)", got)
	}

	// A title-only PUT appends no revision and keeps the body.
	updated = put(`{"title":"Title only"}`)
	if updated.Body != "PUT body" {
		t.Errorf("omitted body = %q, want preserved %q", updated.Body, "PUT body")
	}
	if got := revisionCount(); got != 2 {
		t.Errorf("revisions after body-omitted PUT = %d, want 2 (no empty revision)", got)
	}

	// A re-sent identical body appends no revision either.
	put(`{"body":"PUT body"}`)
	if got := revisionCount(); got != 2 {
		t.Errorf("revisions after identical body = %d, want 2 (no duplicate revision)", got)
	}

	// Explicit null parent_id still detaches (deliberate clear), and the
	// other omitted fields stay preserved.
	updated = put(`{"parent_id":null}`)
	if updated.ParentID != nil {
		t.Errorf("explicit null parent_id = %v, want NULL (detached)", *updated.ParentID)
	}
	if updated.Type != "table" || !reflect.DeepEqual(updated.Tags, []string{"keep"}) || updated.Title != "Title only" {
		t.Errorf("detaching PUT clobbered omitted fields: type=%q tags=%v title=%q", updated.Type, updated.Tags, updated.Title)
	}

	// An explicit empty tags list still clears deliberately.
	updated = put(`{"tags":[]}`)
	if len(updated.Tags) != 0 {
		t.Errorf("explicit empty tags = %v, want cleared", updated.Tags)
	}
}
