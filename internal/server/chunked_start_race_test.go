package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestConcurrentChunkedStartsCreateOneSessionAndFile(t *testing.T) {
	cases := map[string]struct {
		hash        bool
		placeholder bool
	}{
		// The placeholder lookup and insert must be one critical section;
		// otherwise two reloads can both observe no row and insert duplicates.
		"placeholder only": {placeholder: true},
		// The hash fallback needs the same atomicity as the strong token path.
		"hash only": {hash: true},
		// Supplying both keys must not open a second check/insert race window.
		"placeholder and hash": {hash: true, placeholder: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestServerWithMedia(t)
			noteID := covinfraCreateNoteDirect(t, s, "concurrent start "+name)
			content := []byte("hello world")
			sum := sha256.Sum256(content)
			payload := map[string]interface{}{
				"filename": "race.bin", "total_size": len(content), "chunk_size": len(content), "total_chunks": 1,
			}
			if tc.hash {
				payload["file_sha256"] = hex.EncodeToString(sum[:])
			}
			if tc.placeholder {
				payload["placeholder_token"] = "race-token"
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}

			const starters = 16
			start := make(chan struct{})
			var ready, workers sync.WaitGroup
			ready.Add(starters)
			workers.Add(starters)
			type startResult struct {
				id   string
				code int
				body string
			}
			results := make(chan startResult, starters)
			for i := 0; i < starters; i++ {
				go func() {
					defer workers.Done()
					ready.Done()
					<-start
					req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/chunked/start", noteID), bytes.NewReader(encoded))
					req.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					s.handleChunkedStart(w, req, noteID)
					var resp struct {
						UploadID string `json:"upload_id"`
					}
					_ = json.Unmarshal(w.Body.Bytes(), &resp)
					results <- startResult{id: resp.UploadID, code: w.Code, body: w.Body.String()}
				}()
			}
			ready.Wait()
			close(start)
			done := make(chan struct{})
			go func() {
				workers.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("concurrent starts did not complete")
			}
			close(results)

			uploadID := ""
			for result := range results {
				if result.code != http.StatusOK {
					t.Fatalf("start status = %d: %s", result.code, result.body)
				}
				if result.id == "" {
					t.Fatal("start returned an empty upload ID")
				}
				if uploadID == "" {
					uploadID = result.id
				} else if result.id != uploadID {
					t.Fatalf("concurrent starts returned different upload IDs %q and %q", uploadID, result.id)
				}
			}
			var sessions int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM upload_sessions WHERE note_id = ?`, noteID).Scan(&sessions); err != nil {
				t.Fatal(err)
			}
			if sessions != 1 {
				t.Fatalf("sessions = %d, want one", sessions)
			}

			// Complete the single winning session without spawning a second
			// auto-finish path, then prove only one media file is created.
			covinfraWriteChunkFile(t, uploadID, 0, content)
			if _, err := s.db.Exec(`UPDATE upload_sessions SET chunks_done = '[0]' WHERE upload_id = ?`, uploadID); err != nil {
				t.Fatal(err)
			}
			finished := callFinish(t, s, noteID, uploadID)
			if finished.Code != http.StatusCreated {
				t.Fatalf("finish status = %d: %s", finished.Code, finished.Body.String())
			}
			var files int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&files); err != nil {
				t.Fatal(err)
			}
			if files != 1 {
				t.Fatalf("files = %d, want one", files)
			}
		})
	}
}
