package server

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/i5heu/MentisEterna/internal/notebody"
)

// updateNoteContent saves only the inline editor's title and body. Metadata is
// deliberately untouched so a stale editor draft cannot overwrite a concurrent
// parent, type, tag, privacy, or plugin-config change.
func (s *Server) updateNoteContent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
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
	tx, err := s.db.BeginTx(ctx, nil)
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
	if err = notebody.Insert(ctx, tx, id, resolvedBody); err != nil {
		writeErr(w, err)
		return
	}
	effects := noteWriteEffects{
		vssIndex: true, generateTitle: !userProvidedTitle, titleBody: resolvedBody,
		autoTags: true, liveReason: "updated", liveNoteIDs: []int64{id}, liveIncludeParent: true,
	}
	if err := s.recordNoteEffectsTx(ctx, tx, id, effects); err != nil {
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
		orphaned, err := s.mediaService.ReconcileInlineRefs(ctx, id, resolvedBody)
		if err != nil {
			log.Printf("media: reconcile inline refs for note %d: %v", id, err)
		} else if len(orphaned) > 0 {
			log.Printf("media: note %d: cleaned up %d unreferenced inline files", id, len(orphaned))
		}
	}

	// Read after commit so the response contains the latest metadata rather
	// than the potentially stale snapshot from when the inline draft opened.
	n, err := s.loadNoteDetail(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		writeErr(w, err)
		return
	}
	// The outbox resolves IncludeParent during dispatch. The direct fallback
	// uses this same post-commit response read.
	effects.liveNoteIDs = []int64{id}
	if n.ParentID != nil && *n.ParentID > 0 {
		effects.liveNoteIDs = append(effects.liveNoteIDs, *n.ParentID)
	}
	s.dispatchNoteEffects(ctx, id, effects)
	writeJSON(w, http.StatusOK, n)
}
