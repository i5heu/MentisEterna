package server

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Tests for the chunked-upload hardening (audit finding L20 residual):
// (a) chunk writes go through temp-file + rename under the per-session WRITE
// lock, so concurrent same-index POSTs can never produce a torn chunk file;
// (b) a global cap on active chunked-upload sessions is enforced atomically
// at start, closing the many-notes fan-out around the per-note cap.

// TestConcurrentSameIndexChunkPostsNeverTear drives two concurrent POSTs of
// the SAME chunk index with different bodies and asserts the on-disk chunk is
// always exactly one of the two complete bodies — never an interleaving.
func TestConcurrentSameIndexChunkPostsNeverTear(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	noteID := covinfraCreateNoteDirect(t, s, "torn chunk race")

	bodyA := bytes.Repeat([]byte{0xAA}, 512<<10)
	bodyB := bytes.Repeat([]byte{0xBB}, 256<<10)

	const iterations = 25
	for i := 0; i < iterations; i++ {
		// A fresh session per iteration: once a chunk is recorded as done the
		// handler short-circuits re-uploads, which would stop exercising the
		// write path.
		uploadID := fmt.Sprintf("torn-race-%d", i)
		covinfraInsertSession(t, s, noteID, uploadID, covinfraSessionOpts{
			totalSize:   2 << 20,
			chunkSize:   1 << 20,
			totalChunks: 2, // one chunk posted: no auto-finish interference
		})

		start := make(chan struct{})
		var ready, workers sync.WaitGroup
		ready.Add(2)
		workers.Add(2)
		codes := make(chan int, 2)
		// Requests are built on the test goroutine: the covinfra helpers
		// call t.Fatalf, which is only safe there.
		reqA := covinfraChunkRequest(t, http.MethodPost, "/x", "chunk", bodyA, map[string]string{"index": "0"})
		reqB := covinfraChunkRequest(t, http.MethodPost, "/x", "chunk", bodyB, map[string]string{"index": "0"})
		for _, req := range []*http.Request{reqA, reqB} {
			go func(req *http.Request) {
				defer workers.Done()
				ready.Done()
				<-start
				w := httptest.NewRecorder()
				s.handleChunkedChunk(w, req, noteID, uploadID)
				codes <- w.Code
			}(req)
		}
		ready.Wait()
		close(start)
		workers.Wait()
		close(codes)
		for code := range codes {
			if code != http.StatusOK {
				t.Fatalf("iteration %d: chunk POST status = %d, want 200", i, code)
			}
		}

		chunkPath := filepath.Join(chunksDir(uploadID), "0.chunk")
		got, err := os.ReadFile(chunkPath)
		if err != nil {
			t.Fatalf("iteration %d: read chunk file: %v", i, err)
		}
		// The invariant: the file is one complete body. A torn write (the
		// pre-fix behavior under the shared RLock + direct os.WriteFile)
		// would be a byte-interleaving matching neither body.
		if !bytes.Equal(got, bodyA) && !bytes.Equal(got, bodyB) {
			t.Fatalf("iteration %d: chunk file is torn: %d bytes match neither complete body (%d or %d)",
				i, len(got), len(bodyA), len(bodyB))
		}
		// The temp-file + rename discipline leaves no stray temp files.
		entries, err := os.ReadDir(chunksDir(uploadID))
		if err != nil {
			t.Fatalf("iteration %d: read chunks dir: %v", i, err)
		}
		for _, e := range entries {
			if e.Name() != "0.chunk" {
				t.Errorf("iteration %d: stray file %q left in chunks dir", i, e.Name())
			}
		}
	}
}

// TestChunkedStartGlobalCap refuses new sessions once the process-wide
// active-session cap is reached, even on a note with no sessions of its own
// (the per-note cap alone cannot see this).
func TestChunkedStartGlobalCap(t *testing.T) {
	s, _ := newTestServerWithMedia(t)

	// Fill the global cap spread over many notes, each far below the
	// per-note cap of 32, so only the global cap can refuse the next start.
	notes := make([]int64, 8)
	for i := range notes {
		notes[i] = covinfraCreateNoteDirect(t, s, fmt.Sprintf("global cap note %d", i))
	}
	for i := 0; i < maxActiveChunkedUploadSessionsGlobal; i++ {
		covinfraInsertSession(t, s, notes[i%len(notes)], fmt.Sprintf("global-cap-%d", i), covinfraSessionOpts{})
	}

	freshNote := covinfraCreateNoteDirect(t, s, "global cap fresh note")
	body := bytes.NewBufferString(`{"filename":"cap.bin","total_size":11,"chunk_size":11,"total_chunks":1}`)
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/chunked/start", freshNote), body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.handleChunkedStart(w, req, freshNote)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("start at global cap: status = %d, want 429: %s", w.Code, w.Body.String())
	}

	// The refused start must not have inserted a row.
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != maxActiveChunkedUploadSessionsGlobal {
		t.Fatalf("upload_sessions holds %d rows, want exactly the cap %d (refused start inserted a row)", total, maxActiveChunkedUploadSessionsGlobal)
	}
}

// TestChunkedStartGlobalCapAtomic hammers the start endpoint concurrently
// just below the cap and asserts the count-then-insert is atomic: exactly
// the remaining slots succeed, never more.
func TestChunkedStartGlobalCapAtomic(t *testing.T) {
	s, _ := newTestServerWithMedia(t)

	const prefill = maxActiveChunkedUploadSessionsGlobal - 8 // 8 slots remain
	noteID := covinfraCreateNoteDirect(t, s, "atomic cap note")
	for i := 0; i < prefill; i++ {
		covinfraInsertSession(t, s, noteID, fmt.Sprintf("atomic-prefill-%d", i), covinfraSessionOpts{})
	}

	const starters = 20
	// Notes are created on the test goroutine (the covinfra helpers call
	// t.Fatalf, which is only safe there); each starter gets its own note so
	// the per-note cap cannot refuse these starts.
	starterNotes := make([]int64, starters)
	for i := range starterNotes {
		starterNotes[i] = covinfraCreateNoteDirect(t, s, fmt.Sprintf("atomic starter %d", i))
	}

	start := make(chan struct{})
	var ready, workers sync.WaitGroup
	ready.Add(starters)
	workers.Add(starters)
	codes := make(chan int, starters)
	for i := 0; i < starters; i++ {
		go func(nID int64) {
			defer workers.Done()
			ready.Done()
			<-start
			body := bytes.NewBufferString(`{"filename":"atomic.bin","total_size":11,"chunk_size":11,"total_chunks":1}`)
			req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/chunked/start", nID), body)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.handleChunkedStart(w, req, nID)
			codes <- w.Code
		}(starterNotes[i])
	}
	ready.Wait()
	close(start)
	workers.Wait()
	close(codes)

	var ok, refused int
	for code := range codes {
		switch code {
		case http.StatusOK:
			ok++
		case http.StatusTooManyRequests:
			refused++
		default:
			t.Errorf("unexpected start status %d", code)
		}
	}
	if ok != 8 || refused != starters-8 {
		t.Fatalf("concurrent starts at cap: %d succeeded, %d refused; want exactly 8 and %d (count-then-insert not atomic)", ok, refused, starters-8)
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != maxActiveChunkedUploadSessionsGlobal {
		t.Fatalf("upload_sessions holds %d rows, want exactly the cap %d", total, maxActiveChunkedUploadSessionsGlobal)
	}
}
