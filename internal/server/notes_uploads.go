package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// uploadPlaceholderRe matches ![any alt text](__upload__:TOKEN).
// It uses a non-greedy alt-text capture so filenames containing `]` still
// match as long as the closing sequence is ](__upload__:TOKEN).
var uploadPlaceholderRe = regexp.MustCompile(`!\[(.*?)\]\(__upload__:([^)]+)\)`)

func escapeMarkdownLabel(text string) string {
	text = strings.ReplaceAll(text, `\`, `\\`)
	text = strings.ReplaceAll(text, `[`, `\[`)
	text = strings.ReplaceAll(text, `]`, `\]`)
	return text
}

func renderResolvedUploadMarkdown(altText, fallbackAlt, url string, imageSyntax bool) string {
	alt := strings.TrimSpace(altText)
	if alt == "" {
		alt = fallbackAlt
	}
	alt = escapeMarkdownLabel(alt)
	if imageSyntax {
		return fmt.Sprintf("![%s](%s)", alt, url)
	}
	return fmt.Sprintf("[%s](%s)", alt, url)
}

// resolveUploadPlaceholders replaces __upload__:TOKEN placeholder URLs
// in the note body with real /file/NOTEID/FILEID URLs when the matching
// upload session has completed. This ensures inline uploads resolve
// correctly even if the user saved and reloaded before upload completion.
func (s *Server) resolveUploadPlaceholders(noteID int64, body string) string {
	if !strings.Contains(body, "__upload__:") {
		return body
	}

	return uploadPlaceholderRe.ReplaceAllStringFunc(body, func(match string) string {
		parts := uploadPlaceholderRe.FindStringSubmatch(match)
		if len(parts) < 3 {
			return match
		}
		altText := parts[1]
		token := parts[2]

		var finishResult sql.NullString
		err := s.db.QueryRow(
			`SELECT finish_result FROM upload_sessions
			 WHERE placeholder_token = ? AND note_id = ?
			   AND status = 'done' AND finish_result IS NOT NULL
			 ORDER BY created_at DESC LIMIT 1`,
			token, noteID,
		).Scan(&finishResult)
		if err != nil || !finishResult.Valid {
			return match // upload not done yet, keep placeholder
		}

		var result struct {
			File struct {
				URL      string `json:"url"`
				Filename string `json:"filename"`
			} `json:"file"`
			Markdown string `json:"markdown"`
		}
		if err := json.Unmarshal([]byte(finishResult.String), &result); err != nil {
			return match
		}
		if result.File.URL == "" {
			return match
		}

		return renderResolvedUploadMarkdown(altText, result.File.Filename, result.File.URL, strings.HasPrefix(result.Markdown, "!["))
	})
}

func (s *Server) persistResolvedUploadPlaceholders(noteID int64) (string, bool, error) {
	if s == nil || s.db == nil || noteID <= 0 {
		return "", false, nil
	}

	var currentBody string
	err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT 1`, noteID).Scan(&currentBody)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}

	resolvedBody := s.resolveUploadPlaceholders(noteID, currentBody)
	if resolvedBody == currentBody {
		return currentBody, false, nil
	}

	if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, resolvedBody); err != nil {
		return "", false, err
	}

	if s.mediaService != nil {
		if _, err := s.mediaService.ReconcileInlineRefs(context.Background(), noteID, resolvedBody); err != nil {
			return resolvedBody, true, err
		}
	}

	return resolvedBody, true, nil
}
