package server

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestValidateChunkedUploadDeclarationBoundaries(t *testing.T) {
	cases := map[string]struct {
		totalSize   int64
		chunkSize   int64
		totalChunks int64
		maxBytes    int64
		wantErr     error
	}{
		// The largest allowed single-chunk upload is exactly at the byte cap.
		"single chunk at byte cap": {totalSize: 100, chunkSize: 100, totalChunks: 1, maxBytes: 100},
		// Exact multiples and a one-byte final chunk both round up correctly.
		"exact multiple":       {totalSize: 90, chunkSize: 30, totalChunks: 3, maxBytes: 100},
		"one byte final chunk": {totalSize: 91, chunkSize: 30, totalChunks: 4, maxBytes: 100},
		// The chunk-count cap is inclusive; accepting 10001 would permit an
		// unbounded request loop and quadratic bookkeeping behavior.
		"chunk cap exact": {totalSize: 10000, chunkSize: 1, totalChunks: 10000, maxBytes: 10000},
		"chunk cap exceeded": {
			totalSize: 10001, chunkSize: 1, totalChunks: 10001, maxBytes: 20000,
			wantErr: errInvalidChunkedUploadDeclaration,
		},
		// A large declared chunk cannot bypass the configured byte limit just
		// because the actual file is small.
		"chunk size over byte cap": {
			totalSize: 1, chunkSize: 101, totalChunks: 1, maxBytes: 100,
			wantErr: errChunkedUploadTooLarge,
		},
		"total size over byte cap": {
			totalSize: 101, chunkSize: 100, totalChunks: 2, maxBytes: 100,
			wantErr: errChunkedUploadTooLarge,
		},
		// Both directions of inconsistent geometry are rejected before any
		// session or chunk directory can be created.
		"too few chunks": {
			totalSize: 100, chunkSize: 30, totalChunks: 3, maxBytes: 100,
			wantErr: errInvalidChunkedUploadDeclaration,
		},
		"too many chunks for geometry": {
			totalSize: 100, chunkSize: 30, totalChunks: 5, maxBytes: 100,
			wantErr: errInvalidChunkedUploadDeclaration,
		},
		"non-positive chunk size": {
			totalSize: 1, chunkSize: 0, totalChunks: 1, maxBytes: 100,
			wantErr: errInvalidChunkedUploadDeclaration,
		},
		// This would overflow the naive totalSize+chunkSize-1 formula. Huge
		// declarations are now refused by the absolute per-chunk cap before
		// the ceiling arithmetic is reached; the subtraction-first ceiling
		// itself remains overflow-safe by construction (covered by the
		// in-range cases above).
		"ceiling does not overflow": {
			totalSize: math.MaxInt64, chunkSize: math.MaxInt64 - 1, totalChunks: 2, maxBytes: math.MaxInt64,
			wantErr: errChunkedUploadTooLarge,
		},
		// The absolute per-chunk cap applies independently of max_bytes: a
		// deployment with a multi-GB max_upload_bytes must not allow a
		// single multi-GB in-RAM chunk buffer per request.
		"chunk size over absolute cap": {
			totalSize: maxChunkedUploadChunkSize + 1, chunkSize: maxChunkedUploadChunkSize + 1, totalChunks: 1,
			maxBytes: math.MaxInt64,
			wantErr:  errChunkedUploadTooLarge,
		},
		"chunk size at absolute cap": {
			totalSize: maxChunkedUploadChunkSize, chunkSize: maxChunkedUploadChunkSize, totalChunks: 1,
			maxBytes: math.MaxInt64,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := validateChunkedUploadDeclaration(tc.totalSize, tc.chunkSize, tc.totalChunks, tc.maxBytes)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want errors.Is(_, %v)", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("valid declaration rejected: %v", err)
			}
		})
	}
}

func TestChunkedStartEnforcesDeclarationBoundaries(t *testing.T) {
	cases := map[string]struct {
		totalSize    int64
		chunkSize    int64
		totalChunks  int64
		maxBytes     int64
		maxInline    int64
		inline       bool
		wantStatus   int
		wantSessions int
	}{
		// A valid boundary request creates exactly one resumable session.
		"valid at byte cap": {
			totalSize: 100, chunkSize: 100, totalChunks: 1, maxBytes: 100,
			wantStatus: http.StatusOK, wantSessions: 1,
		},
		// Inconsistent geometry is a client error and leaves no database row.
		"inconsistent geometry": {
			totalSize: 100, chunkSize: 30, totalChunks: 3, maxBytes: 100,
			wantStatus: http.StatusBadRequest,
		},
		// Byte-limit violations use 413 and likewise create no session.
		"chunk size over limit": {
			totalSize: 1, chunkSize: 101, totalChunks: 1, maxBytes: 100,
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		"total size over limit": {
			totalSize: 101, chunkSize: 100, totalChunks: 2, maxBytes: 100,
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		// The independent chunk cap is enforced even when the byte cap is high.
		"chunk count over cap": {
			totalSize: 10001, chunkSize: 1, totalChunks: 10001, maxBytes: 20000,
			wantStatus: http.StatusBadRequest,
		},
		"chunk count at cap": {
			totalSize: 10000, chunkSize: 1, totalChunks: 10000, maxBytes: 10000,
			wantStatus: http.StatusOK, wantSessions: 1,
		},
		// Inline uploads use the smaller inline cap rather than the general cap.
		"inline limit is authoritative": {
			totalSize: 101, chunkSize: 100, totalChunks: 2, maxBytes: 1000, maxInline: 100, inline: true,
			wantStatus: http.StatusRequestEntityTooLarge,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestServerWithMedia(t)
			noteID := covinfraCreateNoteDirect(t, s, "start boundaries")
			s.cfg.MaxUploadBytes = tc.maxBytes
			s.cfg.MaxInlineUploadBytes = tc.maxInline
			if s.cfg.MaxInlineUploadBytes == 0 {
				s.cfg.MaxInlineUploadBytes = tc.maxBytes
			}
			body := fmt.Sprintf(`{"filename":"f.bin","total_size":%d,"chunk_size":%d,"total_chunks":%d,"inline":%t}`,
				tc.totalSize, tc.chunkSize, tc.totalChunks, tc.inline)
			req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/chunked/start", noteID), strings.NewReader(body))
			w := httptest.NewRecorder()
			s.handleChunkedStart(w, req, noteID)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			var sessions int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions`).Scan(&sessions); err != nil {
				t.Fatalf("count sessions: %v", err)
			}
			if sessions != tc.wantSessions {
				t.Fatalf("sessions = %d, want %d", sessions, tc.wantSessions)
			}
		})
	}
}

func TestChunkedDeclarationRapidGeometryInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Property: the accepted chunk count is exactly the minimum count whose
		// capacity covers totalSize, and adding one to that count is rejected.
		// This pins the ceil round-trip and prevents overflow/truncation bugs.
		maxBytes := rapid.Int64Range(1, 4096).Draw(rt, "maxBytes")
		totalSize := rapid.Int64Range(1, maxBytes).Draw(rt, "totalSize")
		chunkSize := rapid.Int64Range(1, maxBytes).Draw(rt, "chunkSize")
		expected := int64(1) + (totalSize-1)/chunkSize
		if err := validateChunkedUploadDeclaration(totalSize, chunkSize, expected, maxBytes); err != nil {
			rt.Fatalf("consistent geometry rejected: size=%d chunk=%d count=%d max=%d: %v", totalSize, chunkSize, expected, maxBytes, err)
		}
		if err := validateChunkedUploadDeclaration(totalSize, chunkSize, expected+1, maxBytes); !errors.Is(err, errInvalidChunkedUploadDeclaration) {
			rt.Fatalf("extra chunk accepted: size=%d chunk=%d count=%d: %v", totalSize, chunkSize, expected+1, err)
		}
		lowerCapacity := (expected - 1) * chunkSize
		upperCapacity := expected * chunkSize
		if lowerCapacity >= totalSize || upperCapacity < totalSize {
			rt.Fatalf("capacity invariant broken: size=%d chunk=%d count=%d lower=%d upper=%d",
				totalSize, chunkSize, expected, lowerCapacity, upperCapacity)
		}
	})
}
