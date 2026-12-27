package plugintest

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestMain merges the negative-subprocess coverprofile into the parent's
// -test.coverprofile after the test run.
//
// Why this exists: the harness's rejection branches report through
// t.Errorf/t.Fatalf, so they can only execute in a process whose test run is
// allowed to fail — the subprocess spawned by TestCovptNegativeHarness. Go's
// coverage counters are per-process, so without a merge those branches would
// never appear in `go test -coverprofile` output. The subprocess writes its
// own profile (same instrumented binary, same source positions); after
// m.Run() returns — at which point the testing framework has already written
// the parent's profile file — TestMain unions the subprocess blocks into it.
// The `go test` driver copies that file to the -coverprofile destination
// after the binary exits, so the merged coverage is what `go tool cover`
// reads. Without a -test.coverprofile argument (plain `go test`) this is a
// no-op and the subprocess still runs for its behavioral assertions.
func TestMain(m *testing.M) {
	if os.Getenv(covptSubEnv) == "1" {
		// Subprocess role: just run the scenarios; the parent inspects the
		// exit code and output.
		os.Exit(m.Run())
	}
	code := m.Run()
	if code == 0 && covptSubProfilePath != "" {
		if parent := covptCoverProfileArg(); parent != "" {
			if err := covptMergeCoverProfiles(parent, covptSubProfilePath); err != nil {
				fmt.Fprintf(os.Stderr, "covpt: warning: coverage merge failed: %v\n", err)
			}
		}
		_ = os.Remove(covptSubProfilePath)
	}
	os.Exit(code)
}

// covptCoverProfileArg extracts the -test.coverprofile value from the test
// binary's arguments, accepting both "-flag=value" and "-flag value" forms.
// Returns "" when the run does not collect a coverage profile.
func covptCoverProfileArg() string {
	args := os.Args
	for i, a := range args {
		if a == "-test.coverprofile" && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(a, "-test.coverprofile=") {
			return strings.TrimPrefix(a, "-test.coverprofile=")
		}
	}
	return ""
}

// covptMergeCoverProfiles unions the coverage blocks of srcPath into the
// profile at dstPath (both in Go's text coverprofile format). A block counts
// as covered when either profile covered it (max semantics, exact for the
// default "set" mode; conservative for "count" mode). Blocks present in only
// one profile are preserved, and zero-count blocks are kept so uncovered
// statements remain visible to `go tool cover`.
func covptMergeCoverProfiles(dstPath, srcPath string) error {
	parse := func(path string) (string, map[string]int64, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", nil, err
		}
		lines := strings.Split(string(b), "\n")
		if len(lines) == 0 || !strings.HasPrefix(lines[0], "mode:") {
			return "", nil, fmt.Errorf("%s: missing mode header", path)
		}
		blocks := make(map[string]int64)
		for _, ln := range lines[1:] {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				continue
			}
			fields := strings.Fields(ln)
			if len(fields) != 3 {
				return "", nil, fmt.Errorf("%s: malformed profile line %q", path, ln)
			}
			key := fields[0] + " " + fields[1]
			var count int64
			if _, err := fmt.Sscanf(fields[2], "%d", &count); err != nil {
				return "", nil, fmt.Errorf("%s: bad count in line %q", path, ln)
			}
			if _, ok := blocks[key]; !ok || blocks[key] < count {
				blocks[key] = count
			}
		}
		return lines[0], blocks, nil
	}

	mode, dst, err := parse(dstPath)
	if err != nil {
		return fmt.Errorf("parse destination profile: %w", err)
	}
	_, src, err := parse(srcPath)
	if err != nil {
		return fmt.Errorf("parse source profile: %w", err)
	}
	for key, count := range src {
		if dst[key] < count {
			dst[key] = count
		}
	}

	var sb strings.Builder
	sb.WriteString(mode)
	sb.WriteString("\n")
	for key, count := range dst {
		fmt.Fprintf(&sb, "%s %d\n", key, count)
	}
	return os.WriteFile(dstPath, []byte(sb.String()), 0o644)
}
