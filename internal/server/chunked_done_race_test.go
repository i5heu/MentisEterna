package server

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestAddChunkDoneConcurrentRecordsAllChunks pins the lost-update fix in
// addChunkDone: concurrent chunk uploads must never drop each other's
// chunks_done entries. Before the chunkDoneMu guard, two parallel PUTs both
// read the same snapshot, each appended only its own index, and one write
// overwrote the other — the session then reported a missing chunk forever.
func TestAddChunkDoneConcurrentRecordsAllChunks(t *testing.T) {
	s := newTestServerWithMediaForNotes(t)

	res, err := s.db.Exec(`INSERT INTO notes (title) VALUES ('chunked-done-race')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}

	const totalChunks = 16
	uploadID := fmt.Sprintf("done-race-%d", time.Now().UnixNano())
	_, err = s.db.Exec(`INSERT INTO upload_sessions
		(upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks, inline, chunks_done, expires_at)
		VALUES (?, ?, 'blob.bin', 'application/octet-stream', 1600, 100, ?, 0, '[]', ?)`,
		uploadID, noteID, totalChunks, time.Now().UTC().Add(time.Hour).Format(time.RFC3339))
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, totalChunks)
	for i := 0; i < totalChunks; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, err := s.addChunkDone(uploadID, idx, totalChunks); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("addChunkDone: %v", err)
	}

	var stored string
	if err := s.db.QueryRow(`SELECT chunks_done FROM upload_sessions WHERE upload_id = ?`, uploadID).Scan(&stored); err != nil {
		t.Fatalf("read back chunks_done: %v", err)
	}
	var done []int
	if err := json.Unmarshal([]byte(stored), &done); err != nil {
		t.Fatalf("parse chunks_done %q: %v", stored, err)
	}
	seen := make(map[int]bool, totalChunks)
	for _, idx := range done {
		if idx < 0 || idx >= totalChunks {
			t.Fatalf("chunks_done contains out-of-range index %d", idx)
		}
		seen[idx] = true
	}
	for i := 0; i < totalChunks; i++ {
		if !seen[i] {
			t.Fatalf("chunk %d lost from chunks_done (stored %q): concurrent addChunkDone dropped an entry", i, stored)
		}
	}
}
