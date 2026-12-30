package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	_ "github.com/i5heu/MentisEterna/pkg/notetype/builtins"
)

// §3.24: a non-existent parent_id is a client error (400), not a 500.
func TestCreateNoteNonexistentParentIs400(t *testing.T) {
	s := newTestServer(t)
	r := httptest.NewRequest(http.MethodPost, "/notes",
		strings.NewReader(`{"title":"Orphan","body":"b","parent_id":999999}`))
	w := httptest.NewRecorder()
	s.createNote(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("create with missing parent: status = %d, want 400 (body %q)", w.Code, w.Body.String())
	}
}

func TestUpdateNoteNonexistentParentIs400(t *testing.T) {
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"Child","body":"b"}`)
	r := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", n.ID),
		strings.NewReader(`{"title":"Child","body":"b","parent_id":999999}`))
	w := httptest.NewRecorder()
	s.updateNote(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("update with missing parent: status = %d, want 400 (body %q)", w.Code, w.Body.String())
	}
	// The failed update must not have moved the note.
	var parentID *int64
	if err := s.db.QueryRow(`SELECT parent_id FROM notes WHERE id = ?`, n.ID).Scan(&parentID); err != nil {
		t.Fatal(err)
	}
	if parentID != nil {
		t.Fatalf("parent_id = %v after refused update, want NULL", *parentID)
	}
}

// §3.24: note types are validated against the registry (+ synthetic
// "standard") on both create and update.
func TestNoteTypeValidatedAgainstRegistry(t *testing.T) {
	s := newTestServer(t)

	r := httptest.NewRequest(http.MethodPost, "/notes",
		strings.NewReader(`{"title":"Typo","body":"b","type":"nope"}`))
	w := httptest.NewRecorder()
	s.createNote(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("create with unknown type: status = %d, want 400 (body %q)", w.Code, w.Body.String())
	}

	n := helperCreateNoteRaw(t, s, `{"title":"Typed","body":"b","type":"task"}`)
	r = httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", n.ID),
		strings.NewReader(`{"title":"Typed","body":"b","type":"nope"}`))
	w = httptest.NewRecorder()
	s.updateNote(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("update with unknown type: status = %d, want 400 (body %q)", w.Code, w.Body.String())
	}
	var storedType string
	if err := s.db.QueryRow(`SELECT type FROM notes WHERE id = ?`, n.ID).Scan(&storedType); err != nil {
		t.Fatal(err)
	}
	if storedType != "task" {
		t.Fatalf("type = %q after refused update, want task", storedType)
	}

	// The synthetic standard type and registered plugin types still work.
	helperCreateNoteRaw(t, s, `{"title":"Std","body":"b","type":"standard"}`)
	helperCreateNoteRaw(t, s, `{"title":"Table","body":"b","type":"table"}`)
}
