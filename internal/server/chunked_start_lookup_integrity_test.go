package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestChunkedStartLookupFailureDoesNotInsertDuplicate(t *testing.T) {
	cases := map[string]struct {
		key   string
		value string
	}{
		// A placeholder scan failure must not fall through to a new INSERT;
		// otherwise a reload can create a second session for the same token.
		"placeholder lookup": {key: "placeholder_token", value: "lookup-token"},
		// The hash fallback has the same fail-closed and retry requirements.
		"hash lookup": {key: "file_sha256", value: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestServerWithMedia(t)
			noteID := covinfraCreateNoteDirect(t, s, "start lookup "+name)
			payload := map[string]interface{}{
				"filename": "lookup.bin", "total_size": 1, "chunk_size": 1, "total_chunks": 1,
				tc.key: tc.value,
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal start: %v", err)
			}
			start := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/chunked/start", noteID), bytes.NewReader(encoded))
				w := httptest.NewRecorder()
				s.handleChunkedStart(w, req, noteID)
				return w
			}
			decodeID := func(w *httptest.ResponseRecorder) string {
				t.Helper()
				var response struct {
					UploadID string `json:"upload_id"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
					t.Fatalf("decode start response: %v (body %s)", err, w.Body.String())
				}
				return response.UploadID
			}

			first := start()
			if first.Code != http.StatusOK {
				t.Fatalf("initial start = %d: %s", first.Code, first.Body.String())
			}
			uploadID := decodeID(first)
			// SQLite accepts text in this INTEGER column but scanning it into
			// int64 fails. This injects a lookup-only fault while leaving the
			// subsequent INSERT path valid, which the old code exploited.
			if _, err := s.db.Exec(`UPDATE upload_sessions SET total_chunks = 'temporarily-unreadable' WHERE upload_id = ?`, uploadID); err != nil {
				t.Fatalf("inject lookup scan failure: %v", err)
			}
			failed := start()
			if failed.Code != http.StatusInternalServerError {
				t.Fatalf("start during lookup fault = %d, want 500: %s", failed.Code, failed.Body.String())
			}
			var sessions int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE note_id = ?`, noteID).Scan(&sessions); err != nil {
				t.Fatalf("count sessions after fault: %v", err)
			}
			if sessions != 1 {
				t.Fatalf("sessions after lookup fault = %d, want 1", sessions)
			}

			// Restoring the readable value models the transient fault clearing;
			// retry must recover the original session rather than create another.
			if _, err := s.db.Exec(`UPDATE upload_sessions SET total_chunks = 1 WHERE upload_id = ?`, uploadID); err != nil {
				t.Fatalf("clear lookup fault: %v", err)
			}
			retried := start()
			if retried.Code != http.StatusOK {
				t.Fatalf("retry after recovery = %d: %s", retried.Code, retried.Body.String())
			}
			if got := decodeID(retried); got != uploadID {
				t.Fatalf("retry upload ID = %q, want original %q", got, uploadID)
			}
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE note_id = ?`, noteID).Scan(&sessions); err != nil {
				t.Fatalf("count sessions after retry: %v", err)
			}
			if sessions != 1 {
				t.Fatalf("sessions after retry = %d, want 1", sessions)
			}
		})
	}
}
