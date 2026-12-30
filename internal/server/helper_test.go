package server

import (
	"path/filepath"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := New(d, ":0", nil, nil, nil, nil, nil, nil)
	// M-5/M-6: existing device-channel tests use hardcoded device ids that
	// are not key fingerprints. Bypass PoP for these tests; tests specific
	// to PoP verification must set s.liveHub.testDisableDeviceHelloPoP = false.
	// liveHub is nil when New() returned early on a config error.
	if s.liveHub != nil {
		s.liveHub.testDisableDeviceHelloPoP = true
	}
	return s
}

func mustServerConfig(t *testing.T, addr string) serverConfig {
	t.Helper()
	cfg, err := loadServerConfig(addr)
	if err != nil {
		t.Fatalf("load server config: %v", err)
	}
	return cfg
}

func createTestSession(t *testing.T, s *Server) string {
	t.Helper()
	if err := s.db.SetAdminPassword("testpass"); err != nil {
		t.Fatalf("set admin password: %v", err)
	}
	token, _, err := s.db.CreateSession("admin")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return token
}

func TestNewServerJobWorkersDefault(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	s := newTestServer(t)
	if got := s.jobManager.WorkerCount(); got != 10 {
		t.Fatalf("WorkerCount() = %d, want 10", got)
	}
}

func TestNewServerJobWorkersFromEnv(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Jobs.Workers = 6
	s := newTestServer(t)
	if got := s.jobManager.WorkerCount(); got != 6 {
		t.Fatalf("WorkerCount() = %d, want 6", got)
	}
}

// newTestServer uses the configured fast-lane count; the default (3)
// must reach the manager alongside the normal pool.
func TestNewServerJobFastWorkersDefault(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	s := newTestServer(t)
	if got := s.jobManager.FastWorkerCount(); got != 3 {
		t.Fatalf("FastWorkerCount() = %d, want 3", got)
	}
	config.Get().Jobs.FastWorkers = 5
	s2 := newTestServer(t)
	if got := s2.jobManager.FastWorkerCount(); got != 5 {
		t.Fatalf("FastWorkerCount() = %d, want 5", got)
	}
}

func TestRecipeCategoryWorkerCountDefault(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	s := newTestServer(t)
	if got := s.recipeCategoryWorkerCount(); got != 10 {
		t.Fatalf("recipeCategoryWorkerCount() = %d, want 10", got)
	}
}

func TestRecipeCategoryWorkerCountFromEnv(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Recipe.CategoryWorkers = 4
	s := newTestServer(t)
	if got := s.recipeCategoryWorkerCount(); got != 4 {
		t.Fatalf("recipeCategoryWorkerCount() = %d, want 4", got)
	}
}
