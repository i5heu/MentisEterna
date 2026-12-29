package media

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"
)

func TestIsTextExtractable(t *testing.T) {
	for _, mimeType := range []string{"text/plain", "text/markdown", "text/csv", "text/srt", "text/vtt", "application/pdf"} {
		if !IsTextExtractable(mimeType) {
			t.Errorf("IsTextExtractable(%q) = false, want true", mimeType)
		}
	}
	for _, mimeType := range []string{"image/png", "application/zip", "text/html", ""} {
		if IsTextExtractable(mimeType) {
			t.Errorf("IsTextExtractable(%q) = true, want false", mimeType)
		}
	}
}

func TestExtractSearchTextPlain(t *testing.T) {
	text, err := ExtractSearchText([]byte("\uFEFF  first line\r\nsecond line  "), "text/plain")
	if err != nil {
		t.Fatalf("ExtractSearchText: %v", err)
	}
	if text != "first line\r\nsecond line" {
		t.Fatalf("text = %q", text)
	}
	if _, err := ExtractSearchText([]byte{0xff, 0xfe, 0xfd}, "text/plain"); err == nil {
		t.Fatal("invalid UTF-8 must return an error")
	}
	if _, err := ExtractSearchText([]byte("hello"), "application/zip"); err == nil {
		t.Fatal("unsupported MIME must return an error")
	}
}

func TestExtractSearchTextPDF(t *testing.T) {
	data := makeSearchTextPDF("Quarterly reset code")
	text, err := ExtractSearchText(data, "application/pdf")
	if err != nil {
		t.Fatalf("ExtractSearchText PDF: %v", err)
	}
	if !strings.Contains(text, "Quarterly reset code") {
		t.Fatalf("PDF text = %q, want embedded phrase", text)
	}
	if _, err := ExtractSearchText([]byte("%PDF-not-a-real-file"), "application/pdf"); err == nil {
		t.Fatal("malformed PDF must return an error")
	}
}

func TestExtractSearchTextWithLimitPlainUTF8(t *testing.T) {
	text, truncated, err := ExtractSearchTextWithLimit([]byte("abcd€ef"), "text/plain", 5)
	if err != nil {
		t.Fatalf("ExtractSearchTextWithLimit: %v", err)
	}
	if !truncated || text != "abcd" || !utf8.ValidString(text) {
		t.Fatalf("text = %q, truncated = %t; want valid prefix abcd and truncation", text, truncated)
	}

	text, truncated, err = ExtractSearchTextWithLimit([]byte("abcdef"), "text/plain", 6)
	if err != nil {
		t.Fatal(err)
	}
	if truncated || text != "abcdef" {
		t.Fatalf("exact-limit text = %q, truncated = %t", text, truncated)
	}
}

func TestExtractPlainTextStreamChunkBoundaries(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		maxBytes  int
		want      string
		truncated bool
	}{
		{name: "leading whitespace", input: strings.Repeat(" ", 20) + "abc", maxBytes: 3, want: "abc"},
		{name: "trailing whitespace", input: "abc" + strings.Repeat(" ", 20), maxBytes: 3, want: "abc"},
		{name: "BOM and whitespace", input: "\uFEFF  abc  ", maxBytes: 3, want: "abc"},
		{name: "multibyte cut", input: "abcd€ef", maxBytes: 5, want: "abcd", truncated: true},
		{name: "whitespace at cap", input: "ab" + strings.Repeat(" ", 10) + "cd", maxBytes: 5, want: "ab", truncated: true},
		{name: "exact cap", input: "abcdef", maxBytes: 6, want: "abcdef"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, truncated, err := extractPlainTextStream(iotest.OneByteReader(strings.NewReader(tt.input)), tt.maxBytes)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want || truncated != tt.truncated {
				t.Fatalf("got %q, %t; want %q, %t", got, truncated, tt.want, tt.truncated)
			}
		})
	}
	if _, _, err := extractPlainTextStream(iotest.OneByteReader(strings.NewReader("abc\xff")), 10); err == nil {
		t.Fatal("invalid UTF-8 after the retained prefix must still fail")
	}
}

func TestExtractSearchTextWithLimitPDFPages(t *testing.T) {
	data := makeSearchTextPDFPages("first page phrase", "second page phrase")
	text, truncated, err := ExtractSearchTextWithLimit(data, "application/pdf", 1024)
	if err != nil {
		t.Fatalf("ExtractSearchTextWithLimit PDF: %v", err)
	}
	if truncated || !strings.Contains(text, "first page phrase") || !strings.Contains(text, "second page phrase") {
		t.Fatalf("PDF text = %q, truncated = %t; want both pages", text, truncated)
	}

	text, truncated, err = ExtractSearchTextWithLimit(data, "application/pdf", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(text) > 5 || !utf8.ValidString(text) {
		t.Fatalf("capped PDF text = %q, truncated = %t", text, truncated)
	}
}

func TestRunOCRForFileDirectTextExtraction(t *testing.T) {
	tests := []struct {
		name      string
		filename  string
		mimeType  string
		data      []byte
		wantModel string
		wantText  string
	}{
		{
			name:      "plain text",
			filename:  "notes.txt",
			mimeType:  "text/plain",
			data:      []byte("plain text content"),
			wantModel: "plain-text",
			wantText:  "plain text content",
		},
		{
			name:      "PDF",
			filename:  "document.pdf",
			mimeType:  "application/pdf",
			data:      makeSearchTextPDF("PDF search phrase"),
			wantModel: "pdf-text",
			wantText:  "PDF search phrase",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, _ := newTestService(t)
			ctx := context.Background()
			noteID := covmediaCreateNote(t, svc, "search note")
			rec, _, err := svc.CreateAttachment(ctx, noteID, tt.filename, tt.mimeType, bytes.NewReader(tt.data))
			if err != nil {
				t.Fatalf("CreateAttachment: %v", err)
			}

			fake := &covmediaFakeOCRer{text: "vision model must not be used"}
			res, err := svc.RunOCRForFile(ctx, rec.ID, fake)
			if err != nil {
				t.Fatalf("RunOCRForFile: %v", err)
			}
			if res.Error != "" {
				t.Fatalf("result.Error = %q", res.Error)
			}
			if !strings.Contains(res.OCRText, tt.wantText) {
				t.Fatalf("OCRText = %q, want it to contain %q", res.OCRText, tt.wantText)
			}
			if res.Model != tt.wantModel {
				t.Fatalf("Model = %q, want %q", res.Model, tt.wantModel)
			}
			if fake.callCount() != 0 {
				t.Fatalf("vision model calls = %d, want 0", fake.callCount())
			}
			stored, err := svc.GetOCRResult(rec.ID)
			if err != nil {
				t.Fatalf("GetOCRResult: %v", err)
			}
			if !strings.Contains(stored.OCRText, tt.wantText) {
				t.Fatalf("stored OCRText = %q", stored.OCRText)
			}
		})
	}
}

func TestRunOCRForFileTruncatesLargeDirectText(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "large text note")
	data := bytes.Repeat([]byte("a"), MaxExtractedTextBytes+127)
	rec, _, err := svc.CreateAttachment(ctx, noteID, "large.txt", "text/plain", bytes.NewReader(data))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	// Force the hash-verified replica path as well as the streaming parser.
	if err := svc.Cache.Delete(rec.ID, rec.CiphertextSHA256); err != nil {
		t.Fatal(err)
	}

	res, err := svc.RunOCRForFile(ctx, rec.ID, nil)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if !res.Truncated || len(res.OCRText) != MaxExtractedTextBytes {
		t.Fatalf("result length = %d, truncated = %t; want cap %d", len(res.OCRText), res.Truncated, MaxExtractedTextBytes)
	}
	stored, err := svc.GetOCRResult(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.OCRText) != MaxExtractedTextBytes {
		t.Fatalf("stored length = %d, want cap %d", len(stored.OCRText), MaxExtractedTextBytes)
	}
}

func TestRunOCRForFileTruncatesLargePDF(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "large PDF note")
	data := makeSearchTextPDF(strings.Repeat("x", MaxExtractedTextBytes+127))
	rec, _, err := svc.CreateAttachment(ctx, noteID, "large.pdf", "application/pdf", bytes.NewReader(data))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if err := svc.Cache.Delete(rec.ID, rec.CiphertextSHA256); err != nil {
		t.Fatal(err)
	}
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)

	res, err := svc.RunOCRForFile(ctx, rec.ID, nil)
	if err != nil {
		t.Fatalf("RunOCRForFile: %v", err)
	}
	if !res.Truncated || len(res.OCRText) == 0 || len(res.OCRText) > MaxExtractedTextBytes {
		t.Fatalf("PDF result length = %d, truncated = %t", len(res.OCRText), res.Truncated)
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary extraction files remain: %v", entries)
	}
}

func TestRunOCRForFileImageRequiresClient(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	noteID := covmediaCreateNote(t, svc, "image note")
	rec, _, err := svc.CreateAttachment(ctx, noteID, "scan.png", "image/png", bytes.NewReader(covmediaPNG))
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if _, err := svc.RunOCRForFile(ctx, rec.ID, nil); err == nil || !strings.Contains(err.Error(), "client not configured") {
		t.Fatalf("error = %v, want client-not-configured", err)
	}
}

func makeSearchTextPDF(text string) []byte {
	return makeSearchTextPDFPages(text)
}

func makeSearchTextPDFPages(texts ...string) []byte {
	objects := make([]string, 2)
	kids := make([]string, 0, len(texts))
	for _, text := range texts {
		pageID := len(objects) + 1
		fontID := pageID + 1
		contentID := pageID + 2
		kids = append(kids, fmt.Sprintf("%d 0 R", pageID))
		escaped := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`).Replace(text)
		stream := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", escaped)
		objects = append(objects,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", fontID, contentID),
			"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		)
	}
	objects[0] = "<< /Type /Catalog /Pages 2 0 R >>"
	objects[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(texts))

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
