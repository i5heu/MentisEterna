package server

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	internaltags "github.com/i5heu/MentisEterna/internal/tags"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/mattn/go-sqlite3"
)

const (
	maxWebClipURLLength     = 2048
	maxWebClipTitleLength   = 300
	maxWebClipContentLength = 100_000
	webClipNoteTag          = "web-clip"
	webClipTruncatedNotice  = "\n\n_[Clipped content truncated]_"
)

// normalizeWebClipURL validates the untrusted page URL before it is embedded
// in the note's markdown source link. Only absolute http(s) URLs without
// credentials, whitespace, control characters, or angle brackets are accepted.
func normalizeWebClipURL(raw string) (string, error) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return "", errors.New("web ingest: url is required")
	}
	if utf8.RuneCountInString(t) > maxWebClipURLLength {
		return "", fmt.Errorf("web ingest: url exceeds %d characters", maxWebClipURLLength)
	}
	if strings.IndexFunc(t, func(r rune) bool {
		return r <= 0x20 || r == 0x7f || unicode.IsSpace(r) || r == '<' || r == '>'
	}) >= 0 {
		return "", errors.New("web ingest: url contains whitespace, control characters, or angle brackets")
	}
	u, err := url.Parse(t)
	if err != nil {
		return "", fmt.Errorf("web ingest: invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("web ingest: url must be an absolute http(s) URL")
	}
	if u.User != nil {
		return "", errors.New("web ingest: url must not contain credentials")
	}
	u.Scheme = scheme
	return u.String(), nil
}

// normalizeWebClipTitle collapses page-title whitespace and caps the title by
// runes, never bytes, so a multibyte page title cannot be cut mid-encoding.
func normalizeWebClipTitle(raw string) string {
	title := strings.Join(strings.Fields(raw), " ")
	if title == "" {
		return "Web clip"
	}
	r := []rune(title)
	if len(r) <= maxWebClipTitleLength {
		return title
	}
	return string(r[:maxWebClipTitleLength-1]) + "…"
}

// normalizeWebClipContent normalizes line endings and caps clipped text by
// runes. The returned bool reports whether content was truncated.
func normalizeWebClipContent(raw string) (string, bool) {
	content := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"))
	if content == "" {
		return "", false
	}
	r := []rune(content)
	if len(r) <= maxWebClipContentLength {
		return content, false
	}
	return string(r[:maxWebClipContentLength]) + webClipTruncatedNotice, true
}

// webClipBody keeps provenance in a fixed-label markdown link. The URL has
// already been normalized; angle-bracket destinations allow balanced
// parentheses in otherwise valid page URLs.
func webClipBody(sourceURL, content string) string {
	return fmt.Sprintf("[Open original](<%s>)\n\n%s", sourceURL, content)
}

// handleWebIngest creates a standard note from browser-extension capture. The
// browser sends already-captured text; the server never fetches sourceURL, so
// authenticated pages work and this endpoint adds no server-side fetch/SSRF
// surface. It uses the same bearer-token boundary as the other ingest routes.
func (s *Server) handleWebIngest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.ingestToken == "" {
		http.Error(w, "web ingest not configured", http.StatusServiceUnavailable)
		return
	}
	provided := extractBearerToken(r)
	if provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(s.ingestToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	var in struct {
		Title    string   `json:"title"`
		URL      string   `json:"url"`
		Content  string   `json:"content"`
		ParentID *int64   `json:"parent_id"`
		Tags     []string `json:"tags"`
	}
	if !s.decodeJSONBody(w, r, &in) {
		return
	}

	sourceURL, err := normalizeWebClipURL(in.URL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	content, _ := normalizeWebClipContent(in.Content)
	if content == "" {
		http.Error(w, "web ingest: content is required", http.StatusBadRequest)
		return
	}
	if in.ParentID != nil && *in.ParentID <= 0 {
		http.Error(w, "web ingest: invalid parent_id", http.StatusBadRequest)
		return
	}

	tags := internaltags.NormalizeNames(append(append([]string{}, in.Tags...), webClipNoteTag))
	n, err := s.createNoteCore(r.Context(), createNoteInput{
		Title:    normalizeWebClipTitle(in.Title),
		Body:     webClipBody(sourceURL, content),
		ParentID: in.ParentID,
		Type:     "standard",
		Tags:     tags,
	})
	if err != nil {
		var badReq *notetype.BadRequestError
		if errors.As(err, &badReq) {
			http.Error(w, badReq.Error(), http.StatusBadRequest)
			return
		}
		// The parent can be deleted after validation, so the foreign key inside
		// createNoteCore's transaction is the authoritative existence check.
		var sqliteErr sqlite3.Error
		if errors.As(err, &sqliteErr) && sqliteErr.ExtendedCode == sqlite3.ErrConstraintForeignKey {
			http.Error(w, "web ingest: parent note not found", http.StatusBadRequest)
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, n)
}
