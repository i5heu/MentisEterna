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
	"sort"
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
	appConfig     *config.Config
	plugins       map[string]notetype.Plugin
	initErr       error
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
	// mcpAuthLimit bounds the AUTHORIZED /mcp request rate per credential /
	// client IP (M-4 residual), so a valid credential cannot spam tool
	// fan-out (add_todo job storms) without limit.
	mcpAuthLimit *tokenBucket
	// ingestThrottle rate-limits /ingest/* bearer-token failures per client
	// IP so the shared ingest secret cannot be guessed online without bound.
	ingestThrottle *keyThrottle
	// webauthnBeginLim rate-limits the public /webauthn/login/begin endpoint.
	webauthnBeginLim *webAuthnBeginLimiter
	jobManager       *jobs.Manager
	mediaService     *media.Service
	backupService    *backup.Service
	liveHub          *liveHub
	outbox           *noteOutboxDispatcher
	outboxOnce       sync.Once
	ingestToken      string
	mcpToken         string
	mcpServer        *mcp.Server
	mcpTunnel        *mcptunnel.Client
	uploadLocks      chunkedUploadLocks
	// Upload resolution hooks are optional deterministic, per-server test seams.
	beforeUploadResolutionInsert func()
	afterUploadResolutionInsert  func()
	// chunkedAutoFinishWG lets deterministic tests join bare auto-finish workers.
	// Start's shutdown path (there is no separate Server.Stop method) deliberately
	// does not Wait for them: finalization currently uses a background context and
	// includes non-context DB/filesystem calls plus long S3 timeouts, so cancellation
	// cannot bound a wait safely. Durable upload_sessions state is sufficient for
	// recovery: initialize calls failInterruptedUploadFinalizations on restart.
	chunkedAutoFinishWG sync.WaitGroup
}

func (s *Server) configOrDefault() *config.Config {
	if s != nil && s.appConfig != nil {
		return s.appConfig
	}
	return config.Get()
}

func (s *Server) pluginRegistry() map[string]notetype.Plugin {
	if s != nil && s.plugins != nil {
		return s.plugins
	}
	return notetype.Registry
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

// Dependencies contains the server's explicit configuration and collaborators.
// Nil Config or Plugins selects the legacy process-wide defaults; passing an
// empty plugin map deliberately creates a server with no note types.
type Dependencies struct {
	Config     *config.Config
	Plugins    map[string]notetype.Plugin
	Embedder   llm.Embedder
	Title      llm.Generator
	AutoTagger llm.AutoTagger
	Subtasks   llm.SubTaskGenerator
	OCR        llm.OCRer
	STT        llm.STTer
}

// loginMaxConcurrentVerifies bounds concurrent argon2id password
// verifications (64 MiB each) so an unauthenticated concurrent-login burst
// cannot amplify memory without bound; excess attempts are answered 429
// before any KDF work runs. The semaphore lives in the login throttle so the
// block check and the slot reservation are atomic (auth #3 residual).
const loginMaxConcurrentVerifies = 4

// New preserves the original constructor for existing callers. New code should
// use NewWithDependencies so configuration and plugins have an explicit owner.
func New(d *db.DB, addr string, llmClient llm.Embedder, titleClient llm.Generator, autoTagger llm.AutoTagger, subtaskGen llm.SubTaskGenerator, ocrClient llm.OCRer, sttClient llm.STTer) *Server {
	return NewWithDependencies(d, addr, Dependencies{
		Embedder: llmClient, Title: titleClient, AutoTagger: autoTagger,
		Subtasks: subtaskGen, OCR: ocrClient, STT: sttClient,
	})
}

func NewWithDependencies(d *db.DB, addr string, deps Dependencies) *Server {
	appConfig := deps.Config
	if appConfig == nil {
		appConfig = config.Get()
	} else {
		cloned := appConfig.Clone()
		appConfig = &cloned
	}
	plugins := deps.Plugins
	if plugins == nil {
		plugins = notetype.Registry
	} else {
		snapshot := make(map[string]notetype.Plugin, len(plugins))
		for id, plugin := range plugins {
			snapshot[id] = plugin
		}
		plugins = snapshot
	}
	llmClient := deps.Embedder
	titleClient := deps.Title
	autoTagger := deps.AutoTagger
	subtaskGen := deps.Subtasks
	ocrClient := deps.OCR
	sttClient := deps.STT

	cfg, configErr := loadServerConfigWith(addr, appConfig)
	if configErr != nil {
		return &Server{db: d, addr: addr, cfg: cfg, appConfig: appConfig, plugins: plugins, initErr: configErr}
	}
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

	jobMgr := jobs.NewManager(d.DB, appConfig.Jobs.Workers, appConfig.Jobs.FastWorkers)
	liveHub := newLiveHub()
	// L10: the hub janitor re-validates each connection's session token
	// against the sessions table, so revocation (logout, password rotation,
	// expiry) terminates open websockets even when it happens outside this
	// process.
	liveHub.validateSession = func(token string) error {
		_, err := d.ValidateSession(token)
		return err
	}
	// Device-to-device queue: persisted offline delivery for the device
	// channel (opaque payloads, FIFO, acked on receipt, TTL-bounded).
	liveHub.attachDeviceQueue(newDeviceQueue(d.DB, deviceQueueConfigFrom(appConfig)))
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
	cacheDir := appConfig.Media.CacheDir
	endpoints, epErr := media.BuildEndpointsFromConfig(appConfig.Media) // endpoint defs from config, keys stay env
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
	// [backup] accept_legacy_v1 wires the restore policy into internal/backup
	// (which deliberately does not depend on internal/config).
	if v := config.Get().Backup.AcceptLegacyV1; v != nil {
		backup.AcceptLegacyV1 = *v
	}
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

	// The login throttle owns the password-verification semaphore so the
	// block check and the slot reservation are one atomic step (auth #3).
	loginThrottle := newLoginThrottle()
	loginThrottle.verifySem = make(chan struct{}, loginMaxConcurrentVerifies)

	s := &Server{
		db:               d,
		addr:             addr,
		cfg:              cfg,
		appConfig:        appConfig,
		plugins:          plugins,
		llm:              llmClient,
		titleClient:      titleClient,
		autoTagger:       autoTagger,
		subtaskGen:       subtaskGen,
		ocrClient:        ocrClient,
		sttClient:        sttClient,
		webauthn:         w,
		sessionStore:     newWebAuthnSessionStore(),
		loginThrottle:    loginThrottle,
		mcpThrottle:      newKeyThrottle(mcpThrottleFreeFailures, mcpThrottleMaxDelay),
		mcpAuthLimit:     newTokenBucket(mcpAuthRatePerSec, mcpAuthBurst),
		ingestThrottle:   newKeyThrottle(ingestThrottleFreeFailures, ingestThrottleMaxDelay),
		webauthnBeginLim: newWebAuthnBeginLimiter(),
		jobManager:       jobMgr,
		mediaService:     mediaSvc,
		backupService:    backupSvc,
		liveHub:          liveHub,
		ingestToken:      os.Getenv("INGEST_TOKEN"),
		mcpToken:         os.Getenv("MCP_TOKEN"),
	}
	// One L-16 residual: wire the websocket upgrader's origin check to the
	// same trusted-origin validation the HTTP middleware uses (the
	// in-handler check in handleWebSocket stays as defense in depth).
	liveHub.upgrader.CheckOrigin = s.wsCheckOrigin
	s.outbox = newNoteOutboxDispatcher(d.DB, jobMgr, liveHub)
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
	mcpCfg := s.configOrDefault().MCP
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
//  3. A freshly generated 32-byte random token (hex), persisted in the DB
//     secrets table. It is NOT printed by default (stdout lands in container
//     logs, journald, and log shippers that are routinely broader-read than
//     the host); an operator who needs it once can opt in with
//     MENTIS_PRINT_TUNNEL_TOKEN=1.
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
	// Auth residual: never print the token by default — stdout lands in
	// container logs, journald, and log shippers. Log only where it was
	// stored; printing is an explicit one-time opt-in.
	if os.Getenv("MENTIS_PRINT_TUNNEL_TOKEN") == "1" {
		fmt.Printf("\n*** MCP tunnel token (shown only once, configure it as the proxy binding's tunnel_token): %s ***\n\n", generated)
	} else {
		log.Printf("mcp tunnel: auto-generated token stored in the DB secrets table (key %s); set MENTIS_PRINT_TUNNEL_TOKEN=1 to print it once", mcpTunnelTokenKey)
	}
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

func (s *Server) initialize(ctx context.Context) error {
	if s.initErr != nil {
		return s.initErr
	}
	if err := initAdminPassword(s.db); err != nil {
		return err
	}

	// L-22: enforce the single-account invariant at boot. The live hub's
	// broadcast/replay log and the device registry are account-blind by
	// design; a second account would activate those latent cross-user gaps.
	nonAdmin, err := s.db.NonAdminAccounts()
	if err != nil {
		return fmt.Errorf("auth: check single-account invariant: %w", err)
	}
	if len(nonAdmin) > 0 {
		return fmt.Errorf("security: database contains non-admin auth rows (%s); MentisEterna is single-account — remove them to boot",
			strings.Join(nonAdmin, ", "))
	}

	plugins := make([]notetype.Plugin, 0, len(s.pluginRegistry()))
	for _, plugin := range s.pluginRegistry() {
		plugins = append(plugins, plugin)
	}
	sort.Slice(plugins, func(i, j int) bool { return plugins[i].ID() < plugins[j].ID() })

	// Validate all registered plugins at startup — fail fast on capability mismatches.
	for _, plugin := range plugins {
		if err := notetype.ValidatePlugin(plugin); err != nil {
			return fmt.Errorf("plugin validation failed: %w", err)
		}
		log.Printf("plugin %s: validated", plugin.ID())
	}

	// Apply each plugin's current schema version exactly once. The runner
	// keeps DDL and its ledger entry in the same transaction.
	if err := notetype.MigratePluginSchemas(ctx, s.db.DB, plugins); err != nil {
		return fmt.Errorf("initialize plugin schemas: %w", err)
	}
	for _, plugin := range plugins {
		log.Printf("plugin %s schema ready", plugin.ID())
	}

	// Wire LLM call statistics into the directly injected chat clients.
	// Resolved clients carry their own DB-backed recorder; these clients
	// are constructed by the composition root and need the same explicit
	// attachment. No process-global recorder is installed.
	for _, plugin := range s.pluginRegistry() {
		if csr, ok := plugin.(notetype.CallStatsRecorder); ok {
			csr.SetCallStatsDB(s.db.DB)
			recorder := llm.CallStatsRecorder(csr.RecordCall)
			for _, client := range []any{s.titleClient, s.autoTagger, s.subtaskGen} {
				if setter, ok := client.(llm.CallStatsRecorderSetter); ok {
					setter.SetCallStatsRecorder(recorder)
				}
			}
			log.Printf("plugin %s: llm call stats recorder attached to clients", plugin.ID())
		}
	}

	// Initialize the job system: upsert plugin cron jobs and start workers.
	for _, plugin := range s.pluginRegistry() {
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
			return fmt.Errorf("register jobs for plugin %s: %w", plugin.ID(), err)
		}
		log.Printf("plugin %s: %d job(s) registered", plugin.ID(), len(jobsForPlugin))
	}

	// Remove abandoned chunked uploads while the server stays running. Sessions
	// expire after 12 h; the hourly sweep bounds how long their chunks persist.
	if err := s.jobManager.UpsertDefinitions("_system", []jobs.CronJob{{
		Name: "cleanup_expired_uploads", Schedule: "@every 1h", Timeout: 5 * time.Minute, MaxRetries: 3,
		Task: s.cleanupExpiredUploadSessionsTask,
	}}); err != nil {
		return fmt.Errorf("register chunked upload cleanup job: %w", err)
	}

	// Register ad-hoc maintenance jobs (on-demand, not cron).
	// High priority + generous parallelism: these are per-note jobs the
	// UI actively waits on. Register them before workers start so the tasks
	// are available.
	embeddingParallel := 4
	llmTimeout := 30 * time.Minute
	if s.llm != nil {
		systemJobs := []jobs.CronJob{{
			Name:        "recalculate_recipe_ingredient_categories",
			MaxParallel: 2,
			Timeout:     30 * time.Minute,
			Task:        s.recalculateRecipeIngredientCategoriesTask,
		}, {
			Name:        "classify_recipe_ingredients",
			MaxParallel: 2,
			Timeout:     30 * time.Minute,
			Task:        s.classifyRecipeIngredientsTask,
		}}
		if s.db.VSSAvailable() {
			systemJobs = append(systemJobs,
				jobs.CronJob{Name: "vss_index", Priority: jobs.PriorityHigh, MaxParallel: embeddingParallel, Timeout: llmTimeout, Task: s.syncEmbeddingTask},
				jobs.CronJob{Name: "sync_ocr_embedding", Priority: jobs.PriorityHigh, MaxParallel: embeddingParallel, Timeout: llmTimeout, Task: s.syncOCREmbeddingTask},
				jobs.CronJob{Name: "sync_stt_embedding", Priority: jobs.PriorityHigh, MaxParallel: embeddingParallel, Timeout: llmTimeout, Task: s.syncSTTEmbeddingTask},
			)
		}
		if err := s.jobManager.RegisterAdHoc("_system", systemJobs); err != nil {
			return fmt.Errorf("register system maintenance jobs: %w", err)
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
				return fmt.Errorf("register chat-model jobs: %w", err)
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
			return fmt.Errorf("register subtask generation job: %w", err)
		}
	}

	// Register media jobs (cron + ad-hoc). Must happen before workers start.
	if s.mediaService != nil {
		s.mediaService.EnqueueFunc = s.jobManager.Enqueue
		if err := s.jobManager.UpsertDefinitions("_media", []jobs.CronJob{
			{Name: "repair_replicas", Schedule: "@every 30m", Timeout: 30 * time.Minute, MaxRetries: 3, Task: s.mediaService.RepairSweepTask},
			{Name: "cleanup_pending_inline", Schedule: "@every 1h", Timeout: 30 * time.Minute, Task: s.mediaService.PendingInlineCleanupTask},
		}); err != nil {
			return fmt.Errorf("register media cron jobs: %w", err)
		}
		if err := s.jobManager.RegisterAdHoc("_media", []jobs.CronJob{
			{Name: "repair_file_replica", Priority: jobs.PriorityHigh, MaxRetries: 3, Task: s.mediaService.RepairReplicaTask},
			{Name: "delete_file_replica", Priority: jobs.PriorityHigh, Task: s.mediaService.DeleteReplicaTask},
			{Name: "ocr_file", Priority: jobs.PriorityHigh, Timeout: llmTimeout, Task: s.ocrFileTask},
			{Name: "stt_file", Priority: jobs.PriorityHigh, Timeout: llmTimeout, Task: s.sttFileTask},
			{Name: "stt_to_note", Priority: jobs.PriorityHigh, Timeout: llmTimeout, Task: s.ingestSTTToNoteTask},
			{Name: "ocr_to_note", Priority: jobs.PriorityHigh, Timeout: llmTimeout, Task: s.ingestOCRToNoteTask},
		}); err != nil {
			return fmt.Errorf("register media ad-hoc jobs: %w", err)
		}
		log.Printf("media: jobs registered")
	}

	// Register encrypted backup and retention purge cron jobs.
	if s.backupService != nil {
		if err := s.jobManager.UpsertDefinitions("_backup", []jobs.CronJob{
			{Name: "encrypted_backup", Schedule: "@every 12h", Timeout: 1 * time.Hour, Task: s.backupTask},
			{Name: "retention_purge", Schedule: "@every 24h", Timeout: 1 * time.Hour, Task: s.purgeTask},
		}); err != nil {
			return fmt.Errorf("register backup job: %w", err)
		}
		log.Printf("backup: jobs registered (encrypted_backup: @every 12h, retention_purge: @every 24h)")
	}

	// Inject the job enqueue function into plugins that asked for it.
	for _, plugin := range s.pluginRegistry() {
		if je, ok := plugin.(notetype.JobEnqueuer); ok {
			je.SetJobEnqueueFunc(s.jobManager.Enqueue)
		}
	}

	// Inject the live progress broadcast into plugins that stream progress
	// for long-running background work (notetype.ProgressReporter).
	for _, plugin := range s.pluginRegistry() {
		if pr, ok := plugin.(notetype.ProgressReporter); ok {
			pluginID := plugin.ID()
			pr.SetProgressFunc(func(payload json.RawMessage) {
				s.broadcastPluginProgress(pluginID, payload)
			})
		}
	}

	// Start workers after all task registrations are complete.
	if err := s.jobManager.Start(); err != nil {
		return fmt.Errorf("start job manager: %w", err)
	}

	// No finalizer survives a restart; do not leave interrupted sessions active.
	if err := s.failInterruptedUploadFinalizations(); err != nil {
		log.Printf("chunked upload: startup finalization reset: %v", err)
	}
	// Clean up any expired chunked upload sessions from a previous run.
	if _, err := s.CleanupExpiredUploadSessions(); err != nil {
		log.Printf("chunked upload: startup cleanup: %v", err)
	}

	// Start background sweeping only after every error-prone initialization
	// step has succeeded, so a failed Start cannot leak the janitor.
	s.liveHub.startJanitor(ctx)
	if s.outbox != nil {
		s.outboxOnce.Do(func() { go s.outbox.run(ctx) })
	}
	return nil
}

func (s *Server) Start(ctx context.Context) error {
	serveCtx, cancel := context.WithCancel(ctx)
	if err := s.initialize(serveCtx); err != nil {
		cancel()
		return err
	}
	defer func() {
		cancel()
		s.jobManager.Stop()
	}()

	srv := &http.Server{
		Addr:              s.addr,
		Handler:           s.handler(),
		ReadTimeout:       10 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		<-serveCtx.Done()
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
		go s.mcpTunnel.Run(serveCtx)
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
