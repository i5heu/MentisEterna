package db

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCovDBNeedsVecTableRecreate(t *testing.T) {
	cases := []struct {
		name       string
		tableSQL   string
		columnName string
		dim        int
		want       bool
	}{
		{"empty", "", "embedding", 2560, true},
		{"plain table", "CREATE TABLE vss_notes (id INTEGER)", "body_embedding", 2560, true},
		{
			"correct schema",
			"CREATE VIRTUAL TABLE vss_notes USING vec0(body_embedding float[2560] distance_metric=cosine)",
			"body_embedding", 2560, false,
		},
		{
			"wrong dimension",
			"CREATE VIRTUAL TABLE vss_notes USING vec0(body_embedding float[128] distance_metric=cosine)",
			"body_embedding", 2560, true,
		},
		{
			"wrong metric",
			"CREATE VIRTUAL TABLE vss_notes USING vec0(body_embedding float[2560] distance_metric=L2)",
			"body_embedding", 2560, true,
		},
		{
			"wrong column name",
			"CREATE VIRTUAL TABLE vss_notes USING vec0(other float[2560] distance_metric=cosine)",
			"body_embedding", 2560, true,
		},
		{
			"legacy vss module",
			"CREATE VIRTUAL TABLE vss_notes USING vss(body_embedding float[2560] distance_metric=cosine)",
			"body_embedding", 2560, true,
		},
		{
			"case and whitespace insensitive",
			"CREATE VIRTUAL TABLE vss_note_search USING vec0(\n\t\tembedding   float[2560]   distance_metric=cosine\n\t)",
			"embedding", 2560, false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := needsVecTableRecreate(tc.tableSQL, tc.columnName, tc.dim); got != tc.want {
				t.Errorf("needsVecTableRecreate(%q, %q, %d) = %v, want %v",
					tc.tableSQL, tc.columnName, tc.dim, got, tc.want)
			}
		})
	}
}

func TestCovDBNormalizeSQL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"  CREATE   TABLE\n\tx  ", "create table x"},
		{"Already Lower", "already lower"},
		{"a\tb\nc", "a b c"},
	}
	for _, tc := range cases {
		if got := normalizeSQL(tc.in); got != tc.want {
			t.Errorf("normalizeSQL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCovDBZeroVectorJSON(t *testing.T) {
	cases := []struct {
		dim  int
		want string
	}{
		{0, "[]"},
		{1, "[0]"},
		{3, "[0,0,0]"},
	}
	for _, tc := range cases {
		if got := zeroVectorJSON(tc.dim); got != tc.want {
			t.Errorf("zeroVectorJSON(%d) = %q, want %q", tc.dim, got, tc.want)
		}
	}
	// The real embedding dimension produces a parseable JSON array of the
	// right length.
	got := zeroVectorJSON(2560)
	if len(got) != len("[")+2560*1+2559*1+len("]") {
		t.Errorf("zeroVectorJSON(2560) has unexpected length %d", len(got))
	}
}

func TestCovDBHasVecExtension(t *testing.T) {
	// Empty directory: no extension.
	dir := t.TempDir()
	if hasVecExtension(dir) {
		t.Error("expected no vec extension in empty dir")
	}
	// Each recognized filename is detected.
	for _, name := range []string{"vec0.so", "vec0.dylib", "vec0.dll", "vec0"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fake"), 0o600); err != nil {
			t.Fatalf("write fake extension: %v", err)
		}
		if !hasVecExtension(dir) {
			t.Errorf("expected %s to be detected", name)
		}
	}
	// An unrelated file is not an extension.
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "other.so"), []byte("fake"), 0o600); err != nil {
		t.Fatalf("write other file: %v", err)
	}
	if hasVecExtension(dir2) {
		t.Error("unrelated .so must not count as the vec extension")
	}
}

func TestCovDBFindExtPath(t *testing.T) {
	p := findExtPath()
	if p == "" {
		t.Fatal("findExtPath returned empty path")
	}
	if !hasVecExtension(p) {
		// The fallback "lib" relative to the package dir legitimately has no
		// extension when the repo's lib/ is absent — skip rather than fail.
		t.Skipf("no vec extension found at %q (repo lib/ absent?)", p)
	}
}

// TestCovDBFindExtPathFallback walks up from a directory outside the repo
// where no lib/ with a vec extension exists, exercising the root-break and
// final fallback return. The working directory is restored before the test
// ends (parallel tests only run after sequential ones, so the brief Chdir
// cannot race them).
func TestCovDBFindExtPathFallback(t *testing.T) {
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	defer func() { _ = os.Chdir(orig) }()

	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	if got := findExtPath(); got != "lib" {
		t.Errorf("findExtPath() = %q, want fallback %q", got, "lib")
	}
}

// TestCovDBFindExtPathGetwdError exercises the os.Getwd failure branch by
// deleting the current working directory out from under the process.
func TestCovDBFindExtPathGetwdError(t *testing.T) {
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	defer func() { _ = os.Chdir(orig) }()

	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Chdir(sub); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("removeall: %v", err)
	}
	if _, err := os.Getwd(); err == nil {
		t.Skip("os.Getwd still succeeds on a deleted CWD in this environment")
	}
	if got := findExtPath(); got != "lib" {
		t.Errorf("findExtPath() = %q, want fallback %q", got, "lib")
	}
}

func TestCovDBVSSAvailableConsistent(t *testing.T) {
	fileDB := openTestDB(t)
	memDB, err := OpenInMemory()
	if err != nil {
		t.Fatalf("OpenInMemory: %v", err)
	}
	defer func() { _ = memDB.Close() }()

	// Both open paths probe the same extension, so they must agree.
	if fileDB.VSSAvailable() != memDB.VSSAvailable() {
		t.Errorf("VSSAvailable mismatch: file=%v memory=%v",
			fileDB.VSSAvailable(), memDB.VSSAvailable())
	}
}

func TestCovDBTableColumnsInvalidName(t *testing.T) {
	d := openTestDB(t)
	// An unbalanced paren makes the PRAGMA statement unprepareable,
	// exercising the query-error branch.
	if _, err := d.tableColumns("notes)"); err == nil {
		t.Error("expected error for malformed table name")
	}
}
