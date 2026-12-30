package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/i5heu/MentisEterna/internal/notebody"
	"github.com/i5heu/MentisEterna/internal/searchindex"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/mattn/go-sqlite3"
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

// noteListSelectSQL is the list-endpoint variant of noteSelectSQL: it omits
// the note body entirely. GET /notes previously materialized every note's
// full body on every list call (measured 1.8 MB for two 900 KB notes) — the
// sidebar only needs id/title/type/pinned/high_private/timestamps. Single-note
// fetches (detail, search results, related) still use noteSelectSQL.
const noteListSelectSQL = `
	SELECT n.id, n.title, n.parent_id, n.type, n.pinned, n.high_private, n.created_at,
	       '' AS body,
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
	s.enrichDetailContext(context.Background(), n)
}

func (s *Server) enrichDetailContext(ctx context.Context, n *NoteDetail) {
	if n == nil {
		return
	}

	// Resolve any __upload__:TOKEN placeholder URLs in the body to real
	// file URLs. This handles the case where inline uploads completed
	// after the note was saved (or while the tab was closed).
	if s.db != nil {
		resolved, err := s.resolveUploadPlaceholdersContext(ctx, n.ID, n.Body)
		if err != nil {
			log.Printf("chunked upload: resolve placeholders for note %d: %v", n.ID, err)
		}
		n.Body = resolved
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

	plugin, exists := s.pluginRegistry()[n.Type]
	if !exists {
		return
	}

	pd := &PluginDetail{Type: n.Type}

	// Config
	if cl, ok := plugin.(notetype.ConfigLoader); ok {
		config, err := cl.LoadConfig(ctx, s.db.DB, 0, n.ID)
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
		view, err := vb.BuildView(ctx, s.db.DB, 0, n.ID)
		if err != nil {
			log.Printf("notetype: build view for note %d (type=%s): %v", n.ID, n.Type, err)
		} else {
			pd.View = view
		}
	}

	n.Plugin = pd
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) listNotes(w http.ResponseWriter, _ *http.Request) {
	rows, err := s.db.Query(noteListSelectSQL + ` ORDER BY n.pinned DESC, updated_at DESC`)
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
	n, err := s.createNoteCore(r.Context(), createNoteInput{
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
	return singletonCheckWithRegistry(q, notetype.Registry, noteType, excludeID)
}

func singletonCheckWithRegistry(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, registry map[string]notetype.Plugin, noteType string, excludeID int64) error {
	plugin, exists := registry[noteType]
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

// parentFKError maps a SQLite foreign-key violation on notes.parent_id to a
// client error: a non-existent parent is a 400, not a 500 (§3.24). The FK
// inside the transaction stays the authoritative existence check (the parent
// can be deleted after any pre-check); this only translates its error.
// Returns nil when err is not an FK violation.
func parentFKError(err error) error {
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) && sqliteErr.ExtendedCode == sqlite3.ErrConstraintForeignKey {
		return &notetype.BadRequestError{Message: "parent note not found"}
	}
	return nil
}

// validNoteType reports whether t is a usable note type: the synthetic
// "standard" type or a registered plugin ID. Unknown types are refused at the
// API boundary (§3.24) so a typo cannot persist a note no renderer can repair.
func (s *Server) validNoteType(t string) bool {
	if t == "standard" {
		return true
	}
	_, ok := s.pluginRegistry()[t]
	return ok
}

// createNoteCore creates a note with its body, plugin config, and tags, plus
// every post-creation side effect (recipe classification, media
// reconciliation, embedding/title/auto-tag jobs, live notification). Invalid
// plugin config yields a *notetype.BadRequestError; other errors are internal.
func (s *Server) createNoteCore(ctx context.Context, in createNoteInput) (NoteDetail, error) {
	in.CustomData = normalizeCustomData(in.CustomData)
	userProvidedTitle := strings.TrimSpace(in.Title) != ""
	if !userProvidedTitle {
		in.Title = "Untitled"
	}
	if in.Type == "" {
		in.Type = "standard"
	}
	if !s.validNoteType(in.Type) {
		return NoteDetail{}, &notetype.BadRequestError{Message: fmt.Sprintf("unknown note type %q", in.Type)}
	}

	// Validate custom data against the plugin, if any.
	if plugin, exists := s.pluginRegistry()[in.Type]; exists && len(in.CustomData) > 0 {
		if cv, ok := plugin.(notetype.ConfigValidator); ok {
			if err := cv.ValidateConfig(in.CustomData); err != nil {
				return NoteDetail{}, &notetype.BadRequestError{Message: err.Error()}
			}
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return NoteDetail{}, err
	}
	defer func() { _ = tx.Rollback() }()

	// Singleton note types (one per app) — checked inside the transaction.
	if err := singletonCheckWithRegistry(tx, s.pluginRegistry(), in.Type, 0); err != nil {
		return NoteDetail{}, err
	}

	res, err := tx.Exec(`INSERT INTO notes (title, parent_id, type, high_private) VALUES (?, ?, ?, ?)`, in.Title, in.ParentID, in.Type, in.HighPrivate)
	if err != nil {
		if fkErr := parentFKError(err); fkErr != nil {
			return NoteDetail{}, fkErr
		}
		return NoteDetail{}, err
	}
	id, _ := res.LastInsertId()
	resolvedBody := in.Body

	if err = notebody.Insert(ctx, tx, id, resolvedBody); err != nil {
		return NoteDetail{}, err
	}

	// Let the plugin persist its config.
	if plugin, exists := s.pluginRegistry()[in.Type]; exists && len(in.CustomData) > 0 {
		if cs, ok := plugin.(notetype.ConfigSaver); ok {
			if err := cs.SaveConfig(ctx, tx, 0, id, in.CustomData); err != nil {
				return NoteDetail{}, err
			}
		}
	}

	// Save tags.
	if err := saveTags(tx, id, in.Tags); err != nil {
		return NoteDetail{}, err
	}

	notifyIDs := []int64{id}
	if in.ParentID != nil && *in.ParentID > 0 {
		notifyIDs = append(notifyIDs, *in.ParentID)
	}
	effects := noteWriteEffects{
		vssIndex: true, generateTitle: !userProvidedTitle,
		autoTags: true, liveReason: "created", liveNoteIDs: notifyIDs,
	}
	if err := s.recordNoteEffectsTx(ctx, tx, id, effects); err != nil {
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
		orphaned, err := s.mediaService.ReconcileInlineRefs(ctx, id, resolvedBody)
		if err != nil {
			log.Printf("media: reconcile inline refs for note %d: %v", id, err)
		} else if len(orphaned) > 0 {
			log.Printf("media: note %d: cleaned up %d unreferenced inline files", id, len(orphaned))
		}
	}

	n, err := s.loadNoteDetail(ctx, id)
	if err != nil {
		return NoteDetail{}, err
	}
	s.dispatchNoteEffects(ctx, id, effects)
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
	s.enrichDetailContext(r.Context(), &n)
	n.Attachments, _ = s.loadNoteAttachments(n.ID)
	writeJSON(w, http.StatusOK, n)
}

// updateNoteInput is the PUT /notes/{id} request body. Field presence is
// tracked separately from field values: an OMITTED field preserves the
// note's current value, while an explicit null clears it (parent_id
// detaches) or resets it to the default (title/body/type/tags) — a plain
// pointer cannot distinguish the two, and treating omission as the zero
// value silently detached parents, reset types to "standard", wiped tags,
// and appended empty body revisions. The frontend's save path always sends
// the complete object, so its full-replace behavior is unchanged; partial
// clients stop destroying fields they did not mean to touch.
type updateNoteInput struct {
	Title       string
	Body        string
	ParentID    *int64
	Type        string
	CustomData  json.RawMessage
	Tags        []string
	HighPrivate *bool

	present map[string]bool
}

// UnmarshalJSON decodes the known fields and records which keys appeared in
// the request object.
func (in *updateNoteInput) UnmarshalJSON(b []byte) error {
	var fields struct {
		Title       string          `json:"title"`
		Body        string          `json:"body"`
		ParentID    *int64          `json:"parent_id"`
		Type        string          `json:"type"`
		CustomData  json.RawMessage `json:"custom_data"`
		Tags        []string        `json:"tags"`
		HighPrivate *bool           `json:"high_private"`
	}
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return err
	}
	in.Title = fields.Title
	in.Body = fields.Body
	in.ParentID = fields.ParentID
	in.Type = fields.Type
	in.CustomData = fields.CustomData
	in.Tags = fields.Tags
	in.HighPrivate = fields.HighPrivate
	in.present = make(map[string]bool, len(keys))
	for k := range keys {
		in.present[k] = true
	}
	return nil
}

// has reports whether the field appeared in the request JSON.
func (in *updateNoteInput) has(field string) bool { return in.present[field] }

func (s *Server) updateNote(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	var in updateNoteInput
	if !s.decodeJSONBody(w, r, &in) {
		return
	}
	in.CustomData = normalizeCustomData(in.CustomData)

	// Upload placeholders resolve only when a body was actually sent; an
	// omitted body must not touch the revision chain at all.
	var resolvedBody string
	if in.has("body") {
		var err error
		resolvedBody, err = s.resolveUploadPlaceholdersContext(ctx, id, in.Body)
		if err != nil {
			writeErr(w, err)
			return
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	// Current values: omitted fields preserve these (presence semantics,
	// see updateNoteInput).
	var curTitle, curType string
	var previousParentID sql.NullInt64
	if err := tx.QueryRow(`SELECT title, parent_id, type FROM notes WHERE id = ?`, id).Scan(&curTitle, &previousParentID, &curType); errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		writeErr(w, err)
		return
	}

	// Effective values: present fields win — an explicit null parent_id
	// clears, an explicit blank title/type falls back to the defaults as
	// before — omitted fields keep the current value.
	title := curTitle
	userProvidedTitle := true
	if in.has("title") {
		userProvidedTitle = strings.TrimSpace(in.Title) != ""
		title = in.Title
		if !userProvidedTitle {
			title = "Untitled"
		}
	}
	noteType := curType
	if in.has("type") {
		noteType = in.Type
		if noteType == "" {
			noteType = "standard"
		}
	}
	if !s.validNoteType(noteType) {
		http.Error(w, fmt.Sprintf("unknown note type %q", noteType), http.StatusBadRequest)
		return
	}
	parentID := (*int64)(nil)
	if previousParentID.Valid {
		v := previousParentID.Int64
		parentID = &v
	}
	if in.has("parent_id") {
		parentID = in.ParentID // explicit null detaches; a value re-parents
	}

	// Validate custom data against the plugin of the EFFECTIVE type.
	if plugin, exists := s.pluginRegistry()[noteType]; exists && len(in.CustomData) > 0 {
		if cv, ok := plugin.(notetype.ConfigValidator); ok {
			if err := cv.ValidateConfig(in.CustomData); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
	}

	// Singleton note types (one per app) — the note itself is excluded so
	// an existing singleton note can still be edited.
	if err := singletonCheckWithRegistry(tx, s.pluginRegistry(), noteType, id); err != nil {
		var badReq *notetype.BadRequestError
		if errors.As(err, &badReq) {
			http.Error(w, badReq.Error(), http.StatusBadRequest)
			return
		}
		writeErr(w, err)
		return
	}

	// Tree integrity: refuse self-parenting and cycles (checked inside the
	// transaction so the walk and the UPDATE see the same state). Only a
	// presented parent_id needs validation; an omitted one is unchanged.
	if in.has("parent_id") && in.ParentID != nil {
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
	res, err := tx.Exec(`UPDATE notes SET title = ?, parent_id = ?, type = ? WHERE id = ?`, title, parentID, noteType, id)
	if err != nil {
		if fkErr := parentFKError(err); fkErr != nil {
			http.Error(w, fkErr.Error(), http.StatusBadRequest)
			return
		}
		writeErr(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// Append a body revision only when a body was sent AND it differs from
	// the latest revision: an omitted body preserves the current text, and
	// a re-sent identical body must not spam the history.
	if in.has("body") {
		_, latest, lerr := notebody.LoadLatest(ctx, tx, id)
		switch {
		case lerr == nil && latest == resolvedBody:
			// Unchanged body: keep the revision chain as is.
		case lerr != nil && !errors.Is(lerr, sql.ErrNoRows):
			writeErr(w, lerr)
			return
		default:
			if err := notebody.Insert(ctx, tx, id, resolvedBody); err != nil {
				writeErr(w, err)
				return
			}
		}
	}

	// Let the plugin persist its config. Unlike create, this runs only
	// when custom_data was sent — with no custom_data (or a JSON null,
	// see normalizeCustomData) a plugin's delete-then-insert SaveConfig
	// would wipe the persisted config on every unrelated note update.
	if plugin, exists := s.pluginRegistry()[noteType]; exists && len(in.CustomData) > 0 {
		if cs, ok := plugin.(notetype.ConfigSaver); ok {
			if err := cs.SaveConfig(ctx, tx, 0, id, in.CustomData); err != nil {
				writeErr(w, err)
				return
			}
		}
	}

	// Save tags only when the field was sent: an omitted tags field
	// preserves the current tags; a presented list (including an empty or
	// null one) replaces them.
	if in.has("tags") {
		if err := saveTags(tx, id, in.Tags); err != nil {
			writeErr(w, err)
			return
		}
	}

	notifyIDs := []int64{id}
	if previousParentID.Valid && previousParentID.Int64 > 0 {
		notifyIDs = append(notifyIDs, previousParentID.Int64)
	}
	if parentID != nil && *parentID > 0 {
		notifyIDs = append(notifyIDs, *parentID)
	}
	effects := noteWriteEffects{
		vssIndex: true, generateTitle: !userProvidedTitle,
		autoTags: true, liveReason: "updated", liveNoteIDs: notifyIDs,
	}
	if err := s.recordNoteEffectsTx(ctx, tx, id, effects); err != nil {
		writeErr(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		writeErr(w, err)
		return
	}
	if noteType == "recipe" {
		s.classifyRecipeIngredientsForNotes(id)
	}

	// Reconcile inline file refs from markdown body (after commit) — only
	// when a body was actually sent.
	if s.mediaService != nil && in.has("body") && resolvedBody != "" {
		orphaned, err := s.mediaService.ReconcileInlineRefs(ctx, id, resolvedBody)
		if err != nil {
			log.Printf("media: reconcile inline refs for note %d: %v", id, err)
		} else if len(orphaned) > 0 {
			log.Printf("media: note %d: cleaned up %d unreferenced inline files", id, len(orphaned))
		}
	}

	n, err := s.loadNoteDetail(ctx, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	s.dispatchNoteEffects(ctx, id, effects)
	writeJSON(w, http.StatusOK, n)
}

func (s *Server) deleteNote(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := noteID(w, r)
	if !ok {
		return
	}

	// Ownership checks, index cleanup, file soft-deletion, and note removal
	// share one transaction. Any transient lookup or cleanup failure leaves
	// the note and every file untouched instead of silently losing ownership.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var parentRef sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT parent_id FROM notes WHERE id = ?`, id).Scan(&parentRef); errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		writeErr(w, err)
		return
	}

	detachedChildIDs := make([]int64, 0)
	rows, err := tx.QueryContext(ctx, `SELECT id FROM notes WHERE parent_id = ? ORDER BY id ASC`, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	for rows.Next() {
		var childID int64
		if err := rows.Scan(&childID); err != nil {
			_ = rows.Close()
			writeErr(w, err)
			return
		}
		detachedChildIDs = append(detachedChildIDs, childID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		writeErr(w, err)
		return
	}
	if err := rows.Close(); err != nil {
		writeErr(w, err)
		return
	}

	// Collect deletable file IDs BEFORE deleting the note (refs still exist).
	var deletableFiles []int64
	if s.mediaService != nil {
		deletableFiles, err = s.mediaService.CollectDeletableFilesAfterNoteDeleteTx(ctx, tx, id)
		if err != nil {
			writeErr(w, fmt.Errorf("media: collect deletable files for note %d: %w", id, err))
			return
		}
		// ON DELETE CASCADE on pending_inline_note_id would otherwise
		// hard-delete even shared files that must survive this note.
		if err := s.mediaService.DetachPendingInlineFilesTx(ctx, tx, id); err != nil {
			writeErr(w, err)
			return
		}
		if len(deletableFiles) > 0 {
			if err := s.mediaService.SoftDeleteFilesTx(ctx, tx, deletableFiles); err != nil {
				writeErr(w, fmt.Errorf("media: soft delete files for note %d: %w", id, err))
				return
			}
		}
	}

	if s.db.VSSAvailable() {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+searchindex.VecTableName+` WHERE rowid IN (SELECT id FROM `+searchindex.ChunkTableName+` WHERE note_id = ?)`, id); err != nil {
			writeErr(w, fmt.Errorf("search: delete vectors for note %d: %w", id, err))
			return
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+searchindex.ChunkTableName+` WHERE note_id = ?`, id); err != nil {
			writeErr(w, fmt.Errorf("search: delete chunks for note %d: %w", id, err))
			return
		}
		// Clean up any legacy whole-note vector row in the same transaction.
		if _, err := tx.ExecContext(ctx, `DELETE FROM vss_notes WHERE rowid = ?`, id); err != nil {
			writeErr(w, fmt.Errorf("search: delete legacy index for note %d: %w", id, err))
			return
		}
	}

	res, err := tx.ExecContext(ctx, `DELETE FROM notes WHERE id = ?`, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if n, err := res.RowsAffected(); err != nil {
		writeErr(w, err)
		return
	} else if n == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, err)
		return
	}

	// Replica deletion must happen after commit. The media repair sweep also
	// selects soft-deleted files, so a queue failure is loud and retryable.
	if s.mediaService != nil && len(deletableFiles) > 0 {
		if err := s.mediaService.EnqueueFileDeletes(deletableFiles); err != nil {
			log.Printf("media: ERROR enqueue replica deletion for note %d: %v (repair sweep will retry)", id, err)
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
	ctx := r.Context()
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

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE notes SET pinned = ? WHERE id = ?`, in.Pinned, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	effects := noteWriteEffects{liveReason: "pin_changed", liveNoteIDs: []int64{id}}
	if err := s.recordNoteEffectsTx(ctx, tx, id, effects); err != nil {
		writeErr(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, err)
		return
	}

	var n NoteDetail
	sum, err := scanSummary(s.db.QueryRowContext(ctx, noteSelectSQL+` WHERE n.id = ?`, id))
	if err != nil {
		writeErr(w, err)
		return
	}
	n = NoteDetail{
		ID: sum.ID, Title: sum.Title, ParentID: sum.ParentID,
		Type: sum.Type, Pinned: sum.Pinned, HighPrivate: sum.HighPrivate,
		Body: sum.Body, CreatedAt: sum.CreatedAt, UpdatedAt: sum.UpdatedAt,
	}
	s.enrichDetailContext(ctx, &n)
	s.dispatchNoteEffects(ctx, id, effects)
	writeJSON(w, http.StatusOK, n)
}

// setNotePrivacy toggles the high_private flag of a note. A note marked
// highly private is never sent to a remote LLM provider: the archive chat
// excludes it from remote context, and call sites that embed note bodies in
// prompts (e.g. the RSS classification prompt) downgrade to the local LLM.
// POST /notes/:id/privacy with {"high_private": true|false}
func (s *Server) setNotePrivacy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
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

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE notes SET high_private = ? WHERE id = ?`, in.HighPrivate, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	effects := noteWriteEffects{liveReason: "privacy_changed", liveNoteIDs: []int64{id}}
	if err := s.recordNoteEffectsTx(ctx, tx, id, effects); err != nil {
		writeErr(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, err)
		return
	}

	var n NoteDetail
	sum, err := scanSummary(s.db.QueryRowContext(ctx, noteSelectSQL+` WHERE n.id = ?`, id))
	if err != nil {
		writeErr(w, err)
		return
	}
	n = NoteDetail{
		ID: sum.ID, Title: sum.Title, ParentID: sum.ParentID,
		Type: sum.Type, Pinned: sum.Pinned, HighPrivate: sum.HighPrivate,
		Body: sum.Body, CreatedAt: sum.CreatedAt, UpdatedAt: sum.UpdatedAt,
	}
	s.enrichDetailContext(ctx, &n)
	s.dispatchNoteEffects(ctx, id, effects)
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
		// Resolve upload placeholders in the body for inline display. Read
		// paths retain unresolved markers and log lookup failures.
		resolvedBody, resolveErr := s.resolveUploadPlaceholdersContext(r.Context(), n.ID, n.Body)
		if resolveErr != nil {
			log.Printf("chunked upload: resolve placeholders for child note %d: %v", n.ID, resolveErr)
		}
		cn.Body = resolvedBody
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

// maxNoteHistoryRevisions caps how many revisions GET /notes/{id}/history
// returns per call: the endpoint previously returned ALL revisions with
// full bodies, unbounded. The response stays a plain JSON array (backward
// compatible); when the history is longer than the returned window the
// X-Note-History-Truncated response header is set to "true". A ?limit=
// query parameter selects a smaller window, bounded by this cap.
const maxNoteHistoryRevisions = 200

func (s *Server) getNoteHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := noteID(w, r)
	if !ok {
		return
	}

	limit := maxNoteHistoryRevisions
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			http.Error(w, "invalid limit", http.StatusBadRequest)
			return
		}
		if n > maxNoteHistoryRevisions {
			n = maxNoteHistoryRevisions
		}
		limit = n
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

	// Fetch one row past the window so truncation is detectable.
	rows, err := s.db.Query(
		`SELECT id, note_id, body, created_at FROM updates WHERE note_id = ? ORDER BY id DESC LIMIT ?`, id, limit+1,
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
	if len(updates) > limit {
		updates = updates[:limit]
		w.Header().Set("X-Note-History-Truncated", "true")
	}
	writeJSON(w, http.StatusOK, updates)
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
