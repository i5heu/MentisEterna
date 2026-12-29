package server

import (
	"net/http"
	"strings"
)

// routes registers the application API without the SPA catch-all. Start and
// contract tests both use handler below so they cannot drift apart.
func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	protected := func(h http.HandlerFunc) http.Handler {
		return s.requireAuth(h)
	}

	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		s.handleLogin(w, r)
	})
	mux.HandleFunc("/logout", s.handleLogout)
	mux.Handle("/session", protected(s.handleSession))
	mux.Handle("/devices", protected(s.handleDevices))
	mux.HandleFunc("/health", s.handleHealth)
	mux.Handle("/oauth/mastodon/callback", protected(s.handleMastodonOAuthCallback))
	mux.Handle("/mcp", http.HandlerFunc(s.handleMCP))
	mux.Handle("/ws", protected(s.handleWebSocket))
	mux.Handle("/notes", protected(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			s.listNotes(w, r)
		case http.MethodPost:
			s.createNote(w, r)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	mux.Handle("/note-types", protected(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			s.handleNoteTypes(w, r)
		} else {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	mux.Handle("/notes/search", protected(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			s.searchNotes(w, r)
		} else {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	mux.Handle("/notes/chat", protected(func(w http.ResponseWriter, r *http.Request) {
		s.archiveChat(w, r)
	}))
	mux.Handle("/notes/", protected(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/history") {
			if r.Method == http.MethodGet {
				s.getNoteHistory(w, r)
			} else {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			}
			return
		}
		if strings.HasSuffix(r.URL.Path, "/children") {
			if r.Method == http.MethodGet {
				s.getNoteChildren(w, r)
			} else {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			}
			return
		}
		if strings.HasSuffix(r.URL.Path, "/ancestors") {
			if r.Method == http.MethodGet {
				s.getNoteAncestors(w, r)
			} else {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			}
			return
		}
		if strings.HasSuffix(r.URL.Path, "/related") {
			s.getNoteRelated(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/privacy") {
			s.setNotePrivacy(w, r)
			return
		}
		// POST /notes/:id/actions/:actionID (must be checked before /action)
		if idx := strings.LastIndex(r.URL.Path, "/actions/"); idx >= 0 {
			s.handlePluginActionV2(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/action") {
			s.handlePluginAction(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/pin") {
			s.setNotePin(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/auto-tags") {
			s.handleAutoTags(w, r)
			return
		}
		if strings.Contains(r.URL.Path, "/chunked/") {
			s.handleChunkedRoute(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/files/inline") {
			s.uploadInlineFile(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/files") {
			s.uploadAttachment(w, r)
			return
		}
		// DELETE /notes/:id/files/:fileID
		if idx := strings.LastIndex(r.URL.Path, "/files/"); idx > 0 && r.Method == http.MethodDelete {
			s.deleteAttachment(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			s.getNote(w, r)
		case http.MethodPut:
			s.updateNote(w, r)
		case http.MethodPatch:
			s.updateNoteContent(w, r)
		case http.MethodDelete:
			s.deleteNote(w, r)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))

	// WebAuthn routes
	mux.Handle("/webauthn/register/begin", protected(s.handleWebAuthnRegisterBegin))
	mux.Handle("/webauthn/register/finish", protected(s.handleWebAuthnRegisterFinish))
	mux.HandleFunc("/webauthn/login/begin", s.handleWebAuthnLoginBegin)
	mux.HandleFunc("/webauthn/login/finish", s.handleWebAuthnLoginFinish)

	// Tag autocomplete
	mux.Handle("/tags", protected(s.handleTags))

	// Job routes
	mux.Handle("/jobs", protected(s.handleJobs))
	mux.Handle("/jobs/stats", protected(s.handleJobStats))
	mux.Handle("/jobs/", protected(s.handleJobByID))

	// On-demand backup trigger
	mux.Handle("/backup/trigger", protected(s.handleBackupTrigger))
	mux.Handle("/backup/purge", protected(s.handleBackupPurge))

	// Maintenance reindex endpoints
	mux.Handle("/maintenance/reindex", protected(s.handleReindexNotes))
	mux.Handle("/maintenance/reindex-ocr", protected(s.handleReindexOCR))
	mux.Handle("/maintenance/reindex-ocr-all", protected(s.handleReindexAllOCR))
	mux.Handle("/maintenance/reindex-stt", protected(s.handleReindexSTT))
	mux.Handle("/maintenance/reindex-stt-all", protected(s.handleReindexAllSTT))
	mux.Handle("/maintenance/refresh-auto-tags", protected(s.handleRefreshAllAutoTags))
	mux.Handle("/maintenance/recalculate-recipe-categories", protected(s.handleRecalculateRecipeIngredientCategories))
	mux.Handle("/maintenance/delete-unknown-s3-files", protected(s.handleDeleteUnknownS3Files))
	mux.Handle("/maintenance/delete-search-leftovers", protected(s.handleDeleteSearchLeftovers))

	// System status endpoints
	mux.Handle("/system/printer-status", protected(s.handlePrinterStatus))
	mux.Handle("/system/ai-status", protected(s.handleAIStatus))
	mux.Handle("/system/stats", protected(s.handleServerStats))

	mux.Handle("/file/", protected(s.serveFile))

	// Files routes: OCR and STT results
	mux.Handle("/files/", protected(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stt") {
			if r.Method == http.MethodPost {
				s.handleTriggerSTT(w, r)
				return
			}
			s.handleFileSTT(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/ocr") {
			if r.Method == http.MethodPost {
				s.handleTriggerOCR(w, r)
				return
			}
			s.handleFileOCR(w, r)
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))

	mux.HandleFunc("/ingest/audio", s.handleAudioIngest)
	mux.HandleFunc("/ingest/audio/{parent_id}", s.handleAudioIngest)
	mux.HandleFunc("/ingest/audio/{parent_id}/{flag}", s.handleAudioIngest)

	mux.HandleFunc("/ingest/handwritten", s.handleHandwrittenIngest)
	mux.HandleFunc("/ingest/handwritten/{parent_id}", s.handleHandwrittenIngest)
	mux.HandleFunc("/ingest/handwritten/{parent_id}/{flag}", s.handleHandwrittenIngest)

	mux.HandleFunc("/ingest/web", s.handleWebIngest)

	mux.Handle("/ingest/token", protected(s.handleIngestToken))

	return mux
}

// handler builds the complete production HTTP handler, including the SPA
// catch-all and the security middleware around the API router.
func (s *Server) handler() http.Handler {
	mux := s.routes()
	mux.Handle("/", newSPAHandler("./FrontEndDist"))
	return s.withSecurityHeaders(s.requireTrustedRequest(mux))
}
