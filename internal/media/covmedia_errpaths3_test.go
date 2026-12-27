package media

// Third round of error-path coverage: S3 request-construction and body-read
// failures, ListObjects pagination, replica body-read/decrypt skip loops in
// OCR/STT, cache-put failure logs, and scan errors via schema surgery.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCovmediaS3ListObjectsPagination(t *testing.T) {
	var rawQueries []string
	page := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawQueries = append(rawQueries, r.URL.RawQuery)
		page++
		w.Header().Set("Content-Type", "application/xml")
		if page == 1 {
			_, _ = fmt.Fprint(w, `<ListBucketResult><IsTruncated>true</IsTruncated>`+
				`<NextContinuationToken>tok2</NextContinuationToken>`+
				`<Contents><Key>files/a</Key><Size>10</Size></Contents></ListBucketResult>`)
			return
		}
		_, _ = fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`+
			`<Contents><Key>files/b</Key><Size>20</Size></Contents></ListBucketResult>`)
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	objs, err := store.ListObjects(context.Background(), covmediaS3EP(server), "files/")
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}
	want := []S3ObjectInfo{{Key: "files/a", Size: 10}, {Key: "files/b", Size: 20}}
	if len(objs) != 2 || objs[0] != want[0] || objs[1] != want[1] {
		t.Errorf("objs = %+v, want %+v", objs, want)
	}
	if len(rawQueries) != 2 || !strings.Contains(rawQueries[1], "continuation-token=tok2") {
		t.Errorf("queries = %v, want second page with continuation-token=tok2", rawQueries)
	}
}

func TestCovmediaS3NewRequestErrors(t *testing.T) {
	store := NewS3Store()
	// ForcePathStyle builds the URL by sprintf without parsing, so the
	// invalid endpoint survives objectURL and fails request construction.
	ep := EndpointConfig{
		ID: "bad", Bucket: "b", Endpoint: "://bad",
		AccessKeyID: "x", SecretAccessKey: "y", ForcePathStyle: true,
	}
	ctx := context.Background()

	if _, err := store.Put(ctx, ep, "k", strings.NewReader("x"), 1); err == nil {
		t.Error("Put: expected request construction error")
	}
	if _, err := store.Get(ctx, ep, "k"); err == nil {
		t.Error("Get: expected request construction error")
	}
	if err := store.Delete(ctx, ep, "k"); err == nil {
		t.Error("Delete: expected request construction error")
	}
}

func TestCovmediaS3ListBodyReadError(t *testing.T) {
	// The handler promises more bytes than it writes: the client's body
	// read fails with an unexpected EOF.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<ListBucketResult>"))
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	ep := covmediaS3EP(server)

	if _, err := store.List(context.Background(), ep, "files/"); err == nil ||
		!strings.Contains(err.Error(), "read list body") {
		t.Errorf("List err = %v, want 'read list body'", err)
	}
	if _, err := store.ListObjects(context.Background(), ep, "files/"); err == nil ||
		!strings.Contains(err.Error(), "read list body") {
		t.Errorf("ListObjects err = %v, want 'read list body'", err)
	}
}

func TestCovmediaPreparePayloadTempError(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "nonexistent"))
	nonSeeker := struct{ io.Reader }{strings.NewReader("x")}
	if _, _, _, err := preparePayload(nonSeeker); err == nil {
		t.Error("expected temp-file creation error")
	}
}

func TestCovmediaOCRReplicaBodyReadError(t *testing.T) {
	wrapper := newCovmediaStoreWrapper()
	svc := covmediaNewServiceWithStore(t, wrapper)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")

	rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Cache.Delete(rec.ID, rec.CiphertextSHA256); err != nil {
		t.Fatal(err)
	}
	// Primary's body fails mid-read: the loop must continue to backup.
	wrapper.errGetBody["primary"] = true

	fake := &covmediaFakeOCRer{text: "via backup"}
	res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if res.OCRText != "via backup" {
		t.Errorf("result = %+v", res)
	}
}

func TestCovmediaSTTReplicaSkipLoops(t *testing.T) {
	ctx := context.Background()

	t.Run("body read error continues", func(t *testing.T) {
		wrapper := newCovmediaStoreWrapper()
		svc := covmediaNewServiceWithStore(t, wrapper)
		plaintext := []byte("stt audio bytes")
		fileID, cipherSHA, cipherData := covmediaInsertAudioFile(t, svc, "stt-skip-1", "clip.mpeg", "audio/mpeg", plaintext)
		covmediaPlantStore(wrapper.fakeReplicaStore, svc, "stt-skip-1", cipherData)
		if err := svc.Cache.Delete(fileID, cipherSHA); err != nil {
			t.Fatal(err)
		}
		wrapper.errGetBody["primary"] = true

		fake := &covmediaFakeSTTer{text: "via backup"}
		res, err := svc.RunSTTForFile(ctx, fileID, fake)
		if err != nil {
			t.Fatalf("RunSTTForFile: %v", err)
		}
		if res.STTText != "via backup" {
			t.Errorf("result = %+v", res)
		}
	})

	t.Run("decrypt failure continues", func(t *testing.T) {
		wrapper := newCovmediaStoreWrapper()
		svc := covmediaNewServiceWithStore(t, wrapper)
		plaintext := []byte("stt audio bytes")
		fileID, cipherSHA, cipherData := covmediaInsertAudioFile(t, svc, "stt-skip-2", "clip.mpeg", "audio/mpeg", plaintext)
		covmediaPlantStore(wrapper.fakeReplicaStore, svc, "stt-skip-2", cipherData)
		if err := svc.Cache.Delete(fileID, cipherSHA); err != nil {
			t.Fatal(err)
		}
		// Corrupt only the primary copy.
		wrapper.mu.Lock()
		data := wrapper.objects["primary/stt-skip-2"]
		data[len(data)-1] ^= 0xFF
		wrapper.objects["primary/stt-skip-2"] = data
		wrapper.mu.Unlock()

		fake := &covmediaFakeSTTer{text: "via backup after corrupt primary"}
		res, err := svc.RunSTTForFile(ctx, fileID, fake)
		if err != nil {
			t.Fatalf("RunSTTForFile: %v", err)
		}
		if res.STTText != "via backup after corrupt primary" {
			t.Errorf("result = %+v", res)
		}
	})
}

// covmediaBreakCacheRoot points the service cache under a regular file so
// every cache operation fails while replicas still serve.
func covmediaBreakCacheRoot(t *testing.T, svc *Service) {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.Cache = Cache{Root: filepath.Join(blocker, "cache")}
}

func TestCovmediaOCRCachePutFailureLog(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")
	covmediaBreakCacheRoot(t, svc)

	// createFile's own cache put fails (logged); the upload still succeeds.
	rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	// RunOCRForFile: cache open fails, replica fetch succeeds, the
	// re-cache put fails (logged) and OCR still runs.
	fake := &covmediaFakeOCRer{text: "ocr despite broken cache"}
	res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if res.OCRText != "ocr despite broken cache" {
		t.Errorf("result = %+v", res)
	}
}

func TestCovmediaSTTCachePutFailureLog(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "n")
	covmediaBreakCacheRoot(t, svc)

	// ID3 header sniffs as audio/mpeg; the trailing garbage is unprobeable,
	// so transcription falls back to one whole-file request.
	plaintext := []byte("ID3\x04\x00\x00\x00\x00\x00\x00not really audio")
	rec, _, err := svc.CreateAttachment(ctx, noteID, "clip.mp3", "audio/mpeg", bytes.NewReader(plaintext))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if rec.MimeType != "audio/mpeg" {
		t.Fatalf("mime = %q, want audio/mpeg", rec.MimeType)
	}

	fake := &covmediaFakeSTTer{text: "stt despite broken cache"}
	res, err := svc.RunSTTForFile(ctx, rec.ID, fake)
	if err != nil {
		t.Fatalf("RunSTTForFile: %v", err)
	}
	if res.STTText != "stt despite broken cache" {
		t.Errorf("result = %+v", res)
	}
}

func TestCovmediaFindNoteIDsByFileIDScanError(t *testing.T) {
	svc, _ := newTestService(t)
	// TEXT note_id: the refs query returns a row that fails to scan.
	if _, err := svc.DB.Exec(`DROP TABLE files_refs`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`CREATE TABLE files_refs (note_id TEXT, file_id INTEGER, ref_kind TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES ('abc', 1, 'attachment')`); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.FindNoteIDsByFileID(1); err == nil {
		t.Error("expected scan error from TEXT note_id")
	}
}

func TestCovmediaTranscribeChunkedTempDirError(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "nonexistent"))
	svc, _ := newTestService(t)
	_, err := svc.transcribeChunked(context.Background(), &covmediaFakeSTTer{text: "x"}, []byte("audio"), "in.wav")
	if err == nil || !strings.Contains(err.Error(), "stt: temp dir") {
		t.Errorf("err = %v, want 'stt: temp dir'", err)
	}
}
