package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/i5heu/MentisEterna/internal/backup"
	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/internal/mcp"
	"github.com/i5heu/MentisEterna/internal/mcptunnel"
	"github.com/i5heu/MentisEterna/internal/media"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/printer"
)

type Server struct {
	db            *db.DB
	addr          string
	cfg           serverConfig
	llm           llm.Embedder
	titleClient   llm.Generator
	autoTagger    llm.AutoTagger
	subtaskGen    llm.SubTaskGenerator
	ocrClient     llm.OCRer
	sttClient     llm.STTer
	webauthn      *webauthn.WebAuthn
	sessionStore  *webAuthnSessionStore
	loginThrottle *loginThrottle
	mcpThrottle   *keyThrottle
	jobManager    *jobs.Manager
	mediaService  *media.Service
	backupService *backup.Service
	liveHub       *liveHub
	ingestToken   string
	mcpToken      string
	mcpServer     *mcp.Server
	mcpTunnel     *mcptunnel.Client
	// chunkDoneMu serializes read-modify-write updates of
	// upload_sessions.chunks_done (addChunkDone); without it two concurrent
	// chunk uploads can each append to a stale snapshot and lose a chunk.
	chunkDoneMu sync.Mutex
}

func New(d *db.DB, addr string, llmClient llm.Embedder, titleClient llm.Generator, autoTagger llm.AutoTagger, subtaskGen llm.SubTaskGenerator, ocrClient llm.OCRer, sttClient llm.STTer) *Server {
	cfg := loadServerConfig(addr)
	wconfig := &webauthn.Config{
		RPID:                  cfg.WebAuthnRPID,
		RPDisplayName:         "MentisEterna",
		RPOrigins:             cfg.WebAuthnOrigins,
		AttestationPreference: "none",
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			AuthenticatorAttachment: "platform",
			RequireResidentKey:      protocol.ResidentKeyRequired(),
			UserVerification:        protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Login: webauthn.TimeoutConfig{
				Enforce:    false,
				Timeout:    300000 * time.Millisecond,
				TimeoutUVD: 120000 * time.Millisecond,
			},
			Registration: webauthn.TimeoutConfig{
				Enforce:    false,
				Timeout:    300000 * time.Millisecond,
				TimeoutUVD: 120000 * time.Millisecond,
			},
		},
	}
	w, err := webauthn.New(wconfig)
	if err != nil {
		log.Fatalf("webauthn: %v", err)
	}

	jobMgr := jobs.NewManager(d.DB, config.Get().Jobs.Workers, config.Get().Jobs.FastWorkers)
	liveHub := newLiveHub()
	// Device-to-device queue: persisted offline delivery for the device
	// channel (opaque payloads, FIFO, acked on receipt, TTL-bounded).
	liveHub.attachDeviceQueue(newDeviceQueue(d.DB, deviceQueueConfigFromGlobal()))
	jobMgr.SetObserver(func(evt jobs.RunEvent) {
		// Progress events stream on their own ws type (the job queue
		// merges them into the running row without a refetch); every
		// other lifecycle event prompts a queue refresh.
		liveType := liveTypeJobsChange
		if evt.Type == "progress" {
			liveType = liveTypeJobsProgress
		}
		liveHub.broadcast(liveMessage{
			Type:      liveType,
			Timestamp: liveTimestamp(),
			Job:       &evt,
		})
	})

	// Media subsystem: set up cache, S3 store, and the service orchestrator.
	var mediaSvc *media.Service
	var mediaEndpoints []media.EndpointConfig
	cacheDir := config.Get().Media.CacheDir
	endpoints, epErr := media.BuildEndpoints() // endpoint defs from config, keys stay env
	if cacheDir == "" {
		log.Printf("media: not enabled (media.cache_dir not set)")
	} else if epErr != nil {
		log.Printf("media: not enabled (S3 endpoints missing: %v)", epErr)
	} else {
		mediaCfg := media.Config{CacheDir: cacheDir, Endpoints: endpoints}
		mediaSvc = media.NewService(d, mediaCfg)
		mediaEndpoints = endpoints
		// EnqueueFunc will be wired after jobMgr is started.
		log.Printf("media: enabled with %d endpoint(s), cache=%s", len(endpoints), cacheDir)
	}

	// Backup subsystem: AES-256-GCM encrypted SQLite backups to S3.
	var backupSvc *backup.Service
	if hexKey := os.Getenv("BACKUP_ENCRYPTION_KEY"); hexKey != "" {
		key, keyErr := backup.KeyFromHex(hexKey)
		if keyErr != nil {
			log.Printf("backup: invalid BACKUP_ENCRYPTION_KEY (%v) — backups disabled", keyErr)
		} else if len(mediaEndpoints) == 0 {
			log.Printf("backup: encryption key set but no S3 endpoints configured — backups disabled")
		} else {
			backupSvc = backup.NewService(d.DB, media.NewS3Store(), mediaEndpoints, key)
			log.Printf("backup: enabled with %d S3 endpoint(s)", len(mediaEndpoints))
		}
	} else {
		log.Printf("backup: BACKUP_ENCRYPTION_KEY not set — backups disabled")
	}

	s := &Server{
		db:            d,
		addr:          addr,
		cfg:           cfg,
		llm:           llmClient,
		titleClient:   titleClient,
		autoTagger:    autoTagger,
		subtaskGen:    subtaskGen,
		ocrClient:     ocrClient,
		sttClient:     sttClient,
		webauthn:      w,
		sessionStore:  newWebAuthnSessionStore(),
		loginThrottle: newLoginThrottle(),
		mcpThrottle:   newKeyThrottle(),
		jobManager:    jobMgr,
		mediaService:  mediaSvc,
		backupService: backupSvc,
		liveHub:       liveHub,
		ingestToken:   os.Getenv("INGEST_TOKEN"),
		mcpToken:      os.Getenv("MCP_TOKEN"),
	}
	s.mcpServer = newMCPRegistry(s)
	if len(s.mcpServer.Tools()) > 0 {
		log.Printf("mcp: endpoint /mcp enabled (%d tools)", len(s.mcpServer.Tools()))
	}
	s.mcpTunnel = newMCPTunnel(s)
	return s
}

// newMCPTunnel creates the outbound MCP proxy tunnel client (see
// docs/MCPProxy.md) when it is fully configured. It returns nil when the
// tunnel is off: MCP disabled or no proxy_url. The tunnel relays into the
// regular handleMCP handler, so auth, limits, and tool dispatch are identical
// to the LAN endpoint. The tunnel token comes from MCP_TUNNEL_TOKEN or, when
// that is unset, is generated and persisted by resolveMCPTunnelToken.
func newMCPTunnel(s *Server) *mcptunnel.Client {
	mcpCfg := config.Get().MCP
	if mcpCfg.Disabled {
		return nil
	}
	proxyURL := strings.TrimSpace(mcpCfg.ProxyURL)
	if proxyURL == "" {
		return nil
	}
	token, tokenSource, err := s.resolveMCPTunnelToken()
	if err != nil {
		log.Printf("mcp tunnel: not started: %v", err)
		return nil
	}
	cfg := mcptunnel.Config{
		URL:            proxyURL,
		Token:          token,
		Handler:        http.HandlerFunc(s.handleMCP),
		MaxConcurrency: mcpCfg.ProxyMaxConcurrency,
		Method:         http.MethodPost,
		Path:           "/mcp",
	}
	if err := cfg.Validate(); err != nil {
		log.Printf("mcp tunnel: not started: %v", err)
		return nil
	}
	for _, warn := range cfg.Warnings() {
		log.Printf("mcp tunnel: warning: %s", warn)
	}
	log.Printf("mcp: tunnel enabled to %s (auth via %s)", proxyURL, tokenSource)
	return mcptunnel.New(cfg)
}

// mcpTunnelTokenKey is the DB secrets key holding the auto-generated tunnel
// token when MCP_TUNNEL_TOKEN is not set in the environment.
const mcpTunnelTokenKey = "mcp_tunnel_token"

// mcpTunnelTokenBytes is the size (bytes, hex-encoded to 64 chars) of the
// auto-generated tunnel token.
const mcpTunnelTokenBytes = 32

// resolveMCPTunnelToken returns the tunnel auth token and a short human
// description of where it came from. Preference order:
//
//  1. MCP_TUNNEL_TOKEN env var (operator-managed, overrides the DB).
//  2. The secrets-table value persisted on an earlier start.
//  3. A freshly generated 32-byte random token (hex), persisted and printed
//     to stdout exactly once, like the initial admin password.
//
// The agents' MCP_TOKEN is deliberately never used for the tunnel: the tunnel
// token must stay meaningless to MentisEterna itself so a compromised proxy
// does not hold a valid app credential (see docs/MCPProxy.md, security model).
func (s *Server) resolveMCPTunnelToken() (token, source string, err error) {
	if envToken := os.Getenv("MCP_TUNNEL_TOKEN"); envToken != "" {
		return envToken, "MCP_TUNNEL_TOKEN", nil
	}
	stored, err := s.db.GetSecret(mcpTunnelTokenKey)
	if err != nil {
		return "", "", fmt.Errorf("read stored tunnel token: %w", err)
	}
	if stored != "" {
		return stored, "stored secret (secrets/" + mcpTunnelTokenKey + ")", nil
	}

	generated, err := generateTokenHex(mcpTunnelTokenBytes)
	if err != nil {
		return "", "", fmt.Errorf("generate tunnel token: %w", err)
	}
	created, err := s.db.SetSecretIfAbsent(mcpTunnelTokenKey, generated)
	if err != nil {
		return "", "", fmt.Errorf("store tunnel token: %w", err)
	}
	if !created {
		// A concurrent writer won the race: use whichever value persisted.
		stored, err = s.db.GetSecret(mcpTunnelTokenKey)
		if err != nil {
			return "", "", fmt.Errorf("read stored tunnel token: %w", err)
		}
		if stored == "" {
			return "", "", errors.New("tunnel token missing after insert")
		}
		return stored, "stored secret (secrets/" + mcpTunnelTokenKey + ")", nil
	}
	fmt.Printf("\n*** MCP tunnel token (shown only once, configure it as the proxy binding's tunnel_token): %s ***\n\n", generated)
	return generated, "auto-generated (stored in DB as secrets/" + mcpTunnelTokenKey + ")", nil
}

// generateTokenHex returns n crypto-random bytes, hex-encoded.
func generateTokenHex(n int) (string, error) {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func (s *Server) Start(ctx context.Context) error {
	initAdminPassword(s.db)

	// Device queue janitor: sweep TTL-expired rows until shutdown.
	s.liveHub.startJanitor(ctx)

	// Validate all registered plugins at startup — fail fast on capability mismatches.
	for _, plugin := range notetype.Registry {
		if err := notetype.ValidatePlugin(plugin); err != nil {
			log.Fatalf("plugin validation failed: %v", err)
		}
		log.Printf("plugin %s: validated", plugin.ID())
	}

	// Initialize all registered plugin schemas.
	for _, plugin := range notetype.Registry {
		if err := plugin.InitSchema(s.db.DB); err != nil {
			log.Fatalf("Failed to initialize schema for plugin %s: %v", plugin.ID(), err)
		}
		log.Printf("plugin %s initialized", plugin.ID())
	}

	// Wire LLM call statistics into the plugin that records them
	// (llm_inferencer): every chat completion the transport performs —
	// tokens, routing source, model, latency — reports through the global
	// sink into the ct_llm_inferencer_stats ledger, surfaced in the
	// llm_inferencer note's view.
	for _, plugin := range notetype.Registry {
		if csr, ok := plugin.(notetype.CallStatsRecorder); ok {
			csr.SetCallStatsDB(s.db.DB)
			llm.SetCallStatsSink(csr.RecordCall)
			log.Printf("plugin %s: llm call stats recorder wired", plugin.ID())
		}
	}

	// Initialize the job system: upsert plugin cron jobs and start workers.
	for _, plugin := range notetype.Registry {
		pluginJobs := plugin.CronJobs()
		if len(pluginJobs) == 0 {
			continue
		}
		// Convert notetype.CronJob → jobs.CronJob (same shape).
		jobsForPlugin := make([]jobs.CronJob, len(pluginJobs))
		for i, j := range pluginJobs {
			jobsForPlugin[i] = jobs.CronJob{
				Name:        j.Name,
				Schedule:    j.Schedule,
				Priority:    j.Priority,
				MaxParallel: j.MaxParallel,
				Timeout:     j.Timeout,
				MaxRetries:  j.MaxRetries,
				Task:        j.Task,
			}
		}
		if err := s.jobManager.UpsertDefinitions(plugin.ID(), jobsForPlugin); err != nil {
			log.Fatalf("Failed to register jobs for plugin %s: %v", plugin.ID(), err)
		}
		log.Printf("plugin %s: %d job(s) registered", plugin.ID(), len(jobsForPlugin))
	}

	// Register ad-hoc maintenance jobs (on-demand, not cron).
	// High priority + generous parallelism: these are per-note jobs the
	// UI actively waits on. Must happen before Start() so workers see
	// the tasks.
	embeddingParallel := 4
	llmTimeout := 30 * time.Minute
	if s.llm != nil {
		systemJobs := []jobs.CronJob{{
			Name:        "recalculate_recipe_ingredient_categories",
			MaxParallel: 2,
			Timeout:     30 * time.Minute,
			Task:        s.recalculateRecipeIngredientCategoriesTask,
		}}
		if s.db.VSSAvailable() {
			systemJobs = append(systemJobs,
				jobs.CronJob{Name: "vss_index", Priority: jobs.PriorityHigh, MaxParallel: embeddingParallel, Timeout: llmTimeout, Task: s.syncEmbeddingTask},
				jobs.CronJob{Name: "sync_ocr_embedding", Priority: jobs.PriorityHigh, MaxParallel: embeddingParallel, Timeout: llmTimeout, Task: s.syncOCREmbeddingTask},
				jobs.CronJob{Name: "sync_stt_embedding", Priority: jobs.PriorityHigh, MaxParallel: embeddingParallel, Timeout: llmTimeout, Task: s.syncSTTEmbeddingTask},
			)
		}
		if err := s.jobManager.RegisterAdHoc("_system", systemJobs); err != nil {
			log.Fatalf("Failed to register system maintenance jobs: %v", err)
		}
	}

	// Register ad-hoc chat-model jobs — interactive latency, high lane.
	if s.titleClient != nil || s.autoTagger != nil {
		chatJobs := make([]jobs.CronJob, 0, 2)
		if s.titleClient != nil {
			chatJobs = append(chatJobs, jobs.CronJob{
				Name:        "generate_title",
				Priority:    jobs.PriorityHigh,
				MaxParallel: 4,
				Timeout:     llmTimeout,
				Task:        s.generateTitleTask,
			})
		}
		if s.autoTagger != nil {
			chatJobs = append(chatJobs,
				jobs.CronJob{Name: "generate_auto_tags", Priority: jobs.PriorityHigh, MaxParallel: 4, Timeout: llmTimeout, Task: s.generateAutoTagsTask},
				jobs.CronJob{Name: "refresh_all_auto_tags", Timeout: 1 * time.Hour, Task: s.refreshAllAutoTagsTask},
			)
		}
		if len(chatJobs) > 0 {
			if err := s.jobManager.RegisterAdHoc("_system", chatJobs); err != nil {
				log.Fatalf("Failed to register chat-model jobs: %v", err)
			}
		}
	}

	// Register the ad-hoc LLM subtask generation job (interactive).
	if s.subtaskGen != nil {
		if err := s.jobManager.RegisterAdHoc("_system", []jobs.CronJob{{
			Name:        "generate_subtasks",
			Priority:    jobs.PriorityHigh,
			MaxParallel: 2,
			Timeout:     llmTimeout,
			Task:        s.generateSubTasksTask,
		}}); err != nil {
			log.Fatalf("Failed to register subtask generation job: %v", err)
		}
	}

	// Register media jobs (cron + ad-hoc). Must happen before Start().
	if s.mediaService != nil {
		s.mediaService.EnqueueFunc = s.jobManager.Enqueue
		if err := s.jobManager.UpsertDefinitions("_media", []jobs.CronJob{
			{Name: "repair_replicas", Schedule: "@every 30m", Timeout: 30 * time.Minute, MaxRetries: 3, Task: s.mediaService.RepairSweepTask},
			{Name: "cleanup_pending_inline", Schedule: "@every 1h", Timeout: 30 * time.Minute, Task: s.mediaService.PendingInlineCleanupTask},
		}); err != nil {
			log.Fatalf("Failed to register media cron jobs: %v", err)
		}
		if err := s.jobManager.RegisterAdHoc("_media", []jobs.CronJob{
			{Name: "repair_file_replica", Priority: jobs.PriorityHigh, MaxRetries: 3, Task: s.mediaService.RepairReplicaTask},
			{Name: "delete_file_replica", Priority: jobs.PriorityHigh, Task: s.mediaService.DeleteReplicaTask},
			{Name: "ocr_file", Priority: jobs.PriorityHigh, Timeout: llmTimeout, Task: s.ocrFileTask},
			{Name: "stt_file", Priority: jobs.PriorityHigh, Timeout: llmTimeout, Task: s.sttFileTask},
			{Name: "stt_to_note", Priority: jobs.PriorityHigh, Timeout: llmTimeout, Task: s.ingestSTTToNoteTask},
			{Name: "ocr_to_note", Priority: jobs.PriorityHigh, Timeout: llmTimeout, Task: s.ingestOCRToNoteTask},
		}); err != nil {
			log.Fatalf("Failed to register media ad-hoc jobs: %v", err)
		}
		log.Printf("media: jobs registered")
	}

	// Register encrypted backup and retention purge cron jobs.
	if s.backupService != nil {
		if err := s.jobManager.UpsertDefinitions("_backup", []jobs.CronJob{
			{Name: "encrypted_backup", Schedule: "@every 12h", Timeout: 1 * time.Hour, Task: s.backupTask},
			{Name: "retention_purge", Schedule: "@every 24h", Timeout: 1 * time.Hour, Task: s.purgeTask},
		}); err != nil {
			log.Fatalf("Failed to register backup job: %v", err)
		}
		log.Printf("backup: jobs registered (encrypted_backup: @every 12h, retention_purge: @every 24h)")
	}

	// Inject the job enqueue function into plugins that asked for it.
	for _, plugin := range notetype.Registry {
		if je, ok := plugin.(notetype.JobEnqueuer); ok {
			je.SetJobEnqueueFunc(s.jobManager.Enqueue)
		}
	}

	// Inject the live progress broadcast into plugins that stream progress
	// for long-running background work (notetype.ProgressReporter).
	for _, plugin := range notetype.Registry {
		if pr, ok := plugin.(notetype.ProgressReporter); ok {
			pluginID := plugin.ID()
			pr.SetProgressFunc(func(payload json.RawMessage) {
				s.broadcastPluginProgress(pluginID, payload)
			})
		}
	}

	// Start workers after all task registrations are complete.
	if err := s.jobManager.Start(); err != nil {
		log.Fatalf("Failed to start job manager: %v", err)
	}

	// Clean up any expired chunked upload sessions from a previous run.
	s.CleanupExpiredUploadSessions()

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

	mux.Handle("/ingest/token", protected(s.handleIngestToken))

	mux.Handle("/", newSPAHandler("./FrontEndDist"))

	srv := &http.Server{
		Addr:              s.addr,
		Handler:           s.withSecurityHeaders(s.requireTrustedRequest(mux)),
		ReadTimeout:       10 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			log.Printf("shutdown: %v", err)
		}
		s.jobManager.Stop()
	}()
	// Outbound MCP proxy tunnel: permanent reconnecting connection to the
	// public relay proxy (see docs/MCPProxy.md).
	if s.mcpTunnel != nil {
		go s.mcpTunnel.Run(ctx)
	}

	listenURL := listenerURL(s.addr, s.cfg.TLSEnabled())
	if s.cfg.TLSEnabled() {
		log.Printf("listening on %s using TLS cert=%s key=%s", listenURL, s.cfg.TLSCertFile, s.cfg.TLSKeyFile)
		if err := srv.ListenAndServeTLS(s.cfg.TLSCertFile, s.cfg.TLSKeyFile); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}

	log.Printf("listening on %s", listenURL)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func listenerURL(addr string, tlsEnabled bool) string {
	scheme := "http"
	if tlsEnabled {
		scheme = "https"
	}
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return scheme + "://localhost"
	}
	if strings.HasPrefix(addr, ":") {
		return scheme + "://localhost" + addr
	}
	return scheme + "://" + addr
}

// --- Job Handlers ---

// handleJobStats serves GET /jobs/stats: worker pools, queue depth,
// 24 h window, and per-definition lifetime statistics.
func (s *Server) handleJobStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	resp, err := s.jobManager.Stats()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	resp, err := s.jobManager.ListRuns(50)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleJobByID(w http.ResponseWriter, r *http.Request) {
	// Parse /jobs/123/retry or /jobs/123/cancel
	path := strings.TrimPrefix(r.URL.Path, "/jobs/")
	parts := strings.SplitN(path, "/", 2)
	if len(parts) != 2 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		http.Error(w, "invalid job run id", http.StatusBadRequest)
		return
	}

	switch parts[1] {
	case "retry":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		newID, err := s.jobManager.RetryRun(id)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"retried":    true,
			"new_run_id": newID,
		})
	case "cancel":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := s.jobManager.CancelRun(id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"cancelled": true,
		})
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

// --- Backup Handler ---

func (s *Server) handleBackupTrigger(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.backupService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Backups are not enabled. Set BACKUP_ENCRYPTION_KEY & MEDIA_S3_<ID>_* keys in env, media.cache_dir & media.endpoints in config."})
		return
	}
	// Enqueue a one-shot backup via the job system so it shows up in /jobs.
	runID, err := s.jobManager.Enqueue("_backup", "encrypted_backup", nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("failed to enqueue backup: %v", err)})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":  "queued",
		"run_id":  runID,
		"message": "Backup job enqueued. Check /jobs for progress.",
	})
}

func (s *Server) handleBackupPurge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.backupService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Backups are not enabled. Set BACKUP_ENCRYPTION_KEY & MEDIA_S3_<ID>_* keys in env, media.cache_dir & media.endpoints in config."})
		return
	}
	runID, err := s.jobManager.Enqueue("_backup", "retention_purge", nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("failed to enqueue purge: %v", err)})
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
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.llm == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Embedding client not available"})
		return
	}

	runID, err := s.jobManager.Enqueue("_system", "recalculate_recipe_ingredient_categories", nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("failed to enqueue ingredient category recalculation: %v", err)})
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
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.db.VSSAvailable() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "VSS not available"})
		return
	}

	result := map[string]int64{}

	// Delete vss_note_search vectors whose chunk no longer exists.
	if n, err := s.db.Exec(`DELETE FROM vss_note_search WHERE rowid NOT IN (SELECT id FROM note_search_chunks)`); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("vss_note_search: %v", err)})
		return
	} else {
		result["vss_note_search_orphaned"], _ = n.RowsAffected()
	}

	// Delete note_search_chunks whose note no longer exists.
	if n, err := s.db.Exec(`DELETE FROM note_search_chunks WHERE note_id NOT IN (SELECT id FROM notes)`); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("note_search_chunks: %v", err)})
		return
	} else {
		result["note_search_chunks_orphaned"], _ = n.RowsAffected()
	}

	// Delete legacy vss_notes vectors whose note no longer exists.
	if n, err := s.db.Exec(`DELETE FROM vss_notes WHERE rowid NOT IN (SELECT id FROM notes)`); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("vss_notes: %v", err)})
		return
	} else {
		result["vss_notes_orphaned"], _ = n.RowsAffected()
	}

	// Delete vss_files_ocr vectors whose file is deleted or doesn't exist.
	if n, err := s.db.Exec(`DELETE FROM vss_files_ocr WHERE rowid NOT IN (SELECT id FROM files WHERE deleted_at IS NULL)`); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("vss_files_ocr: %v", err)})
		return
	} else {
		result["vss_files_ocr_orphaned"], _ = n.RowsAffected()
	}

	// Delete vss_files_stt vectors whose file is deleted or doesn't exist.
	if n, err := s.db.Exec(`DELETE FROM vss_files_stt WHERE rowid NOT IN (SELECT id FROM files WHERE deleted_at IS NULL)`); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("vss_files_stt: %v", err)})
		return
	} else {
		result["vss_files_stt_orphaned"], _ = n.RowsAffected()
	}

	writeJSON(w, http.StatusOK, result)
}

// handleReindexNotes enqueues vss_index jobs for all notes that are missing
// chunked search embeddings. Returns the count of enqueued jobs.
func (s *Server) handleReindexNotes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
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
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("query notes: %v", err)})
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

// handleReindexOCR enqueues ocr_file jobs for image files that are missing OCR
// text OR have OCR text but are missing embeddings in vss_files_ocr.
func (s *Server) handleReindexOCR(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.mediaService == nil || s.ocrClient == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "OCR service not configured"})
		return
	}

	rows, err := s.db.Query(`
		SELECT f.id, COALESCE(focr.ocr_text, '')
		FROM files f
		LEFT JOIN files_ocr focr ON focr.file_id = f.id
		LEFT JOIN vss_files_ocr v ON v.rowid = f.id
		WHERE f.deleted_at IS NULL
		  AND f.mime_type IN ('image/jpeg','image/png','image/gif','image/webp','image/bmp','image/tiff','image/svg+xml')
		  AND (
		    focr.file_id IS NULL
		    OR focr.error IS NOT NULL
		    OR (focr.ocr_text != '' AND v.rowid IS NULL)
		  )
		ORDER BY f.id ASC
	`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("query files: %v", err)})
		return
	}
	defer func() { _ = rows.Close() }()

	var count int
	for rows.Next() {
		var fileID int64
		var ocrText string
		if err := rows.Scan(&fileID, &ocrText); err != nil {
			log.Printf("reindex-ocr: scan file: %v", err)
			continue
		}
		// If we already have OCR text but no embedding, just enqueue the embedding.
		// Otherwise, enqueue a full ocr_file job (which chains embedding on success).
		if ocrText != "" {
			payload, _ := json.Marshal(map[string]interface{}{
				"file_id":  fileID,
				"ocr_text": ocrText,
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
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.mediaService == nil || s.sttClient == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "STT service not configured"})
		return
	}

	rows, err := s.db.Query(fmt.Sprintf(`
		SELECT f.id, COALESCE(fstt.stt_text, '')
		FROM files f
		LEFT JOIN files_stt fstt ON fstt.file_id = f.id
		LEFT JOIN vss_files_stt v ON v.rowid = f.id
		WHERE f.deleted_at IS NULL
		  AND f.mime_type IN (%s)
		  AND (
		    fstt.file_id IS NULL
		    OR fstt.error IS NOT NULL
		    OR (fstt.stt_text != '' AND v.rowid IS NULL)
		  )
		ORDER BY f.id ASC
	`, media.STTMIMETypeList()))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("query files: %v", err)})
		return
	}
	defer func() { _ = rows.Close() }()

	var count int
	for rows.Next() {
		var fileID int64
		var sttText string
		if err := rows.Scan(&fileID, &sttText); err != nil {
			log.Printf("reindex-stt: scan file: %v", err)
			continue
		}
		// If we already have STT text but no embedding, just enqueue the embedding.
		// Otherwise, enqueue a full stt_file job (which chains embedding on success).
		if sttText != "" {
			payload, _ := json.Marshal(map[string]interface{}{
				"file_id":  fileID,
				"stt_text": sttText,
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

// handleReindexAllOCR enqueues ocr_file jobs for ALL image files, regardless of
// whether they have already been OCR'd or have embeddings.
func (s *Server) handleReindexAllOCR(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.mediaService == nil || s.ocrClient == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "OCR service not configured"})
		return
	}

	rows, err := s.db.Query(`
		SELECT f.id
		FROM files f
		WHERE f.deleted_at IS NULL
		  AND f.mime_type IN ('image/jpeg','image/png','image/gif','image/webp','image/bmp','image/tiff','image/svg+xml')
		ORDER BY f.id ASC
	`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("query files: %v", err)})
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
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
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
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("query files: %v", err)})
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
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.autoTagger == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Chat model not available for auto-tag refresh"})
		return
	}

	runID, err := s.jobManager.Enqueue("_system", "refresh_all_auto_tags", nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("failed to enqueue auto-tag refresh: %v", err)})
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
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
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
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	baseURL := config.Get().LLM.BaseURL
	if baseURL == "" {
		baseURL = "http://localhost:8080"
	}

	embeddingModel := config.Get().LLM.EmbeddingModel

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

// --- Helpers ---
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	log.Printf("error: %v", err)
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

// handleDeleteUnknownS3Files lists all objects under files/ on each configured
// S3 endpoint, compares them against the active storage_key values in the DB,
// and deletes any objects that are no longer referenced.
func (s *Server) handleDeleteUnknownS3Files(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.mediaService == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Media not enabled. Set media.cache_dir and media.endpoints."})
		return
	}

	result, err := s.mediaService.DeleteUnknownS3Files(context.Background())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// handleServerStats returns aggregate server statistics: embedding counts,
// total notes, database file size, media storage usage, and backup info.
func (s *Server) handleServerStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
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
	dbPath := config.Get().Database.Path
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
