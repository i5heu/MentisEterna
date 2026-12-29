package media

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

var plainTextMIMETypes = map[string]bool{
	"text/plain":           true,
	"text/markdown":        true,
	"text/csv":             true,
	"text/srt":             true,
	"text/vtt":             true,
	"text/x-vtt":           true,
	"application/x-subrip": true,
}

var textExtractableMIMETypeList = []string{
	"application/pdf",
	"application/x-subrip",
	"text/csv",
	"text/markdown",
	"text/plain",
	"text/srt",
	"text/vtt",
	"text/x-vtt",
}

// IsTextExtractable reports whether a file's text can be indexed directly,
// without sending it to a vision model.
func IsTextExtractable(mimeType string) bool {
	return mimeType == "application/pdf" || plainTextMIMETypes[mimeType]
}

// TextExtractableMIMETypeList returns the directly indexable MIME types as a
// single-quoted, comma-separated SQL IN-list.
func TextExtractableMIMETypeList() string {
	return "'" + strings.Join(textExtractableMIMETypeList, "','") + "'"
}

// ExtractSearchText extracts indexable text from a supported plain-text or
// PDF payload.
func ExtractSearchText(data []byte, mimeType string) (string, error) {
	if mimeType == "application/pdf" {
		return extractPDFSearchText(data)
	}
	if !plainTextMIMETypes[mimeType] {
		return "", fmt.Errorf("unsupported MIME type for text extraction: %s", mimeType)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("plain text is not valid UTF-8")
	}
	text := strings.TrimPrefix(string(data), "\uFEFF")
	return strings.TrimSpace(text), nil
}

func extractPDFSearchText(data []byte) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("empty PDF")
	}
	reader, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("open PDF: %w", err)
	}
	plain, err := reader.GetPlainText()
	if err != nil {
		return "", fmt.Errorf("extract PDF text: %w", err)
	}
	text, err := io.ReadAll(plain)
	if err != nil {
		return "", fmt.Errorf("read PDF text: %w", err)
	}
	return strings.TrimSpace(strings.ToValidUTF8(string(text), "�")), nil
}
