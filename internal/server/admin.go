package server

// Admin & maintenance HTTP handlers: manual backups, retention purge, search
// reindexing, recipe-category recalculation, auto-tag refresh, printer/AI
// status, S3 leftover cleanup, and the /system/stats endpoint.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/internal/media"
	"github.com/i5heu/MentisEterna/pkg/printer"
)

// --- Backup Handler ---

func (s *Server) handleBackupTrigger(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if s.backupService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Backups are not enabled. Set BACKUP_ENCRYPTION_KEY & MEDIA_S3_<ID>_* keys in env, media.cache_dir & media.endpoints in config."})
		return
	}
	// Enqueue a one-shot backup via the job system so it shows up in /jobs.
	runID, err := s.jobManager.Enqueue("_backup", "encrypted_backup", nil)
	if err != nil {
		writeErr(w, fmt.Errorf("admin: enqueue backup: %w", err))
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":  "queued",
		"run_id":  runID,
		"message": "Backup job enqueued. Check /jobs for progress.",
	})
}

func (s *Server) handleBackupPurge(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if s.backupService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Backups are not enabled. Set BACKUP_ENCRYPTION_KEY & MEDIA_S3_<ID>_* keys in env, media.cache_dir & media.endpoints in config."})
		return
	}
	runID, err := s.jobManager.Enqueue("_backup", "retention_purge", nil)
	if err != nil {
		writeErr(w, fmt.Errorf("admin: enqueue purge: %w", err))
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":  "queued",
		"run_id":  runID,
		"message": "Retention purge enqueued. Check /jobs for progress.",
	})
}

// --- Maintenance Reindex Handlers ---

func (s *Server) handleRecalculateRecipeIngredientCategories(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if s.llm == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Embedding client not available"})
		return
	}

	runID, err := s.jobManager.Enqueue("_system", "recalculate_recipe_ingredient_categories", nil)
	if err != nil {
		writeErr(w, fmt.Errorf("admin: enqueue ingredient category recalculation: %w", err))
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":  "queued",
		"run_id":  runID,
		"message": "Ingredient category recalculation enqueued. Check /jobs for progress.",
	})
}

// handleDeleteSearchLeftovers removes orphaned rows from all vector and chunk
// tables: rows that reference deleted notes or files. Returns the count of
// deleted rows per table.
func (s *Server) handleDeleteSearchLeftovers(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if !s.db.VSSAvailable() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "VSS not available"})
		return
	}

	result := map[string]int64{}

	// Delete vss_note_search vectors whose chunk no longer exists.
	if n, err := s.db.Exec(`DELETE FROM vss_note_search WHERE rowid NOT IN (SELECT id FROM note_search_chunks)`); err != nil {
		writeErr(w, fmt.Errorf("admin: delete search leftovers vss_note_search: %w", err))
		return
	} else {
		result["vss_note_search_orphaned"], _ = n.RowsAffected()
	}

	// Delete note_search_chunks whose note no longer exists.
	if n, err := s.db.Exec(`DELETE FROM note_search_chunks WHERE note_id NOT IN (SELECT id FROM notes)`); err != nil {
		writeErr(w, fmt.Errorf("admin: delete search leftovers note_search_chunks: %w", err))
		return
	} else {
		result["note_search_chunks_orphaned"], _ = n.RowsAffected()
	}

	// Delete legacy vss_notes vectors whose note no longer exists.
	if n, err := s.db.Exec(`DELETE FROM vss_notes WHERE rowid NOT IN (SELECT id FROM notes)`); err != nil {
		writeErr(w, fmt.Errorf("admin: delete search leftovers vss_notes: %w", err))
		return
	} else {
		result["vss_notes_orphaned"], _ = n.RowsAffected()
	}

	// Delete vss_files_ocr vectors whose file is deleted or doesn't exist.
	if n, err := s.db.Exec(`DELETE FROM vss_files_ocr WHERE rowid NOT IN (SELECT id FROM files WHERE deleted_at IS NULL)`); err != nil {
		writeErr(w, fmt.Errorf("admin: delete search leftovers vss_files_ocr: %w", err))
		return
	} else {
		result["vss_files_ocr_orphaned"], _ = n.RowsAffected()
	}

	// Delete vss_files_stt vectors whose file is deleted or doesn't exist.
	if n, err := s.db.Exec(`DELETE FROM vss_files_stt WHERE rowid NOT IN (SELECT id FROM files WHERE deleted_at IS NULL)`); err != nil {
		writeErr(w, fmt.Errorf("admin: delete search leftovers vss_files_stt: %w", err))
		return
	} else {
		result["vss_files_stt_orphaned"], _ = n.RowsAffected()
	}

	writeJSON(w, http.StatusOK, result)
}

// handleReindexNotes enqueues vss_index jobs for all notes that are missing
// chunked search embeddings. Returns the count of enqueued jobs.
func (s *Server) handleReindexNotes(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if !s.db.VSSAvailable() || s.llm == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "VSS or embedding client not available"})
		return
	}

	rows, err := s.db.Query(`
		SELECT n.id
		FROM notes n
		WHERE NOT EXISTS (
			SELECT 1 FROM note_search_chunks c WHERE c.note_id = n.id
		)
		ORDER BY n.id ASC
	`)
	if err != nil {
		writeErr(w, fmt.Errorf("admin: reindex notes query: %w", err))
		return
	}
	defer func() { _ = rows.Close() }()

	var count int
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			log.Printf("reindex: scan note: %v", err)
			continue
		}
		payload, _ := json.Marshal(map[string]interface{}{
			"note_id": id,
		})
		if _, err := s.jobManager.Enqueue("_system", "vss_index", payload); err != nil {
			log.Printf("reindex: enqueue vss_index for note %d: %v", id, err)
			continue
		}
		count++
	}

	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":  "queued",
		"count":   count,
		"message": fmt.Sprintf("Enqueued %d reindex jobs. Check /jobs for progress.", count),
	})
}

// handleReindexOCR enqueues ocr_file jobs for images and directly extractable
// text/PDF files that are missing text OR have text but no embedding.
func (s *Server) handleReindexOCR(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if s.mediaService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "OCR service not configured"})
		return
	}
	mimeTypes := media.TextExtractableMIMETypeList()
	if s.ocrClient != nil {
		mimeTypes += "," + media.OCRMIMETypeList()
	}

	// Same VSS degradation as handleReindexSTT: without the vec0 extension
	// there is no vss_files_ocr table and no embeddings to sync — the
	// handler still re-queues missing or errored OCR runs.
	vssJoin := ""
	vssBranch := ""
	if s.db.VSSAvailable() {
		vssJoin = "LEFT JOIN vss_files_ocr v ON v.rowid = f.id"
		vssBranch = " OR (focr.ocr_text != '' AND v.rowid IS NULL)"
	}
	rows, err := s.db.Query(fmt.Sprintf(`
		SELECT f.id, COALESCE(focr.ocr_text, ''), COALESCE(focr.error IS NOT NULL, 0)
		FROM files f
		LEFT JOIN files_ocr focr ON focr.file_id = f.id
		%s
		WHERE f.deleted_at IS NULL
		  AND f.mime_type IN (%s)
		  AND (
		    focr.file_id IS NULL
		    OR focr.error IS NOT NULL%s
		  )
		ORDER BY f.id ASC
	`, vssJoin, mimeTypes, vssBranch))
	if err != nil {
		writeErr(w, fmt.Errorf("admin: reindex query files: %w", err))
		return
	}
	defer func() { _ = rows.Close() }()

	var count int
	for rows.Next() {
		var fileID int64
		var ocrText string
		var ocrFailed bool
		if err := rows.Scan(&fileID, &ocrText, &ocrFailed); err != nil {
			log.Printf("reindex-ocr: scan file: %v", err)
			continue
		}
		// Errors always retry OCR, even when last good text is preserved.
		// Only a clean row with text but no embedding needs an embedding-only job.
		if !ocrFailed && ocrText != "" && s.db.VSSAvailable() {
			payload, _ := json.Marshal(map[string]interface{}{
				"file_id": fileID,
			})
			if _, err := s.jobManager.Enqueue("_system", "sync_ocr_embedding", payload); err != nil {
				log.Printf("reindex-ocr: enqueue sync_ocr_embedding for file %d: %v", fileID, err)
				continue
			}
		} else {
			s.enqueueOCR(fileID)
		}
		count++
	}

	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":  "queued",
		"count":   count,
		"message": fmt.Sprintf("Enqueued %d OCR reindex jobs. Check /jobs for progress.", count),
	})
}

// handleReindexSTT enqueues stt_file jobs for audio files that are missing STT
// text OR have STT text but are missing embeddings in vss_files_stt.
func (s *Server) handleReindexSTT(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if s.mediaService == nil || s.sttClient == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "STT service not configured"})
		return
	}

	// The embedding-sync arm only exists with the vec0 extension: without
	// it the vss_files_stt table doesn't exist and there are no embeddings
	// to be missing. The handler still does its primary job (re-queueing
	// missing or errored transcriptions) on VSS-less servers instead of
	// 500ing with "no such table".
	vssJoin := ""
	vssBranch := ""
	if s.db.VSSAvailable() {
		vssJoin = "LEFT JOIN vss_files_stt v ON v.rowid = f.id"
		vssBranch = " OR (fstt.stt_text != '' AND v.rowid IS NULL)"
	}
	rows, err := s.db.Query(fmt.Sprintf(`
		SELECT f.id, COALESCE(fstt.stt_text, ''), COALESCE(fstt.error IS NOT NULL, 0)
		FROM files f
		LEFT JOIN files_stt fstt ON fstt.file_id = f.id
		%s
		WHERE f.deleted_at IS NULL
		  AND f.mime_type IN (%s)
		  AND (
		    fstt.file_id IS NULL
		    OR fstt.error IS NOT NULL%s
		  )
		ORDER BY f.id ASC
	`, vssJoin, media.STTMIMETypeList(), vssBranch))
	if err != nil {
		writeErr(w, fmt.Errorf("admin: reindex query files: %w", err))
		return
	}
	defer func() { _ = rows.Close() }()

	var count int
	for rows.Next() {
		var fileID int64
		var sttText string
		var sttFailed bool
		if err := rows.Scan(&fileID, &sttText, &sttFailed); err != nil {
			log.Printf("reindex-stt: scan file: %v", err)
			continue
		}
		// Errors always retry STT, even when last good text is preserved.
		// Only a clean row with text but no embedding needs an embedding-only job.
		if !sttFailed && sttText != "" && s.db.VSSAvailable() {
			payload, _ := json.Marshal(map[string]interface{}{
				"file_id": fileID,
			})
			if _, err := s.jobManager.Enqueue("_system", "sync_stt_embedding", payload); err != nil {
				log.Printf("reindex-stt: enqueue sync_stt_embedding for file %d: %v", fileID, err)
				continue
			}
		} else {
			s.enqueueSTT(fileID)
		}
		count++
	}

	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":  "queued",
		"count":   count,
		"message": fmt.Sprintf("Enqueued %d STT reindex jobs. Check /jobs for progress.", count),
	})
}

// handleReindexAllOCR enqueues ocr_file jobs for ALL supported image and
// text/PDF files, regardless of whether they already have text or embeddings.
func (s *Server) handleReindexAllOCR(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if s.mediaService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "OCR service not configured"})
		return
	}
	mimeTypes := media.TextExtractableMIMETypeList()
	if s.ocrClient != nil {
		mimeTypes += "," + media.OCRMIMETypeList()
	}

	rows, err := s.db.Query(fmt.Sprintf(`
		SELECT f.id
		FROM files f
		WHERE f.deleted_at IS NULL
		  AND f.mime_type IN (%s)
		ORDER BY f.id ASC
	`, mimeTypes))
	if err != nil {
		writeErr(w, fmt.Errorf("admin: reindex query files: %w", err))
		return
	}
	defer func() { _ = rows.Close() }()

	var count int
	for rows.Next() {
		var fileID int64
		if err := rows.Scan(&fileID); err != nil {
			log.Printf("reindex-all-ocr: scan file: %v", err)
			continue
		}
		s.enqueueOCR(fileID)
		count++
	}

	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":  "queued",
		"count":   count,
		"message": fmt.Sprintf("Enqueued %d OCR reindex-all jobs. Check /jobs for progress.", count),
	})
}

// handleReindexAllSTT enqueues stt_file jobs for ALL audio files, regardless of
// whether they have already been STT'd or have embeddings.
func (s *Server) handleReindexAllSTT(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if s.mediaService == nil || s.sttClient == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "STT service not configured"})
		return
	}

	rows, err := s.db.Query(fmt.Sprintf(`
		SELECT f.id
		FROM files f
		WHERE f.deleted_at IS NULL
		  AND f.mime_type IN (%s)
		ORDER BY f.id ASC
	`, media.STTMIMETypeList()))
	if err != nil {
		writeErr(w, fmt.Errorf("admin: reindex query files: %w", err))
		return
	}
	defer func() { _ = rows.Close() }()

	var count int
	for rows.Next() {
		var fileID int64
		if err := rows.Scan(&fileID); err != nil {
			log.Printf("reindex-all-stt: scan file: %v", err)
			continue
		}
		s.enqueueSTT(fileID)
		count++
	}

	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":  "queued",
		"count":   count,
		"message": fmt.Sprintf("Enqueued %d STT reindex-all jobs. Check /jobs for progress.", count),
	})
}

func (s *Server) handleRefreshAllAutoTags(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if s.autoTagger == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Chat model not available for auto-tag refresh"})
		return
	}

	runID, err := s.jobManager.Enqueue("_system", "refresh_all_auto_tags", nil)
	if err != nil {
		writeErr(w, fmt.Errorf("admin: enqueue auto-tag refresh: %w", err))
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":  "queued",
		"run_id":  runID,
		"message": "Auto-tag refresh enqueued. Check /jobs for progress.",
	})
}

// --- Helpers ---

// --- System Status Handlers ---

func (s *Server) handlePrinterStatus(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	// Use the same printer.FindPrinter() that actual printing uses.
	// This covers [printer] device, /dev/usb/lp*, and [printer] usb_id.
	prDev, err := printer.FindPrinter()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"connected":   false,
			"device_path": "",
			"error":       err.Error(),
			"code_page":   printer.ConfiguredCodePageName(),
			"checked":     []string{"printer.device", "/dev/usb/lp0-lp2", "printer.usb_id", "printer.codepage"},
		})
		return
	}

	// Close immediately - we only needed to verify connectivity.
	_ = prDev.Close()

	writeJSON(w, http.StatusOK, map[string]any{
		"connected":   true,
		"device_path": "", // raw USB devices don not have a simple path
		"error":       "",
		"method":      "Printer detected via FindPrinter()",
		"code_page":   printer.ConfiguredCodePageName(),
	})
}

func (s *Server) handleAIStatus(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	baseURL := s.configOrDefault().LLM.BaseURL
	if baseURL == "" {
		baseURL = "http://localhost:8080"
	}

	embeddingModel := s.configOrDefault().LLM.EmbeddingModel

	chatModel := llm.FeatureModel("title")

	ocrModel := llm.FeatureModel("ocr")

	sttModel := llm.FeatureModel("stt")

	// Test embedding connectivity
	embeddingOK := false
	embeddingErr := ""
	if s.llm != nil {
		release := llm.BeginBackendUse(s.llm)
		_, err := s.llm.GenerateEmbedding("test")
		release()
		if err != nil {
			embeddingErr = err.Error()
		} else {
			embeddingOK = true
		}
	} else {
		embeddingErr = "Embedding client not configured"
	}

	// Test chat connectivity
	chatOK := false
	chatErr := ""
	if s.titleClient != nil {
		release := llm.BeginBackendUse(s.titleClient)
		_, err := s.titleClient.GenerateTitle("test")
		release()
		if err != nil {
			chatErr = err.Error()
		} else {
			chatOK = true
		}
	} else {
		chatErr = "Chat client not configured"
	}

	// OCR and STT: verify client exists (actual test requires real media files)
	ocrOK := s.ocrClient != nil
	ocrErr := ""
	if !ocrOK {
		ocrErr = "OCR client not configured"
	}

	sttOK := s.sttClient != nil
	sttErr := ""
	if !sttOK {
		sttErr = "STT client not configured"
	}

	vssAvailable := s.db.VSSAvailable()

	// Detailed VSS diagnostics
	vssNotesCount := int64(-1) // -1 = not checked
	vssOCRFilesCount := int64(-1)
	vssSTTFilesCount := int64(-1)
	vssError := ""
	vssTablesExist := false

	if vssAvailable {
		var count int64
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM vss_note_search`).Scan(&count); err != nil {
			vssError = fmt.Sprintf("vss_note_search query error: %v", err)
		} else {
			vssTablesExist = true
			vssNotesCount = count
		}

		if err := s.db.QueryRow(`SELECT COUNT(*) FROM vss_files_ocr`).Scan(&count); err == nil {
			vssOCRFilesCount = count
		}

		if err := s.db.QueryRow(`SELECT COUNT(*) FROM vss_files_stt`).Scan(&count); err == nil {
			vssSTTFilesCount = count
		}

		if vssError == "" && !vssTablesExist {
			vssError = "VSS extension loaded but no vss tables exist (migration may have failed)"
		}
	} else {
		vssError = "sqlite-vec extension (vec0) not loaded — vector search is unavailable"
	}

	allOK := embeddingOK && chatOK && ocrOK && sttOK

	writeJSON(w, http.StatusOK, map[string]any{
		"base_url":      baseURL,
		"all_ok":        allOK,
		"vss_available": vssAvailable,
		"vss": map[string]any{
			"available":       vssAvailable,
			"error":           vssError,
			"notes_count":     vssNotesCount,
			"ocr_files_count": vssOCRFilesCount,
			"stt_files_count": vssSTTFilesCount,
		},
		"embedding": map[string]any{
			"model": embeddingModel,
			"ok":    embeddingOK,
			"error": embeddingErr,
		},
		"chat": map[string]any{
			"model": chatModel,
			"ok":    chatOK,
			"error": chatErr,
		},
		"ocr": map[string]any{
			"model": ocrModel,
			"ok":    ocrOK,
			"error": ocrErr,
		},
		"stt": map[string]any{
			"model": sttModel,
			"ok":    sttOK,
			"error": sttErr,
		},
		"tiers": map[string]any{
			"smart":  map[string]any{"model": llm.TierModel(llm.TierSmart), "base_url": llm.TierBaseURL(llm.TierSmart)},
			"medium": map[string]any{"model": llm.TierModel(llm.TierMedium), "base_url": llm.TierBaseURL(llm.TierMedium)},
			"small":  map[string]any{"model": llm.TierModel(llm.TierSmall), "base_url": llm.TierBaseURL(llm.TierSmall)},
			"tiny":   map[string]any{"model": llm.TierModel(llm.TierTiny), "base_url": llm.TierBaseURL(llm.TierTiny)},
		},
		"features": map[string]any{
			"title":    map[string]any{"tier": llm.FeatureTier("title"), "model": llm.FeatureModel("title"), "base_url": llm.FeatureBaseURL("title")},
			"tags":     map[string]any{"tier": llm.FeatureTier("tags"), "model": llm.FeatureModel("tags"), "base_url": llm.FeatureBaseURL("tags")},
			"subtasks": map[string]any{"tier": llm.FeatureTier("subtasks"), "model": llm.FeatureModel("subtasks"), "base_url": llm.FeatureBaseURL("subtasks")},
			"ocr":      map[string]any{"tier": llm.FeatureTier("ocr"), "model": llm.FeatureModel("ocr"), "base_url": llm.FeatureBaseURL("ocr")},
			"stt":      map[string]any{"tier": llm.FeatureTier("stt"), "model": llm.FeatureModel("stt"), "base_url": llm.FeatureBaseURL("stt")},
		},
	})
}

// handleDeleteUnknownS3Files lists all objects under files/ on each configured
// S3 endpoint, compares them against the active storage_key values in the DB,
// and deletes any objects that are no longer referenced.
func (s *Server) handleDeleteUnknownS3Files(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if s.mediaService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Media not enabled. Set media.cache_dir and media.endpoints."})
		return
	}

	result, err := s.mediaService.DeleteUnknownS3Files(r.Context())
	if err != nil {
		// Media #16 residual: no driver/S3 detail in the response body.
		// Context cancellation is answered with its standard, non-sensitive
		// string — TestDeleteUnknownS3FilesHandlerHonorsRequestCancellation
		// (outside this change's file set) pins that body to prove
		// cancellation stopped the work; everything else goes through the
		// generic writeErr pattern with the detail kept in the server log.
		switch {
		case errors.Is(err, context.Canceled):
			log.Printf("admin: delete unknown S3 files: %v", err)
			http.Error(w, context.Canceled.Error(), http.StatusInternalServerError)
			return
		case errors.Is(err, context.DeadlineExceeded):
			log.Printf("admin: delete unknown S3 files: %v", err)
			http.Error(w, context.DeadlineExceeded.Error(), http.StatusInternalServerError)
			return
		}
		writeErr(w, fmt.Errorf("admin: delete unknown S3 files: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// handleServerStats returns aggregate server statistics: embedding counts,
// total notes, database file size, media storage usage, and backup info.
func (s *Server) handleServerStats(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	resp := map[string]any{}

	// Embedding counts.
	vssNotesCount := int64(-1)
	vssOCRCount := int64(-1)
	vssSTTCount := int64(-1)
	if s.db.VSSAvailable() {
		var count int64
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM vss_note_search`).Scan(&count); err == nil {
			vssNotesCount = count
		}
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM vss_files_ocr`).Scan(&count); err == nil {
			vssOCRCount = count
		}
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM vss_files_stt`).Scan(&count); err == nil {
			vssSTTCount = count
		}
	}
	resp["vss_notes_count"] = vssNotesCount
	resp["vss_ocr_count"] = vssOCRCount
	resp["vss_stt_count"] = vssSTTCount
	resp["vss_available"] = s.db.VSSAvailable()

	// Total notes.
	var totalNotes int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&totalNotes); err != nil {
		resp["total_notes"] = int64(-1)
	} else {
		resp["total_notes"] = totalNotes
	}

	// Database file size.
	dbPath := s.configOrDefault().Database.Path
	dbSize := int64(-1)
	if fi, err := os.Stat(dbPath); err == nil {
		dbSize = fi.Size()
	}
	resp["db_size_bytes"] = dbSize

	// Media space usage: sum of size_bytes for non-deleted files.
	mediaSize := int64(-1)
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(size_bytes), 0) FROM files WHERE deleted_at IS NULL`).Scan(&mediaSize); err != nil {
		mediaSize = -1
	}
	resp["media_size_bytes"] = mediaSize

	// MCP tunnel status.
	if s.mcpTunnel != nil {
		st := s.mcpTunnel.Status()
		tunnel := map[string]any{
			"enabled":       st.Enabled,
			"url":           st.URL,
			"connected":     st.Connected,
			"connect_count": st.ConnectCount,
			"last_error":    st.LastError,
		}
		if !st.LastConnectedAt.IsZero() {
			tunnel["last_connected_at"] = st.LastConnectedAt.Format(time.RFC3339)
		}
		resp["mcp_tunnel"] = tunnel
	} else {
		resp["mcp_tunnel"] = map[string]any{"enabled": false}
	}

	// Backup stats.
	if s.backupService != nil {
		stats, err := s.backupService.Stats(context.Background())
		if err != nil {
			resp["backup_count"] = int64(-1)
			resp["backup_size_bytes"] = int64(-1)
			resp["backup_error"] = err.Error()
		} else {
			resp["backup_count"] = stats.Count
			resp["backup_size_bytes"] = stats.TotalSizeBytes
		}
	} else {
		resp["backup_count"] = int64(-1)
		resp["backup_size_bytes"] = int64(-1)
		resp["backup_error"] = "Backups not enabled"
	}

	writeJSON(w, http.StatusOK, resp)
}
