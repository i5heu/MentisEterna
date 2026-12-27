package server

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
)

// initAdminPassword guards its startup invariants with log.Fatalf, which
// exits the process — untestable in-process. These tests re-exec the test
// binary as a helper process (the standard subprocess pattern); under
// `go test -coverprofile` the child inherits GOCOVERDIR, so its coverage
// merges into the parent's profile.

// TestCovauthInitAdminPasswordFatalHelper is the child-process entry point.
// It runs ONLY when COVAUTH_FATAL_SCENARIO is set; the parent test drives it.
func TestCovauthInitAdminPasswordFatalHelper(t *testing.T) {
	scenario := os.Getenv("COVAUTH_FATAL_SCENARIO")
	if scenario == "" {
		t.Skip("helper process entry point; driven by TestCovauthInitAdminPasswordFatal")
	}
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	switch scenario {
	case "closed-db":
		// HasAdminPassword fails -> log.Fatalf("auth: check admin password").
		if err := d.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
		initAdminPassword(d)
	case "set-fails":
		// SetAdminPassword fails -> log.Fatalf("auth: set admin password").
		if _, err := d.Exec(`CREATE TRIGGER covauth_fail_auth BEFORE INSERT ON auth
			BEGIN SELECT RAISE(ABORT, 'covauth: auth insert refused'); END`); err != nil {
			t.Fatalf("create trigger: %v", err)
		}
		initAdminPassword(d)
	default:
		t.Fatalf("unknown scenario %q", scenario)
	}
	// Any Fatalf above exits the process; reaching here means it did not fire.
	os.Exit(0)
}

func TestCovauthInitAdminPasswordFatal(t *testing.T) {
	for _, tc := range []struct {
		scenario  string
		wantInLog string
	}{
		{"closed-db", "auth: check admin password"},
		{"set-fails", "auth: set admin password"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run", "^TestCovauthInitAdminPasswordFatalHelper$")
			cmd.Env = append(os.Environ(), "COVAUTH_FATAL_SCENARIO="+tc.scenario)
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("helper must exit non-zero via log.Fatalf, err=%v output=%s", err, out)
			}
			if exitErr.ExitCode() != 1 {
				t.Fatalf("helper exit code = %d, want 1 (log.Fatalf)", exitErr.ExitCode())
			}
			if !strings.Contains(string(out), tc.wantInLog) {
				t.Fatalf("helper log must contain %q, got: %s", tc.wantInLog, out)
			}
		})
	}
}
