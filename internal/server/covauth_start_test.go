package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "github.com/i5heu/MentisEterna/pkg/notetype/builtins"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/llm"
)

// covauthStubLLM satisfies every LLM client interface the server accepts,
// so Start's conditional job-registration branches can be exercised without
// a real LocalAI backend.
type covauthStubLLM struct{}

func (covauthStubLLM) GenerateEmbedding(string) ([]float64, error) {
	return make([]float64, 2560), nil
}
func (covauthStubLLM) GenerateTitle(string) (string, error) { return "stub title", nil }
func (covauthStubLLM) SuggestTags(llm.AutoTagSuggestionInput) (llm.AutoTagSuggestion, error) {
	return llm.AutoTagSuggestion{}, nil
}
func (covauthStubLLM) GenerateSubTasks(llm.SubTaskGenerationInput) (llm.SubTaskSuggestion, error) {
	return llm.SubTaskSuggestion{}, nil
}
func (covauthStubLLM) RunOCR([]byte) (string, error)         { return "", nil }
func (covauthStubLLM) RunSTT([]byte, string) (string, error) { return "", nil }

// covauthFreeAddr reserves then releases an ephemeral port so the test
// server can bind a known address.
func covauthFreeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("release port: %v", err)
	}
	return addr
}

// covauthAwaitListener polls (deadline-bounded) until the address accepts
// TCP connections, proving Start reached ListenAndServe. It returns nil once
// the listener is up. If Start returns first, its error is returned instead:
// a bind failure (lost port race, see covauthRunServer) must surface as-is
// rather than be misreported as "never listened" after the full deadline.
func covauthAwaitListener(t *testing.T, addr string, errCh <-chan error) error {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		select {
		case err := <-errCh:
			if err == nil {
				return fmt.Errorf("Start returned before the listener on %s was reachable", addr)
			}
			return err
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if time.Now().After(deadline) {
			t.Fatalf("server never listened on %s", addr)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// TestCovauthAwaitListenerReportsStartError pins the fail-fast path: when
// Start returns before its listener is reachable, the await must surface that
// error immediately instead of polling until the deadline.
func TestCovauthAwaitListenerReportsStartError(t *testing.T) {
	addr := covauthFreeAddr(t) // reserved and released: nothing listens here
	sentinel := errors.New("sentinel start failure")
	errCh := make(chan error, 1)
	errCh <- sentinel

	start := time.Now()
	err := covauthAwaitListener(t, addr, errCh)
	if !errors.Is(err, sentinel) {
		t.Fatalf("await error = %v, want the Start error", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("await took %s; Start's error must surface immediately", d)
	}
}

// covauthRunServer starts a server built by newServer in the background,
// waits for the listener, runs the probe, then cancels and asserts a clean
// shutdown.
//
// The port comes from covauthFreeAddr, which releases its reservation before
// Start binds: Start's initialize (plugin schemas, job registration, password
// setup) runs in between, and during that window anything else in the process
// or on the host — a leaked keep-alive connection, a reconnect loop, a
// parallel test's listener — can claim the port, making the bind fail with
// EADDRINUSE. initialize is idempotent on the shared DB (job definitions
// upsert, plugin schemas are ledger-migrated, initAdminPassword skips an
// existing password — the same guarantees a server restart relies on), so a
// lost race is retried with a fresh port and a fresh Server. Any other Start
// error is reported as-is.
func covauthRunServer(t *testing.T, newServer func(addr string) *Server, probe func(baseURL string)) {
	t.Helper()
	// §3.15: Start calls initAdminPassword, which requires
	// MENTIS_INITIAL_PASSWORD when no password is set. Tests that set a
	// password via SetAdminPassword before Start are unaffected (the env var
	// is only read when no password exists).
	t.Setenv("MENTIS_INITIAL_PASSWORD", "covauth-test-password-123")

	const maxAttempts = 5
	for attempt := 1; ; attempt++ {
		addr := covauthFreeAddr(t)
		s := newServer(addr)
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() { errCh <- s.Start(ctx) }()

		err := covauthAwaitListener(t, addr, errCh)
		if err == nil {
			if probe != nil {
				probe("http://" + addr)
			}
			cancel()
			select {
			case err := <-errCh:
				if err != nil {
					t.Fatalf("Start returned an error after shutdown: %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("Start did not return within 30s of cancellation")
			}
			return
		}
		cancel()
		if attempt >= maxAttempts || !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("Start failed on %s (attempt %d/%d): %v", addr, attempt, maxAttempts, err)
		}
		t.Logf("bind on %s lost the reserve-bind race (attempt %d/%d); retrying with a fresh port", addr, attempt, maxAttempts)
	}
}

// TestCovauthServerStartServesHealthAndShutsDown boots the real server
// end-to-end on an ephemeral port: plugin validation + schema init, job
// registration, the full mux/middleware chain, and graceful shutdown. The
// probe walks the principal routes through the real HTTP stack so the mux
// closures in Start are exercised, not just the handlers directly.
func TestCovauthServerStartServesHealthAndShutsDown(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	// initAdminPassword (run by Start) generates a random password; set a
	// known one afterwards so the probe can log in.
	if err := d.SetAdminPassword("covauth-pw"); err != nil {
		t.Fatalf("set password: %v", err)
	}

	covauthRunServer(t, func(addr string) *Server {
		return New(d, addr, nil, nil, nil, nil, nil, nil)
	}, func(baseURL string) {
		do := func(method, path, body, token string) (int, []byte) {
			var rdr io.Reader
			if body != "" {
				rdr = strings.NewReader(body)
			}
			req, err := http.NewRequest(method, baseURL+path, rdr)
			if err != nil {
				t.Fatalf("build %s %s: %v", method, path, err)
			}
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			defer func() { _ = resp.Body.Close() }()
			b, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read %s %s: %v", method, path, err)
			}
			return resp.StatusCode, b
		}
		expect := func(method, path, body, token string, want int) []byte {
			code, b := do(method, path, body, token)
			if code != want {
				t.Fatalf("%s %s: status = %d, want %d (body %.200s)", method, path, code, want, b)
			}
			return b
		}

		// /health is public.
		b := expect("GET", "/health", "", "", http.StatusOK)
		var health map[string]string
		if err := json.Unmarshal(b, &health); err != nil || health["status"] != "ok" {
			t.Fatalf("/health body = %s", b)
		}

		// Login route: method guard, JSON guard, credential guard, success.
		expect("GET", "/login", "", "", http.StatusMethodNotAllowed)
		expect("POST", "/login", `{bad`, "", http.StatusBadRequest)
		expect("POST", "/login", `{"username":"admin","password":"wrong"}`, "", http.StatusUnauthorized)
		b = expect("POST", "/login", `{"username":"admin","password":"covauth-pw"}`, "", http.StatusOK)
		var loginResp map[string]string
		if err := json.Unmarshal(b, &loginResp); err != nil || loginResp["token"] == "" {
			t.Fatalf("login body = %s", b)
		}
		token := loginResp["token"]

		// Session route through the requireAuth middleware.
		expect("GET", "/session", "", "", http.StatusUnauthorized)
		expect("GET", "/session", "", token, http.StatusOK)

		// Notes CRUD through the big /notes/ dispatcher closure.
		expect("GET", "/notes", "", token, http.StatusOK)
		b = expect("POST", "/notes", `{"title":"T1","body":"b1"}`, token, http.StatusCreated)
		var created struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(b, &created); err != nil || created.ID == 0 {
			t.Fatalf("create body = %s", b)
		}
		notePath := fmt.Sprintf("/notes/%d", created.ID)
		expect("GET", notePath, "", token, http.StatusOK)
		expect("PUT", notePath, `{"title":"T1b","body":"b2"}`, token, http.StatusOK)
		expect("PATCH", notePath, `{"title":"T1c","body":"b3"}`, token, http.StatusOK)
		expect("POST", notePath+"/pin", `{"pinned":true}`, token, http.StatusOK)
		expect("GET", notePath+"/history", "", token, http.StatusOK)
		expect("GET", notePath+"/children", "", token, http.StatusOK)
		expect("GET", notePath+"/ancestors", "", token, http.StatusOK)
		// /related is VSS-dependent in body but always 200.
		expect("GET", notePath+"/related", "", token, http.StatusOK)
		expect("POST", notePath+"/privacy", `{"high_private":true}`, token, http.StatusOK)
		expect("GET", notePath, "", "", http.StatusUnauthorized) // auth still enforced

		// Catalog + jobs + tags routes.
		expect("GET", "/note-types", "", token, http.StatusOK)
		expect("GET", "/tags", "", token, http.StatusOK)
		expect("GET", "/jobs", "", token, http.StatusOK)
		expect("GET", "/jobs/stats", "", token, http.StatusOK)

		// The addr is an IP literal, so passkeys degraded at boot: the
		// WebAuthn route must answer the honest 503 through the real mux.
		b = expect("GET", "/webauthn/login/begin", "", "", http.StatusServiceUnavailable)
		if !strings.Contains(string(b), "passkeys are disabled") {
			t.Fatalf("webauthn begin body = %s", b)
		}

		// Security headers ride on every response through the real chain.
		req, _ := http.NewRequest("GET", baseURL+"/health", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /health: %v", err)
		}
		_ = resp.Body.Close()
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("missing security headers: %v", resp.Header)
		}

		// --- Dispatch-closure walk -----------------------------------------
		// The mux closures in Start own the method guards and the
		// suffix dispatch; these assertions pin THAT contract (the
		// delegated handlers' own semantics belong to their tests).
		// Method guards written in the closures themselves:
		expect("POST", "/notes/search", "", token, http.StatusMethodNotAllowed)
		expect("POST", notePath+"/history", "", token, http.StatusMethodNotAllowed)
		expect("POST", notePath+"/children", "", token, http.StatusMethodNotAllowed)
		expect("POST", notePath+"/ancestors", "", token, http.StatusMethodNotAllowed)
		expect("POST", notePath, `{}`, token, http.StatusMethodNotAllowed)
		expect("POST", "/note-types", "", token, http.StatusMethodNotAllowed)
		// The /files/ closure's own fallthrough 404:
		b = expect("GET", "/files/1/other", "", token, http.StatusNotFound)
		if strings.TrimSpace(string(b)) != "not found" {
			t.Fatalf("/files/ fallthrough body = %q", b)
		}
		// Delegated routes: the request must reach the handler (any
		// response other than the ServeMux's unregistered-pattern 404
		// page proves the closure dispatched).
		for _, tc := range []struct{ method, path, body string }{
			{"GET", "/notes/search", ""},
			{"POST", "/notes/chat", `{"query":"q"}`},
			{"POST", notePath + "/actions/nope", `{}`},
			{"POST", notePath + "/action", `{}`},
			{"GET", notePath + "/auto-tags", ""},
			{"POST", notePath + "/chunked/x", `{}`},
			{"POST", notePath + "/files/inline", `{}`},
			{"POST", notePath + "/files", `{}`},
			{"DELETE", notePath + "/files/2", ""},
			{"GET", "/files/1/stt", ""},
			{"POST", "/files/1/stt", ""},
			{"GET", "/files/1/ocr", ""},
			{"POST", "/files/1/ocr", ""},
			{"GET", "/devices", ""},
			{"GET", "/system/stats", ""},
			{"POST", "/backup/trigger", ""},
			{"POST", "/maintenance/reindex", ""},
			{"GET", "/ingest/token", ""},
		} {
			code, body := do(tc.method, tc.path, tc.body, token)
			if code == 0 {
				t.Fatalf("%s %s: no response", tc.method, tc.path)
			}
			if code == http.StatusNotFound && strings.TrimSpace(string(body)) == "404 page not found" {
				t.Fatalf("%s %s: mux pattern not registered (bare 404)", tc.method, tc.path)
			}
		}

		// Delete + logout round out the dispatcher branches (last: logout
		// revokes the token).
		expect("DELETE", notePath, "", token, http.StatusNoContent)
		expect("POST", "/logout", "", token, http.StatusNoContent)
	})
}

// TestCovauthServerStartWithAllClients exercises Start's conditional
// job-registration branches: embedder (+VSS when available), title/auto-tag/
// subtask generators, and the media + backup services.
func TestCovauthServerStartWithAllClients(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("BACKUP_ENCRYPTION_KEY", "abababababababababababababababababababababababababababababababab")
	t.Setenv("MEDIA_S3_COVAUTH_ACCESS_KEY_ID", "key-id")
	t.Setenv("MEDIA_S3_COVAUTH_SECRET_ACCESS_KEY", "secret")
	config.Get().Media.CacheDir = t.TempDir()
	config.Get().Media.Endpoints = []config.MediaEndpointConfig{
		{ID: "covauth", Bucket: "bucket", Endpoint: "https://s3.example.com"},
	}

	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	stub := covauthStubLLM{}
	covauthRunServer(t, func(addr string) *Server {
		s := New(d, addr, stub, stub, stub, stub, stub, stub)
		if s.mediaService == nil || s.backupService == nil {
			t.Fatal("media and backup services must be configured for this test")
		}
		return s
	}, func(baseURL string) {
		resp, err := http.Get(baseURL + "/health")
		if err != nil {
			t.Fatalf("GET /health: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /health: status = %d", resp.StatusCode)
		}
	})

	// The conditional job definitions must have been registered.
	for _, want := range []string{"generate_title", "generate_auto_tags", "generate_subtasks", "encrypted_backup", "retention_purge", "repair_replicas", "cleanup_expired_uploads"} {
		var n int
		if err := d.QueryRow(`SELECT COUNT(*) FROM job_definitions WHERE name = ?`, want).Scan(&n); err != nil {
			t.Fatalf("count job definition %q: %v", want, err)
		}
		if n == 0 {
			t.Errorf("job definition %q was not registered", want)
		}
	}
	var cleanupSchedule string
	if err := d.QueryRow(`SELECT schedule FROM job_definitions WHERE plugin_id = '_system' AND name = 'cleanup_expired_uploads'`).Scan(&cleanupSchedule); err != nil {
		t.Fatalf("load cleanup schedule: %v", err)
	}
	if cleanupSchedule != "@every 1h" {
		t.Errorf("cleanup schedule = %q, want @every 1h", cleanupSchedule)
	}
	if d.VSSAvailable() {
		for _, want := range []string{"vss_index", "sync_ocr_embedding", "sync_stt_embedding"} {
			var n int
			if err := d.QueryRow(`SELECT COUNT(*) FROM job_definitions WHERE name = ?`, want).Scan(&n); err != nil {
				t.Fatalf("count job definition %q: %v", want, err)
			}
			if n == 0 {
				t.Errorf("VSS job definition %q was not registered", want)
			}
		}
	} else {
		t.Log("VSS unavailable in this environment; skipping vss_* job assertions")
	}
}

// TestCovauthServerStartMCPDisabled still serves the rest of the app when
// the MCP endpoint is disabled (handleMCP answers 404).
func TestCovauthServerStartMCPDisabled(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().MCP.Disabled = true

	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	covauthRunServer(t, func(addr string) *Server {
		s := New(d, addr, nil, nil, nil, nil, nil, nil)
		if s.mcpTunnel != nil {
			t.Fatal("tunnel must be off when MCP is disabled")
		}
		return s
	}, func(baseURL string) {
		req, err := http.NewRequest(http.MethodPost, baseURL+"/mcp", nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /mcp: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("POST /mcp while disabled: status = %d, want 404", resp.StatusCode)
		}
	})
}

// TestCovauthServerStartWithTunnel covers Start's outbound-tunnel branch:
// with proxy_url configured the tunnel client runs alongside the HTTP
// server and shuts down with the context. The proxy address refuses
// connections (port 1), so the client sits in its reconnect backoff — the
// HTTP server must stay fully functional regardless.
func TestCovauthServerStartWithTunnel(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("MCP_TUNNEL_TOKEN", "covauth-tunnel-token")
	config.Get().MCP.ProxyURL = "ws://127.0.0.1:1/tunnel" // refused instantly

	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	covauthRunServer(t, func(addr string) *Server {
		s := New(d, addr, nil, nil, nil, nil, nil, nil)
		if s.mcpTunnel == nil {
			t.Fatal("tunnel must be configured for this test")
		}
		return s
	}, func(baseURL string) {
		resp, err := http.Get(baseURL + "/health")
		if err != nil {
			t.Fatalf("GET /health with tunnel running: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /health: status = %d", resp.StatusCode)
		}
	})
}

// covauthWriteSelfSignedCert writes a throwaway ECDSA self-signed
// certificate + key PEM pair for the TLS start test.
func covauthWriteSelfSignedCert(t *testing.T, dir string) (certFile, keyFile string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certFile, keyFile
}

// TestCovauthServerStartTLS covers Start's HTTPS branch: with cert + key
// configured the server serves TLS and listenerURL reports https.
func TestCovauthServerStartTLS(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	dir := t.TempDir()
	certFile, keyFile := covauthWriteSelfSignedCert(t, dir)
	config.Get().Server.TLSCertFile = certFile
	config.Get().Server.TLSKeyFile = keyFile

	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	covauthRunServer(t, func(addr string) *Server {
		s := New(d, addr, nil, nil, nil, nil, nil, nil)
		if !s.cfg.TLSEnabled() {
			t.Fatal("TLS must be enabled for this test")
		}
		return s
	}, func(baseURL string) {
		// baseURL is http:// from the helper; the server actually speaks TLS.
		client := &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test cert
		}}
		resp, err := client.Get("https://" + strings.TrimPrefix(baseURL, "http://") + "/health")
		if err != nil {
			t.Fatalf("GET https /health: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET https /health: status = %d", resp.StatusCode)
		}
		// HSTS is set on TLS deployments.
		if h := resp.Header.Get("Strict-Transport-Security"); h == "" {
			t.Fatal("TLS deployment must set Strict-Transport-Security")
		}
	})
}
