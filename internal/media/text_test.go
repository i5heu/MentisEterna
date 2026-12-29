package media

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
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
	escaped := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`).Replace(text)
	stream := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", escaped)
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
	}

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
