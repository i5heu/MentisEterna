package db

import (
	"os"
	"path/filepath"
	"testing"
)

// Tests for the vec0 discovery restriction (audit finding: findExtPath walked
// ancestor directories up to the filesystem root, letting any parent directory
// choose which native binary the server loaded). Discovery is now limited to
// the CWD's lib/ subdir and the executable's directory lib/ subdir.

// covvecWriteFakeExt writes a stand-in extension file into dir/lib.
func covvecWriteFakeExt(t *testing.T, dir string) string {
	t.Helper()
	lib := filepath.Join(dir, "lib")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatalf("mkdir lib: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lib, "vec0.so"), []byte("fake-vec0"), 0o600); err != nil {
		t.Fatalf("write fake vec0.so: %v", err)
	}
	return lib
}

func TestFindExtPathFromDiscoveryPolicy(t *testing.T) {
	cases := map[string]struct {
		// setup builds the directory layout and returns (cwd, cwdOK, exeDir).
		setup func(t *testing.T) (cwd string, cwdOK bool, exeDir string)
		want  func(t *testing.T, cwd, exeDir string) string
	}{
		// The audit vector: a lib/vec0.so in a PARENT of the CWD must not be
		// discovered — the old ancestor walk loaded exactly this.
		"parent directory lib is not loaded": {
			setup: func(t *testing.T) (string, bool, string) {
				parent := t.TempDir()
				covvecWriteFakeExt(t, parent)
				child := filepath.Join(parent, "child")
				if err := os.Mkdir(child, 0o755); err != nil {
					t.Fatal(err)
				}
				return child, true, ""
			},
			want: func(t *testing.T, cwd, exeDir string) string { return "lib" },
		},
		// The CWD's own lib/ subdir is a legitimate discovery location.
		"cwd lib subdir is found": {
			setup: func(t *testing.T) (string, bool, string) {
				cwd := t.TempDir()
				covvecWriteFakeExt(t, cwd)
				return cwd, true, ""
			},
			want: func(t *testing.T, cwd, exeDir string) string {
				return filepath.Join(cwd, "lib")
			},
		},
		// The executable's directory lib/ subdir is the second legitimate
		// location (e.g. an installed layout with lib/ next to the binary).
		"executable dir lib subdir is found": {
			setup: func(t *testing.T) (string, bool, string) {
				cwd := t.TempDir() // empty: no cwd/lib
				exeDir := t.TempDir()
				covvecWriteFakeExt(t, exeDir)
				return cwd, true, exeDir
			},
			want: func(t *testing.T, cwd, exeDir string) string {
				return filepath.Join(exeDir, "lib")
			},
		},
		// CWD wins over the executable directory when both have one.
		"cwd lib wins over executable dir lib": {
			setup: func(t *testing.T) (string, bool, string) {
				cwd := t.TempDir()
				covvecWriteFakeExt(t, cwd)
				exeDir := t.TempDir()
				covvecWriteFakeExt(t, exeDir)
				return cwd, true, exeDir
			},
			want: func(t *testing.T, cwd, exeDir string) string {
				return filepath.Join(cwd, "lib")
			},
		},
		// No extension anywhere keeps the graceful relative fallback, which
		// makes the load fail and openAndMigrate fall back to no-VSS.
		"no extension anywhere falls back": {
			setup: func(t *testing.T) (string, bool, string) {
				return t.TempDir(), true, t.TempDir()
			},
			want: func(t *testing.T, cwd, exeDir string) string { return "lib" },
		},
		// An os.Getwd failure skips the CWD candidate instead of aborting.
		"getwd failure still checks executable dir": {
			setup: func(t *testing.T) (string, bool, string) {
				exeDir := t.TempDir()
				covvecWriteFakeExt(t, exeDir)
				return "", false, exeDir
			},
			want: func(t *testing.T, cwd, exeDir string) string {
				return filepath.Join(exeDir, "lib")
			},
		},
		"getwd failure with no executable dir falls back": {
			setup: func(t *testing.T) (string, bool, string) {
				return "", false, ""
			},
			want: func(t *testing.T, cwd, exeDir string) string { return "lib" },
		},
	}
	for name, tc := range cases {
		// Map iteration order is randomized on purpose: each case builds its
		// own directory layout and shares no state with the others.
		t.Run(name, func(t *testing.T) {
			cwd, cwdOK, exeDir := tc.setup(t)
			if got := findExtPathFrom(cwd, cwdOK, exeDir); got != tc.want(t, cwd, exeDir) {
				t.Errorf("findExtPathFrom() = %q, want %q", got, tc.want(t, cwd, exeDir))
			}
		})
	}
}
