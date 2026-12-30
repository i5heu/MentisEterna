package media

// Coverage tests for cache.go: round trip, missing entries, and the
// error paths of Put/Delete.

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCovmediaCachePathFor(t *testing.T) {
	c := Cache{Root: "/root"}
	const hash = "6ca13d52ca70c883e0f0bb101e425a89e8624de51db2d2392593af6a84118090"
	want := filepath.Join("/root", "42-"+hash+".enc")
	if got := c.PathFor(42, hash); got != want {
		t.Errorf("PathFor = %q, want %q", got, want)
	}
}

// Regression (security L-10): the ciphertext hash comes from a DB column, so
// a hostile/restored database could store "../../..." and escape the cache
// root on read/delete. Non-conforming values must be neutralized.
func TestCovmediaCachePathForNeutralizesTraversal(t *testing.T) {
	root := t.TempDir()
	c := Cache{Root: root}
	for _, evil := range []string{"../../etc/passwd", "..\\..\\x", "/abs/path", "abc123", ""} {
		got := c.PathFor(7, evil)
		if !strings.HasPrefix(got, root+string(os.PathSeparator)) {
			t.Errorf("PathFor(7, %q) = %q escapes the cache root", evil, got)
		}
		if strings.Contains(got, "..") {
			t.Errorf("PathFor(7, %q) = %q still contains traversal segments", evil, got)
		}
	}
}

func TestCovmediaCachePutOpenDeleteRoundTrip(t *testing.T) {
	// Nested root: Put must create the directory chain.
	root := filepath.Join(t.TempDir(), "nested", "cache")
	c := Cache{Root: root}

	if err := c.Put(7, "sha256hex", strings.NewReader("encrypted bytes")); err != nil {
		t.Fatalf("Put: %v", err)
	}

	f, err := c.Open(7, "sha256hex")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "encrypted bytes" {
		t.Errorf("read %q, want %q", data, "encrypted bytes")
	}

	// Overwriting the same key replaces the content (atomic rename).
	if err := c.Put(7, "sha256hex", strings.NewReader("second version")); err != nil {
		t.Fatalf("Put (overwrite): %v", err)
	}
	f, err = c.Open(7, "sha256hex")
	if err != nil {
		t.Fatalf("Open after overwrite: %v", err)
	}
	data, _ = io.ReadAll(f)
	_ = f.Close()
	if string(data) != "second version" {
		t.Errorf("after overwrite read %q", data)
	}

	// Delete removes it; deleting again is not an error.
	if err := c.Delete(7, "sha256hex"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := c.Open(7, "sha256hex"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Open after delete: err = %v, want os.ErrNotExist", err)
	}
	if err := c.Delete(7, "sha256hex"); err != nil {
		t.Errorf("Delete of missing entry must not error, got %v", err)
	}
}

func TestCovmediaCacheOpenMissing(t *testing.T) {
	c := Cache{Root: t.TempDir()}
	if _, err := c.Open(1, "nope"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v, want os.ErrNotExist", err)
	}
}

func TestCovmediaCachePutReaderError(t *testing.T) {
	c := Cache{Root: filepath.Join(t.TempDir(), "cache")}
	err := c.Put(1, "sha", &covmediaErrReader{err: errors.New("source exploded")})
	if err == nil || !strings.Contains(err.Error(), "write temp") {
		t.Errorf("err = %v, want 'write temp'", err)
	}
	// The temp file must have been cleaned up.
	entries, _ := os.ReadDir(c.Root)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "tmp-") {
			t.Errorf("temp file %s left behind after failed Put", e.Name())
		}
	}
}

func TestCovmediaCachePutUncreatableRoot(t *testing.T) {
	// Root under a regular file: MkdirAll fails with ENOTDIR.
	dir := t.TempDir()
	filePath := filepath.Join(dir, "afile")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := Cache{Root: filepath.Join(filePath, "sub")}
	err := c.Put(1, "sha", strings.NewReader("data"))
	if err == nil || !strings.Contains(err.Error(), "create cache dir") {
		t.Errorf("err = %v, want 'create cache dir'", err)
	}
}
