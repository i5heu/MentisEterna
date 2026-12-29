package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ledongthuc/pdf"
)

func TestDecryptToWriterRejectsForgedLengths(t *testing.T) {
	key := make([]byte, 32)
	nonce := make([]byte, nonceSize)
	header := func(chunkSize uint32) []byte {
		data := make([]byte, 9)
		copy(data, objectMagic)
		data[4] = 1
		binary.BigEndian.PutUint32(data[5:9], chunkSize)
		return data
	}
	withChunkLength := func(chunkSize, plainLen uint32) []byte {
		data := header(chunkSize)
		var length [4]byte
		binary.BigEndian.PutUint32(length[:], plainLen)
		return append(data, length[:]...)
	}

	tests := []struct {
		name    string
		data    []byte
		wantErr string
	}{
		{name: "zero header chunk size", data: header(0), wantErr: "invalid chunk size 0"},
		{name: "oversize header chunk size", data: header(maxChunkPlainSize + 1), wantErr: "invalid chunk size"},
		{name: "zero chunk plaintext length", data: withChunkLength(1024, 0), wantErr: "invalid chunk 0 plaintext length 0"},
		{name: "oversize chunk plaintext length", data: withChunkLength(1024, 1025), wantErr: "maximum 1024"},
		{name: "forged four gigabyte chunk", data: withChunkLength(maxChunkPlainSize, ^uint32(0)), wantErr: "plaintext length 4294967295"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := DecryptToWriter(context.Background(), bytes.NewReader(tt.data), io.Discard, key, nonce)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestReadPlaintextPrefixExactAndOversize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plain.bin")
	if err := os.WriteFile(path, []byte("abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := readPlaintextPrefix(file, 6, "test input")
	_ = file.Close()
	if err != nil || string(data) != "abcdef" {
		t.Fatalf("exact-limit read = %q, %v", data, err)
	}

	file, err = os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err = readPlaintextPrefix(file, 5, "test input")
	_ = file.Close()
	if err == nil || !strings.Contains(err.Error(), "test input size 6 exceeds limit of 5 bytes") || data != nil {
		t.Fatalf("oversize read = %q, %v", data, err)
	}
	if err := checkPlaintextSize(1, 0, "test input"); err == nil {
		t.Fatal("nonpositive limit must fail")
	}

	sparsePath := filepath.Join(t.TempDir(), "chunk.wav")
	sparse, err := os.Create(sparsePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := sparse.Truncate(MaxSTTChunkBytes + 1); err != nil {
		_ = sparse.Close()
		t.Fatal(err)
	}
	_ = sparse.Close()
	if _, err := readPlaintextPathPrefix(sparsePath, MaxSTTChunkBytes, "STT chunk"); err == nil || !strings.Contains(err.Error(), "STT chunk size") {
		t.Fatalf("sparse chunk error = %v, want size limit", err)
	}
}

func TestRunOCRForFileRejectsOversizeImage(t *testing.T) {
	svc, _ := newTestService(t)
	fileID, _, _ := covmediaInsertAudioFile(t, svc, "large-image", "scan.png", "image/png", covmediaPNG)
	if _, err := svc.DB.Exec(`UPDATE files SET size_bytes = ? WHERE id = ?`, MaxOCRImageBytes+1, fileID); err != nil {
		t.Fatal(err)
	}
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)
	fake := &covmediaFakeOCRer{text: "must not run"}

	result, err := svc.RunOCRForFile(context.Background(), fileID, fake)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if !strings.Contains(result.Error, "OCR image size") || !strings.Contains(result.Error, "exceeds limit") {
		t.Fatalf("result.Error = %q, want explicit size error", result.Error)
	}
	if fake.callCount() != 0 {
		t.Fatalf("model calls = %d, want 0", fake.callCount())
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary files remain: %v", entries)
	}
}

func TestRunOCRForFileCapsModelOutputAndCleansTemp(t *testing.T) {
	svc, _ := newTestService(t)
	noteID := covmediaCreateNote(t, svc, "OCR output cap")
	rec, _, err := svc.CreateAttachment(context.Background(), noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatal(err)
	}
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)
	fake := &covmediaFakeOCRer{text: strings.Repeat("x", MaxExtractedTextBytes+123)}

	result, err := svc.RunOCRForFile(context.Background(), rec.ID, fake)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if !result.Truncated || len(result.OCRText) != MaxExtractedTextBytes {
		t.Fatalf("result length = %d, truncated = %t", len(result.OCRText), result.Truncated)
	}
	stored, err := svc.GetOCRResult(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.OCRText) != MaxExtractedTextBytes {
		t.Fatalf("stored length = %d, want %d", len(stored.OCRText), MaxExtractedTextBytes)
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary files remain: %v", entries)
	}
}

func TestRunSTTForFileCapsModelOutputAndCleansTemp(t *testing.T) {
	svc, _ := newTestService(t)
	fileID, _, _ := covmediaInsertAudioFile(t, svc, "stt-output", "audio.wav", "audio/wav", []byte("audio"))
	t.Setenv("PATH", t.TempDir()) // force the whole-file path without ffmpeg
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)
	fake := &covmediaFakeSTTer{text: strings.Repeat("x", MaxExtractedTextBytes+123)}

	result, err := svc.RunSTTForFile(context.Background(), fileID, fake)
	if err != nil {
		t.Fatalf("RunSTTForFile: %v", err)
	}
	if !result.Truncated || len(result.STTText) != MaxExtractedTextBytes {
		t.Fatalf("result length = %d, truncated = %t", len(result.STTText), result.Truncated)
	}
	stored, err := svc.GetSTTResult(fileID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.STTText) != MaxExtractedTextBytes {
		t.Fatalf("stored length = %d, want %d", len(stored.STTText), MaxExtractedTextBytes)
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary files remain: %v", entries)
	}
}

func TestTranscribeOpenFileRejectsOversizeWholeFile(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	file, err := os.CreateTemp(t.TempDir(), "sparse-audio-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err := file.Truncate(MaxSTTWholeFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	fake := &covmediaFakeSTTer{text: "must not run"}

	text, truncated, err := (&Service{}).transcribeOpenFile(context.Background(), fake, file, "large.wav", 1)
	if err == nil || !strings.Contains(err.Error(), "exceeds limit") || !strings.Contains(err.Error(), "install ffmpeg") {
		t.Fatalf("error = %v, want whole-file limit and ffmpeg hint", err)
	}
	if text != "" || truncated || fake.callCount() != 0 {
		t.Fatalf("text = %q, truncated = %t, calls = %d", text, truncated, fake.callCount())
	}
}

func TestParseSTTDurationRejectsInvalidValues(t *testing.T) {
	for _, raw := range []string{"NaN", "+Inf", "-Inf", "-1", "not-a-number"} {
		t.Run(raw, func(t *testing.T) {
			if _, err := parseSTTDuration(raw); err == nil {
				t.Fatalf("parseSTTDuration(%q) succeeded, want error", raw)
			}
		})
	}
	duration, err := parseSTTDuration("1e300\n")
	if err != nil || duration != 1e300 {
		t.Fatalf("huge finite duration = %v, %v", duration, err)
	}
}

func TestSTTChunkWindowAtHugeDurationIsLazy(t *testing.T) {
	first, ok := sttChunkWindowAt(1e300, 0)
	if !ok || first != (sttChunkWindow{Start: 0, Length: sttChunkSeconds}) {
		t.Fatalf("first window = %+v, %t", first, ok)
	}
	second, ok := sttChunkWindowAt(1e300, 1)
	if !ok || second.Start != sttChunkSeconds-sttChunkOverlapSeconds || second.Length != sttChunkSeconds {
		t.Fatalf("second window = %+v, %t", second, ok)
	}
}

func TestOpenPlaintextTempCleansUpReadError(t *testing.T) {
	svc, _ := newTestService(t)
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)

	file, cleanup, err := svc.openPlaintextTemp(context.Background(), 999999, "mentis-limit-test-*")
	if err == nil {
		cleanup()
		t.Fatal("openPlaintextTemp succeeded for a missing file")
	}
	if file != nil {
		t.Fatalf("file = %v, want nil on error", file)
	}
	if cleanup != nil {
		cleanup()
		t.Fatal("cleanup function returned on error, want nil")
	}
	entries, readErr := os.ReadDir(tmpDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary files remain after read error: %v", entries)
	}
}

func TestMergeTranscriptionsWithLimit(t *testing.T) {
	text, truncated := mergeTranscriptionsWithLimit([]string{"one two"}, 7)
	if text != "one two" || truncated {
		t.Fatalf("exact cap = %q, %t", text, truncated)
	}
	text, truncated = mergeTranscriptionsWithLimit([]string{"one two"}, 5)
	if text != "one" || !truncated {
		t.Fatalf("word-boundary cap = %q, %t", text, truncated)
	}
	text, truncated = mergeTranscriptionsWithLimit([]string{"oversized"}, 3)
	if text != "" || !truncated {
		t.Fatalf("single-word cap = %q, %t", text, truncated)
	}

	merger := sttTranscriptMerger{maxBytes: 5}
	merger.Add("one two")
	merger.Add("three")
	text, truncated = merger.Text()
	if text != "one" || !truncated {
		t.Fatalf("incremental cap = %q, %t", text, truncated)
	}
}

func TestTranscribeChunkedPathRejectsOversizeChunk(t *testing.T) {
	ffmpegScript := fmt.Sprintf("#!/bin/sh\nfor last in \"$@\"; do :; done\ndd if=/dev/zero of=\"$last\" bs=1 count=1 seek=%d 2>/dev/null\n", MaxSTTChunkBytes)
	covmediaFakeFFmpeg(t, "#!/bin/sh\necho 1\n", ffmpegScript)
	svc, _ := newTestService(t)

	_, err := svc.transcribeChunked(context.Background(), &covmediaFakeSTTer{text: "must not run"}, []byte("audio"), "in.wav")
	if err == nil || !strings.Contains(err.Error(), "read chunk 0") || !strings.Contains(err.Error(), "STT chunk size") {
		t.Fatalf("error = %v, want chunk size limit", err)
	}
}

func TestTranscribeChunkedPathStopsAtTranscriptCap(t *testing.T) {
	covmediaFakeFFmpeg(t, covmediaFFprobe60s, "#!/bin/sh\nfor last in \"$@\"; do :; done\nprintf 'fakewav' > \"$last\"\n")
	svc, _ := newTestService(t)
	srcPath := filepath.Join(t.TempDir(), "input.wav")
	if err := os.WriteFile(srcPath, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &covmediaFakeSTTer{text: strings.Repeat("word ", MaxExtractedTextBytes/5+1)}

	text, truncated, err := svc.transcribeChunkedPath(context.Background(), fake, srcPath, t.TempDir())
	if err != nil {
		t.Fatalf("transcribeChunkedPath: %v", err)
	}
	if !truncated || len(text) > MaxExtractedTextBytes {
		t.Fatalf("text length = %d, truncated = %t", len(text), truncated)
	}
	if fake.callCount() != 1 {
		t.Fatalf("model calls = %d, want 1 after the first chunk reaches the cap", fake.callCount())
	}
}

func TestExtractPDFSearchTextMatchesPagePlainText(t *testing.T) {
	streams := []string{
		"BT /F1 12 Tf (Hello,) Tj T* [(world) 20 (again)] TJ (next) ' ET",
		string([]byte{'B', 'T', ' ', '(', 0xff, ')', ' ', 'T', 'j', ' ', 'E', 'T'}),
	}
	for i, stream := range streams {
		t.Run(fmt.Sprintf("stream-%d", i), func(t *testing.T) {
			data := makeMediaLimitPDF(stream)
			reader, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatal(err)
			}
			page := reader.Page(1)
			fonts := make(map[string]*pdf.Font)
			for _, name := range page.Fonts() {
				font := page.Font(name)
				fonts[name] = &font
			}
			want, err := page.GetPlainText(fonts)
			if err != nil {
				t.Fatalf("GetPlainText: %v", err)
			}
			want = strings.TrimSpace(strings.ToValidUTF8(want, "�"))

			got, truncated, err := extractPDFSearchTextReader(bytes.NewReader(data), int64(len(data)), 1<<20)
			if err != nil {
				t.Fatalf("capped parser: %v", err)
			}
			if truncated || got != want {
				t.Fatalf("capped parser = %q, %t; GetPlainText = %q", got, truncated, want)
			}
		})
	}
}

func TestExtractPDFSearchTextStopsAtCapBeforeMalformedSuffix(t *testing.T) {
	data := makeMediaLimitPDF("(aaaaa) Tj (")
	text, truncated, err := extractPDFSearchTextReader(bytes.NewReader(data), int64(len(data)), 4)
	if err != nil {
		t.Fatalf("parser read beyond the cap: %v", err)
	}
	if text != "aaaa" || !truncated {
		t.Fatalf("text = %q, truncated = %t", text, truncated)
	}
}

func TestExtractPDFSearchTextExactCapWithEmptyPage(t *testing.T) {
	data := makeMediaLimitPDF("(abc) Tj", "")
	text, truncated, err := extractPDFSearchTextReader(bytes.NewReader(data), int64(len(data)), 3)
	if err != nil {
		t.Fatal(err)
	}
	if text != "abc" || truncated {
		t.Fatalf("text = %q, truncated = %t; want exact-cap abc without truncation", text, truncated)
	}
}

func makeMediaLimitPDF(streams ...string) []byte {
	objects := make([]string, 2)
	kids := make([]string, 0, len(streams))
	for _, stream := range streams {
		pageID := len(objects) + 1
		fontID := pageID + 1
		contentID := pageID + 2
		kids = append(kids, fmt.Sprintf("%d 0 R", pageID))
		objects = append(objects,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", fontID, contentID),
			"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		)
	}
	objects[0] = "<< /Type /Catalog /Pages 2 0 R >>"
	objects[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(streams))

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 0, len(objects))
	for i, object := range objects {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", len(objects)+1)
	buf.WriteString("0000000000 65535 f \n")
	for _, offset := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return buf.Bytes()
}
