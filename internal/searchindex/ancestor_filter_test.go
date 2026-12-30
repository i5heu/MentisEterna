package searchindex

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
)

// Regression tests for the ancestor-title privacy filter: a high_private
// ancestor's title must be omittable from a public child's document text
// (it would otherwise egress via the child's embedding when the endpoint is
// remote). A nil filter preserves the historical behavior.

// privateAncestorFilter mimics the server task's filter: exclude ancestors
// whose notes row is flagged high_private.
func privateAncestorFilter(t *testing.T, d *db.DB) AncestorFilter {
	t.Helper()
	return func(ancestorID int64) (bool, error) {
		var private int
		err := d.QueryRow(`SELECT high_private FROM notes WHERE id = ?`, ancestorID).Scan(&private)
		if err != nil {
			return false, err
		}
		return private != 0, nil
	}
}

func TestLoadDocumentContextFilteredOmitsPrivateAncestorTitles(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	root := insertNote(t, d, "Root", nil)
	parent := insertNote(t, d, "SecretParentTitle", &root)
	child := insertNote(t, d, "Child", &parent)
	if _, err := d.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, parent); err != nil {
		t.Fatalf("flag parent: %v", err)
	}
	insertUpdate(t, d, child, "child body", "")

	// Unfiltered (local endpoint behavior): the full chain is present.
	doc, err := LoadDocumentContextFiltered(ctx, d.DB, child, nil)
	if err != nil {
		t.Fatalf("load unfiltered: %v", err)
	}
	if got := doc.SearchPathText(); !strings.Contains(got, "SecretParentTitle") {
		t.Fatalf("unfiltered path = %q, want the parent title present", got)
	}

	// Filtered (remote endpoint behavior): the private ancestor's title is
	// omitted, the walk continues above it, and the note's own title stays.
	doc, err = LoadDocumentContextFiltered(ctx, d.DB, child, privateAncestorFilter(t, d))
	if err != nil {
		t.Fatalf("load filtered: %v", err)
	}
	got := doc.SearchPathText()
	if strings.Contains(got, "SecretParentTitle") {
		t.Fatalf("filtered path = %q, private ancestor title must be absent", got)
	}
	if !strings.Contains(got, "Root") || !strings.Contains(got, "Child") {
		t.Fatalf("filtered path = %q, want Root and Child present", got)
	}
	// The embedded document text (what BuildChunks feeds the embedder) must
	// not carry the private title either.
	for _, c := range BuildChunks(doc) {
		if strings.Contains(c.Text, "SecretParentTitle") {
			t.Fatalf("chunk %q carries the private ancestor title", c.Text)
		}
	}
}

// The note's own title is never filtered by the ancestor filter — callers
// guard the note itself separately.
func TestLoadDocumentContextFilteredNeverFiltersOwnTitle(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	parent := insertNote(t, d, "Parent", nil)
	child := insertNote(t, d, "OwnTitle", &parent)

	excludeAll := func(ancestorID int64) (bool, error) { return true, nil }
	doc, err := LoadDocumentContextFiltered(ctx, d.DB, child, excludeAll)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if doc.Title != "OwnTitle" {
		t.Fatalf("doc.Title = %q, want OwnTitle", doc.Title)
	}
	got := doc.SearchPathText()
	if !strings.Contains(got, "OwnTitle") {
		t.Fatalf("path = %q, the note's own title must survive the ancestor filter", got)
	}
	if strings.Contains(got, "Parent") {
		t.Fatalf("path = %q, the excluded ancestor must be absent", got)
	}
}

// A filter error aborts the load (fail closed): no document is produced.
func TestLoadDocumentContextFilteredFilterErrorAborts(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	parent := insertNote(t, d, "Parent", nil)
	child := insertNote(t, d, "Child", &parent)

	wantErr := errors.New("privacy check failed")
	failing := func(ancestorID int64) (bool, error) { return false, wantErr }
	if _, err := LoadDocumentContextFiltered(ctx, d.DB, child, failing); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want the filter error", err)
	}
}

// LoadDocumentContext (nil filter) is byte-identical in behavior to the
// filtered variant with nil — the existing callers are unaffected.
func TestLoadDocumentContextMatchesFilteredNil(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	root := insertNote(t, d, "Root", nil)
	child := insertNote(t, d, "Child", &root)
	insertUpdate(t, d, child, "body text", "")

	plain, err := LoadDocumentContext(ctx, d.DB, child)
	if err != nil {
		t.Fatalf("LoadDocumentContext: %v", err)
	}
	filtered, err := LoadDocumentContextFiltered(ctx, d.DB, child, nil)
	if err != nil {
		t.Fatalf("LoadDocumentContextFiltered: %v", err)
	}
	if plain.Title != filtered.Title || plain.Body != filtered.Body ||
		strings.Join(plain.PathSegments, "|") != strings.Join(filtered.PathSegments, "|") ||
		strings.Join(plain.Tags, "|") != strings.Join(filtered.Tags, "|") {
		t.Fatalf("nil-filter mismatch: plain=%+v filtered=%+v", plain, filtered)
	}
}
