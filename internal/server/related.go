package server

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/i5heu/MentisEterna/internal/searchindex"
)

const (
	relatedResultLimit  = 6
	relatedSeedChunkCap = 24
	// M-12: cap the literal-boost seed body so a huge note cannot turn
	// GET /notes/:id/related into a multi-megabyte buffer + lowercase copy.
	relatedSeedBodyRunes = 4096
)

// RelatedNote is the slim shape of one related-notes result (no body: the
// panel only links to the note).
type RelatedNote struct {
	ID          int64   `json:"id"`
	Title       string  `json:"title"`
	Type        string  `json:"type"`
	Path        string  `json:"path,omitempty"`
	Distance    float64 `json:"distance"`
	UpdatedAt   string  `json:"updated_at"`
	HighPrivate bool    `json:"high_private"`
}

// RelatedNotesResponse is the slim related-notes panel payload.
type RelatedNotesResponse struct {
	Available bool          `json:"available"`
	Results   []RelatedNote `json:"results"`
}

// getNoteRelated returns the semantic neighbors of a note: the notes whose
// content is closest to it in embedding space. The note itself, its
// ancestors, and its direct children are excluded — they are already
// visible in the tree/thread, the panel surfaces forgotten connections.
//
// The seed is the note's own stored chunk vectors (title + body chunks
// from the shared chunk index, vss_note_search) — NOT a freshly generated
// embedding. The note was already embedded when it was saved, so this
// endpoint performs zero LLM/embedding calls: the nearest-neighbor search
// itself runs on the CPU inside sqlite-vec.
//
// GET /notes/:id/related
func (s *Server) getNoteRelated(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	id, ok := noteID(w, r)
	if !ok {
		return
	}

	if !s.db.VSSAvailable() {
		writeJSON(w, http.StatusOK, RelatedNotesResponse{Available: false, Results: []RelatedNote{}})
		return
	}

	sum, err := scanSummary(s.db.QueryRow(noteSelectSQL+` WHERE n.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		writeErr(w, err)
		return
	}

	seedVecs, err := s.noteSeedEmbeddings(id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if len(seedVecs) == 0 {
		// Nothing indexed yet (empty note, or the embedding job has not
		// run). Honest empty answer instead of a panic or a GPU call.
		writeJSON(w, http.StatusOK, RelatedNotesResponse{Available: true, Results: []RelatedNote{}})
		return
	}

	scores := map[int64]*noteSearchScore{}
	for _, vecJSON := range seedVecs {
		hits, err := s.searchNoteChunkHits(vecJSON, nil)
		if err != nil {
			writeErr(w, err)
			return
		}
		for noteID, hit := range hits {
			if scores[noteID] == nil {
				scores[noteID] = &noteSearchScore{}
			}
			scores[noteID].sum += hit.sum
			scores[noteID].count += hit.count
		}
		if err := s.mergeAttachmentSearchHits(scores, vecJSON, "vss_files_ocr", "ocr_embedding", nil); err != nil {
			writeErr(w, err)
			return
		}
		if err := s.mergeAttachmentSearchHits(scores, vecJSON, "vss_files_stt", "stt_embedding", nil); err != nil {
			writeErr(w, err)
			return
		}
	}

	exclude, err := s.relatedExclusionSet(id)
	if err != nil {
		writeErr(w, err)
		return
	}

	// The seed text is only used for the literal-match boost — no
	// embedding is generated from it. The body portion is capped (M-12):
	// the boost compares the seed against candidate titles/paths/tags, so
	// buffering a multi-megabyte body as the needle buys nothing.
	seed := strings.TrimSpace(sum.Title + "\n\n" + truncateRunes(sum.Body, relatedSeedBodyRunes))
	results, err := s.buildSearchResultsFiltered(scores, seed, exclude, relatedResultLimit)
	if err != nil {
		writeErr(w, err)
		return
	}

	out := make([]RelatedNote, 0, len(results))
	for _, res := range results {
		out = append(out, RelatedNote{
			ID:          res.ID,
			Title:       res.Title,
			Type:        res.Type,
			Path:        res.Path,
			Distance:    res.Distance,
			UpdatedAt:   res.UpdatedAt,
			HighPrivate: res.HighPrivate,
		})
	}
	writeJSON(w, http.StatusOK, RelatedNotesResponse{Available: true, Results: out})
}

// noteSeedEmbeddings loads the note's own stored chunk vectors from the
// shared chunk index: the title chunk first, then the body chunks in
// document order, capped at relatedSeedChunkCap. These are the embeddings
// generated when the note was saved — reusing them means the related-notes
// panel needs no fresh embedding (no LLM/GPU inference).
func (s *Server) noteSeedEmbeddings(noteID int64) ([]string, error) {
	rows, err := s.db.Query(`
		SELECT vec_to_json(vss_note_search.embedding)
		FROM note_search_chunks c
		JOIN vss_note_search ON vss_note_search.rowid = c.id
		WHERE c.note_id = ? AND c.field IN (?, ?)
		ORDER BY CASE c.field WHEN ? THEN 0 ELSE 1 END, c.ordinal ASC
		LIMIT ?
	`,
		noteID,
		searchindex.ChunkFieldTitle, searchindex.ChunkFieldBody,
		searchindex.ChunkFieldTitle,
		relatedSeedChunkCap,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var vecs []string
	for rows.Next() {
		var vecJSON string
		if err := rows.Scan(&vecJSON); err != nil {
			return nil, err
		}
		vecs = append(vecs, vecJSON)
	}
	return vecs, rows.Err()
}

// relatedExclusionSet collects the note ids the related panel must not
// surface: the note itself, its ancestor chain, and its direct children.
func (s *Server) relatedExclusionSet(id int64) (map[int64]bool, error) {
	exclude := map[int64]bool{id: true}

	// Ancestor chain.
	cur := id
	for {
		sum, err := scanSummary(s.db.QueryRow(noteSelectSQL+` WHERE n.id = ?`, cur))
		if errors.Is(err, sql.ErrNoRows) {
			break
		} else if err != nil {
			return nil, err
		}
		if sum.ParentID == nil || *sum.ParentID == 0 {
			break
		}
		cur = *sum.ParentID
		if exclude[cur] {
			break
		}
		exclude[cur] = true
	}

	// Direct children.
	rows, err := s.db.Query(`SELECT id FROM notes WHERE parent_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var childID int64
		if err := rows.Scan(&childID); err != nil {
			return nil, err
		}
		exclude[childID] = true
	}
	return exclude, rows.Err()
}
