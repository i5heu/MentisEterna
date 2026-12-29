package server

import (
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
)

// Reachability note (Go 1.24+): crypto/rand.Read never returns an error — it
// crashes the process irrecoverably on failure (runtime.fatal). That makes
// the error branches after rand.Read in generateWebAuthnToken,
// generateTokenHex, handleWebAuthnLoginBegin (via protocol.CreateChallenge)
// and resolveMCPTunnelToken (via generateTokenHex) unreachable dead code;
// no test can execute them. generatePassword is different: it calls
// rand.Int(rand.Reader, max), and rand.Int reads the passed reader directly
// and DOES return its error — so its error branch (and initAdminPassword's
// "auth: generate password" error return) is reachable by overriding
// crypto/rand.Reader.
//
// The override happens in a re-execed helper process so the package global
// is never disturbed for other tests in the main binary (coverage merges
// via GOCOVERDIR under `go test -coverprofile`).

// covauthFailReader fails every read.
type covauthFailReader struct{}

func (covauthFailReader) Read([]byte) (int, error) { return 0, errors.New("covauth: rand failure") }

// TestCovauthRandFailureHelper is the child-process entry point. It runs
// only when COVAUTH_RAND_SCENARIO is set.
func TestCovauthRandFailureHelper(t *testing.T) {
	scenario := os.Getenv("COVAUTH_RAND_SCENARIO")
	if scenario == "" {
		t.Skip("helper process entry point; driven by the covauth rand-failure tests")
	}

	var d *db.DB
	if scenario == "init-admin-generate" {
		var err error
		d, err = db.Open(filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		defer func() { _ = d.Close() }()
	}

	// Break the entropy source. rand.Int (used by generatePassword) reads
	// this reader directly and propagates its error.
	rand.Reader = covauthFailReader{}

	switch scenario {
	case "password":
		if _, err := generatePassword(16); err == nil {
			t.Fatal("generatePassword with failing rand must error")
		}
	case "init-admin-generate":
		err := initAdminPassword(d)
		if err == nil || !strings.Contains(err.Error(), "auth: generate password") {
			t.Fatalf("initAdminPassword error = %v, want password generation error", err)
		}
	default:
		t.Fatalf("unknown scenario %q", scenario)
	}
}

// covauthRunRandScenario re-execs the test binary for one scenario and
// returns the combined output plus the exit error (nil when exit code 0).
func covauthRunRandScenario(t *testing.T, scenario string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run", "^TestCovauthRandFailureHelper$")
	cmd.Env = append(os.Environ(), "COVAUTH_RAND_SCENARIO="+scenario)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestCovauthGeneratePasswordRandFailure(t *testing.T) {
	out, err := covauthRunRandScenario(t, "password")
	if err != nil {
		t.Fatalf("helper scenario failed: %v\n%s", err, out)
	}
}

// TestCovauthInitAdminPasswordGenerateReturnsError pins entropy-failure
// propagation without terminating the test process.
func TestCovauthInitAdminPasswordGenerateReturnsError(t *testing.T) {
	out, err := covauthRunRandScenario(t, "init-admin-generate")
	if err != nil {
		t.Fatalf("helper scenario failed: %v\n%s", err, out)
	}
}
