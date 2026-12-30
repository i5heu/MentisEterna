package server

import (
	"database/sql"
	"errors"
	"net/http"

	internaltags "github.com/i5heu/MentisEterna/internal/tags"
)

func loadNoteTagNames(d *sql.DB, refTable string, noteID int64) ([]string, error) {
	rows, err := d.Query(`SELECT t.name FROM tags t JOIN `+refTable+` tr ON tr.tag_id = t.id WHERE tr.note_id = ? ORDER BY t.name`, noteID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]string, 0)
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

	autoTags, err := s.generateAndPersistAutoTags(r.Context(), s.db.DB, id)
	if autoTags == nil {
		autoTags = []string{}
	}
	if errors.Is(err, errPrivateNoteRemoteEndpoint) {
		// The note is high_private and the configured auto-tag endpoint is
		// remote: refuse honestly instead of sending the content out.
		writeJSON(w, http.StatusOK, map[string]any{
			"auto_tags": autoTags,
			"skipped":   "note is marked highly private and the configured LLM endpoint is remote",
		})
		return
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
