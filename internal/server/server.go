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
	uploadLocks chunkedUploadLocks
}

// newWebAuthn builds the WebAuthn relying-party instance from the derived
// server config. Extracted from New so tests can pin the RP-ID validation
// boundary (domain hosts succeed, IP literals fail) without a full boot.
func newWebAuthn(cfg serverConfig) (*webauthn.WebAuthn, error) {
	return webauthn.New(&webauthn.Config{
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
	})
}

func New(d *db.DB, addr string, llmClient llm.Embedder, titleClient llm.Generator, autoTagger llm.AutoTagger, subtaskGen llm.SubTaskGenerator, ocrClient llm.OCRer, sttClient llm.STTer) *Server {
	cfg := loadServerConfig(addr)
	// go-webauthn v0.18+ validates the RP ID as a domain string (WebAuthn
	// L3), so an IP-literal public_base_url (or a malformed [auth]
	// webauthn_rpid) cannot produce a usable config. Passkeys never worked
	// from an IP origin anyway (browsers refuse IP RP IDs) — degrade to
	// passkeys-disabled and keep the server bootable instead of fatal-ing
	// the whole app for IP-hosted self-hosters.
	w, err := newWebAuthn(cfg)
	if err != nil {
		log.Printf("webauthn: passkeys disabled: %v", err)
	}

	jobMgr := jobs.NewManager(d.DB, config.Get().Jobs.Workers, config.Get().Jobs.FastWorkers)
	liveHub := newLiveHub()
	// Device-to-device queue: persisted offline delivery for the device
	// channel (opaque payloads, FIFO, acked on receipt, TTL-bounded).
	liveHub.attachDeviceQueue(newDeviceQueue(d.DB, deviceQueueConfigFromGlobal()))
	jobMgr.SetObserver(func(evt jobs.RunEvent) {
		// Progress events stream on their own live type (the job queue
		// merges them into the running row without a refetch); every
		// other lifecycle event prompts a queue refresh. Both ride the
		// replayable event log so a reconnecting client can catch up
		// exactly instead of polling.
		liveType := liveTypeJobsChange
		if evt.Type == "progress" {
			liveType = liveTypeJobsProgress
		}
		liveHub.publishReplayable(liveMessage{
			Type: liveType,
			Job:  &evt,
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

	// Remove abandoned chunked uploads while the server stays running. Sessions
	// expire after 12 h; the hourly sweep bounds how long their chunks persist.
	if err := s.jobManager.UpsertDefinitions("_system", []jobs.CronJob{{
		Name: "cleanup_expired_uploads", Schedule: "@every 1h", Timeout: 5 * time.Minute, MaxRetries: 3,
		Task: s.cleanupExpiredUploadSessionsTask,
	}}); err != nil {
		log.Fatalf("Failed to register chunked upload cleanup job: %v", err)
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

	// No finalizer survives a restart; do not leave interrupted sessions active.
	if err := s.failInterruptedUploadFinalizations(); err != nil {
		log.Printf("chunked upload: startup finalization reset: %v", err)
	}
	// Clean up any expired chunked upload sessions from a previous run.
	if _, err := s.CleanupExpiredUploadSessions(); err != nil {
		log.Printf("chunked upload: startup cleanup: %v", err)
	}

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
