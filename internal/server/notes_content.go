package server

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"
)

// updateNoteContent saves only the inline editor's title and body. Metadata is
// deliberately untouched so a stale editor draft cannot overwrite a concurrent
// parent, type, tag, privacy, or plugin-config change.
func (s *Server) updateNoteContent(w http.ResponseWriter, r *http.Request) {
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	var in struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if !s.decodeJSONBody(w, r, &in) {
		return
	}
	userProvidedTitle := strings.TrimSpace(in.Title) != ""
	if !userProvidedTitle {
		in.Title = "Untitled"
	}

	var currentType string
	if err := s.db.QueryRow(`SELECT type FROM notes WHERE id = ?`, id).Scan(&currentType); errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		writeErr(w, err)
		return
	}

	resolvedBody := s.resolveUploadPlaceholders(id, in.Body)
	tx, err := s.db.Begin()
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`UPDATE notes SET title = ? WHERE id = ?`, in.Title, id)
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
	if err = tx.Commit(); err != nil {
		writeErr(w, err)
		return
	}

	if currentType == "recipe" {
		s.classifyRecipeIngredientsForNotes(id)
	}
	if s.mediaService != nil && resolvedBody != "" {
		orphaned, err := s.mediaService.ReconcileInlineRefs(context.Background(), id, resolvedBody)
		if err != nil {
			log.Printf("media: reconcile inline refs for note %d: %v", id, err)
		} else if len(orphaned) > 0 {
			log.Printf("media: note %d: cleaned up %d unreferenced inline files", id, len(orphaned))
		}
	}

	// Read after commit so the response contains the latest metadata rather
	// than the potentially stale snapshot from when the inline draft opened.
	sum, err := scanSummary(s.db.QueryRow(noteSelectSQL+` WHERE n.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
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

	s.enqueueVSSIndex(id)
	if !userProvidedTitle {
		s.enqueueTitleGeneration(id, resolvedBody)
	}
	s.enqueueAutoTagGeneration(id)
	notifyIDs := []int64{id}
	if sum.ParentID != nil && *sum.ParentID > 0 {
		notifyIDs = append(notifyIDs, *sum.ParentID)
	}
	s.notifyNotesChanged("updated", notifyIDs...)
	writeJSON(w, http.StatusOK, n)
}
