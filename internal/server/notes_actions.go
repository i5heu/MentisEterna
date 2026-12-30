package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/i5heu/MentisEterna/pkg/notetype"
)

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

	plugin, exists := s.pluginRegistry()[noteType]
	if !exists {
		http.Error(w, "no actions for this note type", http.StatusNotFound)
		return
	}

	ah, ok := plugin.(notetype.ActionHandler)
	if !ok {
		http.Error(w, "no actions for this note type", http.StatusNotFound)
		return
	}

	// Manifest enforcement (super-deep audit: the manifest was advisory and
	// dispatch never checked actionID against it, so any handled-but-
	// undeclared action was reachable). Refuse actionIDs the plugin does not
	// declare in Manifest().Actions before they reach the handler.
	declared := false
	for _, a := range plugin.Manifest().Actions {
		if a.ID == actionID {
			declared = true
			break
		}
	}
	if !declared {
		// Same shape as the handler's own ErrUnknownAction refusal so
		// clients (and the OpenAPI conformance pins) see one format.
		handler := fmt.Errorf("%w: %s", notetype.ErrUnknownAction, actionID)
		http.Error(w, handler.Error(), http.StatusNotFound)
		return
	}

	result, err := ah.HandleAction(r.Context(), s.db.DB, 0, noteID, actionID, params)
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
