package media

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strings"
	"unicode"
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

// MaxExtractedTextBytes bounds the text retained for search and embedding.
const MaxExtractedTextBytes = 1 << 20
const maxPDFPages = 10000

// ExtractSearchText extracts indexable text from a supported plain-text or
// PDF payload, retaining at most MaxExtractedTextBytes.
func ExtractSearchText(data []byte, mimeType string) (string, error) {
	text, _, err := ExtractSearchTextWithLimit(data, mimeType, MaxExtractedTextBytes)
	return text, err
}

// ExtractSearchTextWithLimit is ExtractSearchText with an explicit byte cap.
// The boolean reports whether extracted content was omitted. Cutting never
// splits a UTF-8 encoding.
func ExtractSearchTextWithLimit(data []byte, mimeType string, maxBytes int) (string, bool, error) {
	if maxBytes <= 0 {
		return "", false, fmt.Errorf("text extraction limit must be positive")
	}
	if mimeType == "application/pdf" {
		return extractPDFSearchTextWithLimit(data, maxBytes)
	}
	if !plainTextMIMETypes[mimeType] {
		return "", false, fmt.Errorf("unsupported MIME type for text extraction: %s", mimeType)
	}
	return extractPlainTextStream(bytes.NewReader(data), maxBytes)
}

// extractPlainTextStream trims and caps text while consuming the complete
// stream. Draining after the cap is intentional: OCR supplies this parser with
// a pipe from the decryptor, and stopping early would block that writer.
func extractPlainTextStream(source io.Reader, maxBytes int) (string, bool, error) {
	reader := bufio.NewReader(source)
	var output []byte
	var pendingSpace []byte
	pendingSpaceBytes := 0
	firstRune := true
	leadingSpace := true
	invalidUTF8 := false
	truncated := false

	write := func(p []byte) {
		if truncated || len(p) == 0 {
			return
		}
		remaining := maxBytes - len(output)
		if remaining <= 0 {
			truncated = true
			return
		}
		if len(p) > remaining {
			cut := remaining
			for cut > 0 && !utf8.RuneStart(p[cut]) {
				cut--
			}
			output = append(output, p[:cut]...)
			truncated = true
			return
		}
		output = append(output, p...)
	}

	for {
		r, size, err := reader.ReadRune()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", false, fmt.Errorf("read plain text: %w", err)
		}
		if r == utf8.RuneError && size == 1 {
			invalidUTF8 = true
			continue
		}
		if invalidUTF8 {
			continue
		}

		var encoded [utf8.UTFMax]byte
		n := utf8.EncodeRune(encoded[:], r)
		raw := encoded[:n]
		if firstRune && r == '\uFEFF' {
			firstRune = false
			continue
		}
		firstRune = false
		if leadingSpace && unicode.IsSpace(r) {
			continue
		}
		leadingSpace = false
		if unicode.IsSpace(r) {
			pendingSpaceBytes += n
			// Keep whole runes only; the byte count still tracks omitted
			// whitespace so a later non-space marks truncation correctly.
			if len(pendingSpace)+n <= maxBytes {
				pendingSpace = append(pendingSpace, raw...)
			}
			continue
		}
		if pendingSpaceBytes > 0 {
			write(pendingSpace)
			if pendingSpaceBytes > len(pendingSpace) {
				truncated = true
			}
			pendingSpace = pendingSpace[:0]
			pendingSpaceBytes = 0
		}
		write(raw)
	}
	if invalidUTF8 {
		return "", false, fmt.Errorf("plain text is not valid UTF-8")
	}
	return strings.TrimSpace(string(output)), truncated, nil
}

func capExtractedText(text string, maxBytes int) (string, bool) {
	if len(text) <= maxBytes {
		return text, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], true
}

func extractPDFSearchTextWithLimit(data []byte, maxBytes int) (string, bool, error) {
	if len(data) == 0 {
		return "", false, fmt.Errorf("empty PDF")
	}
	return extractPDFSearchTextReader(bytes.NewReader(data), int64(len(data)), maxBytes)
}

// extractPDFSearchTextReader walks one page at a time instead of using
// Reader.GetPlainText, which buffers every page before returning. The PDF
// package can panic while resolving malformed objects, so the whole traversal
// has a recovery boundary and returns an error instead of crashing the job.
func extractPDFSearchTextReader(source io.ReaderAt, size int64, maxBytes int) (text string, truncated bool, err error) {
	if maxBytes <= 0 {
		return "", false, fmt.Errorf("text extraction limit must be positive")
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			text = ""
			truncated = false
			err = fmt.Errorf("extract PDF text: malformed PDF: %v", recovered)
		}
	}()

	reader, err := pdf.NewReader(source, size)
	if err != nil {
		return "", false, fmt.Errorf("open PDF: %w", err)
	}
	fonts := make(map[string]*pdf.Font)
	var builder strings.Builder
	pages := reader.NumPage()
	pageLimit := pages
	if pageLimit > maxPDFPages {
		pageLimit = maxPDFPages
		truncated = true
	}
	for pageNumber := 1; pageNumber <= pageLimit; pageNumber++ {
		page := reader.Page(pageNumber)
		for _, name := range page.Fonts() {
			if _, ok := fonts[name]; ok {
				continue
			}
			font := page.Font(name)
			fonts[name] = &font
		}
		pageText, pageErr := page.GetPlainText(fonts)
		if pageErr != nil {
			return "", false, fmt.Errorf("extract PDF text: %w", pageErr)
		}
		// Empty pages after an exact-cap write do not make the result
		// truncated; nonempty pages still need to be examined and capped.
		if builder.Len() >= maxBytes && len(pageText) > 0 {
			truncated = true
			break
		}
		remaining := maxBytes - builder.Len()
		if len(pageText) > remaining {
			prefix, _ := capExtractedText(pageText, remaining)
			builder.WriteString(prefix)
			truncated = true
			break
		}
		builder.WriteString(pageText)
	}

	text = strings.TrimSpace(strings.ToValidUTF8(builder.String(), "�"))
	text, capped := capExtractedText(text, maxBytes)
	return text, truncated || capped, nil
}
