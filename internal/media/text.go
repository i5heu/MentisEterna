package media

import (
	"bufio"
	"bytes"
	"context"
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

// maxPDFContentStreamBytes caps the DECOMPRESSED size of one page's content
// stream before interpretation. The vendored interpreter pushes one Value
// (~40 B) per operand token onto an unbounded stack that only drains when an
// operator fires; a FlateDecode stream of bare "1 " tokens compresses
// ~1000:1, so a 78 KB PDF carried ~40 M pushes (+3 GB RSS, live-proven) and
// larger ones OOM-kill the whole server (fatal, not recoverable). Capping the
// decompressed stream bounds the token count — and therefore the stack —
// directly. The cap sits at 8× MaxExtractedTextBytes (the 1 MiB output cap):
// enough headroom that a legitimate maximum-size text extraction is never
// refused, while the worst admitted operand flood (~4 M tokens) costs a
// transient ~160-320 MB instead of a fatal multi-GB allocation.
const maxPDFContentStreamBytes = 8 << 20

// maxPDFOperandStack bounds the interpreter's operand stack as observed from
// the operator callback (defense in depth behind the stream-size cap).
const maxPDFOperandStack = 100000

// capPDFContentStream reads a page's content stream (single stream or array
// of streams, matching Interpret's io.MultiReader concatenation) up to limit+1
// decompressed bytes and refuses anything larger. Value.Reader returns a
// fresh reader per call, so the subsequent Interpret re-reads the same data.
func capPDFContentStream(v pdf.Value, limit int64) error {
	var rd io.Reader
	if v.Kind() == pdf.Array {
		readers := make([]io.Reader, 0, v.Len())
		for i := 0; i < v.Len(); i++ {
			readers = append(readers, v.Index(i).Reader())
		}
		rd = io.MultiReader(readers...)
	} else {
		rd = v.Reader()
	}
	n, err := io.CopyN(io.Discard, rd, limit+1)
	if n > limit {
		return fmt.Errorf("content stream exceeds the %d byte decompressed cap", limit)
	}
	if err != nil && err != io.EOF {
		// Decode failure: let Interpret produce its usual malformed-PDF
		// error rather than failing here with a different message.
		return nil
	}
	return nil
}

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

type pdfTextLimitReached struct{}

type pdfRawTextEncoding struct{}

func (pdfRawTextEncoding) Decode(raw string) string { return raw }

func popPDFTextArgs(stack *pdf.Stack) []pdf.Value {
	if stack == nil {
		return nil
	}
	args := make([]pdf.Value, stack.Len())
	for i := stack.Len() - 1; i >= 0; i-- {
		args[i] = stack.Pop()
	}
	return args
}

// extractPDFPageTextCapped mirrors the PDF package's Page.GetPlainText operator
// handling but stops the interpreter as soon as the output cap is reached.
func extractPDFPageTextCapped(page pdf.Page, fonts map[string]*pdf.Font, maxBytes int) (text string, truncated bool, err error) {
	var builder strings.Builder
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, ok := recovered.(pdfTextLimitReached); ok {
				text = builder.String()
				truncated = true
				err = nil
				return
			}
			text = ""
			truncated = false
			err = fmt.Errorf("malformed PDF: %v", recovered)
		}
	}()

	if page.V.IsNull() || page.V.Key("Contents").Kind() == pdf.Null {
		return "", false, nil
	}
	var encoding pdf.TextEncoding = pdfRawTextEncoding{}
	writeText := func(value string) {
		if len(value) == 0 {
			return
		}
		remaining := maxBytes - builder.Len()
		if remaining <= 0 {
			panic(pdfTextLimitReached{})
		}
		if len(value) > remaining {
			prefix, _ := capExtractedText(value, remaining)
			builder.WriteString(prefix)
			panic(pdfTextLimitReached{})
		}
		builder.WriteString(value)
	}
	writeEncoded := func(value string) {
		// Ranging and WriteRune match the PDF package's decodeText,
		// including invalid UTF-8 replacement, without a second full copy.
		for _, r := range encoding.Decode(value) {
			runeBytes := utf8.RuneLen(r)
			if runeBytes > maxBytes-builder.Len() {
				panic(pdfTextLimitReached{})
			}
			builder.WriteRune(r)
		}
	}

	contents := page.V.Key("Contents")
	// Bound the decompressed content stream BEFORE interpreting: the
	// interpreter's operand stack grows per token and only drains on
	// operators, so an operator-free token flood would otherwise OOM the
	// process (fatal — not recoverable by the panic boundary below).
	if err := capPDFContentStream(contents, maxPDFContentStreamBytes); err != nil {
		return "", false, fmt.Errorf("malformed PDF: %w", err)
	}

	pdf.Interpret(contents, func(stack *pdf.Stack, operator string) {
		if stack.Len() > maxPDFOperandStack {
			panic("PDF operand stack limit exceeded")
		}
		args := popPDFTextArgs(stack)
		switch operator {
		case "BT":
			writeText("\n")
		case "T*":
			writeEncoded("\n")
		case "Tf":
			if len(args) != 2 {
				panic("bad TL")
			}
			if font, ok := fonts[args[0].Name()]; ok {
				encoding = font.Encoder()
			} else {
				encoding = pdfRawTextEncoding{}
			}
		case "\"":
			if len(args) != 3 {
				panic("bad \" operator")
			}
			fallthrough
		case "'":
			if len(args) != 1 {
				panic("bad ' operator")
			}
			fallthrough
		case "Tj":
			if len(args) != 1 {
				panic("bad Tj operator")
			}
			writeEncoded(args[0].RawString())
		case "TJ":
			value := args[0]
			for i := 0; i < value.Len(); i++ {
				item := value.Index(i)
				if item.Kind() == pdf.String {
					writeEncoded(item.RawString())
				}
			}
		}
	})
	return builder.String(), false, nil
}

// extractPDFSearchTextReader walks one page at a time instead of using
// Page.GetPlainText, which buffers every page before returning. The PDF
// package can panic while resolving malformed objects, so the whole traversal
// has a recovery boundary and returns an error instead of crashing the job.
func extractPDFSearchTextReader(source io.ReaderAt, size int64, maxBytes int) (text string, truncated bool, err error) {
	return extractPDFSearchTextReaderContext(context.Background(), source, size, maxBytes)
}

func extractPDFSearchTextReaderContext(ctx context.Context, source io.ReaderAt, size int64, maxBytes int) (text string, truncated bool, err error) {
	if maxBytes <= 0 {
		return "", false, fmt.Errorf("text extraction limit must be positive")
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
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
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		page := reader.Page(pageNumber)
		for _, name := range page.Fonts() {
			if _, ok := fonts[name]; ok {
				continue
			}
			font := page.Font(name)
			fonts[name] = &font
		}
		remaining := maxBytes - builder.Len()
		pageText, pageTruncated, pageErr := extractPDFPageTextCapped(page, fonts, remaining)
		if pageErr != nil {
			return "", false, fmt.Errorf("extract PDF text: %w", pageErr)
		}
		builder.WriteString(pageText)
		if pageTruncated {
			truncated = true
			break
		}
	}

	text = strings.TrimSpace(strings.ToValidUTF8(builder.String(), "�"))
	text, capped := capExtractedText(text, maxBytes)
	return text, truncated || capped, nil
}
