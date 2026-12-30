package server

// Regression test for the tunnel-token stdout leak (auth residual, fix 7):
// the auto-generated MCP tunnel token must not be printed by default; it is
// stored in the DB secrets table and printed only on explicit opt-in.

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

// captureStdout runs fn with os.Stdout redirected to a pipe and returns
// everything fn printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()

	done := make(chan string)
	go func() {
		out, _ := io.ReadAll(r)
		done <- string(out)
	}()

	fn()

	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	os.Stdout = old
	out := <-done
	if err := r.Close(); err != nil {
		t.Fatalf("close pipe reader: %v", err)
	}
	return out
}

func TestTunnelTokenNotPrintedByDefault(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("MENTIS_PRINT_TUNNEL_TOKEN", "")

	s := newTestServer(t)
	var token string
	out := captureStdout(t, func() {
		var err error
		token, _, err = s.resolveMCPTunnelToken()
		if err != nil {
			t.Fatalf("resolveMCPTunnelToken: %v", err)
		}
	})
	if token == "" {
		t.Fatal("expected a generated token")
	}
	if strings.Contains(out, token) {
		t.Fatalf("tunnel token printed to stdout by default: %q", out)
	}
	// It must still be persisted for the operator to retrieve deliberately.
	stored, err := s.db.GetSecret(mcpTunnelTokenKey)
	if err != nil || stored != token {
		t.Fatalf("stored secret = %q, %v; want the generated token", stored, err)
	}
}

func TestTunnelTokenPrintedOnExplicitOptIn(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	t.Setenv("MENTIS_PRINT_TUNNEL_TOKEN", "1")

	s := newTestServer(t)
	var token string
	out := captureStdout(t, func() {
		var err error
		token, _, err = s.resolveMCPTunnelToken()
		if err != nil {
			t.Fatalf("resolveMCPTunnelToken: %v", err)
		}
	})
	if token == "" {
		t.Fatal("expected a generated token")
	}
	if !strings.Contains(out, token) {
		t.Fatalf("opt-in print missing the token: %q", out)
	}
}
