package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/BurntSushi/toml"
)

// Note: this package deliberately reads NO environment variables. Secrets
// (S3 keys, backup encryption key, MCP tokens) stay in the environment and
// every non-secret setting comes from the TOML file — so there is no
// env-override behavior to test here, only file loading.

// writeConfigFile writes content to a fresh TOML file in a per-test temp dir
// and returns its path.
func writeConfigFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	return path
}

// loadConfigFile is Load with a failure guard so table-driven tests fail with
// the decode error instead of a confusing follow-up assertion.
func loadConfigFile(t *testing.T, path string) {
	t.Helper()
	if err := Load(path); err != nil {
		t.Fatalf("Load(%q): %v", path, err)
	}
}

// TestDefaultConfig pins every built-in default. These are the values the
// server runs with when no config file exists at all.
func TestDefaultConfig(t *testing.T) {
	got := DefaultConfig()

	scalars := map[string]struct{ got, want any }{
		// database defaults to the conventional repo-root mentis.db
		"database.path": {got.Database.Path, "mentis.db"},
		// vec extension dir is auto-detected when empty
		"database.vec_ext_path": {got.Database.VecExtPath, ""},
		// legacy VSS alias is unset by default
		"database.vss_ext_path": {got.Database.LegacyVSSExtPath, ""},

		"server.addr":                    {got.Server.Addr, ":8080"},
		"server.public_base_url":         {got.Server.PublicBaseURL, ""},
		"server.max_upload_bytes":        {got.Server.MaxUploadBytes, int64(64 << 20)},
		"server.max_inline_upload_bytes": {got.Server.MaxInlineUploadBytes, int64(64 << 20)},
		"server.max_json_body_bytes":     {got.Server.MaxJSONBodyBytes, int64(1 << 20)},
		"server.tls_cert_file":           {got.Server.TLSCertFile, ""},
		"server.tls_key_file":            {got.Server.TLSKeyFile, ""},

		// WebAuthn RP id/origins are derived from public_base_url when unset
		"auth.webauthn_rpid": {got.Auth.WebAuthnRPID, ""},

		"llm.base_url":              {got.LLM.BaseURL, ""},
		"llm.embedding_model":       {got.LLM.EmbeddingModel, "text-embedding-ada-002"},
		"llm.embedding_max_chars":   {got.LLM.EmbeddingMaxChars, 16 * 1024},
		"llm.tls_insecure":          {got.LLM.TLSInsecure, false},
		"llm.ocr_dedicated_model":   {got.LLM.OCRDedicatedModel, "GLM-OCR-GGUF"},
		"llm.stt_dedicated_model":   {got.LLM.STTDedicatedModel, "vibevoice-cpp-asr"},
		"llm.max_concurrency":       {got.LLM.MaxConcurrency, 1},
		"llm.request_cooldown_ms":   {got.LLM.RequestCooldownMS, 1000},
		"llm.retry_attempts":        {got.LLM.RetryAttempts, 3},
		"llm.retry_delay_ms":        {got.LLM.RetryDelayMS, 3000},
		"llm.request_timeout_sec":   {got.LLM.RequestTimeoutSec, 600},
		"llm.stop_backend_on_idle":  {got.LLM.StopBackendOnIdle, true},
		"llm.backend_stop_endpoint": {got.LLM.BackendStopEndpoint, "/backend/shutdown"},
		"llm.stop_delay_ms":         {got.LLM.StopDelayMS, 5000},

		"media.cache_dir": {got.Media.CacheDir, ""},

		"printer.image_threshold":      {got.Printer.ImageThreshold, 120.0},
		"printer.image_darkness_scale": {got.Printer.ImageDarknessScale, 0.96},

		"jobs.workers":      {got.Jobs.Workers, 10},
		"jobs.fast_workers": {got.Jobs.FastWorkers, 3},

		"recipe.category_workers": {got.Recipe.CategoryWorkers, 10},

		// device queue fallbacks (15 min / 256 msgs / 32 MiB) are applied at
		// the use site, so the struct defaults stay zero here
		"device.queue_ttl_minutes":  {got.Device.QueueTTLMinutes, 0},
		"device.queue_max_messages": {got.Device.QueueMaxMessages, 0},
		"device.queue_max_bytes":    {got.Device.QueueMaxBytes, int64(0)},

		"mcp.disabled":              {got.MCP.Disabled, false},
		"mcp.proxy_url":             {got.MCP.ProxyURL, ""},
		"mcp.proxy_max_concurrency": {got.MCP.ProxyMaxConcurrency, 8},
	}
	for name, tc := range scalars {
		t.Run(name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("%s = %v, want %v", name, tc.got, tc.want)
			}
		})
	}

	// The four built-in model tiers are part of the defaults.
	wantTiers := map[string]TierConfig{
		"smart":  {Model: "Qwen3.6-27B-MTP-GGUF"},
		"medium": {Model: "gemma-4-e2b-it-qat-q4_0"},
		"small":  {Model: "gemma-4-e2b-it-qat-q4_0"},
		"tiny":   {Model: "granite-4.1-3b-Q4_K_M"},
	}
	if !reflect.DeepEqual(got.LLM.Tiers, wantTiers) {
		t.Errorf("LLM.Tiers = %#v, want %#v", got.LLM.Tiers, wantTiers)
	}

	// Features intentionally has no built-in defaults: unset features fall
	// back to the per-usage system defaults owned by internal/llm.
	if len(got.LLM.Features) != 0 {
		t.Errorf("LLM.Features = %#v, want empty", got.LLM.Features)
	}
	if len(got.Auth.WebAuthnRPOrigins) != 0 {
		t.Errorf("Auth.WebAuthnRPOrigins = %#v, want empty", got.Auth.WebAuthnRPOrigins)
	}
	if len(got.Media.Endpoints) != 0 {
		t.Errorf("Media.Endpoints = %#v, want empty", got.Media.Endpoints)
	}
}

// TestGetReturnsDefaultsBeforeLoad verifies the documented behavior that
// until Load is called, Get() serves the pure defaults.
func TestGetReturnsDefaultsBeforeLoad(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	cfg := Get()
	if cfg.Database.Path != "mentis.db" {
		t.Errorf("Database.Path = %q, want default %q", cfg.Database.Path, "mentis.db")
	}
	if cfg.Server.Addr != ":8080" {
		t.Errorf("Server.Addr = %q, want default %q", cfg.Server.Addr, ":8080")
	}
	if cfg.Jobs.Workers != 10 {
		t.Errorf("Jobs.Workers = %d, want default 10", cfg.Jobs.Workers)
	}
	if len(cfg.LLM.Tiers) != 4 {
		t.Errorf("LLM.Tiers has %d entries, want the 4 default tiers", len(cfg.LLM.Tiers))
	}
}

// TestGetReturnsSamePointer documents that Get() hands out a pointer to the
// shared process-wide config — mutations through it are immediately visible
// to every other caller (and are what Reset exists to undo).
func TestGetReturnsSamePointer(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	first, second := Get(), Get()
	if first != second {
		t.Fatal("Get() returned different pointers on consecutive calls")
	}
	first.Server.Addr = ":4242"
	if Get().Server.Addr != ":4242" {
		t.Error("mutation via the pointer from Get() is not visible through a later Get()")
	}
}

// TestLoadFullConfig parses a config file exercising every section and key
// and verifies each one lands in the right field.
func TestLoadFullConfig(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	path := writeConfigFile(t, `
[database]
path = "/data/custom.db"
vec_ext_path = "/custom/lib"
vss_ext_path = "/legacy/lib"

[server]
addr = ":9090"
public_base_url = "https://notes.example.com"
max_upload_bytes = 5368709120
max_inline_upload_bytes = 1048576
max_json_body_bytes = 2097152
tls_cert_file = "/tls/cert.pem"
tls_key_file = "/tls/key.pem"

[auth]
webauthn_rpid = "notes.example.com"
webauthn_rp_origins = ["https://notes.example.com", "https://alt.example.com"]

[llm]
base_url = "http://llm.internal:1234"
embedding_model = "custom-embed"
embedding_max_chars = 8192
tls_insecure = true
ocr_dedicated_model = "ocr-model"
stt_dedicated_model = "stt-model"
max_concurrency = 4
request_cooldown_ms = 250
retry_attempts = 5
retry_delay_ms = 1500
request_timeout_sec = 120
stop_backend_on_idle = false
backend_stop_endpoint = "/custom/shutdown"
stop_delay_ms = 8000

[llm.tiers]
smart = { model = "big-model", base_url = "http://big.internal" }
medium = { model = "mid-model" }
small = { model = "small-model", base_url = "" }
tiny = { model = "", base_url = "http://tiny.internal" }

[llm.features]
title = { tier = "smart" }
tags = { tier = "tiny" }

[media]
cache_dir = "/media/cache"

[[media.endpoints]]
id = "primary"
bucket = "bucket-one"
region = "eu-central-1"
endpoint = "https://s3.example.com"
force_path_style = true

[[media.endpoints]]
id = "secondary"
bucket = "bucket-two"
region = "us-west-2"
endpoint = "http://localhost:9000"
force_path_style = false

[jobs]
workers = 15
fast_workers = 7

[recipe]
category_workers = 3

[device]
queue_ttl_minutes = 30
queue_max_messages = 128
queue_max_bytes = 1048576

[mcp]
disabled = true
proxy_url = "wss://proxy.example.com/tunnel"
proxy_max_concurrency = 4

[printer]
device = "/dev/usb/lp0"
usb_id = "08a6:003d"
codepage = "pc437"
image_threshold = 100.5
image_darkness_scale = 1.5
write_chunk_bytes = 512
write_delay_ms = 50
`)
	loadConfigFile(t, path)
	cfg := Get()

	scalars := map[string]struct{ got, want any }{
		"database.path":         {cfg.Database.Path, "/data/custom.db"},
		"database.vec_ext_path": {cfg.Database.VecExtPath, "/custom/lib"},
		"database.vss_ext_path": {cfg.Database.LegacyVSSExtPath, "/legacy/lib"},

		"server.addr":                    {cfg.Server.Addr, ":9090"},
		"server.public_base_url":         {cfg.Server.PublicBaseURL, "https://notes.example.com"},
		"server.max_upload_bytes":        {cfg.Server.MaxUploadBytes, int64(5368709120)},
		"server.max_inline_upload_bytes": {cfg.Server.MaxInlineUploadBytes, int64(1048576)},
		"server.max_json_body_bytes":     {cfg.Server.MaxJSONBodyBytes, int64(2097152)},
		"server.tls_cert_file":           {cfg.Server.TLSCertFile, "/tls/cert.pem"},
		"server.tls_key_file":            {cfg.Server.TLSKeyFile, "/tls/key.pem"},

		"auth.webauthn_rpid": {cfg.Auth.WebAuthnRPID, "notes.example.com"},

		"llm.base_url":              {cfg.LLM.BaseURL, "http://llm.internal:1234"},
		"llm.embedding_model":       {cfg.LLM.EmbeddingModel, "custom-embed"},
		"llm.embedding_max_chars":   {cfg.LLM.EmbeddingMaxChars, 8192},
		"llm.tls_insecure":          {cfg.LLM.TLSInsecure, true},
		"llm.ocr_dedicated_model":   {cfg.LLM.OCRDedicatedModel, "ocr-model"},
		"llm.stt_dedicated_model":   {cfg.LLM.STTDedicatedModel, "stt-model"},
		"llm.max_concurrency":       {cfg.LLM.MaxConcurrency, 4},
		"llm.request_cooldown_ms":   {cfg.LLM.RequestCooldownMS, 250},
		"llm.retry_attempts":        {cfg.LLM.RetryAttempts, 5},
		"llm.retry_delay_ms":        {cfg.LLM.RetryDelayMS, 1500},
		"llm.request_timeout_sec":   {cfg.LLM.RequestTimeoutSec, 120},
		"llm.stop_backend_on_idle":  {cfg.LLM.StopBackendOnIdle, false},
		"llm.backend_stop_endpoint": {cfg.LLM.BackendStopEndpoint, "/custom/shutdown"},
		"llm.stop_delay_ms":         {cfg.LLM.StopDelayMS, 8000},

		"media.cache_dir": {cfg.Media.CacheDir, "/media/cache"},

		"printer.device":               {cfg.Printer.Device, "/dev/usb/lp0"},
		"printer.usb_id":               {cfg.Printer.USBID, "08a6:003d"},
		"printer.codepage":             {cfg.Printer.CodePage, "pc437"},
		"printer.image_threshold":      {cfg.Printer.ImageThreshold, 100.5},
		"printer.image_darkness_scale": {cfg.Printer.ImageDarknessScale, 1.5},
		"printer.write_chunk_bytes":    {cfg.Printer.WriteChunkBytes, 512},
		"printer.write_delay_ms":       {cfg.Printer.WriteDelayMS, 50},

		"jobs.workers":      {cfg.Jobs.Workers, 15},
		"jobs.fast_workers": {cfg.Jobs.FastWorkers, 7},

		"recipe.category_workers": {cfg.Recipe.CategoryWorkers, 3},

		"device.queue_ttl_minutes":  {cfg.Device.QueueTTLMinutes, 30},
		"device.queue_max_messages": {cfg.Device.QueueMaxMessages, 128},
		"device.queue_max_bytes":    {cfg.Device.QueueMaxBytes, int64(1048576)},

		"mcp.disabled":              {cfg.MCP.Disabled, true},
		"mcp.proxy_url":             {cfg.MCP.ProxyURL, "wss://proxy.example.com/tunnel"},
		"mcp.proxy_max_concurrency": {cfg.MCP.ProxyMaxConcurrency, 4},
	}
	for name, tc := range scalars {
		t.Run(name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("%s = %v, want %v", name, tc.got, tc.want)
			}
		})
	}

	// list-typed fields
	wantOrigins := []string{"https://notes.example.com", "https://alt.example.com"}
	if !reflect.DeepEqual(cfg.Auth.WebAuthnRPOrigins, wantOrigins) {
		t.Errorf("Auth.WebAuthnRPOrigins = %#v, want %#v", cfg.Auth.WebAuthnRPOrigins, wantOrigins)
	}

	// tier map, including an empty model and an empty base_url
	wantTiers := map[string]TierConfig{
		"smart":  {Model: "big-model", BaseURL: "http://big.internal"},
		"medium": {Model: "mid-model"},
		"small":  {Model: "small-model"},
		"tiny":   {BaseURL: "http://tiny.internal"},
	}
	if !reflect.DeepEqual(cfg.LLM.Tiers, wantTiers) {
		t.Errorf("LLM.Tiers = %#v, want %#v", cfg.LLM.Tiers, wantTiers)
	}

	// feature -> tier bindings
	wantFeatures := map[string]FeatureConfig{
		"title": {Tier: "smart"},
		"tags":  {Tier: "tiny"},
	}
	if !reflect.DeepEqual(cfg.LLM.Features, wantFeatures) {
		t.Errorf("LLM.Features = %#v, want %#v", cfg.LLM.Features, wantFeatures)
	}

	// array-of-tables endpoints, in file order
	wantEndpoints := []MediaEndpointConfig{
		{ID: "primary", Bucket: "bucket-one", Region: "eu-central-1", Endpoint: "https://s3.example.com", ForcePathStyle: true},
		{ID: "secondary", Bucket: "bucket-two", Region: "us-west-2", Endpoint: "http://localhost:9000", ForcePathStyle: false},
	}
	if !reflect.DeepEqual(cfg.Media.Endpoints, wantEndpoints) {
		t.Errorf("Media.Endpoints = %#v, want %#v", cfg.Media.Endpoints, wantEndpoints)
	}
}

// TestLoadPartialConfigKeepsDefaults verifies the core "absent fields keep
// defaults" behavior: Load starts from DefaultConfig and decodes the file
// over it, so a minimal file only changes what it mentions.
func TestLoadPartialConfigKeepsDefaults(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	path := writeConfigFile(t, `
[server]
addr = ":7070"

[database]
path = "/data/other.db"
`)
	loadConfigFile(t, path)
	cfg := Get()

	if cfg.Server.Addr != ":7070" {
		t.Errorf("Server.Addr = %q, want overridden %q", cfg.Server.Addr, ":7070")
	}
	if cfg.Database.Path != "/data/other.db" {
		t.Errorf("Database.Path = %q, want overridden %q", cfg.Database.Path, "/data/other.db")
	}
	// everything the file did not mention must still be the built-in default
	if cfg.Server.MaxUploadBytes != 64<<20 {
		t.Errorf("Server.MaxUploadBytes = %d, want default %d", cfg.Server.MaxUploadBytes, 64<<20)
	}
	if cfg.LLM.EmbeddingModel != "text-embedding-ada-002" {
		t.Errorf("LLM.EmbeddingModel = %q, want default", cfg.LLM.EmbeddingModel)
	}
	if cfg.LLM.RequestTimeoutSec != 600 {
		t.Errorf("LLM.RequestTimeoutSec = %d, want default 600", cfg.LLM.RequestTimeoutSec)
	}
	if cfg.Jobs.Workers != 10 {
		t.Errorf("Jobs.Workers = %d, want default 10", cfg.Jobs.Workers)
	}
	if len(cfg.LLM.Tiers) != 4 {
		t.Errorf("LLM.Tiers has %d entries, want the 4 default tiers", len(cfg.LLM.Tiers))
	}
	if cfg.MCP.ProxyMaxConcurrency != 8 {
		t.Errorf("MCP.ProxyMaxConcurrency = %d, want default 8", cfg.MCP.ProxyMaxConcurrency)
	}
}

// TestLoadEmptyFileKeepsDefaults covers the degenerate-but-valid files: empty
// and comments-only TOML load without error and change nothing.
func TestLoadEmptyFileKeepsDefaults(t *testing.T) {
	cases := map[string]string{
		// a zero-byte file is a valid (empty) TOML document
		"empty file": "",
		// comments and a bare section header with no keys are also valid
		"comments only": "# nothing configured\n[server]\n# addr commented out\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			Reset()
			t.Cleanup(Reset)

			loadConfigFile(t, writeConfigFile(t, content))
			cfg := Get()
			if cfg.Server.Addr != ":8080" {
				t.Errorf("Server.Addr = %q, want default %q", cfg.Server.Addr, ":8080")
			}
			if cfg.Jobs.Workers != 10 {
				t.Errorf("Jobs.Workers = %d, want default 10", cfg.Jobs.Workers)
			}
			if cfg.LLM.EmbeddingMaxChars != 16*1024 {
				t.Errorf("LLM.EmbeddingMaxChars = %d, want default %d", cfg.LLM.EmbeddingMaxChars, 16*1024)
			}
		})
	}
}

// TestLoadClampsInvalidEmbeddingBudget verifies that a non-positive
// embedding_max_chars falls back to the default instead of poisoning the
// search indexer's rune-splitting (a zero budget used to panic it).
func TestLoadClampsInvalidEmbeddingBudget(t *testing.T) {
	for name, val := range map[string]int{
		"zero":       0,
		"negative":   -5,
		"absurd low": -1,
	} {
		t.Run(name, func(t *testing.T) {
			Reset()
			t.Cleanup(Reset)

			content := "[llm]\nembedding_max_chars = " + strconv.Itoa(val) + "\n"
			loadConfigFile(t, writeConfigFile(t, content))
			if got := Get().LLM.EmbeddingMaxChars; got != 16*1024 {
				t.Errorf("LLM.EmbeddingMaxChars = %d, want default %d after clamping %d", got, 16*1024, val)
			}
		})
	}
}

// TestLoadMissingFileReturnsError verifies a missing file is a hard error
// (callers decide whether to fall back to defaults), surfaced as a path error.
func TestLoadMissingFileReturnsError(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	missing := filepath.Join(t.TempDir(), "absent.toml")
	err := Load(missing)
	if err == nil {
		t.Fatal("Load of a missing file returned nil error")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error %v does not match fs.ErrNotExist", err)
	}
}

// TestLoadDirectoryReturnsError verifies a directory path is rejected rather
// than silently treated as an empty config.
func TestLoadDirectoryReturnsError(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	err := Load(t.TempDir())
	if err == nil {
		t.Fatal("Load of a directory returned nil error")
	}
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) {
		t.Errorf("error %v is not a *fs.PathError", err)
	}
}

// TestLoadMalformedReturnsParseError verifies syntax-level TOML failures
// return an error (of type toml.ParseError) instead of being swallowed.
func TestLoadMalformedReturnsParseError(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	cases := map[string]string{
		// unclosed table header
		"unclosed table header": "[llm\nbad = \n",
		// a string literal that never terminates
		"unterminated string": "[server]\naddr = \"unterminated\n",
		// a bare key with no '=' and no value
		"bare key": "justakey",
		// redefining a key in the same table is invalid TOML
		"duplicate key": "[server]\naddr = \"a\"\naddr = \"b\"\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			err := Load(writeConfigFile(t, content))
			if err == nil {
				t.Fatalf("Load of malformed TOML (%s) returned nil error", name)
			}
			var parseErr toml.ParseError
			if !errors.As(err, &parseErr) {
				t.Errorf("error %v is not a toml.ParseError", err)
			}
		})
	}
}

// TestLoadTypeMismatchReturnsError verifies a value whose TOML type cannot
// decode into the destination field is an error, not a silently-skipped key.
func TestLoadTypeMismatchReturnsError(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	err := Load(writeConfigFile(t, "[jobs]\nworkers = \"notanint\"\n"))
	if err == nil {
		t.Fatal("Load with a string where an int is expected returned nil error")
	}
}

// TestLoadErrorLeavesCurrentConfigUnchanged pins the no-partial-application
// guarantee: when Load fails, the previously loaded config stays in place —
// a broken file on disk never mutates the live configuration.
func TestLoadErrorLeavesCurrentConfigUnchanged(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	loadConfigFile(t, writeConfigFile(t, "[server]\naddr = \":1111\"\n"))
	if Get().Server.Addr != ":1111" {
		t.Fatalf("setup: addr = %q, want %q", Get().Server.Addr, ":1111")
	}

	cases := map[string]struct {
		path string
	}{
		// unreadable file: open error
		"missing file": {path: filepath.Join(t.TempDir(), "absent.toml")},
		// TOML syntax failure
		"syntax error": {path: writeConfigFile(t, "[llm\nbad = \n")},
		// redefined key
		"duplicate key": {path: writeConfigFile(t, "[server]\naddr = \"a\"\naddr = \"b\"\n")},
		// undecodable value type
		"type mismatch": {path: writeConfigFile(t, "[jobs]\nworkers = \"notanint\"\n")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := Load(tc.path); err == nil {
				t.Fatal("expected Load error")
			}
			if got := Get().Server.Addr; got != ":1111" {
				t.Errorf("failed Load mutated current config: addr = %q, want %q", got, ":1111")
			}
		})
	}
}

// TestLoadOverwritesPreviousLoad verifies each Load starts from defaults
// again: values from a previously loaded file never linger into the next
// Load (the whole config is replaced, not merged).
func TestLoadOverwritesPreviousLoad(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	loadConfigFile(t, writeConfigFile(t, `
[server]
addr = ":1111"
max_json_body_bytes = 2048
`))
	if Get().Server.Addr != ":1111" || Get().Server.MaxJSONBodyBytes != 2048 {
		t.Fatalf("setup: first Load did not apply: %+v", Get().Server)
	}

	// Second file sets the addr but says nothing about max_json_body_bytes.
	loadConfigFile(t, writeConfigFile(t, "[server]\naddr = \":2222\"\n"))

	if got := Get().Server.Addr; got != ":2222" {
		t.Errorf("Server.Addr = %q, want %q from the second file", got, ":2222")
	}
	// The first file's override must be gone: each Load re-baselines on defaults.
	if got := Get().Server.MaxJSONBodyBytes; got != 1<<20 {
		t.Errorf("Server.MaxJSONBodyBytes = %d, want default %d (stale value from previous Load)", got, 1<<20)
	}
}

// TestLoadUnknownKeysIgnored documents the non-strict decode: unknown
// sections and keys neither fail the Load nor disturb known settings.
func TestLoadUnknownKeysIgnored(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	loadConfigFile(t, writeConfigFile(t, `
[nosuchsection]
whatever = 1

[server]
addr = ":7070"
unknown_key = "ignored"
`))
	cfg := Get()
	if cfg.Server.Addr != ":7070" {
		t.Errorf("Server.Addr = %q, want %q", cfg.Server.Addr, ":7070")
	}
	if cfg.Server.MaxUploadBytes != 64<<20 {
		t.Errorf("Server.MaxUploadBytes = %d, want default %d", cfg.Server.MaxUploadBytes, 64<<20)
	}
}

// TestLoadTiersSectionForm verifies the dotted section-header form for tier
// definitions works like the inline-table form used in config.default.toml.
// It also pins an important merge behavior: TOML map decoding merges into
// the built-in default map, so a file that defines only some tiers keeps the
// default entries for the rest (per-key defaults, like scalar fields).
func TestLoadTiersSectionForm(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	loadConfigFile(t, writeConfigFile(t, `
[llm.tiers.big]
model = "m1"
base_url = "http://b1"

[llm.tiers.second]
model = "m2"

# overriding an existing default tier replaces only that entry
[llm.tiers.tiny]
model = "overridden"
`))
	got := Get().LLM.Tiers
	want := map[string]TierConfig{
		"big":    {Model: "m1", BaseURL: "http://b1"},
		"second": {Model: "m2"},
		// the four built-in tiers merge in, with tiny overridden by the file
		"smart":  {Model: "Qwen3.6-27B-MTP-GGUF"},
		"medium": {Model: "gemma-4-e2b-it-qat-q4_0"},
		"small":  {Model: "gemma-4-e2b-it-qat-q4_0"},
		"tiny":   {Model: "overridden"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("LLM.Tiers = %#v, want %#v", got, want)
	}
}

// TestResetRestoresDefaults verifies Reset undoes any Load/mutation and puts
// the pure defaults back (the cleanup primitive for tests that use Get()).
func TestResetRestoresDefaults(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	loadConfigFile(t, writeConfigFile(t, `
[server]
addr = ":9090"

[jobs]
workers = 42
`))
	if Get().Server.Addr != ":9090" || Get().Jobs.Workers != 42 {
		t.Fatalf("setup: custom config not applied: addr=%q workers=%d", Get().Server.Addr, Get().Jobs.Workers)
	}

	Reset()

	if got := Get().Server.Addr; got != ":8080" {
		t.Errorf("after Reset: Server.Addr = %q, want default %q", got, ":8080")
	}
	if got := Get().Jobs.Workers; got != 10 {
		t.Errorf("after Reset: Jobs.Workers = %d, want default 10", got)
	}
	if got := len(Get().LLM.Tiers); got != 4 {
		t.Errorf("after Reset: LLM.Tiers has %d entries, want the 4 default tiers", got)
	}
}
