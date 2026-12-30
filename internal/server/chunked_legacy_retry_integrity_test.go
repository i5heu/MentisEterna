package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLegacyChunkMetadataReclaimsSafely(t *testing.T) {
	legacyResult := `{"error":"legacy retry","retryable":true}`
	cases := map[string]struct {
		status       string
		chunksDone   string
		finishResult *string
		wantFirst    int
	}{
		// Malformed JSON previously forced terminal failed; it is safe to reset
		// only because no durable file identity exists and re-upload is required.
		"malformed JSON": {status: "uploading", chunksDone: "{", wantFirst: http.StatusConflict},
		// Duplicate indices can satisfy a naive length check while leaving a
		// different chunk missing, so they must not be trusted as complete.
		"duplicate indices": {status: "uploading", chunksDone: "[0,0]", wantFirst: http.StatusConflict},
		// An out-of-range index must not make assembly read an unrelated path or
		// leave an unrecoverable extra entry after the client re-uploads.
		"out of range index": {status: "uploading", chunksDone: "[1]", wantFirst: http.StatusConflict},
		// Negative indices are likewise invalid metadata, not legitimate progress.
		"negative index": {status: "uploading", chunksDone: "[-1]", wantFirst: http.StatusConflict},
		// Legacy finish_failed rows may carry a non-file error result. Corrupt
		// progress plus that result must be cleared rather than failing the old
		// finish_result IS NULL bookkeeping guard.
		"legacy pre-file failure with corrupt progress": {
			status: uploadStatusFinishFailed, chunksDone: "not-json", finishResult: &legacyResult, wantFirst: http.StatusConflict,
		},
		// Valid complete progress in a legacy pre-file finish_failed row is
		// already safe to claim and must finish directly without a reset/re-upload.
		"legacy pre-file failure with valid progress": {
			status: uploadStatusFinishFailed, chunksDone: "[0]", finishResult: &legacyResult, wantFirst: http.StatusCreated,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestServerWithMedia(t)
			noteID := covinfraCreateNoteDirect(t, s, "legacy retry "+name)
			uploadID := "legacy-" + strings.ReplaceAll(name, " ", "-")
			covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
				totalSize: 11, chunkSize: 11, totalChunks: 1,
				status: tc.status, chunksDone: tc.chunksDone, finishResult: tc.finishResult,
			})
			covinfraWriteChunkFile(t, uploadID, 0, []byte("hello world"))

			first := callFinish(t, s, noteID, uploadID)
			if first.Code != tc.wantFirst {
				t.Fatalf("first finish = %d, want %d: %s", first.Code, tc.wantFirst, first.Body.String())
			}
			if tc.wantFirst == http.StatusCreated {
				if got := covinfraSessionStatus(t, s, uploadID); got != "done" {
					t.Fatalf("valid legacy retry status = %q, want done", got)
				}
				return
			}

			row, err := s.loadUploadSession(uploadID, noteID)
			if err != nil {
				t.Fatalf("load reset session: %v", err)
			}
			if row.Status != "uploading" || row.ChunksDone != "[]" || row.FinishResult != nil {
				t.Fatalf("corrupt progress was not safely reset: status=%q chunks=%q result=%v", row.Status, row.ChunksDone, row.FinishResult)
			}
			if expiry := parseTime(row.ExpiresAt); expiry.IsZero() || expiry.Year() == 9999 {
				t.Fatalf("pre-file reset expiry = %q, want bounded TTL", row.ExpiresAt)
			}

			// A real re-upload repopulates progress and triggers the actual bare
			// auto-finish path; no manual status repair is permitted in the test.
			chunk := covinfraChunkRequest(t, http.MethodPost, "/x", "chunk", []byte("hello world"), map[string]string{"index": "0"})
			w := httptest.NewRecorder()
			s.handleChunkedChunk(w, chunk, noteID, uploadID)
			if w.Code != http.StatusOK {
				t.Fatalf("re-upload status = %d: %s", w.Code, w.Body.String())
			}
			waitForChunkedAutoFinish(t, s)
			if got := covinfraSessionStatus(t, s, uploadID); got != "done" {
				t.Fatalf("status after re-upload = %q, want done", got)
			}
			finished := callFinish(t, s, noteID, uploadID)
			if finished.Code != http.StatusCreated {
				t.Fatalf("finish after re-upload = %d: %s", finished.Code, finished.Body.String())
			}
			var fileCount int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&fileCount); err != nil {
				t.Fatalf("count files: %v", err)
			}
			if fileCount != 1 {
				t.Fatalf("file count = %d, want exactly one", fileCount)
			}
		})
	}
}

func TestInvalidLegacyChunkGeometryIsNotAutoReclaimed(t *testing.T) {
	cases := map[string]struct {
		query string
	}{
		// Resetting progress cannot restore a missing byte declaration; keeping
		// the row terminal is safer than assembling an arbitrary-size file.
		"zero total size": {query: `UPDATE upload_sessions SET total_size = 0 WHERE upload_id = ?`},
		// A nonpositive chunk count has no meaningful valid index to re-upload;
		// automatically clearing metadata would only create a retry loop.
		"zero chunk count": {query: `UPDATE upload_sessions SET total_chunks = 0 WHERE upload_id = ?`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestServerWithMedia(t)
			noteID := covinfraCreateNoteDirect(t, s, "invalid geometry "+name)
			uploadID := "geometry-" + strings.ReplaceAll(name, " ", "-")
			covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{chunksDone: "[0]"})
			if _, err := s.db.Exec(tc.query, uploadID); err != nil {
				t.Fatalf("inject invalid geometry: %v", err)
			}
			w := callFinish(t, s, noteID, uploadID)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("finish with invalid geometry = %d, want 500: %s", w.Code, w.Body.String())
			}
			if got := covinfraSessionStatus(t, s, uploadID); got != "failed" {
				t.Fatalf("invalid geometry status = %q, want failed", got)
			}
		})
	}
}
