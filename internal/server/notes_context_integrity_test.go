package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func seedNotePlaceholderSession(t *testing.T, s *Server, noteID int64, token, finishResult string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO upload_sessions (
		upload_id, note_id, filename, total_size, chunk_size, total_chunks,
		status, finish_result, placeholder_token, expires_at
	) VALUES (?, ?, 'pic.png', 1, 1, 1, 'done', ?, ?, '9999-12-31T23:59:59.000Z')`,
		"placeholder-"+token, noteID, finishResult, token); err != nil {
		t.Fatalf("seed placeholder session: %v", err)
	}
}

func TestEnrichDetailPlaceholderResolutionHonorsContext(t *testing.T) {
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"placeholder","body":"original"}`)
	const token = "canceled-read"
	seedNotePlaceholderSession(t, s, n.ID, token,
		`{"file":{"id":9,"filename":"pic.png","url":"/file/9/9"},"markdown":"![pic.png](/file/9/9)"}`)
	detail := NoteDetail{ID: n.ID, Body: "![pic.png](__upload__:" + token + ")"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// A detached resolver would replace the marker despite cancellation. The
	// request-aware path must leave it byte-identical and report the error in
	// the server log while the read path remains best-effort.
	s.enrichDetailContext(ctx, &detail)
	if !strings.Contains(detail.Body, "__upload__:"+token) {
		t.Fatalf("body = %q, want unresolved placeholder after cancellation", detail.Body)
	}
}

func TestUpdateNotePlaceholderFailureDoesNotSave(t *testing.T) {
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"before","body":"original"}`)
	const token = "malformed-result"
	seedNotePlaceholderSession(t, s, n.ID, token, `{not-json`)
	payload, err := json.Marshal(map[string]string{
		"title": "after",
		"body":  "![pic.png](__upload__:" + token + ")",
	})
	if err != nil {
		t.Fatalf("marshal update: %v", err)
	}
	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", n.ID), bytes.NewReader(payload))
	w := httptest.NewRecorder()
	s.updateNote(w, req)

	// The old fire-and-forget resolver logged the malformed result and saved
	// the unresolved body. Update must instead fail before opening its write
	// transaction, preserving both the prior title and body for a retry.
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
	}
	var title, body string
	if err := s.db.QueryRow(`SELECT n.title, COALESCE(u.body, '') FROM notes n
		LEFT JOIN updates u ON u.id = (SELECT id FROM updates WHERE note_id = n.id ORDER BY id DESC LIMIT 1)
		WHERE n.id = ?`, n.ID).Scan(&title, &body); err != nil {
		t.Fatalf("load note after rejected update: %v", err)
	}
	if title != "before" || body != "original" {
		t.Fatalf("saved note = (%q, %q), want (before, original)", title, body)
	}
}
