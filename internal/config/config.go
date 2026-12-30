package config

import "github.com/BurntSushi/toml"

// Config is the complete non-secret application configuration. Secrets (S3
// credentials, LocalAI base URLs, backup encryption key) are deliberately NOT
// here — they stay in the environment (see config.default.toml).
type Config struct {
	Database DatabaseConfig `toml:"database"`
	Server   ServerConfig   `toml:"server"`
	Auth     AuthConfig     `toml:"auth"`
	LLM      LLMConfig      `toml:"llm"`
	Media    MediaConfig    `toml:"media"`
	Printer  PrinterConfig  `toml:"printer"`
	Jobs     JobsConfig     `toml:"jobs"`
	Recipe   RecipeConfig   `toml:"recipe"`
	Device   DeviceConfig   `toml:"device"`
	MCP      MCPConfig      `toml:"mcp"`
	Backup   BackupConfig   `toml:"backup"`
}

// BackupConfig holds backup/restore policy. AcceptLegacyV1 is a *bool so
// "unset" is distinguishable from an explicit true: nil keeps the package
// default (legacy MEB1 v1 objects restorable, with a loud warning); an
// explicit false refuses v1 objects entirely (audit: v1 truncation at a
// chunk boundary is undetectable). Also settable via
// MENTIS_BACKUP_ACCEPT_LEGACY_V1=0.
type BackupConfig struct {
	AcceptLegacyV1 *bool `toml:"accept_legacy_v1"`
}

type DatabaseConfig struct {
	Path             string `toml:"path"`         // was DB_PATH
	VecExtPath       string `toml:"vec_ext_path"` // was VEC_EXT_PATH
	LegacyVSSExtPath string `toml:"vss_ext_path"` // was VSS_EXT_PATH (legacy alias)
	// VecExtAllowUnpinned opts out of the pinned-sha256 verification of the
	// vec0 extension (audit finding B.5). Default false: an extension whose
	// digest does not match the pinned constant is refused. Also settable
	// via MENTIS_DB_VEC_EXT_ALLOW_UNPINNED=1.
	VecExtAllowUnpinned bool `toml:"vec_ext_allow_unpinned"`
}

type ServerConfig struct {
	Addr                 string `toml:"addr"`                    // was ADDR
	PublicBaseURL        string `toml:"public_base_url"`         // was PUBLIC_BASE_URL
	MaxUploadBytes       int64  `toml:"max_upload_bytes"`        // was MAX_UPLOAD_BYTES
	MaxInlineUploadBytes int64  `toml:"max_inline_upload_bytes"` // was MAX_INLINE_UPLOAD_BYTES
	MaxJSONBodyBytes     int64  `toml:"max_json_body_bytes"`     // was MAX_JSON_BODY_BYTES
	TLSCertFile          string `toml:"tls_cert_file"`           // was TLS_CERT_FILE
	TLSKeyFile           string `toml:"tls_key_file"`            // was TLS_KEY_FILE
	// TrustedProxies lists reverse proxies (IPs/CIDRs) allowed to speak for
	// clients via X-Forwarded-For (login/MCP/ingest throttle keying). Empty
	// = ignore the header (spoof-proof default). Also settable via
	// MENTIS_TRUSTED_PROXIES (comma/space-separated).
	TrustedProxies []string `toml:"trusted_proxies"`
}

type AuthConfig struct {
	WebAuthnRPID      string   `toml:"webauthn_rpid"`       // was WEBAUTHN_RPID
	WebAuthnRPOrigins []string `toml:"webauthn_rp_origins"` // was WEBAUTHN_RP_ORIGINS (comma list)
}

type LLMConfig struct {
	BaseURL             string                   `toml:"base_url"`              // was LOCALAI_BASE_URL
	EmbeddingModel      string                   `toml:"embedding_model"`       // was LOCALAI_EMBEDDING_MODEL
	EmbeddingMaxChars   int                      `toml:"embedding_max_chars"`   // was LOCALAI_EMBEDDING_MAX_CHARS
	TLSInsecure         bool                     `toml:"tls_insecure"`          // was LOCALAI_TLS_INSECURE
	OCRDedicatedModel   string                   `toml:"ocr_dedicated_model"`   // was LLM_OCR_MODEL
	STTDedicatedModel   string                   `toml:"stt_dedicated_model"`   // was LLM_STT_MODEL
	MaxConcurrency      int                      `toml:"max_concurrency"`       // 0 = unlimited
	RequestCooldownMS   int                      `toml:"request_cooldown_ms"`   // 0 = no gap
	RetryAttempts       int                      `toml:"retry_attempts"`        // retries AFTER the first attempt; 0 = no retry
	RetryDelayMS        int                      `toml:"retry_delay_ms"`        // 0 = retry immediately
	RequestTimeoutSec   int                      `toml:"request_timeout_sec"`   // per-request hard cap; 0 = default (600)
	StopBackendOnIdle   bool                     `toml:"stop_backend_on_idle"`  // default true
	BackendStopEndpoint string                   `toml:"backend_stop_endpoint"` // default "/backend/shutdown"
	StopDelayMS         int                      `toml:"stop_delay_ms"`         // idle-stop grace window; default 5000
	Tiers               map[string]TierConfig    `toml:"tiers"`                 // was LLM_TIER_<NAME>_MODEL
	Features            map[string]FeatureConfig `toml:"features"`              // was LLM_FEATURE_<NAME>_TIER
}

type TierConfig struct {
	Model   string `toml:"model"`    // empty = fall back to the feature's default model
	BaseURL string `toml:"base_url"` // was LLM_TIER_<NAME>_BASE_URL
}

type FeatureConfig struct {
	Tier string `toml:"tier"` // empty = featureSpec default
}

type MediaConfig struct {
	CacheDir  string                `toml:"cache_dir"` // was MEDIA_CACHE_DIR
	Endpoints []MediaEndpointConfig `toml:"endpoints"` // was MEDIA_S3_ENDPOINTS (definitions; API keys stay env)
}

// MediaEndpointConfig is a single S3-compatible endpoint definition. The
// access key ID and secret access key are deliberately NOT here — they stay in
// the environment (MEDIA_S3_<ID>_ACCESS_KEY_ID / _SECRET_ACCESS_KEY).
type MediaEndpointConfig struct {
	ID             string `toml:"id"`
	Bucket         string `toml:"bucket"`
	Region         string `toml:"region"`
	Endpoint       string `toml:"endpoint"`
	ForcePathStyle bool   `toml:"force_path_style"`
}

type PrinterConfig struct {
	Device             string  `toml:"device"`               // was THERMAL_PRINTER_DEVICE
	USBID              string  `toml:"usb_id"`               // was THERMAL_PRINTER_USB_ID
	CodePage           string  `toml:"codepage"`             // was THERMAL_PRINTER_CODEPAGE
	ImageThreshold     float64 `toml:"image_threshold"`      // was THERMAL_PRINTER_IMAGE_THRESHOLD
	ImageDarknessScale float64 `toml:"image_darkness_scale"` // was THERMAL_PRINTER_IMAGE_DARKNESS_SCALE
	WriteChunkBytes    int     `toml:"write_chunk_bytes"`    // was THERMAL_PRINTER_WRITE_CHUNK_BYTES
	WriteDelayMS       int     `toml:"write_delay_ms"`       // was THERMAL_PRINTER_WRITE_DELAY_MS
}

type JobsConfig struct {
	Workers int `toml:"workers"` // was JOB_WORKERS
	// FastWorkers is the dedicated worker pool that only serves
	// high-priority (interactive) jobs, so titles/tags/embeddings never
	// queue behind bulk work. 0 → 3.
	FastWorkers int `toml:"fast_workers"`
}

type RecipeConfig struct {
	CategoryWorkers int `toml:"category_workers"` // was RECIPE_CATEGORY_WORKERS
}

// DeviceConfig configures the same-user device-to-device channel (pairing +
// teleport). The pending-message queue lets a device receive what peers sent
// while it was offline: rows persist server-side (opaque ciphertext) until
// delivered-and-acked or expired.
type DeviceConfig struct {
	// QueueTTLMinutes is how long an undelivered device.msg stays queued
	// for an offline device. <=0 → 15.
	QueueTTLMinutes int `toml:"queue_ttl_minutes"`
	// QueueMaxMessages caps pending rows per target device. <=0 → 256.
	QueueMaxMessages int `toml:"queue_max_messages"`
	// QueueMaxBytes caps the summed payload bytes per target device. <=0 → 32 MiB.
	QueueMaxBytes int64 `toml:"queue_max_bytes"`
}

// MCPConfig configures the MCP (Model Context Protocol) endpoint at /mcp and
// the outbound tunnel to the remote proxy. The tokens stay in the environment.
type MCPConfig struct {
	Disabled bool `toml:"disabled"` // true = MCP endpoint returns 404
	// ProxyURL is the ws:// or wss:// tunnel endpoint of the remote relay
	// proxy (see docs/MCPProxy.md). Empty = tunnel disabled.
	ProxyURL string `toml:"proxy_url"`
	// ProxyMaxConcurrency caps concurrently relayed MCP requests. <=0 = 8.
	ProxyMaxConcurrency int `toml:"proxy_max_concurrency"`
}

var current = DefaultConfig()

// DefaultConfig returns a Config with every production default filled
// (identical to today's behavior when no env var is set).
func DefaultConfig() Config {
	return Config{
		Database: DatabaseConfig{Path: "mentis.db"},
		Server: ServerConfig{
			Addr:                 ":8080",
			MaxUploadBytes:       64 << 20,
			MaxInlineUploadBytes: 64 << 20,
			MaxJSONBodyBytes:     1 << 20,
		},
		LLM: LLMConfig{
			EmbeddingModel:      "text-embedding-ada-002",
			EmbeddingMaxChars:   16 * 1024,
			OCRDedicatedModel:   "GLM-OCR-GGUF",
			STTDedicatedModel:   "vibevoice-cpp-asr",
			MaxConcurrency:      1,
			RequestCooldownMS:   1000,
			RetryAttempts:       3,
			RetryDelayMS:        3000,
			RequestTimeoutSec:   600,
			StopBackendOnIdle:   true,
			BackendStopEndpoint: "/backend/shutdown",
			StopDelayMS:         5000,
			Tiers: map[string]TierConfig{
				"smart":  {Model: "Qwen3.6-27B-MTP-GGUF"},
				"medium": {Model: "gemma-4-e2b-it-qat-q4_0"},
				"small":  {Model: "gemma-4-e2b-it-qat-q4_0"},
				"tiny":   {Model: "granite-4.1-3b-Q4_K_M"},
			},
		},
		Printer: PrinterConfig{
			ImageThreshold:     120.0,
			ImageDarknessScale: 0.96,
		},
		Jobs:   JobsConfig{Workers: 10, FastWorkers: 3},
		Recipe: RecipeConfig{CategoryWorkers: 10},
		// matches mcptunnel.DefaultMaxConcurrency
		MCP: MCPConfig{ProxyMaxConcurrency: 8},
	}
}

// Load replaces `current` with DefaultConfig() then decodes path over it, so
// absent fields keep defaults. Returns an error only for an unreadable/invalid
// file. Secrets are never read here.
func Load(path string) error {
	c := DefaultConfig()
	if _, err := toml.DecodeFile(path, &c); err != nil {
		return err
	}
	// Guard: a non-positive embedding budget would panic the rune-splitting
	// in the search indexer; fall back to the built-in default instead.
	if c.LLM.EmbeddingMaxChars <= 0 {
		c.LLM.EmbeddingMaxChars = DefaultConfig().LLM.EmbeddingMaxChars
	}
	current = c
	return nil
}

// Clone returns an independent snapshot. Maps and slices are copied so a
// server can own its configuration without sharing mutable reference fields
// with the process-wide default or another server.
func (c Config) Clone() Config {
	c.Auth.WebAuthnRPOrigins = append([]string(nil), c.Auth.WebAuthnRPOrigins...)
	c.Media.Endpoints = append([]MediaEndpointConfig(nil), c.Media.Endpoints...)
	if c.LLM.Tiers != nil {
		tiers := make(map[string]TierConfig, len(c.LLM.Tiers))
		for name, tier := range c.LLM.Tiers {
			tiers[name] = tier
		}
		c.LLM.Tiers = tiers
	}
	if c.LLM.Features != nil {
		features := make(map[string]FeatureConfig, len(c.LLM.Features))
		for name, feature := range c.LLM.Features {
			features[name] = feature
		}
		c.LLM.Features = features
	}
	return c
}

// Get returns the process-wide config; DefaultConfig() is returned until Load
// is called, so unloaded (test) use behaves identically to defaults.
func Get() *Config { return &current }

// Reset restores DefaultConfig(); used by tests that mutate Get().
func Reset() { current = DefaultConfig() }
