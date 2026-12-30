package media

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"strings"
	"testing"
)

// buildFloodPDF builds a one-page PDF whose single content stream carries the
// given raw bytes, optionally FlateDecode-compressed. Used for the operand-
// flood regression tests below.
func buildFloodPDF(t *testing.T, content []byte, flate bool) []byte {
	t.Helper()
	stream := content
	filter := ""
	if flate {
		var compressed bytes.Buffer
		zw := zlib.NewWriter(&compressed)
		if _, err := zw.Write(content); err != nil {
			t.Fatalf("zlib write: %v", err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("zlib close: %v", err)
		}
		stream = compressed.Bytes()
		filter = " /Filter /FlateDecode"
	}
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Length %d%s >>\nstream\n", len(stream), filter),
	}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 0, len(objects))
	for i, object := range objects {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s", i+1, object)
		if i == len(objects)-1 {
			buf.Write(stream)
			buf.WriteString("\nendstream\n")
		} else {
			buf.WriteString("\n")
		}
		buf.WriteString("endobj\n")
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

// Regression (security H-2): a content stream that is a flood of bare operand
// tokens grows the vendored interpreter's operand stack without bound (it only
// drains on operators) — a 78 KB Flate bomb measured +3 GB RSS and larger ones
// OOM-kill the server. The decompressed stream cap must refuse the flood
// BEFORE interpretation, for both raw and compressed streams.
func TestExtractPDFSearchTextRefusesOperandFlood(t *testing.T) {
	// 9 MiB of "1 " tokens: over the 8 MiB decompressed cap either way.
	flood := bytes.Repeat([]byte("1 "), (9<<20)/2)

	for _, flate := range []bool{false, true} {
		name := "raw"
		if flate {
			name = "flate"
		}
		t.Run(name, func(t *testing.T) {
			pdfBytes := buildFloodPDF(t, flood, flate)
			if flate && len(pdfBytes) > 100<<10 {
				t.Fatalf("flate bomb should compress small, got %d bytes", len(pdfBytes))
			}
			_, _, err := extractPDFSearchTextReader(bytes.NewReader(pdfBytes), int64(len(pdfBytes)), MaxExtractedTextBytes)
			if err == nil {
				t.Fatal("operand flood must be refused, got no error")
			}
			if !strings.Contains(err.Error(), "decompressed cap") {
				t.Fatalf("expected decompressed-cap refusal, got: %v", err)
			}
		})
	}
}

// The operand-stack guard in the operator callback catches operator-
// interleaved growth that stays under the stream cap: 100001 operands followed
// by one operator must trip maxPDFOperandStack.
func TestExtractPDFSearchTextOperandStackGuard(t *testing.T) {
	var content bytes.Buffer
	for i := 0; i < maxPDFOperandStack+1; i++ {
		content.WriteString("1 ")
	}
	content.WriteString("Tj\n")
	if content.Len() > maxPDFContentStreamBytes {
		t.Fatalf("test stream %d bytes exceeds the stream cap — guard untestable", content.Len())
	}
	pdfBytes := buildFloodPDF(t, content.Bytes(), false)
	_, _, err := extractPDFSearchTextReader(bytes.NewReader(pdfBytes), int64(len(pdfBytes)), MaxExtractedTextBytes)
	if err == nil {
		t.Fatal("operand stack overflow must be refused")
	}
	if !strings.Contains(err.Error(), "operand stack") && !strings.Contains(err.Error(), "malformed PDF") {
		t.Fatalf("expected operand-stack refusal, got: %v", err)
	}
}

// Control: a legitimate small content stream still extracts normally.
func TestExtractPDFSearchTextSmallStreamStillWorks(t *testing.T) {
	pdfBytes := buildFloodPDF(t, []byte("BT /F1 12 Tf (hello world) Tj ET\n"), false)
	text, _, err := extractPDFSearchTextReader(bytes.NewReader(pdfBytes), int64(len(pdfBytes)), MaxExtractedTextBytes)
	if err != nil {
		t.Fatalf("legitimate stream refused: %v", err)
	}
	if !strings.Contains(text, "hello world") {
		t.Fatalf("expected extracted text, got %q", text)
	}
}
