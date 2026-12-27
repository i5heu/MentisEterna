package server

import (
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

func TestCovauthNewMediaDisabledBranches(t *testing.T) {
	// cache_dir set but no endpoints configured -> media stays disabled.
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Media.CacheDir = t.TempDir()

	s := newTestServer(t)
	if s.mediaService != nil {
		t.Fatal("media must be disabled without S3 endpoints")
	}

	// Endpoint definition present but env keys missing -> still disabled.
	config.Reset()
	config.Get().Media.CacheDir = t.TempDir()
	config.Get().Media.Endpoints = []config.MediaEndpointConfig{
		{ID: "covauth", Bucket: "bucket", Endpoint: "https://s3.example.com"},
	}
	s = newTestServer(t)
	if s.mediaService != nil {
		t.Fatal("media must be disabled when the endpoint env keys are missing")
	}
}

func TestCovauthNewMediaEnabled(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("MEDIA_S3_COVAUTH_ACCESS_KEY_ID", "key-id")
	t.Setenv("MEDIA_S3_COVAUTH_SECRET_ACCESS_KEY", "secret")
	config.Get().Media.CacheDir = t.TempDir()
	config.Get().Media.Endpoints = []config.MediaEndpointConfig{
		{ID: "covauth", Bucket: "bucket", Region: "us-east-1", Endpoint: "https://s3.example.com", ForcePathStyle: true},
	}

	s := newTestServer(t)
	if s.mediaService == nil {
		t.Fatal("media must be enabled with cache_dir + endpoint + env keys")
	}
}

func TestCovauthNewBackupBranches(t *testing.T) {
	// Invalid hex key -> backups disabled, server still boots.
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("BACKUP_ENCRYPTION_KEY", "not-hex")
	s := newTestServer(t)
	if s.backupService != nil {
		t.Fatal("backup must be disabled with an invalid key")
	}

	// Valid key but no S3 endpoints -> backups disabled.
	config.Reset()
	t.Setenv("BACKUP_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	s = newTestServer(t)
	if s.backupService != nil {
		t.Fatal("backup must be disabled without S3 endpoints")
	}

	// Valid key + endpoints -> backup service enabled.
	config.Reset()
	t.Setenv("BACKUP_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	t.Setenv("MEDIA_S3_COVAUTH_ACCESS_KEY_ID", "key-id")
	t.Setenv("MEDIA_S3_COVAUTH_SECRET_ACCESS_KEY", "secret")
	config.Get().Media.CacheDir = t.TempDir()
	config.Get().Media.Endpoints = []config.MediaEndpointConfig{
		{ID: "covauth", Bucket: "bucket", Endpoint: "https://s3.example.com"},
	}
	s = newTestServer(t)
	if s.backupService == nil {
		t.Fatal("backup must be enabled with a valid key and S3 endpoints")
	}
	if s.mediaService == nil {
		t.Fatal("media must be enabled alongside the backup service")
	}
}

func TestCovauthNewMCPTunnelInvalidConfig(t *testing.T) {
	// Wrong URL scheme -> cfg.Validate fails -> no tunnel.
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("MCP_TUNNEL_TOKEN", "covauth-tunnel-token")
	config.Get().MCP.ProxyURL = "http://example.com/tunnel" // not ws/wss
	s := newTestServer(t)
	if s.mcpTunnel != nil {
		t.Fatal("tunnel must not start with a non-ws proxy_url")
	}

	// Token with a space -> header-unsafe -> cfg.Validate fails.
	config.Reset()
	t.Setenv("MCP_TUNNEL_TOKEN", "bad token")
	config.Get().MCP.ProxyURL = "wss://example.com/tunnel"
	s = newTestServer(t)
	if s.mcpTunnel != nil {
		t.Fatal("tunnel must not start with a header-unsafe token")
	}
}

func TestCovauthNewMCPTunnelWarningsStillStarts(t *testing.T) {
	// Plaintext ws:// to a public host + a short token produce warnings but
	// the tunnel still configures itself (warnings are non-fatal).
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("MCP_TUNNEL_TOKEN", "short")
	config.Get().MCP.ProxyURL = "ws://relay.example.com/tunnel"
	s := newTestServer(t)
	if s.mcpTunnel == nil {
		t.Fatal("tunnel must start despite hardening warnings")
	}
}

func TestCovauthResolveMCPTunnelTokenDBError(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	s := newTestServer(t)
	if err := s.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	// With the DB gone and no env token, reading the stored secret fails.
	if _, _, err := s.resolveMCPTunnelToken(); err == nil {
		t.Fatal("resolveMCPTunnelToken must fail when the secrets table is unreadable")
	}
}

func TestCovauthResolveMCPTunnelTokenEnvOverride(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("MCP_TUNNEL_TOKEN", "covauth-env-token")
	s := newTestServer(t)
	token, source, err := s.resolveMCPTunnelToken()
	if err != nil {
		t.Fatalf("resolveMCPTunnelToken: %v", err)
	}
	if token != "covauth-env-token" || source != "MCP_TUNNEL_TOKEN" {
		t.Fatalf("token=%q source=%q", token, source)
	}
}

func TestCovauthResolveMCPTunnelTokenGeneratesAndPersists(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	s := newTestServer(t)

	token1, source1, err := s.resolveMCPTunnelToken()
	if err != nil {
		t.Fatalf("first resolve: %v", err)
	}
	if len(token1) != 64 {
		t.Fatalf("generated token length = %d, want 64", len(token1))
	}
	if !strings.Contains(source1, "auto-generated") {
		t.Fatalf("source = %q, want auto-generated", source1)
	}

	// Second call on the same DB returns the persisted value.
	token2, source2, err := s.resolveMCPTunnelToken()
	if err != nil {
		t.Fatalf("second resolve: %v", err)
	}
	if token2 != token1 {
		t.Fatalf("token changed: %q vs %q", token1, token2)
	}
	if !strings.Contains(source2, "stored secret") {
		t.Fatalf("source = %q, want stored secret", source2)
	}
}

// TestCovauthResolveMCPTunnelTokenStoreFailure covers the token-persistence
// error branch: the secrets insert fails (simulated with a trigger on the
// test's own DB).
func TestCovauthResolveMCPTunnelTokenStoreFailure(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	s := newTestServer(t)
	if _, err := s.db.Exec(`CREATE TRIGGER covauth_fail_secret BEFORE INSERT ON secrets
		BEGIN SELECT RAISE(ABORT, 'covauth: secret insert refused'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if _, _, err := s.resolveMCPTunnelToken(); err == nil {
		t.Fatal("resolveMCPTunnelToken must fail when the token cannot be persisted")
	}
}

// TestCovauthResolveMCPTunnelTokenLostRace covers the concurrent-writer
// branch: SetSecretIfAbsent reports created=false (simulated with a
// RAISE(IGNORE) trigger that silently swallows the insert), and the
// follow-up read finds nothing — an honest error, not a silent success.
func TestCovauthResolveMCPTunnelTokenLostRace(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	s := newTestServer(t)
	if _, err := s.db.Exec(`CREATE TRIGGER covauth_ignore_secret BEFORE INSERT ON secrets
		BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	_, _, err := s.resolveMCPTunnelToken()
	if err == nil {
		t.Fatal("a lost insert race with no stored value must surface an error")
	}
	if !strings.Contains(err.Error(), "missing") {
		t.Fatalf("err = %v, want the missing-after-insert error", err)
	}
}
