package server

import (
	"net/http"

	"github.com/i5heu/MentisEterna/pkg/notetype"
)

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
