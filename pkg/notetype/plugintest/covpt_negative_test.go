package plugintest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// Negative tests for the harness: they verify the battery actually REJECTS
// broken plugins (empty IDs, unregistered plugins, duplicate IDs, failing
// schema/config/view implementations, invalid manifests, ...).
//
// The harness reports rejections through t.Errorf/t.Fatalf, so these
// scenarios cannot run in a passing test process. Instead the parent test
// re-executes its own test binary with COVPT_HARNESS_SUBPROCESS=1; the
// subprocess runs the scenarios (and fails, as intended), the parent asserts
// on the exit code and the rejection messages, and — when the parent run
// collects coverage — the subprocess's coverprofile is merged into the
// parent's by TestMain (covpt_main_test.go) so the rejection branches count
// toward the package coverage.

const covptSubEnv = "COVPT_HARNESS_SUBPROCESS"

// covptSubProfilePath is set by the parent side of TestCovptNegativeHarness
// when the subprocess wrote its own coverprofile; TestMain merges it into
// the parent's -test.coverprofile after m.Run() returns.
var covptSubProfilePath string

// TestCovptNegativeHarness is the entry point for both roles: in the
// subprocess (env set) it runs the rejection scenarios; in the parent it
// spawns the subprocess and asserts the harness rejected every bad plugin.
func TestCovptNegativeHarness(t *testing.T) {
	if os.Getenv(covptSubEnv) == "1" {
		covptRunNegativeScenarios(t)
		return
	}
	covptAssertNegativeSubprocess(t)
}

// covptRunNegativeScenarios runs every rejection scenario. Each scenario is
// expected to FAIL the subtest — that is the behavior under test.
func covptRunNegativeScenarios(t *testing.T) {
	t.Run("empty_id", func(t *testing.T) {
		// Unregistered plugin with an empty ID: Run and Quick must both
		// reject it (ID_NotEmpty + Registry branches of each).
		p := &covptMinimalPlugin{id: ""}
		Run(t, p, TestData{})
		Quick(t, p)
	})

	t.Run("registry_instance_mismatch", func(t *testing.T) {
		// Registered, but the registry entry is a different instance.
		p := covptNewFakePlugin("covptmismatch")
		covptRegisterPlugin(t, p)
		notetype.Registry[p.ID()] = covptNewFakePlugin("covptmismatch")
		Run(t, p, TestData{})
	})

	t.Run("quick_registry_instance_mismatch", func(t *testing.T) {
		p := covptNewFakePlugin("covptquickmismatch")
		covptRegisterPlugin(t, p)
		notetype.Registry[p.ID()] = covptNewFakePlugin("covptquickmismatch")
		Quick(t, p)
	})

	t.Run("duplicate_id", func(t *testing.T) {
		// A registry entry whose key differs from the plugin under test but
		// whose plugin reports the same ID.
		p1 := covptNewFakePlugin("covptdup")
		covptRegisterPlugin(t, p1)
		notetype.Registry["covptdup_imposter_key"] = &covptMinimalPlugin{id: "covptdup"}
		covptUnregister(t, "covptdup_imposter_key")
		Run(t, p1, TestData{})
	})

	t.Run("init_schema_always_fails", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadschema")
		p.initSchemaErr = errors.New("covpt schema boom")
		covptRegisterPlugin(t, p)
		// Covers the InitSchema error branches of InitSchema_Idempotent,
		// InitSchema_AfterNotesTable, Config_RoundTrip and View_Builder.
		Run(t, p, TestData{ValidPayload: covptValidPayload})
		// Covers the DB helper's InitSchema branch.
		DB(t, p)
	})

	t.Run("init_schema_second_call_fails", func(t *testing.T) {
		p := covptNewFakePlugin("covptflaky")
		p.initSchemaFailOnCall = 2
		covptRegisterPlugin(t, p)
		Run(t, p, TestData{})
	})

	t.Run("cron_jobs_invalid", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadcron")
		p.cronJobs = []notetype.CronJob{{Name: "", Schedule: "", Task: nil}}
		covptRegisterPlugin(t, p)
		Run(t, p, TestData{})
	})

	t.Run("manifest_fields_invalid", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadmanifest1")
		p.manifest.ID = "covpt_some_other_id"
		p.manifest.Label = ""
		p.manifest.DefaultConfig = json.RawMessage(`{"unterminated":`)
		p.manifest.Editor = notetype.EditorMeta{Mode: "bogus"}
		p.manifest.Viewer = notetype.ViewerMeta{Mode: "bogus"}
		covptRegisterPlugin(t, p)
		Run(t, p, TestData{})
	})

	t.Run("manifest_schema_mode_and_empty_actions", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadmanifest2")
		p.manifest.Editor = notetype.EditorMeta{Mode: "schema"} // no Schema
		p.manifest.Actions = nil
		p.manifest.HasActions = true
		covptRegisterPlugin(t, p)
		Run(t, p, TestData{})
	})

	t.Run("manifest_action_fields_invalid", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadmanifest3")
		p.manifest.HasActions = false
		p.manifest.Actions = []notetype.ActionMeta{
			{ID: "", Label: "", RefreshStrategy: "bogus", ParamsSchema: json.RawMessage(`{invalid`)},
		}
		covptRegisterPlugin(t, p)
		Run(t, p, TestData{})
	})

	t.Run("config_validate_rejects_valid_payload", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadvalidate")
		p.validateErr = errors.New("covpt validate boom")
		covptRegisterPlugin(t, p)
		Run(t, p, TestData{ValidPayload: covptValidPayload})
	})

	t.Run("config_save_fails", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadsave")
		p.saveErr = errors.New("covpt save boom")
		covptRegisterPlugin(t, p)
		// Covers both the Config_RoundTrip save branch (with rollback) and
		// the View_Builder save-config-first branch (with rollback).
		Run(t, p, TestData{ValidPayload: covptValidPayload})
	})

	t.Run("config_load_fails", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadload")
		p.loadErr = errors.New("covpt load boom")
		covptRegisterPlugin(t, p)
		Run(t, p, TestData{ValidPayload: covptValidPayload})
	})

	t.Run("config_loaded_payload_invalid", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadloaded")
		p.loadOverride = json.RawMessage(`{"wrong":true}`)
		covptRegisterPlugin(t, p)
		Run(t, p, TestData{ValidPayload: covptValidPayload})
	})

	t.Run("view_build_fails", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadview")
		p.viewErr = errors.New("covpt view boom")
		covptRegisterPlugin(t, p)
		Run(t, p, TestData{})
	})

	t.Run("view_not_json_serializable", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadviewjson")
		p.view = map[string]any{"bad": func() {}}
		covptRegisterPlugin(t, p)
		Run(t, p, TestData{})
	})

	t.Run("quick_manifest_invalid", func(t *testing.T) {
		p := &covptMinimalPlugin{id: "covptquickbad", manifest: notetype.Manifest{
			ID:    "covpt_other",
			Label: "",
		}}
		covptRegisterPlugin(t, p)
		Quick(t, p)
	})

	t.Run("create_note_insert_fails", func(t *testing.T) {
		p := covptNewFakePlugin("covptbadinsert")
		d := DB(t, p)
		// Closing the handle makes the INSERT fail inside CreateNote.
		if err := d.Close(); err != nil {
			t.Logf("close before CreateNote: %v", err)
		}
		CreateNote(t, d, "ghost", p)
	})
}

// covptExpectedFailureSignatures lists the harness rejection messages the
// subprocess output must contain — one per rejection branch under test.
var covptExpectedFailureSignatures = []string{
	"ID() returned empty string",
	"not found in registry",
	"registry entry is not the same plugin instance",
	"two plugins share ID",
	"first InitSchema: covpt schema boom",
	"second InitSchema: covpt",
	"InitSchema after notes table: covpt",
	"has empty Name",
	"has empty Schedule",
	"has nil Task",
	`Manifest ID "covpt_some_other_id" != plugin ID "covptbadmanifest1"`,
	"Manifest Label is empty",
	"DefaultConfig is not valid JSON",
	"Editor.Mode is invalid",
	"Viewer.Mode is invalid",
	"Editor.Mode is 'schema' but Editor.Schema is empty",
	"HasActions is true but Actions list is empty",
	"HasActions is false but Actions list is non-empty",
	"has empty ID",
	"has empty Label",
	"has invalid RefreshStrategy",
	"ParamsSchema is not valid JSON",
	"ValidateConfig: covpt validate boom",
	"SaveConfig: covpt save boom",
	"LoadConfig: covpt load boom",
	"loaded config fails ValidateConfig",
	"InitSchema for covptbadschema",
	"save valid config: covpt save boom",
	"BuildView: covpt view boom",
	"non-JSON-serializable",
	"insert note:",
	"InitSchema: covpt schema boom",
}

// covptAssertNegativeSubprocess re-executes the test binary running only
// TestCovptNegativeHarness with the subprocess env var set, then asserts the
// subprocess failed (exit 1) and printed every expected rejection message.
func covptAssertNegativeSubprocess(t *testing.T) {
	args := []string{"-test.run=^TestCovptNegativeHarness$"}
	subProfile := ""
	if covptCoverProfileArg() != "" {
		// The parent run collects coverage: have the subprocess write its
		// own profile so TestMain can merge the rejection branches in.
		subProfile = filepath.Join(os.TempDir(), fmt.Sprintf("covpt_negative_%d.out", os.Getpid()))
		args = append(args, "-test.coverprofile="+subProfile)
	}

	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), covptSubEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("negative subprocess unexpectedly passed — the harness failed to reject broken plugins; output:\n%s", out)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Skipf("cannot re-execute test binary in this environment: %v", err)
	}
	if subProfile != "" {
		covptSubProfilePath = subProfile // merged by TestMain after m.Run()
	}
	if code := exitErr.ExitCode(); code != 1 {
		t.Fatalf("negative subprocess exit code = %d, want 1; output:\n%s", code, out)
	}
	for _, sig := range covptExpectedFailureSignatures {
		if !strings.Contains(string(out), sig) {
			t.Errorf("negative subprocess output missing expected harness rejection %q", sig)
		}
	}
	t.Logf("harness rejected all %d expected failure signatures", len(covptExpectedFailureSignatures))
}
