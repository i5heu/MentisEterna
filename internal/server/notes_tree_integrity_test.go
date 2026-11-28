package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The note tree is the backbone of the app; these tests pin the integrity
// invariants added around updateNote's parent_id handling:
//   - a note cannot become its own parent
//   - a note cannot be moved under one of its own descendants (a cycle)
//   - ancestor chain walks terminate even on pre-existing corrupt data

func TestUpdateNoteRejectsSelfParent(t *testing.T) {
	s := newTestServer(t)
	n := helperCreateNote(t, s, "Self parent", "", nil)

	payload := fmt.Sprintf(`{"title":"Self parent","body":"","parent_id":%d}`, n.ID)
	r := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", n.ID), strings.NewReader(payload))
	w := httptest.NewRecorder()
	s.updateNote(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for self-parenting, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "own parent") {
		t.Errorf("expected self-parent rejection message, got: %s", w.Body.String())
	}
}

func TestUpdateNoteRejectsDescendantParent(t *testing.T) {
	s := newTestServer(t)
	root := helperCreateNote(t, s, "Root", "", nil)
	child := helperCreateNote(t, s, "Child", "", &root.ID)
	grandchild := helperCreateNote(t, s, "Grandchild", "", &child.ID)

	// Moving the root under its own grandchild would create a cycle.
	payload := fmt.Sprintf(`{"title":"Root","body":"","parent_id":%d}`, grandchild.ID)
	r := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", root.ID), strings.NewReader(payload))
	w := httptest.NewRecorder()
	s.updateNote(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for cycle, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "descendants") {
		t.Errorf("expected cycle rejection message, got: %s", w.Body.String())
	}

	// The tree must be untouched.
	var parentID *int64
	if err := s.db.QueryRow(`SELECT parent_id FROM notes WHERE id = ?`, root.ID).Scan(&parentID); err != nil {
		t.Fatalf("read root parent: %v", err)
	}
	if parentID != nil {
		t.Errorf("root parent was modified despite rejection: %v", *parentID)
	}
}

func TestUpdateNoteAllowsLegitMove(t *testing.T) {
	s := newTestServer(t)
	a := helperCreateNote(t, s, "A", "", nil)
	b := helperCreateNote(t, s, "B", "", nil)
	child := helperCreateNote(t, s, "Child", "", &a.ID)

	// Moving child from A to B is a legal re-parent.
	payload := fmt.Sprintf(`{"title":"Child","body":"","parent_id":%d}`, b.ID)
	r := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", child.ID), strings.NewReader(payload))
	w := httptest.NewRecorder()
	s.updateNote(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for legit move, got %d: %s", w.Code, w.Body.String())
	}
}

func TestGetNoteAncestorsTerminatesOnCorruptCycle(t *testing.T) {
	s := newTestServer(t)
	a := helperCreateNote(t, s, "A", "", nil)
	b := helperCreateNote(t, s, "B", "", &a.ID)

	// Corrupt the tree directly (A -> B -> A): the validation must not exist
	// for this write path, but reads must still terminate.
	if _, err := s.db.Exec(`UPDATE notes SET parent_id = ? WHERE id = ?`, b.ID, a.ID); err != nil {
		t.Fatalf("corrupt tree: %v", err)
	}

	r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/ancestors", a.ID), nil)
	w := httptest.NewRecorder()
	s.getNoteAncestors(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with bounded chain, got %d: %s", w.Code, w.Body.String())
	}
	// Bounded result: the cycle must not produce an unbounded chain.
	if count := strings.Count(w.Body.String(), `"id"`); count > 10 {
		t.Errorf("ancestor chain not bounded on corrupt cycle: %d entries", count)
	}
}
