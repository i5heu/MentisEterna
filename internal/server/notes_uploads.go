package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/i5heu/MentisEterna/internal/notebody"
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
	resolved, err := s.resolveUploadPlaceholdersContext(context.Background(), noteID, body)
	if err != nil {
		// Read paths keep any unresolved placeholder byte-identical and make
		// the failure visible in logs; finalization uses the error-returning
		// form below so it can persist a retryable state instead.
		log.Printf("chunked upload: resolve placeholders for note %d: %v", noteID, err)
	}
	return resolved
}

func (s *Server) resolveUploadPlaceholdersContext(ctx context.Context, noteID int64, body string) (string, error) {
	if !strings.Contains(body, "__upload__:") {
		return body, nil
	}

	var firstErr error
	resolved := uploadPlaceholderRe.ReplaceAllStringFunc(body, func(match string) string {
		parts := uploadPlaceholderRe.FindStringSubmatch(match)
		if len(parts) < 3 {
			return match
		}
		altText := parts[1]
		token := parts[2]

		var finishResult sql.NullString
		err := s.db.QueryRowContext(ctx,
			`SELECT finish_result FROM upload_sessions
			 WHERE placeholder_token = ? AND note_id = ?
			   AND status IN ('processing', 'finish_failed', 'done') AND finish_result IS NOT NULL
			 ORDER BY created_at DESC LIMIT 1`,
			token, noteID,
		).Scan(&finishResult)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !finishResult.Valid) {
			return match // upload not finalized yet, keep placeholder
		}
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("load finish result for placeholder %q: %w", token, err)
			}
			return match
		}

		var result struct {
			File struct {
				URL      string `json:"url"`
				Filename string `json:"filename"`
			} `json:"file"`
			Markdown string `json:"markdown"`
		}
		if err := json.Unmarshal([]byte(finishResult.String), &result); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("decode finish result for placeholder %q: %w", token, err)
			}
			return match
		}
		if result.File.URL == "" {
			if firstErr == nil {
				firstErr = fmt.Errorf("finish result for placeholder %q has an empty file URL", token)
			}
			return match
		}

		return renderResolvedUploadMarkdown(altText, result.File.Filename, result.File.URL, strings.HasPrefix(result.Markdown, "!["))
	})
	return resolved, firstErr
}

func (s *Server) persistResolvedUploadPlaceholders(noteID int64) (string, bool, error) {
	return s.persistResolvedUploadPlaceholdersContext(context.Background(), noteID)
}

func (s *Server) persistResolvedUploadPlaceholdersContext(ctx context.Context, noteID int64) (string, bool, error) {
	return s.persistResolvedUploadPlaceholdersForSession(ctx, "", noteID, 0)
}

// persistResolvedUploadPlaceholdersForSession appends a resolved revision only
// while the upload session and file are still live. Empty IDs retain the
// compatibility path for older callers; finalized uploads always supply both.
func (s *Server) persistResolvedUploadPlaceholdersForSession(ctx context.Context, uploadID string, noteID, fileID int64) (string, bool, error) {
	if s == nil || s.db == nil || noteID <= 0 {
		return "", false, nil
	}

	var resolveErr error
	transform := func(currentBody string) (string, bool) {
		resolved, err := s.resolveUploadPlaceholdersContext(ctx, noteID, currentBody)
		if err != nil {
			resolveErr = err
			return currentBody, false
		}
		resolveErr = nil
		return resolved, resolved != currentBody
	}
	var resolvedBody string
	var changed bool
	var err error
	if uploadID == "" || fileID <= 0 {
		resolvedBody, changed, err = notebody.RewriteLatest(ctx, s.db, noteID, transform)
	} else {
		resolvedBody, changed, err = s.rewriteLatestUploadResolution(ctx, uploadID, noteID, fileID, transform)
	}
	if resolveErr != nil {
		return "", false, resolveErr
	}
	if err != nil {
		return "", false, err
	}
	if !changed {
		return resolvedBody, false, nil
	}
	if s.afterUploadResolutionInsert != nil {
		s.afterUploadResolutionInsert()
	}

	if s.mediaService != nil {
		if _, err := s.mediaService.ReconcileInlineRefs(ctx, noteID, resolvedBody); err != nil {
			return resolvedBody, true, err
		}
	}
	return resolvedBody, true, nil
}

// rewriteLatestUploadResolution is the guarded form of notebody.RewriteLatest.
// Latest-revision, session-state, and file-state checks share one INSERT, so a
// deletion that commits first makes the append a no-op instead of resurrecting
// body state. A deletion that commits later is ordered after the append.
func (s *Server) rewriteLatestUploadResolution(ctx context.Context, uploadID string, noteID, fileID int64, transform func(string) (string, bool)) (string, bool, error) {
	const maxAttempts = 64
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		lastID, current, err := notebody.LoadLatest(ctx, s.db, noteID)
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		updated, changed := transform(current)
		if !changed {
			return current, false, nil
		}
		if s.beforeUploadResolutionInsert != nil {
			s.beforeUploadResolutionInsert()
		}
		result, err := s.db.ExecContext(ctx, `
			INSERT INTO updates (note_id, body)
			SELECT ?, ?
			WHERE (SELECT COALESCE(MAX(id), 0) FROM updates WHERE note_id = ?) = ?
			  AND EXISTS (SELECT 1 FROM upload_sessions us
			              WHERE us.upload_id = ? AND us.status <> ?)
			  AND EXISTS (SELECT 1 FROM files f
			              WHERE f.id = ? AND f.deleted_at IS NULL)`,
			noteID, updated, noteID, lastID, uploadID, uploadStatusCancelled, fileID,
		)
		if err != nil {
			return "", false, err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return "", false, err
		}
		if affected == 1 {
			return updated, true, nil
		}
		if affected != 0 {
			return "", false, fmt.Errorf("note %d: guarded upload revision affected %d rows", noteID, affected)
		}

		var status string
		var deleted bool
		err = s.db.QueryRowContext(ctx, `
			SELECT us.status, f.deleted_at IS NOT NULL
			FROM upload_sessions us JOIN files f ON f.id = ?
			WHERE us.upload_id = ?`, fileID, uploadID).Scan(&status, &deleted)
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, errChunkedUploadNotFound
		}
		if err != nil {
			return "", false, err
		}
		if status == uploadStatusCancelled {
			return "", false, errChunkedUploadCancelled
		}
		if deleted {
			return "", false, fmt.Errorf("finished inline file %d was deleted before reconciliation", fileID)
		}
		// Otherwise a newer note revision won the race; reload and retry.
	}
	return "", false, fmt.Errorf("note %d: body changed concurrently after %d attempts", noteID, maxAttempts)
}

// resolveFinishedInlineUpload finishes placeholder persistence for an
// already-created file. It also repairs the partial state where a previous
// attempt rewrote the note body but failed before reconciling file refs.
func (s *Server) resolveFinishedInlineUpload(ctx context.Context, uploadID string, noteID int64, placeholderToken *string, file *NoteFile) (bool, error) {
	if s == nil || s.db == nil || file == nil || file.ID <= 0 || file.URL == "" {
		return false, fmt.Errorf("invalid finished inline upload")
	}
	_, body, err := notebody.LoadLatest(ctx, s.db, noteID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil // no body revision contains this placeholder yet
	}
	if err != nil {
		return false, fmt.Errorf("load latest note body: %w", err)
	}

	marker := ""
	if placeholderToken != nil && *placeholderToken != "" {
		marker = "__upload__:" + *placeholderToken
	}
	if marker != "" && strings.Contains(body, marker) {
		resolvedBody, changed, err := s.persistResolvedUploadPlaceholdersForSession(ctx, uploadID, noteID, file.ID)
		if err != nil {
			return changed, err
		}
		if strings.Contains(resolvedBody, marker) {
			return changed, fmt.Errorf("placeholder %q remains unresolved", *placeholderToken)
		}
		return changed, nil
	}

	if !strings.Contains(body, file.URL) {
		return false, nil // the latest body never included this upload
	}

	var deleted, pending, referenced bool
	if err := s.db.QueryRowContext(ctx, `
		SELECT f.deleted_at IS NOT NULL, f.pending_inline_note_id IS NOT NULL,
		       EXISTS(SELECT 1 FROM files_refs fr
		              WHERE fr.note_id = ? AND fr.file_id = f.id AND fr.ref_kind = 'inline')
		FROM files f WHERE f.id = ?`, noteID, file.ID).Scan(&deleted, &pending, &referenced); err != nil {
		return false, fmt.Errorf("load finished inline file %d: %w", file.ID, err)
	}
	if deleted {
		return false, fmt.Errorf("finished inline file %d was deleted before reconciliation", file.ID)
	}
	if !pending && referenced {
		return false, nil // already fully resolved; retries are idempotent
	}
	if s.mediaService == nil {
		return false, fmt.Errorf("media not configured")
	}
	if _, err := s.mediaService.ReconcileInlineRefs(ctx, noteID, body); err != nil {
		return false, err
	}

	// Reconciliation must both retain the file and clear its pending owner;
	// otherwise report failure rather than marking the session done.
	var pendingOwner *int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT deleted_at IS NOT NULL, pending_inline_note_id
		FROM files WHERE id = ?`, file.ID).Scan(&deleted, &pendingOwner); err != nil {
		return true, fmt.Errorf("verify reconciled inline file %d: %w", file.ID, err)
	}
	if deleted {
		return true, fmt.Errorf("inline file %d was orphaned during reconciliation", file.ID)
	}
	if pendingOwner != nil {
		return true, fmt.Errorf("inline file %d is still pending after reconciliation", file.ID)
	}
	return true, nil
}
