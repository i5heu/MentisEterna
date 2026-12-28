package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/i5heu/MentisEterna/internal/searchindex"
	internaltags "github.com/i5heu/MentisEterna/internal/tags"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// NoteSummary is the lightweight response shape for list endpoints.
type NoteSummary struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	ParentID    *int64 `json:"parent_id"`
	Type        string `json:"type"`
	Pinned      bool   `json:"pinned"`
	HighPrivate bool   `json:"high_private"`
	Body        string `json:"body"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// PluginDetail holds plugin-specific data on detailed note responses.
type PluginDetail struct {
	Type   string `json:"type"`
	Config any    `json:"config,omitempty"`
	View   any    `json:"view,omitempty"`
}

// NoteDetail is the full response shape for single-note endpoints.
type NoteDetail struct {
	ID          int64         `json:"id"`
	Title       string        `json:"title"`
	ParentID    *int64        `json:"parent_id"`
	Type        string        `json:"type"`
	Pinned      bool          `json:"pinned"`
	HighPrivate bool          `json:"high_private"`
	Body        string        `json:"body"`
	CreatedAt   string        `json:"created_at"`
	UpdatedAt   string        `json:"updated_at"`
	Plugin      *PluginDetail `json:"plugin,omitempty"`
	Tags        []string      `json:"tags"`
	AutoTags    []string      `json:"auto_tags"`
	Attachments []NoteFile    `json:"attachments,omitempty"`
}

// NoteFile is a lightweight view of a file for note JSON responses.
type NoteFile struct {
	ID        int64  `json:"id"`
	Filename  string `json:"filename"`
	MimeType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
	URL       string `json:"url"`
	IsImage   bool   `json:"is_image"`
	IsAudio   bool   `json:"is_audio"`
	IsVideo   bool   `json:"is_video"`
}

type NoteUpdate struct {
	ID        int64  `json:"id"`
	NoteID    int64  `json:"note_id"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

const noteSelectSQL = `
	SELECT n.id, n.title, n.parent_id, n.type, n.pinned, n.high_private, n.created_at,
	       COALESCE(u.body, '') AS body,
	       COALESCE(u.created_at, n.created_at) AS updated_at
	FROM notes n
	LEFT JOIN updates u ON u.id = (
		SELECT id FROM updates WHERE note_id = n.id ORDER BY id DESC LIMIT 1
	)
`

func scanSummary(row interface{ Scan(...any) error }) (NoteSummary, error) {
	var n NoteSummary
	err := row.Scan(&n.ID, &n.Title, &n.ParentID, &n.Type, &n.Pinned, &n.HighPrivate, &n.CreatedAt, &n.Body, &n.UpdatedAt)
	return n, err
}

// enrichDetail attaches plugin config/view, tags, and attachments to a note detail.
func (s *Server) enrichDetail(n *NoteDetail) {
	if n == nil {
		return
	}

	// Resolve any __upload__:TOKEN placeholder URLs in the body to real
	// file URLs. This handles the case where inline uploads completed
	// after the note was saved (or while the tab was closed).
	if s.db != nil {
		n.Body = s.resolveUploadPlaceholders(n.ID, n.Body)
	}

	// Load manual tags for all note types (including standard).
	tags, err := loadTags(s.db.DB, n.ID)
	if err != nil {
		log.Printf("tags: load for note %d: %v", n.ID, err)
		tags = []string{}
	} else if tags == nil {
		tags = []string{}
	}
	n.Tags = tags

	autoTags, err := loadAutoTags(s.db.DB, n.ID)
	if err != nil {
		log.Printf("auto tags: load for note %d: %v", n.ID, err)
		autoTags = []string{}
	} else if autoTags == nil {
		autoTags = []string{}
	}
	n.AutoTags = autoTags

	plugin, exists := notetype.Registry[n.Type]
	if !exists {
		return
	}

	pd := &PluginDetail{Type: n.Type}

	// Config
	if cl, ok := plugin.(notetype.ConfigLoader); ok {
		config, err := cl.LoadConfig(context.Background(), s.db.DB, 0, n.ID)
		if err != nil {
			log.Printf("notetype: load config for note %d (type=%s): %v", n.ID, n.Type, err)
		} else if len(config) > 0 {
			var cfg any
			if err := json.Unmarshal(config, &cfg); err == nil {
				pd.Config = cfg
			}
		}
	}

	// View
	if vb, ok := plugin.(notetype.ViewBuilder); ok {
		view, err := vb.BuildView(context.Background(), s.db.DB, 0, n.ID)
		if err != nil {
			log.Printf("notetype: build view for note %d (type=%s): %v", n.ID, n.Type, err)
		} else {
			pd.View = view
		}
	}

	n.Plugin = pd
}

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

func loadNoteTagNames(d *sql.DB, refTable string, noteID int64) ([]string, error) {
	rows, err := d.Query(`SELECT t.name FROM tags t JOIN `+refTable+` tr ON tr.tag_id = t.id WHERE tr.note_id = ? ORDER BY t.name`, noteID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// loadTags returns the manual tag names for a note.
func loadTags(d *sql.DB, noteID int64) ([]string, error) {
	return loadNoteTagNames(d, "tags_refs", noteID)
}

// loadAutoTags returns the model-generated tag names for a note.
func loadAutoTags(d *sql.DB, noteID int64) ([]string, error) {
	return loadNoteTagNames(d, "auto_tags_refs", noteID)
}

func loadAllKnownTags(d *sql.DB) ([]string, error) {
	rows, err := d.Query(`
		SELECT DISTINCT t.name
		FROM tags t
		WHERE EXISTS (SELECT 1 FROM tags_refs tr WHERE tr.tag_id = t.id)
		   OR EXISTS (SELECT 1 FROM auto_tags_refs atr WHERE atr.tag_id = t.id)
		ORDER BY t.name
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func saveTagRefs(tx *sql.Tx, refTable string, noteID int64, tags []string) error {
	if _, err := tx.Exec(`DELETE FROM `+refTable+` WHERE note_id = ?`, noteID); err != nil {
		return err
	}
	for _, name := range internaltags.NormalizeNames(tags) {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO tags (name) VALUES (?)`, name); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			INSERT OR IGNORE INTO `+refTable+` (note_id, tag_id)
			SELECT ?, id FROM tags WHERE name = ?
		`, noteID, name); err != nil {
			return err
		}
	}
	return nil
}

// saveTags replaces the manually managed tags for a note within a transaction.
func saveTags(tx *sql.Tx, noteID int64, tags []string) error {
	return saveTagRefs(tx, "tags_refs", noteID, tags)
}

// saveAutoTags replaces the model-generated tags for a note within a transaction.
func saveAutoTags(tx *sql.Tx, noteID int64, tags []string) error {
	return saveTagRefs(tx, "auto_tags_refs", noteID, tags)
}

// loadNoteAttachments loads attachment metadata for a note from the database.
func (s *Server) loadNoteAttachments(noteID int64) ([]NoteFile, error) {
	rows, err := s.db.Query(`
		SELECT f.id, f.filename, f.mime_type, f.size_bytes
		FROM files f
		JOIN files_refs fr ON fr.file_id = f.id
		WHERE fr.note_id = ? AND fr.ref_kind IN ('attachment', 'inline') AND f.deleted_at IS NULL
	`, noteID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var files []NoteFile
	for rows.Next() {
		var nf NoteFile
		if err := rows.Scan(&nf.ID, &nf.Filename, &nf.MimeType, &nf.SizeBytes); err != nil {
			return nil, err
		}
		nf.URL = fmt.Sprintf("/file/%d/%d", noteID, nf.ID)
		nf.IsImage = isImageMIME(nf.MimeType)
		nf.IsAudio = isAudioMIME(nf.MimeType)
		nf.IsVideo = isVideoMIME(nf.MimeType)
		files = append(files, nf)
	}
	return files, rows.Err()
}

// isImageMIME returns true if the given MIME type represents an image.
func isImageMIME(mimeType string) bool {
	switch mimeType {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/svg+xml", "image/bmp", "image/tiff":
		return true
	default:
		return false
	}
}

// isAudioMIME returns true if the given MIME type represents an audio file.
func isAudioMIME(mimeType string) bool {
	switch mimeType {
	case "audio/mpeg", "audio/wav", "audio/ogg", "audio/mp4", "audio/webm", "audio/flac", "audio/aac":
		return true
	default:
		return false
	}
}

// isVideoMIME returns true if the given MIME type represents a video file.
func isVideoMIME(mimeType string) bool {
	switch mimeType {
	case "video/mp4", "video/webm", "video/ogg":
		return true
	default:
		return false
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) listNotes(w http.ResponseWriter, _ *http.Request) {
	rows, err := s.db.Query(noteSelectSQL + ` ORDER BY n.pinned DESC, updated_at DESC`)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = rows.Close() }()

	notes := []NoteSummary{}
	for rows.Next() {
		n, err := scanSummary(rows)
		if err != nil {
			writeErr(w, err)
			return
		}
		notes = append(notes, n)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, notes)
}

func (s *Server) createNote(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title       string          `json:"title"`
		Body        string          `json:"body"`
		ParentID    *int64          `json:"parent_id"`
		Type        string          `json:"type"`
		CustomData  json.RawMessage `json:"custom_data"`
		Tags        []string        `json:"tags"`
		HighPrivate bool            `json:"high_private"`
	}
	if !s.decodeJSONBody(w, r, &in) {
		return
	}
	n, err := s.createNoteCore(createNoteInput{
		Title:       in.Title,
		Body:        in.Body,
		ParentID:    in.ParentID,
		Type:        in.Type,
		CustomData:  in.CustomData,
		Tags:        in.Tags,
		HighPrivate: in.HighPrivate,
	})
	if err != nil {
		var badReq *notetype.BadRequestError
		if errors.As(err, &badReq) {
			http.Error(w, badReq.Error(), http.StatusBadRequest)
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, n)
}

// createNoteInput is the creation payload shared by the HTTP handler and the
// MCP tools. It carries not-yet-normalized values (empty type/title are
// defaulted by createNoteCore).
type createNoteInput struct {
	Title       string
	Body        string
	ParentID    *int64
	Type        string
	CustomData  json.RawMessage
	Tags        []string
	HighPrivate bool
}

// normalizeCustomData treats a JSON null custom_data as absent. null
// decodes into the non-empty RawMessage "null", which would otherwise
// reach a plugin's SaveConfig — and the delete-then-insert convention
// turns that unmarshal no-op into a full wipe of the persisted config.
func normalizeCustomData(raw json.RawMessage) json.RawMessage {
	if string(raw) == "null" {
		return nil
	}
	return raw
}

// singletonCheck enforces a note type's Singleton manifest flag: at most one
// note of a singleton type may exist in the whole app (e.g. llm_inferencer,
// the single global LLM provider configuration). excludeID lets updateNote
// skip the note it is re-saving (a note keeping its own singleton type stays
// legal). Returns a *notetype.BadRequestError on conflict (→ HTTP 400).
func singletonCheck(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, noteType string, excludeID int64) error {
	plugin, exists := notetype.Registry[noteType]
	if !exists || !plugin.Manifest().Singleton {
		return nil
	}
	var n int
	if err := q.QueryRow(`SELECT COUNT(*) FROM notes WHERE type = ? AND id != ?`, noteType, excludeID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		m := plugin.Manifest()
		return &notetype.BadRequestError{Message: fmt.Sprintf(
			"only one %s note is allowed per app and one already exists (edit the existing one, or delete it first)",
			m.Label)}
	}
	return nil
}

// maxParentChainDepth caps parent-chain walks. Real trees are a few dozen
// deep; the cap is defense in depth so corrupt data can never spin a
// handler forever.
const maxParentChainDepth = 1000

// validateParentRef rejects note moves that would corrupt the tree: a note
// cannot become its own parent, and its new parent must not be one of its
// descendants — the parent chain of the candidate parent must never reach
// the note being moved. Existing cycles in stored data are also refused.
// Returns *notetype.BadRequestError so callers can map it to HTTP 400.
func validateParentRef(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, noteID int64, parentID int64) error {
	if parentID == noteID {
		return &notetype.BadRequestError{Message: "a note cannot be its own parent"}
	}
	seen := make(map[int64]bool)
	cur := parentID
	for i := 0; i < maxParentChainDepth; i++ {
		if cur == noteID {
			return &notetype.BadRequestError{Message: "cannot move a note under itself or one of its descendants"}
		}
		if seen[cur] {
			return &notetype.BadRequestError{Message: "parent chain is corrupt (cycle detected)"}
		}
		seen[cur] = true
		var next sql.NullInt64
		err := q.QueryRow(`SELECT parent_id FROM notes WHERE id = ?`, cur).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // FK constraints own parent-existence errors
		}
		if err != nil {
			return err
		}
		if !next.Valid {
			return nil // reached a root without passing the note: safe
		}
		cur = next.Int64
	}
	return &notetype.BadRequestError{Message: "parent chain too deep"}
}

// createNoteCore creates a note with its body, plugin config, and tags, plus
// every post-creation side effect (recipe classification, media
// reconciliation, embedding/title/auto-tag jobs, live notification). Invalid
// plugin config yields a *notetype.BadRequestError; other errors are internal.
func (s *Server) createNoteCore(in createNoteInput) (NoteDetail, error) {
	in.CustomData = normalizeCustomData(in.CustomData)
	userProvidedTitle := strings.TrimSpace(in.Title) != ""
	if !userProvidedTitle {
		in.Title = "Untitled"
	}
	if in.Type == "" {
		in.Type = "standard"
	}

	// Validate custom data against the plugin, if any.
	if plugin, exists := notetype.Registry[in.Type]; exists && len(in.CustomData) > 0 {
		if cv, ok := plugin.(notetype.ConfigValidator); ok {
			if err := cv.ValidateConfig(in.CustomData); err != nil {
				return NoteDetail{}, &notetype.BadRequestError{Message: err.Error()}
			}
		}
	}

	tx, err := s.db.Begin()
	if err != nil {
		return NoteDetail{}, err
	}
	defer func() { _ = tx.Rollback() }()

	// Singleton note types (one per app) — checked inside the transaction.
	if err := singletonCheck(tx, in.Type, 0); err != nil {
		return NoteDetail{}, err
	}

	res, err := tx.Exec(`INSERT INTO notes (title, parent_id, type, high_private) VALUES (?, ?, ?, ?)`, in.Title, in.ParentID, in.Type, in.HighPrivate)
	if err != nil {
		return NoteDetail{}, err
	}
	id, _ := res.LastInsertId()
	resolvedBody := in.Body

	if _, err = tx.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, id, resolvedBody); err != nil {
		return NoteDetail{}, err
	}

	// Let the plugin persist its config.
	if plugin, exists := notetype.Registry[in.Type]; exists && len(in.CustomData) > 0 {
		if cs, ok := plugin.(notetype.ConfigSaver); ok {
			if err := cs.SaveConfig(context.Background(), tx, 0, id, in.CustomData); err != nil {
				return NoteDetail{}, err
			}
		}
	}

	// Save tags.
	if err := saveTags(tx, id, in.Tags); err != nil {
		return NoteDetail{}, err
	}

	if err = tx.Commit(); err != nil {
		return NoteDetail{}, err
	}
	if in.Type == "recipe" {
		s.classifyRecipeIngredientsForNotes(id)
	}

	// Reconcile inline file refs from markdown body (after commit).
	if s.mediaService != nil && resolvedBody != "" {
		orphaned, err := s.mediaService.ReconcileInlineRefs(context.Background(), id, resolvedBody)
		if err != nil {
			log.Printf("media: reconcile inline refs for note %d: %v", id, err)
		} else if len(orphaned) > 0 {
			log.Printf("media: note %d: cleaned up %d unreferenced inline files", id, len(orphaned))
		}
	}

	sum, err := scanSummary(s.db.QueryRow(noteSelectSQL+` WHERE n.id = ?`, id))
	if err != nil {
		return NoteDetail{}, err
	}
	n := NoteDetail{
		ID: sum.ID, Title: sum.Title, ParentID: sum.ParentID,
		Type: sum.Type, Pinned: sum.Pinned, HighPrivate: sum.HighPrivate,
		Body: sum.Body, CreatedAt: sum.CreatedAt, UpdatedAt: sum.UpdatedAt,
	}
	s.enrichDetail(&n)
	n.Attachments, _ = s.loadNoteAttachments(n.ID)
	// Async search embedding sync via job queue.
	s.enqueueVSSIndex(id)
	// Async title generation (only if the user didn't provide one)
	if !userProvidedTitle {
		s.enqueueTitleGeneration(id, resolvedBody)
	}
	s.enqueueAutoTagGeneration(id)
	notifyIDs := []int64{id}
	if in.ParentID != nil && *in.ParentID > 0 {
		notifyIDs = append(notifyIDs, *in.ParentID)
	}
	s.notifyNotesChanged("created", notifyIDs...)
	return n, nil
}

func (s *Server) getNote(w http.ResponseWriter, r *http.Request) {
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	sum, err := scanSummary(s.db.QueryRow(noteSelectSQL+` WHERE n.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	n := NoteDetail{
		ID: sum.ID, Title: sum.Title, ParentID: sum.ParentID,
		Type: sum.Type, Pinned: sum.Pinned, HighPrivate: sum.HighPrivate,
		Body: sum.Body, CreatedAt: sum.CreatedAt, UpdatedAt: sum.UpdatedAt,
	}
	s.enrichDetail(&n)
	n.Attachments, _ = s.loadNoteAttachments(n.ID)
	writeJSON(w, http.StatusOK, n)
}

func (s *Server) updateNote(w http.ResponseWriter, r *http.Request) {
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	var in struct {
		Title       string          `json:"title"`
		Body        string          `json:"body"`
		ParentID    *int64          `json:"parent_id"`
		Type        string          `json:"type"`
		CustomData  json.RawMessage `json:"custom_data"`
		Tags        []string        `json:"tags"`
		HighPrivate *bool           `json:"high_private"`
	}
	if !s.decodeJSONBody(w, r, &in) {
		return
	}
	in.CustomData = normalizeCustomData(in.CustomData)
	userProvidedTitle := strings.TrimSpace(in.Title) != ""
	if !userProvidedTitle {
		in.Title = "Untitled"
	}
	if in.Type == "" {
		in.Type = "standard"
	}

	var previousParentID sql.NullInt64
	if err := s.db.QueryRow(`SELECT parent_id FROM notes WHERE id = ?`, id).Scan(&previousParentID); errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		writeErr(w, err)
		return
	}

	// Validate custom data against the plugin.
	if plugin, exists := notetype.Registry[in.Type]; exists && len(in.CustomData) > 0 {
		if cv, ok := plugin.(notetype.ConfigValidator); ok {
			if err := cv.ValidateConfig(in.CustomData); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
	}

	resolvedBody := s.resolveUploadPlaceholders(id, in.Body)
	tx, err := s.db.Begin()
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	// Singleton note types (one per app) — the note itself is excluded so
	// an existing singleton note can still be edited.
	if err := singletonCheck(tx, in.Type, id); err != nil {
		var badReq *notetype.BadRequestError
		if errors.As(err, &badReq) {
			http.Error(w, badReq.Error(), http.StatusBadRequest)
			return
		}
		writeErr(w, err)
		return
	}

	// Tree integrity: refuse self-parenting and cycles (checked inside the
	// transaction so the walk and the UPDATE see the same state).
	if in.ParentID != nil {
		if err := validateParentRef(tx, id, *in.ParentID); err != nil {
			var badReq *notetype.BadRequestError
			if errors.As(err, &badReq) {
				http.Error(w, badReq.Error(), http.StatusBadRequest)
				return
			}
			writeErr(w, err)
			return
		}
	}

	if in.HighPrivate != nil {
		if _, err := tx.Exec(`UPDATE notes SET high_private = ? WHERE id = ?`, *in.HighPrivate, id); err != nil {
			writeErr(w, err)
			return
		}
	}
	res, err := tx.Exec(`UPDATE notes SET title = ?, parent_id = ?, type = ? WHERE id = ?`, in.Title, in.ParentID, in.Type, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	if _, err = tx.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, id, resolvedBody); err != nil {
		writeErr(w, err)
		return
	}

	// Let the plugin persist its config. Unlike create, this previously
	// ran unconditionally — with no custom_data sent (or a JSON null,
	// see normalizeCustomData) a plugin's delete-then-insert SaveConfig
	// would wipe the persisted config on every unrelated note update.
	if plugin, exists := notetype.Registry[in.Type]; exists && len(in.CustomData) > 0 {
		if cs, ok := plugin.(notetype.ConfigSaver); ok {
			if err := cs.SaveConfig(context.Background(), tx, 0, id, in.CustomData); err != nil {
				writeErr(w, err)
				return
			}
		}
	}

	// Save tags.
	if err := saveTags(tx, id, in.Tags); err != nil {
		writeErr(w, err)
		return
	}

	if err = tx.Commit(); err != nil {
		writeErr(w, err)
		return
	}
	if in.Type == "recipe" {
		s.classifyRecipeIngredientsForNotes(id)
	}

	// Reconcile inline file refs from markdown body (after commit).
	if s.mediaService != nil && resolvedBody != "" {
		orphaned, err := s.mediaService.ReconcileInlineRefs(context.Background(), id, resolvedBody)
		if err != nil {
			log.Printf("media: reconcile inline refs for note %d: %v", id, err)
		} else if len(orphaned) > 0 {
			log.Printf("media: note %d: cleaned up %d unreferenced inline files", id, len(orphaned))
		}
	}

	var n NoteDetail
	sum, err := scanSummary(s.db.QueryRow(noteSelectSQL+` WHERE n.id = ?`, id))
	if err != nil {
		writeErr(w, err)
		return
	}
	n = NoteDetail{
		ID: sum.ID, Title: sum.Title, ParentID: sum.ParentID,
		Type: sum.Type, Pinned: sum.Pinned, HighPrivate: sum.HighPrivate,
		Body: sum.Body, CreatedAt: sum.CreatedAt, UpdatedAt: sum.UpdatedAt,
	}
	s.enrichDetail(&n)
	n.Attachments, _ = s.loadNoteAttachments(n.ID)
	// Async search embedding sync via job queue.
	s.enqueueVSSIndex(id)
	// Async title generation (only if the user didn't provide one)
	if !userProvidedTitle {
		s.enqueueTitleGeneration(id, resolvedBody)
	}
	s.enqueueAutoTagGeneration(id)
	notifyIDs := []int64{id}
	if previousParentID.Valid && previousParentID.Int64 > 0 {
		notifyIDs = append(notifyIDs, previousParentID.Int64)
	}
	if in.ParentID != nil && *in.ParentID > 0 {
		notifyIDs = append(notifyIDs, *in.ParentID)
	}
	s.notifyNotesChanged("updated", notifyIDs...)
	writeJSON(w, http.StatusOK, n)
}

func (s *Server) deleteNote(w http.ResponseWriter, r *http.Request) {
	id, ok := noteID(w, r)
	if !ok {
		return
	}

	var parentRef sql.NullInt64
	_ = s.db.QueryRow(`SELECT parent_id FROM notes WHERE id = ?`, id).Scan(&parentRef)

	detachedChildIDs := make([]int64, 0)
	rows, err := s.db.Query(`SELECT id FROM notes WHERE parent_id = ? ORDER BY id ASC`, id)
	if err == nil {
		for rows.Next() {
			var childID int64
			if scanErr := rows.Scan(&childID); scanErr != nil {
				log.Printf("live: scan child id for note %d delete: %v", id, scanErr)
				continue
			}
			detachedChildIDs = append(detachedChildIDs, childID)
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			log.Printf("live: list child ids for note %d delete: %v", id, rowsErr)
		}
		_ = rows.Close()
	} else {
		log.Printf("live: query child ids for note %d delete: %v", id, err)
	}

	// Collect deletable file IDs BEFORE deleting the note (refs still exist).
	var deletableFiles []int64
	if s.mediaService != nil {
		var err error
		deletableFiles, err = s.mediaService.CollectDeletableFilesAfterNoteDelete(context.Background(), id)
		if err != nil {
			log.Printf("media: collect deletable files for note %d: %v", id, err)
		}
	}

	if s.db.VSSAvailable() {
		if err := searchindex.DeleteNoteIndex(s.db.DB, id); err != nil {
			log.Printf("search: delete index for note %d: %v", id, err)
		}
	}

	res, err := s.db.Exec(`DELETE FROM notes WHERE id = ?`, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// Clean up any legacy whole-note vector row.
	if s.db.VSSAvailable() {
		_, _ = s.db.Exec(`DELETE FROM vss_notes WHERE rowid = ?`, id)
	}

	// Soft-delete files that have no remaining refs and enqueue replica deletion.
	if s.mediaService != nil && len(deletableFiles) > 0 {
		if err := s.mediaService.SoftDeleteFiles(deletableFiles); err != nil {
			log.Printf("media: soft delete files for note %d: %v", id, err)
		}
	}

	notifyIDs := []int64{id}
	if parentRef.Valid && parentRef.Int64 > 0 {
		notifyIDs = append(notifyIDs, parentRef.Int64)
	}
	notifyIDs = append(notifyIDs, detachedChildIDs...)
	s.notifyNotesChanged("deleted", notifyIDs...)
	w.WriteHeader(http.StatusNoContent)
}

// setNotePin toggles the pinned status of a note.
// POST /notes/:id/pin with {"pinned": true|false}
func (s *Server) setNotePin(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	var in struct {
		Pinned bool `json:"pinned"`
	}
	if !s.decodeJSONBody(w, r, &in) {
		return
	}

	res, err := s.db.Exec(`UPDATE notes SET pinned = ? WHERE id = ?`, in.Pinned, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	var n NoteDetail
	sum, err := scanSummary(s.db.QueryRow(noteSelectSQL+` WHERE n.id = ?`, id))
	if err != nil {
		writeErr(w, err)
		return
	}
	n = NoteDetail{
		ID: sum.ID, Title: sum.Title, ParentID: sum.ParentID,
		Type: sum.Type, Pinned: sum.Pinned, HighPrivate: sum.HighPrivate,
		Body: sum.Body, CreatedAt: sum.CreatedAt, UpdatedAt: sum.UpdatedAt,
	}
	s.enrichDetail(&n)
	s.notifyNotesChanged("pin_changed", id)
	writeJSON(w, http.StatusOK, n)
}

// setNotePrivacy toggles the high_private flag of a note. A note marked
// highly private is never sent to a remote LLM provider: the archive chat
// excludes it from remote context, and call sites that embed note bodies in
// prompts (e.g. the RSS classification prompt) downgrade to the local LLM.
// POST /notes/:id/privacy with {"high_private": true|false}
func (s *Server) setNotePrivacy(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	var in struct {
		HighPrivate bool `json:"high_private"`
	}
	if !s.decodeJSONBody(w, r, &in) {
		return
	}

	res, err := s.db.Exec(`UPDATE notes SET high_private = ? WHERE id = ?`, in.HighPrivate, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	var n NoteDetail
	sum, err := scanSummary(s.db.QueryRow(noteSelectSQL+` WHERE n.id = ?`, id))
	if err != nil {
		writeErr(w, err)
		return
	}
	n = NoteDetail{
		ID: sum.ID, Title: sum.Title, ParentID: sum.ParentID,
		Type: sum.Type, Pinned: sum.Pinned, HighPrivate: sum.HighPrivate,
		Body: sum.Body, CreatedAt: sum.CreatedAt, UpdatedAt: sum.UpdatedAt,
	}
	s.enrichDetail(&n)
	s.notifyNotesChanged("privacy_changed", id)
	writeJSON(w, http.StatusOK, n)
}

// getNoteAncestors returns the full ancestor chain (root -> ... -> self) for a note.
// GET /notes/:id/ancestors
func (s *Server) getNoteAncestors(w http.ResponseWriter, r *http.Request) {
	id, ok := noteIDRaw(r.URL.Path)
	if !ok {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	var chain []NoteSummary
	cur := id
	seen := make(map[int64]bool)
	for i := 0; i < maxParentChainDepth; i++ {
		if seen[cur] {
			break // corrupt tree (cycle): stop instead of spinning forever
		}
		seen[cur] = true
		n, err := scanSummary(s.db.QueryRow(noteSelectSQL+` WHERE n.id = ?`, cur))
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		chain = append(chain, n)
		if n.ParentID == nil {
			break
		}
		cur = *n.ParentID
	}
	// Reverse so the chain is root-first.
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	writeJSON(w, http.StatusOK, chain)
}

// noteIDRaw extracts an int64 id from a path like "/notes/123/ancestors"
func noteIDRaw(path string) (int64, bool) {
	seg := strings.TrimPrefix(path, "/notes/")
	seg = strings.TrimSuffix(seg, "/history")
	seg = strings.TrimSuffix(seg, "/children")
	seg = strings.TrimSuffix(seg, "/ancestors")
	id, err := strconv.ParseInt(seg, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// ChildNote extends NoteSummary with a child_count for thread indicators.
type ChildNote struct {
	NoteSummary
	ChildCount  int64      `json:"child_count"`
	Attachments []NoteFile `json:"attachments,omitempty"`
}

// getNoteChildren returns all notes whose parent_id matches the given note ID.
// GET /notes/:id/children
func (s *Server) getNoteChildren(w http.ResponseWriter, r *http.Request) {
	id, ok := noteID(w, r)
	if !ok {
		return
	}

	// Verify parent note exists
	var exists bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM notes WHERE id = ?)`, id).Scan(&exists); err != nil {
		writeErr(w, err)
		return
	}
	if !exists {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	rows, err := s.db.Query(noteSelectSQL+` WHERE n.parent_id = ? ORDER BY n.created_at ASC`, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = rows.Close() }()

	children := []ChildNote{}
	for rows.Next() {
		n, err := scanSummary(rows)
		if err != nil {
			writeErr(w, err)
			return
		}
		cn := ChildNote{NoteSummary: n}
		// Resolve upload placeholders in the body for inline display.
		cn.Body = s.resolveUploadPlaceholders(n.ID, n.Body)
		// get child count (number of notes whose parent_id is this child's id)
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE parent_id = ?`, n.ID).Scan(&cn.ChildCount)
		// load attachments (skip on error)
		if atts, err := s.loadNoteAttachments(n.ID); err != nil {
			log.Printf("load attachments for child note %d: %v", n.ID, err)
		} else {
			cn.Attachments = atts
		}
		children = append(children, cn)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, children)
}

func (s *Server) getNoteHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := noteID(w, r)
	if !ok {
		return
	}

	// Verify note exists
	var exists bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM notes WHERE id = ?)`, id).Scan(&exists); err != nil {
		writeErr(w, err)
		return
	}
	if !exists {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	rows, err := s.db.Query(
		`SELECT id, note_id, body, created_at FROM updates WHERE note_id = ? ORDER BY id DESC`, id,
	)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = rows.Close() }()

	updates := []NoteUpdate{}
	for rows.Next() {
		var u NoteUpdate
		if err := rows.Scan(&u.ID, &u.NoteID, &u.Body, &u.CreatedAt); err != nil {
			writeErr(w, err)
			return
		}
		updates = append(updates, u)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updates)
}

// handlePluginAction handles RPC-style actions for plugins.
// POST /notes/:id/action  (legacy; delegates to the unified dispatcher)
func (s *Server) handlePluginAction(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	id, ok := noteID(w, r)
	if !ok {
		return
	}

	var in struct {
		Action string          `json:"action"`
		Params json.RawMessage `json:"params"`
	}
	if !s.decodeJSONBody(w, r, &in) {
		return
	}

	s.dispatchAction(w, r, id, in.Action, in.Params)
}

// handlePluginActionV2 handles the new action route.
// POST /notes/:id/actions/:actionID
func (s *Server) handlePluginActionV2(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	id, actionID, ok := noteIDAndAction(w, r)
	if !ok {
		return
	}

	var params json.RawMessage
	if r.Body != nil {
		var in struct {
			Params json.RawMessage `json:"params"`
		}
		if !s.decodeOptionalJSONBody(w, r, &in) {
			return
		}
		params = in.Params
	}

	s.dispatchAction(w, r, id, actionID, params)
}

// dispatchAction resolves the note type, finds the action handler, and executes.
func (s *Server) dispatchAction(w http.ResponseWriter, r *http.Request, noteID int64, actionID string, params json.RawMessage) {
	// Load the note to find its type.
	var noteType string
	err := s.db.QueryRow(`SELECT type FROM notes WHERE id = ?`, noteID).Scan(&noteType)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}

	plugin, exists := notetype.Registry[noteType]
	if !exists {
		http.Error(w, "no actions for this note type", http.StatusNotFound)
		return
	}

	ah, ok := plugin.(notetype.ActionHandler)
	if !ok {
		http.Error(w, "no actions for this note type", http.StatusNotFound)
		return
	}

	result, err := ah.HandleAction(context.Background(), s.db.DB, 0, noteID, actionID, params)
	if err != nil {
		if errors.Is(err, notetype.ErrUnknownAction) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		var badReq *notetype.BadRequestError
		if errors.As(err, &badReq) {
			http.Error(w, badReq.Error(), http.StatusBadRequest)
			return
		}
		writeErr(w, err)
		return
	}
	s.maybePostProcessRecipeAction(noteType, actionID, noteID, result)
	if shouldNotifyForAction(plugin, actionID) {
		s.notifyNotesChanged("plugin_action", actionRelatedNoteIDs(noteID, result)...)
	}
	writeJSON(w, http.StatusOK, result)
}

// handleAutoTags regenerates model-based tags for the current saved note state.
// POST /notes/:id/auto-tags
func (s *Server) handleAutoTags(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if s.autoTagger == nil {
		http.Error(w, "auto tag generation is not configured", http.StatusServiceUnavailable)
		return
	}
	id, ok := noteID(w, r)
	if !ok {
		return
	}

	autoTags, err := s.generateAndPersistAutoTags(context.Background(), s.db.DB, id)
	if autoTags == nil {
		autoTags = []string{}
	}
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}

	s.enqueueVSSIndex(id)
	s.notifyNotesChanged("auto_tags_generated", id)
	writeJSON(w, http.StatusOK, map[string]any{"auto_tags": autoTags})
}

func actionRelatedNoteIDs(sourceNoteID int64, result any) []int64 {
	noteIDs := []int64{sourceNoteID}
	if result == nil {
		return uniquePositiveNoteIDs(noteIDs)
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		return uniquePositiveNoteIDs(noteIDs)
	}

	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return uniquePositiveNoteIDs(noteIDs)
	}
	collectActionResultNoteIDs(decoded, &noteIDs)
	return uniquePositiveNoteIDs(noteIDs)
}

func collectActionResultNoteIDs(value any, noteIDs *[]int64) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if isActionNoteIDKey(key) {
				appendActionResultNoteIDValues(child, noteIDs)
			}
			collectActionResultNoteIDs(child, noteIDs)
		}
	case []any:
		for _, child := range v {
			collectActionResultNoteIDs(child, noteIDs)
		}
	}
}

func appendActionResultNoteIDValues(value any, noteIDs *[]int64) {
	switch v := value.(type) {
	case float64:
		if id := int64(v); float64(id) == v && id > 0 {
			*noteIDs = append(*noteIDs, id)
		}
	case []any:
		for _, child := range v {
			appendActionResultNoteIDValues(child, noteIDs)
		}
	}
}

func isActionNoteIDKey(key string) bool {
	key = strings.TrimSpace(strings.ToLower(key))
	return key == "note_id" || strings.HasSuffix(key, "_note_id") || key == "note_ids" || strings.HasSuffix(key, "_note_ids")
}

func noteID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	seg := strings.TrimPrefix(r.URL.Path, "/notes/")
	seg = strings.TrimSuffix(seg, "/history")
	seg = strings.TrimSuffix(seg, "/children")
	seg = strings.TrimSuffix(seg, "/related")
	seg = strings.TrimSuffix(seg, "/action")
	seg = strings.TrimSuffix(seg, "/pin")
	seg = strings.TrimSuffix(seg, "/privacy")
	seg = strings.TrimSuffix(seg, "/auto-tags")
	// Strip /actions/:actionID suffix if present.
	if idx := strings.LastIndex(seg, "/actions/"); idx >= 0 {
		seg = seg[:idx]
	}
	id, err := strconv.ParseInt(seg, 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

func shouldNotifyForAction(plugin notetype.Plugin, actionID string) bool {
	manifest := plugin.Manifest()
	for _, action := range manifest.Actions {
		if action.ID != actionID {
			continue
		}
		return action.RefreshStrategy != "none"
	}
	return true
}

// noteIDAndAction extracts a note ID and action ID from a path like "/notes/123/actions/generate".
func noteIDAndAction(w http.ResponseWriter, r *http.Request) (int64, string, bool) {
	seg := strings.TrimPrefix(r.URL.Path, "/notes/")
	parts := strings.SplitN(seg, "/actions/", 2)
	if len(parts) != 2 || parts[1] == "" {
		http.Error(w, "invalid action path", http.StatusBadRequest)
		return 0, "", false
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return 0, "", false
	}
	return id, parts[1], true
}

// handleNoteTypes returns the catalog of all available note types.
// GET /note-types
func (s *Server) handleNoteTypes(w http.ResponseWriter, r *http.Request) {
	// Start with the synthetic "standard" type.
	catalog := []notetype.Manifest{
		{
			ID:          "standard",
			Label:       "Standard Note",
			Description: "A plain markdown note with no special structure.",
			Category:    "General",
			SortOrder:   0,
			Editor:      notetype.EditorMeta{Mode: "none"},
			Viewer:      notetype.ViewerMeta{Mode: "none"},
			HasConfig:   false,
			HasView:     false,
			HasActions:  false,
		},
	}

	// Append all registered plugin manifests.
	catalog = append(catalog, notetype.ListManifests()...)

	writeJSON(w, http.StatusOK, catalog)
}

// handleTags returns known tags filtered by an optional ?q= prefix query.
// GET /tags?q=foo
func (s *Server) handleTags(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	q := internaltags.NormalizeName(r.URL.Query().Get("q"))

	var rows *sql.Rows
	var err error
	if q == "" {
		rows, err = s.db.Query(`
			SELECT DISTINCT t.name
			FROM tags t
			WHERE EXISTS (SELECT 1 FROM tags_refs tr WHERE tr.tag_id = t.id)
			   OR EXISTS (SELECT 1 FROM auto_tags_refs atr WHERE atr.tag_id = t.id)
			ORDER BY t.name
		`)
	} else {
		rows, err = s.db.Query(`
			SELECT DISTINCT t.name
			FROM tags t
			WHERE (EXISTS (SELECT 1 FROM tags_refs tr WHERE tr.tag_id = t.id)
			   OR EXISTS (SELECT 1 FROM auto_tags_refs atr WHERE atr.tag_id = t.id))
			  AND t.name LIKE ?
			ORDER BY t.name
			LIMIT 20
		`, q+"%")
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = rows.Close() }()

	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			writeErr(w, err)
			return
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	if names == nil {
		names = []string{}
	}
	writeJSON(w, http.StatusOK, names)
}
