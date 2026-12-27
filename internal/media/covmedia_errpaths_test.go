package media

// Error-path coverage tests: closed-DB failures, dropped-table failures,
// cache/replica failure injection, and chunked-transcription failure modes
// via fake ffmpeg/ffprobe binaries on PATH.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
)

// --- Closed-DB error paths ---

func TestCovmediaClosedDBErrorPaths(t *testing.T) {
	newClosedSvc := func(t *testing.T) *Service {
		t.Helper()
		svc, _ := newTestService(t)
		if err := svc.DB.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
		return svc
	}
	ctx := context.Background()

	t.Run("saveOCRResult", func(t *testing.T) {
		svc := newClosedSvc(t)
		_, err := svc.saveOCRResult(1, "text", "m")
		if err == nil || !strings.Contains(err.Error(), "ocr: save result") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("saveOCRError logs and returns result", func(t *testing.T) {
		svc := newClosedSvc(t)
		res, err := svc.saveOCRError(1, "m", errors.New("boom"))
		if err != nil {
			t.Errorf("saveOCRError must swallow the DB error, got %v", err)
		}
		if res == nil || !strings.Contains(res.Error, "boom") {
			t.Errorf("res = %+v", res)
		}
	})
	t.Run("saveSTTResult", func(t *testing.T) {
		svc := newClosedSvc(t)
		_, err := svc.saveSTTResult(1, "text", "m")
		if err == nil || !strings.Contains(err.Error(), "stt: save result") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("saveSTTError logs and returns result", func(t *testing.T) {
		svc := newClosedSvc(t)
		res, err := svc.saveSTTError(1, "m", errors.New("boom"))
		if err != nil {
			t.Errorf("saveSTTError must swallow the DB error, got %v", err)
		}
		if res == nil || !strings.Contains(res.Error, "boom") {
			t.Errorf("res = %+v", res)
		}
	})
	t.Run("GetOCRTextForNoteFiles", func(t *testing.T) {
		svc := newClosedSvc(t)
		if _, err := svc.GetOCRTextForNoteFiles(1); err == nil {
			t.Error("expected error")
		}
	})
	t.Run("GetSTTTextForNoteFiles", func(t *testing.T) {
		svc := newClosedSvc(t)
		if _, err := svc.GetSTTTextForNoteFiles(1); err == nil {
			t.Error("expected error")
		}
	})
	t.Run("FindNoteIDsByFileID", func(t *testing.T) {
		svc := newClosedSvc(t)
		if _, err := svc.FindNoteIDsByFileID(1); err == nil {
			t.Error("expected error")
		}
	})
	t.Run("RepairSweepTask", func(t *testing.T) {
		svc := newClosedSvc(t)
		if _, err := svc.RepairSweepTask(ctx, &jobs.RunContext{DB: svc.DB.DB}); err == nil {
			t.Error("expected error")
		}
	})
	t.Run("PendingInlineCleanupTask", func(t *testing.T) {
		svc := newClosedSvc(t)
		if _, err := svc.PendingInlineCleanupTask(ctx, &jobs.RunContext{DB: svc.DB.DB}); err == nil {
			t.Error("expected error")
		}
	})
	t.Run("CollectDeletableFilesAfterNoteDelete", func(t *testing.T) {
		svc := newClosedSvc(t)
		if _, err := svc.CollectDeletableFilesAfterNoteDelete(ctx, 1); err == nil {
			t.Error("expected error")
		}
	})
	t.Run("RemoveAttachment begin", func(t *testing.T) {
		svc := newClosedSvc(t)
		if err := svc.RemoveAttachment(ctx, 1, 1); err == nil {
			t.Error("expected error")
		}
	})
	t.Run("ReconcileInlineRefs begin", func(t *testing.T) {
		svc := newClosedSvc(t)
		if _, err := svc.ReconcileInlineRefs(ctx, 1, "body"); err == nil {
			t.Error("expected error")
		}
	})
	t.Run("CreateAttachment begin", func(t *testing.T) {
		svc := newClosedSvc(t)
		_, _, err := svc.CreateAttachment(ctx, 1, "f.bin", "application/octet-stream", strings.NewReader("x"))
		if err == nil {
			t.Error("expected error")
		}
	})
}

// --- Dropped-table error paths ---

func TestCovmediaDroppedTableErrorPaths(t *testing.T) {
	ctx := context.Background()

	t.Run("createFile insert file", func(t *testing.T) {
		svc, _ := newTestService(t)
		noteID := covmediaCreateNote(t, svc, "n")
		if _, err := svc.DB.Exec(`DROP TABLE files`); err != nil {
			t.Fatal(err)
		}
		_, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("x"))
		if err == nil || !strings.Contains(err.Error(), "insert file") {
			t.Errorf("err = %v, want 'insert file'", err)
		}
	})

	t.Run("createFile insert ref", func(t *testing.T) {
		svc, _ := newTestService(t)
		noteID := covmediaCreateNote(t, svc, "n")
		if _, err := svc.DB.Exec(`DROP TABLE files_refs`); err != nil {
			t.Fatal(err)
		}
		_, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("x"))
		if err == nil || !strings.Contains(err.Error(), "insert ref") {
			t.Errorf("err = %v, want 'insert ref'", err)
		}
	})

	t.Run("createFile insert s3 row", func(t *testing.T) {
		svc, _ := newTestService(t)
		noteID := covmediaCreateNote(t, svc, "n")
		if _, err := svc.DB.Exec(`DROP TABLE file_s3`); err != nil {
			t.Fatal(err)
		}
		_, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("x"))
		if err == nil || !strings.Contains(err.Error(), "insert s3 row") {
			t.Errorf("err = %v, want 'insert s3 row'", err)
		}
	})

	t.Run("RemoveAttachment delete ref", func(t *testing.T) {
		svc, _ := newTestService(t)
		if _, err := svc.DB.Exec(`DROP TABLE files_refs`); err != nil {
			t.Fatal(err)
		}
		err := svc.RemoveAttachment(ctx, 1, 1)
		if err == nil || !strings.Contains(err.Error(), "delete ref") {
			t.Errorf("err = %v, want 'delete ref'", err)
		}
	})

	t.Run("ReconcileInlineRefs delete old refs", func(t *testing.T) {
		svc, _ := newTestService(t)
		if _, err := svc.DB.Exec(`DROP TABLE files_refs`); err != nil {
			t.Fatal(err)
		}
		_, err := svc.ReconcileInlineRefs(ctx, 1, "body")
		if err == nil || !strings.Contains(err.Error(), "delete old inline refs") {
			t.Errorf("err = %v, want 'delete old inline refs'", err)
		}
	})

	t.Run("ReconcileInlineRefs insert ref FK violation", func(t *testing.T) {
		svc, _ := newTestService(t)
		noteID := covmediaCreateNote(t, svc, "n")
		// Reference a file ID that does not exist: the files_refs foreign
		// key rejects the insert.
		body := fmt.Sprintf("see [f](/file/%d/999999)", noteID)
		_, err := svc.ReconcileInlineRefs(ctx, noteID, body)
		if err == nil || !strings.Contains(err.Error(), "insert inline ref") {
			t.Errorf("err = %v, want 'insert inline ref'", err)
		}
	})

	t.Run("ReconcileInlineRefs query unreferenced pending", func(t *testing.T) {
		svc, _ := newTestService(t)
		noteID := covmediaCreateNote(t, svc, "n")
		// Replace files with a minimal table that keeps the parent key
		// (so the files_refs DELETE still prepares) but lacks the columns
		// the pending-inline query selects.
		if _, err := svc.DB.Exec(`DROP TABLE files`); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DB.Exec(`CREATE TABLE files (id INTEGER PRIMARY KEY)`); err != nil {
			t.Fatal(err)
		}
		// Empty body: no refs to insert, so execution reaches the
		// pending-inline query, which fails on the missing column.
		_, err := svc.ReconcileInlineRefs(ctx, noteID, "no refs here")
		if err == nil || !strings.Contains(err.Error(), "query unreferenced pending") {
			t.Errorf("err = %v, want 'query unreferenced pending'", err)
		}
	})
}

// --- Failure-injection paths ---

func TestCovmediaCreatePendingInlineCreateFailure(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	store.failPut["primary"] = true
	store.failPut["backup"] = true
	_, _, err := svc.CreatePendingInline(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("x"))
	if err == nil {
		t.Error("expected CreatePendingInline to fail when all replicas fail")
	}
}

func TestCovmediaCleanupFailedUploadDeleteErrors(t *testing.T) {
	wrapper := newCovmediaStoreWrapper()
	svc := covmediaNewServiceWithStore(t, wrapper)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	// All uploads fail AND all cleanup deletes fail: the delete errors are
	// logged best-effort, the create still reports the upload failure.
	wrapper.failPut["primary"] = true
	wrapper.failPut["backup"] = true
	wrapper.failDelete["primary"] = true
	wrapper.failDelete["backup"] = true

	_, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", strings.NewReader("x"))
	if err == nil || !strings.Contains(err.Error(), "all 2 replica uploads failed") {
		t.Errorf("err = %v", err)
	}
}

func TestCovmediaReadFileCachePutFailureStillServes(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	// Point the cache root under a regular file: every cache operation
	// fails, but reads must still be served from replicas.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.Cache = Cache{Root: filepath.Join(blocker, "cache")}

	plaintext := []byte("served despite broken cache")
	rec, _, err := svc.CreateAttachment(ctx, noteID, "f.bin", "application/octet-stream", bytes.NewReader(plaintext))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	var out bytes.Buffer
	if _, err := svc.ReadFile(ctx, rec.ID, &out); err != nil {
		t.Fatalf("ReadFile with broken cache: %v", err)
	}
	if !bytes.Equal(out.Bytes(), plaintext) {
		t.Error("decrypted data doesn't match plaintext")
	}
}

func TestCovmediaCacheDeleteError(t *testing.T) {
	root := t.TempDir()
	c := Cache{Root: root}
	// A non-empty DIRECTORY at the cache file path makes os.Remove fail.
	path := c.PathFor(1, "sha")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "inner"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := c.Delete(1, "sha")
	if err == nil || !strings.Contains(err.Error(), "delete cache") {
		t.Errorf("err = %v, want 'delete cache'", err)
	}
}

func TestCovmediaCachePutRenameError(t *testing.T) {
	root := t.TempDir()
	c := Cache{Root: root}
	// A non-empty directory at the destination path makes the atomic
	// rename fail.
	dst := c.PathFor(1, "sha")
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "inner"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := c.Put(1, "sha", strings.NewReader("data"))
	if err == nil || !strings.Contains(err.Error(), "rename to cache") {
		t.Errorf("err = %v, want 'rename to cache'", err)
	}
}

func TestCovmediaCollectDeletablePendingQueryError(t *testing.T) {
	svc, _ := newTestService(t)
	// The refs query runs first (files_refs still exists); the
	// pending-inline query then fails on the dropped files table.
	if _, err := svc.DB.Exec(`DROP TABLE files`); err != nil {
		t.Fatal(err)
	}
	_, err := svc.CollectDeletableFilesAfterNoteDelete(context.Background(), 1)
	if err == nil {
		t.Error("expected error from dropped files table")
	}
}

func TestCovmediaRepairSweepTaskScanError(t *testing.T) {
	svc, _ := newTestService(t)
	// Recreate file_s3 with retry_count as TEXT: the due-row query still
	// matches, but scanning 'abc' into an int fails.
	if _, err := svc.DB.Exec(`DROP TABLE file_s3`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`CREATE TABLE file_s3 (
		file_id INTEGER, endpoint_id TEXT, state TEXT,
		next_retry_at DATETIME, retry_count TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`INSERT INTO file_s3 (file_id, endpoint_id, state, next_retry_at, retry_count)
		VALUES (1, 'primary', 'upload_failed', NULL, 'abc')`); err != nil {
		t.Fatal(err)
	}
	_, err := svc.RepairSweepTask(context.Background(), &jobs.RunContext{DB: svc.DB.DB})
	if err == nil {
		t.Error("expected scan error from TEXT retry_count")
	}
}

// --- hashReadSeeker error paths ---

// covmediaFakeSeeker fails on demand: readErr fails the copy, seekErrAt
// fails the Nth Seek call (1-based).
type covmediaFakeSeeker struct {
	readErr   error
	seekErrAt int
	seeks     int
}

func (f *covmediaFakeSeeker) Read([]byte) (int, error) {
	if f.readErr != nil {
		return 0, f.readErr
	}
	return 0, io.EOF
}

func (f *covmediaFakeSeeker) Seek(int64, int) (int64, error) {
	f.seeks++
	if f.seekErrAt == f.seeks {
		return 0, errors.New("seek failed")
	}
	return 0, nil
}

func TestCovmediaHashReadSeekerErrorPaths(t *testing.T) {
	// Read failure during hashing.
	if _, err := hashReadSeeker(&covmediaFakeSeeker{readErr: errors.New("read failed")}); err == nil {
		t.Error("expected error from failing reader")
	}
	// Failure rewinding after the hash.
	if _, err := hashReadSeeker(&covmediaFakeSeeker{seekErrAt: 2}); err == nil {
		t.Error("expected error from failing rewind seek")
	}
}

// --- S3 List parse-url error path ---

func TestCovmediaS3ListParseURLError(t *testing.T) {
	store := NewS3Store()
	ep := EndpointConfig{
		ID: "bad", Bucket: "b", Endpoint: "://bad",
		AccessKeyID: "x", SecretAccessKey: "y", ForcePathStyle: true,
	}
	if _, err := store.List(context.Background(), ep, "files/"); err == nil ||
		!strings.Contains(err.Error(), "parse base url") {
		t.Errorf("List err = %v, want 'parse base url'", err)
	}
	if _, err := store.ListObjects(context.Background(), ep, "files/"); err == nil ||
		!strings.Contains(err.Error(), "parse base url") {
		t.Errorf("ListObjects err = %v, want 'parse base url'", err)
	}
}

// --- transcribeChunked failure modes via fake ffmpeg/ffprobe ---

// covmediaFakeFFmpeg installs fake ffprobe/ffmpeg binaries at the front of
// PATH. ffprobeScript prints the probe output; ffmpegScript is the cut
// command (its last argument is the output path).
func covmediaFakeFFmpeg(t *testing.T, ffprobeScript, ffmpegScript string) {
	t.Helper()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "ffprobe"), []byte(ffprobeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ffmpeg"), []byte(ffmpegScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

const covmediaFFprobe60s = "#!/bin/sh\necho 60\n"

func TestCovmediaTranscribeChunkedCutFailure(t *testing.T) {
	covmediaFakeFFmpeg(t, covmediaFFprobe60s, "#!/bin/sh\nexit 1\n")
	svc, _ := newTestService(t)

	_, err := svc.transcribeChunked(context.Background(), &covmediaFakeSTTer{text: "x"}, []byte("audio"), "in.wav")
	if err == nil || !strings.Contains(err.Error(), "cut chunk") {
		t.Errorf("err = %v, want 'cut chunk'", err)
	}
}

func TestCovmediaTranscribeChunkedMissingChunkFile(t *testing.T) {
	// ffmpeg "succeeds" but never writes the output file.
	covmediaFakeFFmpeg(t, covmediaFFprobe60s, "#!/bin/sh\nexit 0\n")
	svc, _ := newTestService(t)

	_, err := svc.transcribeChunked(context.Background(), &covmediaFakeSTTer{text: "x"}, []byte("audio"), "in.wav")
	if err == nil || !strings.Contains(err.Error(), "read chunk 0") {
		t.Errorf("err = %v, want 'read chunk 0'", err)
	}
}

func TestCovmediaTranscribeChunkedSTTChunkError(t *testing.T) {
	// ffmpeg writes a dummy chunk file; the STT model fails on chunk 0.
	covmediaFakeFFmpeg(t, covmediaFFprobe60s, "#!/bin/sh\nfor last in \"$@\"; do :; done\nprintf 'fakewav' > \"$last\"\n")
	svc, _ := newTestService(t)

	_, err := svc.transcribeChunked(context.Background(), &covmediaFakeSTTer{err: errors.New("chunk exploded")}, []byte("audio"), "in.wav")
	if err == nil || !strings.Contains(err.Error(), "stt: chunk 0") {
		t.Errorf("err = %v, want 'stt: chunk 0'", err)
	}
}

func TestCovmediaTranscribeChunkedSuccess(t *testing.T) {
	covmediaFakeFFmpeg(t, covmediaFFprobe60s, "#!/bin/sh\nfor last in \"$@\"; do :; done\nprintf 'fakewav' > \"$last\"\n")
	svc, _ := newTestService(t)

	// 60 seconds -> windows [0,30), [27,57), [54,60): exactly 3 chunks.
	rec := &recordingSTTer{}
	text, err := svc.transcribeChunked(context.Background(), rec, []byte("audio"), "in.wav")
	if err != nil {
		t.Fatalf("transcribeChunked: %v", err)
	}
	if text != "part00 part01 part02" {
		t.Errorf("merged text = %q, want %q", text, "part00 part01 part02")
	}
	rec.mu.Lock()
	calls := append([]sttCall(nil), rec.calls...)
	rec.mu.Unlock()
	if len(calls) != 3 {
		t.Fatalf("expected 3 chunk calls, got %d", len(calls))
	}
	for i, want := range []string{"chunk_000.wav", "chunk_001.wav", "chunk_002.wav"} {
		if calls[i].filename != want {
			t.Errorf("call %d filename = %q, want %q", i, calls[i].filename, want)
		}
	}
}

// TestCovmediaTranscribeFileFallsBackWhenChunkedFails pins the contract that
// a chunking failure never fails the transcription: the whole-file request
// is the fallback.
func TestCovmediaTranscribeFileFallsBackWhenChunkedFails(t *testing.T) {
	covmediaFakeFFmpeg(t, covmediaFFprobe60s, "#!/bin/sh\nexit 1\n")
	svc, _ := newTestService(t)

	plaintext := []byte("whole file audio")
	fake := &covmediaFakeSTTer{text: "whole file text"}
	text, err := svc.transcribeFile(context.Background(), fake, plaintext, "in.wav", 1)
	if err != nil {
		t.Fatalf("transcribeFile: %v", err)
	}
	if text != "whole file text" {
		t.Errorf("text = %q", text)
	}
	if fake.callCount() != 1 {
		t.Errorf("expected exactly 1 whole-file call, got %d", fake.callCount())
	}
	fake.mu.Lock()
	got := fake.calls[0].data
	fake.mu.Unlock()
	if !bytes.Equal(got, plaintext) {
		t.Error("fallback must pass the whole plaintext to the model")
	}
}
