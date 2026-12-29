package server

import (
	"context"
	"errors"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

func TestMediaTasksHonorCanceledJobContext(t *testing.T) {
	s, _ := newTestServerWithMedia(t)
	s.ocrClient = mockOCR{text: "must not run"}
	s.sttClient = mockSTT{text: "must not run"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name string
		run  func() error
	}{
		{
			name: "OCR file",
			run: func() error {
				_, err := s.ocrFileTask(ctx, &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":1}`)})
				return err
			},
		},
		{
			name: "STT file",
			run: func() error {
				_, err := s.sttFileTask(ctx, &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":1}`)})
				return err
			},
		},
		{
			name: "OCR ingest",
			run: func() error {
				_, err := s.ingestOCRToNoteTask(ctx, &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":1,"note_id":1}`)})
				return err
			},
		},
		{
			name: "STT ingest",
			run: func() error {
				_, err := s.ingestSTTToNoteTask(ctx, &jobs.RunContext{DB: s.db.DB, Payload: []byte(`{"file_id":1,"note_id":1}`)})
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.run(); !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want context.Canceled", err)
			}
		})
	}
}
