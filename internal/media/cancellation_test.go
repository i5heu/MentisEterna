package media

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type mediaLimitOCRFunc func([]byte) (string, error)

func (f mediaLimitOCRFunc) RunOCR(data []byte) (string, error) { return f(data) }

type mediaLimitSTTFunc func([]byte, string) (string, error)

func (f mediaLimitSTTFunc) RunSTT(data []byte, filename string) (string, error) {
	return f(data, filename)
}

func TestMediaEntryPointsHonorCancellationDuringModel(t *testing.T) {
	t.Run("OCR", func(t *testing.T) {
		svc, _ := newTestService(t)
		noteID := covmediaCreateNote(t, svc, "OCR cancellation")
		rec, _, err := svc.CreateAttachment(context.Background(), noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		client := mediaLimitOCRFunc(func([]byte) (string, error) {
			cancel()
			return "late result", nil
		})

		result, err := svc.RunOCRForFile(ctx, rec.ID, client)
		if !errors.Is(err, context.Canceled) || result != nil {
			t.Fatalf("result = %+v, error = %v; want context.Canceled", result, err)
		}
		var count int
		if err := svc.DB.QueryRow(`SELECT COUNT(*) FROM files_ocr WHERE file_id = ?`, rec.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("saved %d OCR rows after cancellation", count)
		}
	})

	t.Run("STT", func(t *testing.T) {
		svc, _ := newTestService(t)
		fileID, _, _ := covmediaInsertAudioFile(t, svc, "stt-cancellation", "audio.wav", "audio/wav", []byte("audio"))
		t.Setenv("PATH", t.TempDir())
		ctx, cancel := context.WithCancel(context.Background())
		client := mediaLimitSTTFunc(func([]byte, string) (string, error) {
			cancel()
			return "late result", nil
		})

		result, err := svc.RunSTTForFile(ctx, fileID, client)
		if !errors.Is(err, context.Canceled) || result != nil {
			t.Fatalf("result = %+v, error = %v; want context.Canceled", result, err)
		}
		var count int
		if err := svc.DB.QueryRow(`SELECT COUNT(*) FROM files_stt WHERE file_id = ?`, fileID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("saved %d STT rows after cancellation", count)
		}
	})
}

func TestTranscribeOpenFileCancellationSkipsWholeFileFallback(t *testing.T) {
	covmediaFakeFFmpeg(t, covmediaFFprobe60s, "#!/bin/sh\nfor last in \"$@\"; do :; done\nprintf 'fakewav' > \"$last\"\n")
	input, err := os.CreateTemp(t.TempDir(), "input-*.wav")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if _, err := input.WriteString("audio"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	client := mediaLimitSTTFunc(func([]byte, string) (string, error) {
		calls++
		cancel()
		return "late result", nil
	})

	_, _, err = (&Service{}).transcribeOpenFile(ctx, client, input, "input.wav", 1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if calls != 1 {
		t.Fatalf("model calls = %d, want 1 with no whole-file fallback after cancellation", calls)
	}
}

func TestTranscribeChunkedPathRemovesChunksBeforeModel(t *testing.T) {
	covmediaFakeFFmpeg(t, covmediaFFprobe60s, "#!/bin/sh\nfor last in \"$@\"; do :; done\nprintf 'fakewav' > \"$last\"\n")
	srcPath := filepath.Join(t.TempDir(), "input.wav")
	if err := os.WriteFile(srcPath, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	chunkDir := t.TempDir()
	var entriesDuringCall []int
	client := mediaLimitSTTFunc(func([]byte, string) (string, error) {
		entries, err := os.ReadDir(chunkDir)
		if err != nil {
			return "", err
		}
		entriesDuringCall = append(entriesDuringCall, len(entries))
		return "word", nil
	})

	_, truncated, err := (&Service{}).transcribeChunkedPath(context.Background(), client, srcPath, chunkDir)
	if err != nil {
		t.Fatalf("transcribeChunkedPath: %v", err)
	}
	if truncated {
		t.Fatal("short transcript marked truncated")
	}
	if len(entriesDuringCall) != 3 {
		t.Fatalf("model calls = %d, want 3", len(entriesDuringCall))
	}
	for i, count := range entriesDuringCall {
		if count != 0 {
			t.Fatalf("chunk directory held %d files during call %d", count, i)
		}
	}
}

func TestRunSTTForFileCancellationUnblocksLockWaiter(t *testing.T) {
	svc, _ := newTestService(t)
	fileID, _, _ := covmediaInsertAudioFile(t, svc, "stt-lock-cancellation", "audio.wav", "audio/wav", []byte("audio"))
	t.Setenv("PATH", t.TempDir())
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	first := &blockingSTTer{entered: make(chan struct{}), release: release}
	firstDone := make(chan error, 1)
	go func() {
		_, err := svc.RunSTTForFile(context.Background(), fileID, first)
		firstDone <- err
	}()
	select {
	case <-first.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first transcription did not enter the model")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	secondDone := make(chan error, 1)
	secondCalls := 0
	go func() {
		client := mediaLimitSTTFunc(func([]byte, string) (string, error) {
			secondCalls++
			return "must not run", nil
		})
		_, err := svc.RunSTTForFile(ctx, fileID, client)
		secondDone <- err
	}()
	time.Sleep(50 * time.Millisecond) // let the second caller queue on the held lock
	cancel()
	select {
	case err := <-secondDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("second caller error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled caller remained blocked on the per-file lock")
	}
	if secondCalls != 0 {
		t.Fatalf("canceled waiter reached the model %d times", secondCalls)
	}

	unblock()
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first transcription: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first transcription did not finish after release")
	}
}

func TestExtractPDFSearchTextReaderContextCanceled(t *testing.T) {
	data := makeMediaLimitPDF("(abc) Tj")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	text, truncated, err := extractPDFSearchTextReaderContext(ctx, bytes.NewReader(data), int64(len(data)), 1024)
	if !errors.Is(err, context.Canceled) || text != "" || truncated {
		t.Fatalf("text = %q, truncated = %t, error = %v; want context.Canceled", text, truncated, err)
	}
}
