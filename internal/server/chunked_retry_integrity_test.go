package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startChunkedRetrySession(t *testing.T, s *Server, noteID int64, body string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/chunked/start", noteID), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.handleChunkedStart(w, req, noteID)
	if w.Code != http.StatusOK {
		t.Fatalf("start status = %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		UploadID string `json:"upload_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	return resp.UploadID
}

func waitForChunkedAutoFinish(t *testing.T, s *Server) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		s.chunkedAutoFinishWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("auto-finish did not complete")
	}
}

func TestEarlyFinishThenRemainingChunkThenFinishSucceeds(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "early finish retry")
	uploadID := startChunkedRetrySession(t, s, noteID,
		`{"filename":"retry.bin","total_size":11,"chunk_size":6,"total_chunks":2}`)

	chunk := covinfraChunkRequest(t, http.MethodPost, "/x", "chunk", []byte("hello "), map[string]string{"index": "0"})
	w := httptest.NewRecorder()
	s.handleChunkedChunk(w, chunk, noteID, uploadID)
	if w.Code != http.StatusOK {
		t.Fatalf("first chunk status = %d: %s", w.Code, w.Body.String())
	}

	early := callFinish(t, s, noteID, uploadID)
	if early.Code != http.StatusConflict {
		t.Fatalf("early finish status = %d, want 409: %s", early.Code, early.Body.String())
	}
	if got := covinfraSessionStatus(t, s, uploadID); got != "uploading" {
		t.Fatalf("early finish poisoned session to %q, want uploading", got)
	}
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatal(err)
	}
	if expiry := parseTime(row.ExpiresAt); expiry.Year() == 9999 {
		t.Fatal("pre-file retry received post-file year-9999 expiry")
	}

	// Use the real final-chunk handler and wait for its actual auto-finish
	// goroutine. The explicit finish must then return the same successful result.
	chunk = covinfraChunkRequest(t, http.MethodPost, "/x", "chunk", []byte("world"), map[string]string{"index": "1"})
	w = httptest.NewRecorder()
	s.handleChunkedChunk(w, chunk, noteID, uploadID)
	if w.Code != http.StatusOK {
		t.Fatalf("remaining chunk status = %d: %s", w.Code, w.Body.String())
	}
	waitForChunkedAutoFinish(t, s)
	if got := covinfraSessionStatus(t, s, uploadID); got != "done" {
		t.Fatalf("auto-finish status = %q, want done", got)
	}
	finished := callFinish(t, s, noteID, uploadID)
	if finished.Code != http.StatusCreated {
		t.Fatalf("finish after remaining chunk = %d, want 201: %s", finished.Code, finished.Body.String())
	}
	var fileCount, sessionCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&fileCount); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&sessionCount); err != nil {
		t.Fatal(err)
	}
	if fileCount != 1 || sessionCount != 1 {
		t.Fatalf("files = %d, sessions = %d; want one of each", fileCount, sessionCount)
	}
}

func TestTransientFinalizeFailuresRemainRetryable(t *testing.T) {
	cases := map[string]struct {
		arrange func(*testing.T, *Server, string)
		clear   func(*testing.T, *Server, string)
	}{
		// A transient assembled-path failure must not prevent a later finish
		// from assembling the same chunks after the obstruction disappears.
		"assembled create": {
			arrange: func(t *testing.T, _ *Server, uploadID string) {
				if err := os.MkdirAll(filepath.Join(chunksDir(uploadID), "assembled"), 0o700); err != nil {
					t.Fatal(err)
				}
			},
			clear: func(t *testing.T, _ *Server, uploadID string) {
				if err := os.RemoveAll(filepath.Join(chunksDir(uploadID), "assembled")); err != nil {
					t.Fatal(err)
				}
			},
		},
		// A transient file INSERT fault rolls back media creation. The session
		// must accept a fresh attempt rather than becoming permanently failed.
		"file insert": {
			arrange: func(t *testing.T, s *Server, _ string) {
				if _, err := s.db.Exec(`CREATE TRIGGER retry_integrity_fail_file_insert BEFORE INSERT ON files
					BEGIN SELECT RAISE(FAIL, 'injected transient file insert failure'); END`); err != nil {
					t.Fatal(err)
				}
			},
			clear: func(t *testing.T, s *Server, _ string) {
				if _, err := s.db.Exec(`DROP TRIGGER retry_integrity_fail_file_insert`); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestServerWithMedia(t)
			noteID := covinfraCreateNoteDirect(t, s, "transient finalize "+name)
			uploadID := "transient-" + strings.ReplaceAll(name, " ", "-")
			covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
				totalSize: 11, chunkSize: 11, totalChunks: 1, chunksDone: "[0]",
			})
			covinfraWriteChunkFile(t, uploadID, 0, []byte("hello world"))
			tc.arrange(t, s, uploadID)

			first := callFinish(t, s, noteID, uploadID)
			if first.Code != http.StatusServiceUnavailable {
				t.Fatalf("transient finish status = %d, want 503: %s", first.Code, first.Body.String())
			}
			if got := covinfraSessionStatus(t, s, uploadID); got != "uploading" {
				t.Fatalf("transient failure status = %q, want uploading", got)
			}
			row, err := s.loadUploadSession(uploadID, noteID)
			if err != nil {
				t.Fatal(err)
			}
			if expiry := parseTime(row.ExpiresAt); expiry.Year() == 9999 {
				t.Fatal("pre-file transient failure received year-9999 expiry")
			}
			if _, err := os.Stat(filepath.Join(chunksDir(uploadID), "0.chunk")); err != nil {
				t.Fatalf("pre-file retry lost required chunk data: %v", err)
			}

			tc.clear(t, s, uploadID)
			second := callFinish(t, s, noteID, uploadID)
			if second.Code != http.StatusCreated {
				t.Fatalf("retry status = %d, want 201: %s", second.Code, second.Body.String())
			}
			var fileCount int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&fileCount); err != nil {
				t.Fatal(err)
			}
			if fileCount != 1 {
				t.Fatalf("retry created %d files, want one", fileCount)
			}
		})
	}
}

func TestPostFileFailureImmediatelyRetiresChunkData(t *testing.T) {
	s, noteID, uploadID, _ := newChunkedIntegrityFixture(t)
	if _, err := s.db.Exec(`CREATE TRIGGER retry_integrity_fail_body_append BEFORE INSERT ON updates
		BEGIN SELECT RAISE(FAIL, 'injected post-file body failure'); END`); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.finalizeChunkedUploadSession(noteID, uploadID)
	if !errors.Is(err, errChunkedUploadFinishRetryable) {
		t.Fatalf("finalize error = %v, want retryable post-file failure", err)
	}
	if _, err := os.Stat(chunksDir(uploadID)); !os.IsNotExist(err) {
		t.Fatalf("post-file failure retained chunks after durable identity: %v", err)
	}
	row, err := s.loadUploadSession(uploadID, noteID)
	if err != nil {
		t.Fatal(err)
	}
	if !uploadSessionHasFileResult(row) || parseTime(row.ExpiresAt).Year() != 9999 {
		t.Fatalf("retry row lost durable identity or expiry: status=%q expiry=%q result=%v", row.Status, row.ExpiresAt, row.FinishResult)
	}
}

func TestAbandonedUploadCleanupDistinguishesPreFileAndPostFile(t *testing.T) {
	postFileResult := `{"file":{"id":42,"url":"/file/1/42"}}`
	cases := map[string]struct {
		status       string
		expiresAt    time.Time
		finishResult *string
		wantRemoved  int
		wantRows     int
	}{
		// Pre-file chunks are still required, so normal expiry removes both
		// the abandoned session and its temporary data.
		"pre-file bounded abandonment": {
			status:      "uploading",
			expiresAt:   time.Now().UTC().Add(-time.Hour),
			wantRemoved: 1,
			wantRows:    0,
		},
		// A post-file retry row survives for the client, but its chunks and
		// assembled duplicate are removed even when the client never returns.
		"post-file abandoned retry": {
			status:       uploadStatusFinishFailed,
			expiresAt:    time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
			finishResult: &postFileResult,
			wantRemoved:  0,
			wantRows:     1,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			noteID := covinfraCreateNoteDirect(t, s, "abandoned "+name)
			uploadID := "abandoned-" + strings.ReplaceAll(name, " ", "-")
			covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
				status: tc.status, expiresAt: tc.expiresAt, finishResult: tc.finishResult,
			})
			covinfraWriteChunkFile(t, uploadID, 0, []byte("stale"))
			if err := os.WriteFile(filepath.Join(chunksDir(uploadID), "assembled"), []byte("duplicate"), 0o600); err != nil {
				t.Fatal(err)
			}

			removed, err := s.CleanupExpiredUploadSessionsContext(context.Background())
			if err != nil {
				t.Fatalf("cleanup: %v", err)
			}
			if removed != tc.wantRemoved {
				t.Fatalf("removed = %d, want %d", removed, tc.wantRemoved)
			}
			var rows int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != tc.wantRows {
				t.Fatalf("session rows = %d, want %d", rows, tc.wantRows)
			}
			if _, err := os.Stat(chunksDir(uploadID)); !os.IsNotExist(err) {
				t.Fatalf("abandoned chunk data survives cleanup: %v", err)
			}
		})
	}
}
