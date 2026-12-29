package server

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/media"
)

func TestSTTFileTaskReportsTruncatedTranscript(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	t.Setenv("PATH", t.TempDir()) // force whole-file STT without ffmpeg
	s.sttClient = mockSTT{text: strings.Repeat("x", media.MaxExtractedTextBytes+1)}
	note := helperCreateNoteRaw(t, s, `{"title":"N","body":"b"}`)
	rec, _, err := s.mediaService.CreateAttachment(context.Background(), note.ID, "rec.m4a", "audio/mp4", bytes.NewReader(fakeM4A()))
	if err != nil {
		t.Fatal(err)
	}

	message, err := s.sttFileTask(context.Background(), &jobs.RunContext{
		DB:      s.db.DB,
		Payload: []byte(fmt.Sprintf(`{"file_id":%d}`, rec.ID)),
	})
	if err != nil {
		t.Fatalf("sttFileTask: %v", err)
	}
	want := fmt.Sprintf("STT for file %d completed: %d chars (truncated)", rec.ID, media.MaxExtractedTextBytes)
	if message != want {
		t.Fatalf("message = %q, want %q", message, want)
	}
	var stored string
	if err := s.db.QueryRow(`SELECT stt_text FROM files_stt WHERE file_id = ?`, rec.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != media.MaxExtractedTextBytes {
		t.Fatalf("stored length = %d, want %d", len(stored), media.MaxExtractedTextBytes)
	}
}

func TestIngestSTTToNoteTaskReportsAndAppendsTruncatedTranscript(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	t.Setenv("PATH", t.TempDir())
	s.sttClient = mockSTT{text: strings.Repeat("x", media.MaxExtractedTextBytes+1)}
	note := helperCreateNoteRaw(t, s, `{"title":"N","body":"seed"}`)
	rec, _, err := s.mediaService.CreateAttachment(context.Background(), note.ID, "rec.m4a", "audio/mp4", bytes.NewReader(fakeM4A()))
	if err != nil {
		t.Fatal(err)
	}

	message, err := s.ingestSTTToNoteTask(context.Background(), &jobs.RunContext{
		DB:      s.db.DB,
		Payload: []byte(fmt.Sprintf(`{"file_id":%d,"note_id":%d}`, rec.ID, note.ID)),
	})
	if err != nil {
		t.Fatalf("ingestSTTToNoteTask: %v", err)
	}
	want := fmt.Sprintf("STT for file %d appended to note %d: %d chars (truncated)", rec.ID, note.ID, media.MaxExtractedTextBytes)
	if message != want {
		t.Fatalf("message = %q, want %q", message, want)
	}
	var body string
	if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, note.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	wantBody := "seed\n\n" + strings.Repeat("x", media.MaxExtractedTextBytes)
	if body != wantBody {
		t.Fatalf("body length = %d, want %d with capped transcript", len(body), len(wantBody))
	}
}
