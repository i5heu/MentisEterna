package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A partial PUT that omits type/custom_data must preserve the plugin config:
// the plugin lookup runs under the note's EFFECTIVE (preserved) type, and an
// omitted custom_data never reaches the plugin's delete-then-insert
// SaveConfig.
func TestUpdateNotePartialSendPreservesPluginConfig(t *testing.T) {
	s := newTestServer(t)
	initPluginSchemas(t, s)
	created := helperCreateNoteRaw(t, s, `{"title":"T","body":"body","type":"table","custom_data":{"columns":[{"key":"c1","name":"A"}],"rows":[{"key":"r1","cells":{"c1":"x"}}]}}`)

	getConfig := func() string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d", created.ID), nil)
		w := httptest.NewRecorder()
		s.getNote(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("getNote: %d", w.Code)
		}
		var n NoteDetail
		if err := json.NewDecoder(w.Body).Decode(&n); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if n.Plugin == nil {
			t.Fatal("plugin detail missing")
		}
		raw, _ := json.Marshal(n.Plugin.Config)
		return string(raw)
	}

	before := getConfig()
	if !strings.Contains(before, `"x"`) {
		t.Fatalf("setup: config missing grid data: %s", before)
	}

	// Title-only PUT: no type, no custom_data, no tags, no parent, no body.
	r := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", created.ID), strings.NewReader(`{"title":"Renamed"}`))
	w := httptest.NewRecorder()
	s.updateNote(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("updateNote: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var updated NoteDetail
	if err := json.NewDecoder(w.Body).Decode(&updated); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if updated.Type != "table" {
		t.Errorf("type = %q, want preserved table", updated.Type)
	}
	if updated.Body != "body" {
		t.Errorf("body = %q, want preserved", updated.Body)
	}
	if after := getConfig(); after != before {
		t.Errorf("partial PUT wiped the plugin config:\nbefore: %s\nafter:  %s", before, after)
	}
	var revisions int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM updates WHERE note_id = ?`, created.ID).Scan(&revisions); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if revisions != 1 {
		t.Errorf("revisions = %d, want 1 (body-omitted PUT appends none)", revisions)
	}
}

// GET /notes/{id}/history must cap the returned revisions, flag truncation
// via the X-Note-History-Truncated header (the body stays a plain array),
// and honor a bounded ?limit= parameter.
func TestGetNoteHistoryCapsAndFlagsTruncation(t *testing.T) {
	s := newTestServer(t)
	n := helperCreateNote(t, s, "Note", "v0", nil)

	// 250 revisions total (1 from create + 249 inserted).
	for i := 1; i < 250; i++ {
		if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, n.ID, fmt.Sprintf("v%d", i)); err != nil {
			t.Fatalf("insert revision %d: %v", i, err)
		}
	}

	get := func(query string) (*httptest.ResponseRecorder, []NoteUpdate) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/history%s", n.ID, query), nil)
		w := httptest.NewRecorder()
		s.getNoteHistory(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("history%s: expected 200, got %d: %s", query, w.Code, w.Body.String())
		}
		var updates []NoteUpdate
		if err := json.NewDecoder(w.Body).Decode(&updates); err != nil {
			t.Fatalf("decode history%s: %v", query, err)
		}
		return w, updates
	}

	// Default: capped at maxNoteHistoryRevisions, flagged truncated, newest first.
	w, updates := get("")
	if len(updates) != maxNoteHistoryRevisions {
		t.Errorf("default history len = %d, want cap %d", len(updates), maxNoteHistoryRevisions)
	}
	if w.Header().Get("X-Note-History-Truncated") != "true" {
		t.Errorf("default history: truncation header = %q, want true", w.Header().Get("X-Note-History-Truncated"))
	}
	if updates[0].Body != "v249" {
		t.Errorf("newest first: updates[0].Body = %q, want v249", updates[0].Body)
	}

	// ?limit= selects a smaller window, still flagged.
	w, updates = get("?limit=10")
	if len(updates) != 10 {
		t.Errorf("?limit=10 len = %d, want 10", len(updates))
	}
	if w.Header().Get("X-Note-History-Truncated") != "true" {
		t.Error("?limit=10: truncation header must be set")
	}

	// ?limit= beyond the cap is clamped, not honored.
	_, updates = get("?limit=9999")
	if len(updates) != maxNoteHistoryRevisions {
		t.Errorf("?limit=9999 len = %d, want clamped to %d", len(updates), maxNoteHistoryRevisions)
	}

	// Invalid limit values are rejected.
	for _, q := range []string{"?limit=0", "?limit=-3", "?limit=abc"} {
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/history%s", n.ID, q), nil)
		w := httptest.NewRecorder()
		s.getNoteHistory(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("history%s: status = %d, want 400", q, w.Code)
		}
	}

	// A short history is returned in full and NOT flagged.
	small := helperCreateNote(t, s, "Small", "only", nil)
	r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/history", small.ID), nil)
	w2 := httptest.NewRecorder()
	s.getNoteHistory(w2, r)
	if w2.Code != http.StatusOK {
		t.Fatalf("small history: %d", w2.Code)
	}
	var smallUpdates []NoteUpdate
	if err := json.NewDecoder(w2.Body).Decode(&smallUpdates); err != nil {
		t.Fatalf("decode small history: %v", err)
	}
	if len(smallUpdates) != 1 {
		t.Errorf("small history len = %d, want 1", len(smallUpdates))
	}
	if w2.Header().Get("X-Note-History-Truncated") != "" {
		t.Error("small history must not be flagged truncated")
	}
}
