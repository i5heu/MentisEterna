package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func createBodyRaceNote(t *testing.T, s *Server, body *string) int64 {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO notes (title) VALUES ('body-race')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("note id: %v", err)
	}
	if body != nil {
		if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, *body); err != nil {
			t.Fatalf("insert body: %v", err)
		}
	}
	return noteID
}

func bodyRaceBodies(t *testing.T, s *Server, noteID int64) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT body FROM updates WHERE note_id = ? ORDER BY id`, noteID)
	if err != nil {
		t.Fatalf("load bodies: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatalf("scan body: %v", err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate bodies: %v", err)
	}
	return bodies
}

func assertConcurrentAppends(t *testing.T, s *Server) {
	t.Helper()
	noteID := createBodyRaceNote(t, s, nil)
	const total = 24
	start := make(chan struct{})
	errs := make(chan error, total)
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if err := s.appendNoteTextContext(context.Background(), noteID, fmt.Sprintf("chunk-%02d", i)); err != nil {
				errs <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("appendNoteText: %v", err)
	}
	if t.Failed() {
		return
	}

	bodies := bodyRaceBodies(t, s, noteID)
	if len(bodies) != total {
		t.Fatalf("history rows = %d, want %d", len(bodies), total)
	}
	latest := bodies[len(bodies)-1]
	for i := 0; i < total; i++ {
		want := fmt.Sprintf("chunk-%02d", i)
		if strings.Count(latest, want) != 1 {
			t.Errorf("latest body missing or duplicating %q: %q", want, latest)
		}
	}
}

func TestAppendNoteTextConcurrentNoLostAppendsFileDB(t *testing.T) {
	assertConcurrentAppends(t, newTestServer(t))
}

func TestAppendNoteTextConcurrentNoLostAppendsMemoryDB(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	s.mediaService = nil
	assertConcurrentAppends(t, s)
}

func assertAppendPlaceholderRace(t *testing.T, s *Server) {
	t.Helper()
	initial := "before\n\n![pic.png](__upload__:race-token)\n\nafter"
	noteID := createBodyRaceNote(t, s, &initial)
	finishResult := `{"file":{"url":"/file/1/4242","filename":"pic.png"},"markdown":"![pic.png](/file/1/4242)"}`
	if _, err := s.db.Exec(`INSERT INTO upload_sessions
		(upload_id, note_id, filename, mime_type, total_size, chunk_size, total_chunks,
		 status, finish_result, placeholder_token, expires_at)
		VALUES ('race-upload', ?, 'pic.png', 'image/png', 11, 11, 1,
		        'done', ?, 'race-token', ?)`,
		noteID, finishResult, time.Now().UTC().Add(time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatalf("seed upload session: %v", err)
	}

	const total = 16
	start := make(chan struct{})
	errs := make(chan error, total+1)
	type persistResult struct {
		changed bool
		err     error
	}
	persisted := make(chan persistResult, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		_, changed, err := s.persistResolvedUploadPlaceholders(noteID)
		persisted <- persistResult{changed: changed, err: err}
	}()
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if err := s.appendNoteTextContext(context.Background(), noteID, fmt.Sprintf("chunk-%02d", i)); err != nil {
				errs <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	result := <-persisted
	if result.err != nil {
		t.Errorf("persistResolvedUploadPlaceholders: %v", result.err)
	}
	if !result.changed {
		t.Error("placeholder resolution was lost")
	}
	for err := range errs {
		t.Errorf("appendNoteText: %v", err)
	}
	if t.Failed() {
		return
	}

	bodies := bodyRaceBodies(t, s, noteID)
	if len(bodies) != total+2 {
		t.Fatalf("history rows = %d, want %d", len(bodies), total+2)
	}
	latest := bodies[len(bodies)-1]
	if strings.Contains(latest, "__upload__:race-token") || !strings.Contains(latest, "![pic.png](/file/1/4242)") {
		t.Errorf("latest body did not retain placeholder resolution: %q", latest)
	}
	for i := 0; i < total; i++ {
		want := fmt.Sprintf("chunk-%02d", i)
		if strings.Count(latest, want) != 1 {
			t.Errorf("latest body missing or duplicating %q: %q", want, latest)
		}
	}
}

func TestAppendNoteTextRaceWithPlaceholderResolutionFileDB(t *testing.T) {
	assertAppendPlaceholderRace(t, newTestServer(t))
}

func TestAppendNoteTextRaceWithPlaceholderResolutionMemoryDB(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	s.mediaService = nil
	assertAppendPlaceholderRace(t, s)
}
