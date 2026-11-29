package searchindex

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/llm"
)

// embeddingDim matches the dimension the vec0 virtual tables are created
// with by internal/db migrations (2560) — the mock embedder must stay in
// sync with it, like internal/server's mockEmbedder.
const mockEmbeddingDim = 2560

// errMockEmbedding is the sentinel injected by mockEmbedder.fail.
var errMockEmbedding = errors.New("mock embedder failure")

// mockEmbedder is a deterministic llm.Embedder for tests: vectors are
// derived from the text (identical texts -> identical vectors), every call is
// recorded, and failure/dimension can be injected. It mirrors
// internal/server's mockEmbedder without importing that package.
type mockEmbedder struct {
	dim  int // vector dimension to return; 0 -> mockEmbeddingDim
	fail bool
	err  error // custom failure; nil -> errMockEmbedding

	mu    sync.Mutex
	calls []string
}

// compile-time interface check
var _ llm.Embedder = (*mockEmbedder)(nil)

func (m *mockEmbedder) GenerateEmbedding(text string) ([]float64, error) {
	m.mu.Lock()
	m.calls = append(m.calls, text)
	m.mu.Unlock()

	if m.fail {
		if m.err != nil {
			return nil, m.err
		}
		return nil, errMockEmbedding
	}
	dim := m.dim
	if dim == 0 {
		dim = mockEmbeddingDim
	}
	vec := make([]float64, dim)
	// FNV-1a hash of the text, mixed with the dimension index, mapped to
	// [-1, 1) — deterministic, different texts -> different vectors.
	var h uint64 = 14695981039346656037
	for _, b := range text {
		h ^= uint64(b)
		h *= 1099511628211
	}
	for d := 0; d < dim; d++ {
		h ^= uint64(d) * 2654435761
		h *= 1099511628211
		vec[d] = float64(int64(h>>1))/float64(1<<62) - 1.0
	}
	return vec, nil
}

// recordedCalls returns every text passed to GenerateEmbedding so tests can
// assert exactly which chunks were embedded.
func (m *mockEmbedder) recordedCalls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls...)
}

// setEmbeddingBudget overrides llm.MaxEmbeddingChars (the var the chunker
// reads) for the duration of the test and restores it afterwards.
func setEmbeddingBudget(t *testing.T, budget int) {
	t.Helper()
	orig := llm.MaxEmbeddingChars
	llm.MaxEmbeddingChars = func() int { return budget }
	t.Cleanup(func() { llm.MaxEmbeddingChars = orig })
}

// openTestDB opens a real SQLite database on a temp file, per the repo
// convention for DB tests.
func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// insertNote inserts a note (nil parent = root) and returns its id.
func insertNote(t *testing.T, d *db.DB, title string, parentID *int64) int64 {
	t.Helper()
	var parent any // nil -> SQL NULL
	if parentID != nil {
		parent = *parentID
	}
	res, err := d.Exec(`INSERT INTO notes (title, parent_id) VALUES (?, ?)`, title, parent)
	if err != nil {
		t.Fatalf("insert note %q: %v", title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("note id: %v", err)
	}
	return id
}

// insertUpdate appends a body revision to a note. createdAt may be "" to use
// the column default.
func insertUpdate(t *testing.T, d *db.DB, noteID int64, body, createdAt string) {
	t.Helper()
	var (
		res sql.Result
		err error
	)
	if createdAt == "" {
		res, err = d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, body)
	} else {
		res, err = d.Exec(`INSERT INTO updates (note_id, body, created_at) VALUES (?, ?, ?)`, noteID, body, createdAt)
	}
	if err != nil {
		t.Fatalf("insert update for note %d: %v", noteID, err)
	}
	_ = res
}

// ensureTag returns the id of the named tag, creating it if needed (tags.name
// is unique, so tests can attach one tag via several refs).
func ensureTag(t *testing.T, d *db.DB, name string) int64 {
	t.Helper()
	if _, err := d.Exec(`INSERT OR IGNORE INTO tags (name) VALUES (?)`, name); err != nil {
		t.Fatalf("insert tag %q: %v", name, err)
	}
	var id int64
	if err := d.QueryRow(`SELECT id FROM tags WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatalf("select tag %q: %v", name, err)
	}
	return id
}

// addNoteTag attaches a tag to a note through the manual (tags_refs) or auto
// (auto_tags_refs) table.
func addNoteTag(t *testing.T, d *db.DB, noteID int64, name string, auto bool) {
	t.Helper()
	tagID := ensureTag(t, d, name)
	var (
		res sql.Result
		err error
	)
	if auto {
		res, err = d.Exec(`INSERT INTO auto_tags_refs (note_id, tag_id) VALUES (?, ?)`, noteID, tagID)
	} else {
		res, err = d.Exec(`INSERT INTO tags_refs (note_id, tag_id) VALUES (?, ?)`, noteID, tagID)
	}
	if err != nil {
		t.Fatalf("attach tag %q to note %d: %v", name, noteID, err)
	}
	_ = res
}

// chunkRow mirrors one note_search_chunks row.
type chunkRow struct {
	Field   string
	Ordinal int
	Text    string
}

// readChunks returns a note's stored chunks in insertion (id) order.
func readChunks(t *testing.T, d *db.DB, noteID int64) []chunkRow {
	t.Helper()
	rows, err := d.Query(`SELECT field, ordinal, content FROM note_search_chunks WHERE note_id = ? ORDER BY id`, noteID)
	if err != nil {
		t.Fatalf("query chunks for note %d: %v", noteID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []chunkRow
	for rows.Next() {
		var r chunkRow
		if err := rows.Scan(&r.Field, &r.Ordinal, &r.Text); err != nil {
			t.Fatalf("scan chunk: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate chunks: %v", err)
	}
	return out
}

// vectorRowCount counts the vec rows whose rowid points at one of the note's
// chunks (i.e. vectors actually belonging to the note).
func vectorRowCount(t *testing.T, d *db.DB, noteID int64) int {
	t.Helper()
	var n int
	if err := d.QueryRow(
		`SELECT COUNT(*) FROM vss_note_search WHERE rowid IN (SELECT id FROM note_search_chunks WHERE note_id = ?)`,
		noteID,
	).Scan(&n); err != nil {
		t.Fatalf("count vectors for note %d: %v", noteID, err)
	}
	return n
}

// orphanVectorCount counts vectors whose rowid points at no chunk at all —
// must stay 0 whenever indexing works correctly.
func orphanVectorCount(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	if err := d.QueryRow(
		`SELECT COUNT(*) FROM vss_note_search WHERE rowid NOT IN (SELECT id FROM note_search_chunks)`,
	).Scan(&n); err != nil {
		t.Fatalf("count orphan vectors: %v", err)
	}
	return n
}

// buildChildNote creates a Root -> Parent -> Child chain and returns the ids
// (root, parent, child).
func buildChildNote(t *testing.T, d *db.DB) (int64, int64, int64) {
	t.Helper()
	root := insertNote(t, d, "Root", nil)
	parent := insertNote(t, d, "Parent", &root)
	child := insertNote(t, d, "Child", &parent)
	return root, parent, child
}

// --- pure helpers: DisplayPath / SearchPathText ---

func TestDisplayPath(t *testing.T) {
	cases := map[string]struct {
		segments []string
		want     string
	}{
		// no segments -> empty display path, not "Untitled"
		"nil segments": {segments: nil, want: ""},
		// single root-level note shows just its title
		"single segment": {segments: []string{"Recipes"}, want: "Recipes"},
		// nested notes join with ':' per the display convention
		"multiple segments": {segments: []string{"Recipes", "Pasta", "Carbonara"}, want: "Recipes:Pasta:Carbonara"},
		// empty strings are joined verbatim (no special casing)
		"empty segment preserved": {segments: []string{"", "Child"}, want: ":Child"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := DisplayPath(tc.segments); got != tc.want {
				t.Errorf("DisplayPath(%q) = %q, want %q", tc.segments, got, tc.want)
			}
			// the Document method must delegate to the same function
			doc := Document{PathSegments: tc.segments}
			if got := doc.DisplayPath(); got != tc.want {
				t.Errorf("Document.DisplayPath() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSearchPathText(t *testing.T) {
	cases := map[string]struct {
		segments []string
		want     string
	}{
		// no segments -> empty search text
		"nil segments": {segments: nil, want: ""},
		// single segment passes through
		"single segment": {segments: []string{"Recipes"}, want: "Recipes"},
		// the searchable form joins with ' / ' (what BuildChunks indexes)
		"multiple segments": {segments: []string{"Recipes", "Pasta", "Carbonara"}, want: "Recipes / Pasta / Carbonara"},
		// empty strings are joined verbatim (no special casing)
		"empty segment preserved": {segments: []string{"", "Child"}, want: " / Child"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := SearchPathText(tc.segments); got != tc.want {
				t.Errorf("SearchPathText(%q) = %q, want %q", tc.segments, got, tc.want)
			}
			// the Document method must delegate to the same function
			doc := Document{PathSegments: tc.segments}
			if got := doc.SearchPathText(); got != tc.want {
				t.Errorf("Document.SearchPathText() = %q, want %q", got, tc.want)
			}
		})
	}
}

// --- pure helpers: paragraph splitting ---

func TestSplitParagraphs(t *testing.T) {
	cases := map[string]struct {
		in   string
		want []string
	}{
		// an empty body produces zero paragraphs (non-nil empty slice)
		"empty body": {in: "", want: []string{}},
		// whitespace-only body has no content paragraphs
		"whitespace only": {in: "   \n\n  \t ", want: []string{}},
		// a single line with no blank line is one paragraph
		"single line": {in: "One", want: []string{"One"}},
		// a single newline is NOT a paragraph break — only blank lines are
		"single newline stays one paragraph": {in: "One\nTwo", want: []string{"One\nTwo"}},
		// a blank line splits two paragraphs
		"double newline splits": {in: "One\n\nTwo", want: []string{"One", "Two"}},
		// Windows line endings normalize to blank-line splits
		"crlf normalized": {in: "One\r\n\r\nTwo", want: []string{"One", "Two"}},
		// lone CR also normalizes (to \n) but does not split paragraphs
		"lone cr stays inside paragraph": {in: "One\rTwo", want: []string{"One\nTwo"}},
		// runs of 3+ newlines leave empty parts that are dropped
		"triple newline drops empties": {in: "One\n\n\nTwo", want: []string{"One", "Two"}},
		// each paragraph is trimmed
		"paragraphs trimmed": {in: "  One  \n\n  Two  ", want: []string{"One", "Two"}},
		// leading/trailing blank lines produce empty parts that are dropped
		"border breaks dropped": {in: "\n\nOne\n\n", want: []string{"One"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := splitParagraphs(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("splitParagraphs(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

// --- pure helpers: tag cleaning ---

func TestCleanTags(t *testing.T) {
	cases := map[string]struct {
		in   []string
		want []string
	}{
		// nil input yields an empty (non-nil) slice, not nil
		"nil": {in: nil, want: []string{}},
		// each tag is trimmed in place
		"trims each tag": {in: []string{" go ", "keep"}, want: []string{"go", "keep"}},
		// empty tags are dropped, not joined into the chunk text
		"drops empties": {in: []string{"", "   ", "go"}, want: []string{"go"}},
		// exact duplicates (after trimming) collapse to the first occurrence
		"dedups exact matches": {in: []string{"go", "go", "go "}, want: []string{"go"}},
		// dedup is case-SENSITIVE here (unlike tags.NormalizeNames, which
		// lowercases first) — actual behavior of this package
		"case sensitive dedup": {in: []string{"Go", "go"}, want: []string{"Go", "go"}},
		// relative order of survivors is preserved
		"order preserved": {in: []string{"c", "a", "b"}, want: []string{"c", "a", "b"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := cleanTags(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("cleanTags(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

// --- pure helpers: embedding-budget chunking ---

func TestSplitLongTextForEmbedding(t *testing.T) {
	cases := map[string]struct {
		budget int
		in     string
		want   []string
	}{
		// empty input returns nil (nothing to embed)
		"empty": {budget: 10, in: "", want: nil},
		// whitespace-only input trims down to nothing and returns nil
		"whitespace only": {budget: 10, in: "   ", want: nil},
		// short text comes back as one trimmed chunk
		"short text single chunk": {budget: 100, in: "  hello world  ", want: []string{"hello world"}},
		// text exactly at the budget is NOT split
		"exactly at budget": {budget: 10, in: "0123456789", want: []string{"0123456789"}},
		// one rune over budget, no spaces: hard split at the budget
		"one over budget no spaces": {budget: 10, in: "01234567890", want: []string{"0123456789", "0"}},
		// far over budget, no spaces: consecutive budget-sized chunks + tail
		"no spaces hard split": {budget: 10, in: strings.Repeat("x", 25), want: []string{strings.Repeat("x", 10), strings.Repeat("x", 10), "xxxxx"}},
		// a space in the second half of the window is the preferred split
		"prefers space in second half": {budget: 10, in: "aaaaa bb cccccccc", want: []string{"aaaaa bb", "cccccccc"}},
		// with no space in the second half, the split is hard and the
		// first-half space stays inside the chunk
		"hard split keeps first half intact": {budget: 10, in: "ab cd" + strings.Repeat("x", 16), want: []string{"ab cdxxxxx", strings.Repeat("x", 10), "x"}},
		// a space exactly at the window edge is used as the split
		"space at window edge": {budget: 10, in: "aaaaaaaaa bb", want: []string{"aaaaaaaaa", "bb"}},
		// trailing whitespace is trimmed before the budget check
		"trailing whitespace trimmed": {budget: 10, in: "aaaaa bbbbb ", want: []string{"aaaaa", "bbbbb"}},
		// the budget counts RUNES, not bytes: ü is one rune / two bytes
		"multi byte runes count once": {budget: 10, in: strings.Repeat("ü", 12), want: []string{strings.Repeat("ü", 10), strings.Repeat("ü", 2)}},
		// emoji (astral plane) also count one rune each
		"emoji count once": {budget: 10, in: strings.Repeat("🙂", 11), want: []string{strings.Repeat("🙂", 10), "🙂"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setEmbeddingBudget(t, tc.budget)
			got := splitLongTextForEmbedding(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("splitLongTextForEmbedding(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestSplitLongTextDegenerateBudget verifies that a non-positive embedding
// budget (config.Load now clamps it, but the chunker must not trust its
// caller) degrades to a single whole-text chunk instead of panicking on
// the capacity division.
func TestSplitLongTextDegenerateBudget(t *testing.T) {
	text := strings.Repeat("word ", 30)
	for name, budget := range map[string]int{
		"zero budget":     0,
		"negative budget": -7,
	} {
		t.Run(name, func(t *testing.T) {
			setEmbeddingBudget(t, budget)
			got := splitLongTextForEmbedding(text)
			if len(got) != 1 || got[0] != strings.TrimSpace(text) {
				t.Errorf("budget %d: got %q, want single whole-text chunk", budget, got)
			}
		})
	}
}

// TestSplitLongTextForEmbeddingInvariants checks the properties that must
// hold for ANY input and budget: every chunk is non-empty, no chunk exceeds
// the rune budget, and no textual content is lost or invented — dropping
// boundary whitespace is allowed, losing letters is not.
func TestSplitLongTextForEmbeddingInvariants(t *testing.T) {
	// stripWS removes every whitespace rune; chunking may drop boundary
	// spaces but must never drop or invent non-whitespace content.
	stripWS := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, s)
	}

	texts := []string{
		strings.Repeat("word ", 40),              // many short words
		strings.Repeat("word", 40),               // no whitespace at all (hard splits)
		"a  b\nc\td " + strings.Repeat("e ", 30), // messy whitespace + words
		strings.Repeat("ß", 41),                  // multi-byte runes
		strings.Repeat("héllo ", 17),             // accented words
	}
	for _, budget := range []int{7, 16, 33, 128} {
		setEmbeddingBudget(t, budget)
		for _, text := range texts {
			got := splitLongTextForEmbedding(text)
			for i, chunk := range got {
				// chunks are never empty (empty ones are dropped instead)
				if chunk == "" {
					t.Errorf("budget %d: chunk %d of %q is empty", budget, i, text)
				}
				// the whole point of the budget: every chunk fits the window
				if n := utf8.RuneCountInString(chunk); n > budget {
					t.Errorf("budget %d: chunk %d has %d runes (>%d): %q", budget, i, n, budget, chunk)
				}
			}
			// no content loss: concatenating all chunks yields exactly the
			// original text modulo dropped whitespace
			if joined := stripWS(strings.Join(got, "")); joined != stripWS(text) {
				t.Errorf("budget %d: chunks of %q lost/gained content: %q", budget, text, joined)
			}
		}
	}
}

// --- pure helpers: BuildChunks ---

func TestBuildChunks(t *testing.T) {
	cases := map[string]struct {
		doc  Document
		want []Chunk
	}{
		// a fully empty document yields zero chunks (non-nil empty slice)
		"empty document": {doc: Document{}, want: []Chunk{}},
		// the title is trimmed before indexing
		"title only": {
			doc:  Document{Title: "  Title  "},
			want: []Chunk{{Field: ChunkFieldTitle, Ordinal: 0, Text: "Title"}},
		},
		// a root note's path is just its own title, which duplicates the
		// title chunk — dropped (case-insensitively) to avoid double-indexing
		"root path equals title is dropped": {
			doc:  Document{Title: "Recipes", PathSegments: []string{"recipes"}},
			want: []Chunk{{Field: ChunkFieldTitle, Ordinal: 0, Text: "Recipes"}},
		},
		// deeper paths never equal the title and are indexed
		"multi segment path indexed": {
			doc: Document{Title: "Soup", PathSegments: []string{"Recipes", "Soup"}},
			want: []Chunk{
				{Field: ChunkFieldTitle, Ordinal: 0, Text: "Soup"},
				{Field: ChunkFieldPath, Ordinal: 0, Text: "Recipes / Soup"},
			},
		},
		// with no title the path chunk is still produced
		"path without title": {
			doc:  Document{PathSegments: []string{"Recipes"}},
			want: []Chunk{{Field: ChunkFieldPath, Ordinal: 0, Text: "Recipes"}},
		},
		// tags are cleaned (trimmed, deduped) and joined with single spaces;
		// dedup is case-sensitive here, so Go and go both survive
		"tags cleaned joined case sensitive": {
			doc: Document{Title: "T", Tags: []string{"go", " go ", "", "go", "Go"}},
			want: []Chunk{
				{Field: ChunkFieldTitle, Ordinal: 0, Text: "T"},
				{Field: ChunkFieldTags, Ordinal: 0, Text: "go Go"},
			},
		},
		// body text is trimmed and indexed as one chunk
		"single body paragraph": {
			doc: Document{Title: "T", Body: "  Hello world.  "},
			want: []Chunk{
				{Field: ChunkFieldTitle, Ordinal: 0, Text: "T"},
				{Field: ChunkFieldBody, Ordinal: 0, Text: "Hello world."},
			},
		},
		// each paragraph becomes its own chunk with a sequential ordinal
		"paragraphs get sequential ordinals": {
			doc: Document{Body: "One\n\nTwo\n\nThree"},
			want: []Chunk{
				{Field: ChunkFieldBody, Ordinal: 0, Text: "One"},
				{Field: ChunkFieldBody, Ordinal: 1, Text: "Two"},
				{Field: ChunkFieldBody, Ordinal: 2, Text: "Three"},
			},
		},
		// runs of blank lines do not produce empty chunks
		"blank paragraphs skipped": {
			doc: Document{Body: "One\n\n\n\n  \nTwo"},
			want: []Chunk{
				{Field: ChunkFieldBody, Ordinal: 0, Text: "One"},
				{Field: ChunkFieldBody, Ordinal: 1, Text: "Two"},
			},
		},
		// CRLF and lone CR are normalized: paragraph breaks only on blank lines
		"cr lf normalized": {
			doc: Document{Body: "One\r\n\r\nTwo\rThree\r\n\r\nFour"},
			want: []Chunk{
				{Field: ChunkFieldBody, Ordinal: 0, Text: "One"},
				{Field: ChunkFieldBody, Ordinal: 1, Text: "Two\nThree"},
				{Field: ChunkFieldBody, Ordinal: 2, Text: "Four"},
			},
		},
		// a body with no indexable content produces no body chunks
		"whitespace only body": {doc: Document{Body: "   \n\n  \t "}, want: []Chunk{}},
		// every field together: title, path, tags, then body paragraphs
		"full document": {
			doc: Document{
				Title:        "Child",
				PathSegments: []string{"Root", "Parent", "Child"},
				Tags:         []string{"go", "go"},
				Body:         "Para one.\n\nPara two.",
			},
			want: []Chunk{
				{Field: ChunkFieldTitle, Ordinal: 0, Text: "Child"},
				{Field: ChunkFieldPath, Ordinal: 0, Text: "Root / Parent / Child"},
				{Field: ChunkFieldTags, Ordinal: 0, Text: "go"},
				{Field: ChunkFieldBody, Ordinal: 0, Text: "Para one."},
				{Field: ChunkFieldBody, Ordinal: 1, Text: "Para two."},
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := BuildChunks(tc.doc)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("BuildChunks(%+v) = %+v, want %+v", tc.doc, got, tc.want)
			}
		})
	}
}

// TestBuildChunksOrdinalContinuesAcrossSplitChunks verifies body ordinals
// keep counting through both sub-chunks of an oversized paragraph and into
// the following paragraph (ordinals are per sub-chunk, not per paragraph).
func TestBuildChunksOrdinalContinuesAcrossSplitChunks(t *testing.T) {
	setEmbeddingBudget(t, 10)

	doc := Document{Body: "aaaaa bbbbb ccccc ddddd\n\ntail"}
	got := BuildChunks(doc)
	want := []Chunk{
		// the first paragraph exceeds the budget and splits into four chunks
		{Field: ChunkFieldBody, Ordinal: 0, Text: "aaaaa"},
		{Field: ChunkFieldBody, Ordinal: 1, Text: "bbbbb"},
		{Field: ChunkFieldBody, Ordinal: 2, Text: "ccccc"},
		{Field: ChunkFieldBody, Ordinal: 3, Text: "ddddd"},
		// the second paragraph continues the numbering
		{Field: ChunkFieldBody, Ordinal: 4, Text: "tail"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("BuildChunks(%+v) = %+v, want %+v", doc, got, want)
	}
}

// --- DB-backed helpers: LoadPathSegments ---

func TestLoadPathSegments(t *testing.T) {
	t.Run("root note", func(t *testing.T) {
		d := openTestDB(t)
		id := insertNote(t, d, "Root", nil)
		got, err := LoadPathSegments(d.DB, id)
		if err != nil {
			t.Fatalf("LoadPathSegments: %v", err)
		}
		if want := []string{"Root"}; !reflect.DeepEqual(got, want) {
			t.Errorf("segments = %#v, want %#v", got, want)
		}
	})

	t.Run("chain ordered root first", func(t *testing.T) {
		d := openTestDB(t)
		_, parent, child := buildChildNote(t, d)
		got, err := LoadPathSegments(d.DB, child)
		if err != nil {
			t.Fatalf("LoadPathSegments: %v", err)
		}
		if want := []string{"Root", "Parent", "Child"}; !reflect.DeepEqual(got, want) {
			t.Errorf("segments = %#v, want %#v", got, want)
		}
		// the same chain read from the middle note must be the middle slice
		gotParent, err := LoadPathSegments(d.DB, parent)
		if err != nil {
			t.Fatalf("LoadPathSegments(parent): %v", err)
		}
		if want := []string{"Root", "Parent"}; !reflect.DeepEqual(gotParent, want) {
			t.Errorf("parent segments = %#v, want %#v", gotParent, want)
		}
	})

	t.Run("titles trimmed and blank becomes untitled", func(t *testing.T) {
		d := openTestDB(t)
		root := insertNote(t, d, "  Padded  ", nil)
		blank := insertNote(t, d, "   ", &root)
		got, err := LoadPathSegments(d.DB, blank)
		if err != nil {
			t.Fatalf("LoadPathSegments: %v", err)
		}
		if want := []string{"Padded", "Untitled"}; !reflect.DeepEqual(got, want) {
			t.Errorf("segments = %#v, want %#v", got, want)
		}
	})

	t.Run("missing note returns sql.ErrNoRows", func(t *testing.T) {
		d := openTestDB(t)
		_, err := LoadPathSegments(d.DB, 99999)
		if !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("error = %v, want sql.ErrNoRows", err)
		}
	})

	t.Run("parent cycle terminates", func(t *testing.T) {
		// A <-> B cycle: the seen-map guard must stop the walk instead of
		// spinning forever (the test would time out without it).
		d := openTestDB(t)
		a := insertNote(t, d, "A", nil)
		b := insertNote(t, d, "B", &a)
		if _, err := d.Exec(`UPDATE notes SET parent_id = ? WHERE id = ?`, b, a); err != nil {
			t.Fatalf("close the cycle: %v", err)
		}
		got, err := LoadPathSegments(d.DB, b)
		if err != nil {
			t.Fatalf("LoadPathSegments: %v", err)
		}
		if want := []string{"A", "B"}; !reflect.DeepEqual(got, want) {
			t.Errorf("segments = %#v, want %#v", got, want)
		}
	})

	t.Run("cycle above the start still terminates", func(t *testing.T) {
		// C -> B, with B <-> A above it: the walk from C stops when it
		// revisits B, and still returns a sensible root-first chain.
		d := openTestDB(t)
		a := insertNote(t, d, "A", nil)
		b := insertNote(t, d, "B", &a)
		c := insertNote(t, d, "C", &b)
		if _, err := d.Exec(`UPDATE notes SET parent_id = ? WHERE id = ?`, b, a); err != nil {
			t.Fatalf("close the cycle: %v", err)
		}
		got, err := LoadPathSegments(d.DB, c)
		if err != nil {
			t.Fatalf("LoadPathSegments: %v", err)
		}
		if want := []string{"A", "B", "C"}; !reflect.DeepEqual(got, want) {
			t.Errorf("segments = %#v, want %#v", got, want)
		}
	})

	t.Run("chain capped at 1000 segments", func(t *testing.T) {
		// The walk is bounded at 1000 iterations; a deeper chain must
		// truncate instead of hanging.
		d := openTestDB(t)
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		stmt, err := tx.Prepare(`INSERT INTO notes (title, parent_id) VALUES (?, ?)`)
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		defer func() { _ = stmt.Close() }()
		var prev int64
		for i := 1; i <= 1200; i++ {
			res, err := stmt.Exec(fmt.Sprintf("n%04d", i), prevOrNull(prev))
			if err != nil {
				t.Fatalf("insert note %d: %v", i, err)
			}
			prev, err = res.LastInsertId()
			if err != nil {
				t.Fatalf("note id: %v", err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}

		got, err := LoadPathSegments(d.DB, 1200)
		if err != nil {
			t.Fatalf("LoadPathSegments: %v", err)
		}
		if len(got) != 1000 {
			t.Fatalf("segments = %d entries, want the 1000-iteration cap", len(got))
		}
		// the walk covers notes 1200 (self, last) down to 201 (first)
		if got[0] != "n0201" || got[999] != "n1200" {
			t.Errorf("segment bounds = [%q, %q], want [n0201, n1200]", got[0], got[999])
		}
	})
}

// prevOrNull maps 0 to SQL NULL for the root of the deep-chain fixture.
func prevOrNull(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// --- DB-backed helpers: LoadDocument ---

func TestLoadDocument(t *testing.T) {
	t.Run("title and latest body", func(t *testing.T) {
		d := openTestDB(t)
		id := insertNote(t, d, "My Note", nil)
		insertUpdate(t, d, id, "first revision", "")
		insertUpdate(t, d, id, "second revision", "")
		doc, err := LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		if doc.Title != "My Note" {
			t.Errorf("Title = %q, want %q", doc.Title, "My Note")
		}
		if doc.Body != "second revision" {
			t.Errorf("Body = %q, want latest revision", doc.Body)
		}
	})

	t.Run("latest update chosen by id not created_at", func(t *testing.T) {
		// The join picks the newest update by id; a later created_at on an
		// older id must NOT win.
		d := openTestDB(t)
		id := insertNote(t, d, "T", nil)
		insertUpdate(t, d, id, "written later in time", "2030-01-01T00:00:00Z")   // id 1
		insertUpdate(t, d, id, "written earlier in time", "2020-01-01T00:00:00Z") // id 2
		doc, err := LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		if doc.Body != "written earlier in time" {
			t.Errorf("Body = %q, want the highest-id update %q", doc.Body, "written earlier in time")
		}
	})

	t.Run("note without updates has empty body", func(t *testing.T) {
		d := openTestDB(t)
		id := insertNote(t, d, "Empty", nil)
		doc, err := LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		if doc.Body != "" {
			t.Errorf("Body = %q, want empty (LEFT JOIN + COALESCE)", doc.Body)
		}
	})

	t.Run("latest update with empty body", func(t *testing.T) {
		// An explicit empty revision must win as "" (COALESCE only guards NULL)
		d := openTestDB(t)
		id := insertNote(t, d, "T", nil)
		insertUpdate(t, d, id, "old text", "")
		insertUpdate(t, d, id, "", "")
		doc, err := LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		if doc.Body != "" {
			t.Errorf("Body = %q, want empty latest revision", doc.Body)
		}
	})

	t.Run("missing note returns sql.ErrNoRows", func(t *testing.T) {
		d := openTestDB(t)
		_, err := LoadDocument(d.DB, 99999)
		if !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("error = %v, want sql.ErrNoRows", err)
		}
	})

	t.Run("tags are unioned deduped trimmed and sorted", func(t *testing.T) {
		// Manual and auto tag refs are UNIONed: 'go' is attached via both
		// but must appear once. Whitespace-only names drop out. The sort
		// is on the RAW name, so the padded '  zebra' sorts first (space
		// sorts before letters) even though it is returned trimmed.
		d := openTestDB(t)
		id := insertNote(t, d, "Tagged", nil)
		addNoteTag(t, d, id, "go", false)
		addNoteTag(t, d, id, "  zebra", false)
		addNoteTag(t, d, id, "   ", false)
		addNoteTag(t, d, id, "go", true) // same tag via auto refs -> dedup
		addNoteTag(t, d, id, "recipe", true)

		doc, err := LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		want := []string{"zebra", "go", "recipe"}
		if !reflect.DeepEqual(doc.Tags, want) {
			t.Errorf("Tags = %#v, want %#v", doc.Tags, want)
		}
	})

	t.Run("full document with path and tags", func(t *testing.T) {
		d := openTestDB(t)
		_, _, child := buildChildNote(t, d)
		insertUpdate(t, d, child, "Child body", "")
		addNoteTag(t, d, child, "travel", false)

		doc, err := LoadDocument(d.DB, child)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		want := Document{
			NoteID:       child,
			Title:        "Child",
			Body:         "Child body",
			PathSegments: []string{"Root", "Parent", "Child"},
			Tags:         []string{"travel"},
		}
		if !reflect.DeepEqual(doc, want) {
			t.Errorf("doc = %+v, want %+v", doc, want)
		}
	})
}

// --- DB-backed: ReplaceNoteIndex / DeleteNoteIndex (need the vec0 extension) ---

func TestReplaceNoteIndex(t *testing.T) {
	// These tests write to the vec0 virtual table created by the db
	// migrations; without the extension those tables do not exist.
	d := openTestDB(t)
	if !d.VSSAvailable() {
		t.Skip("sqlite-vec extension not available (vec0 missing)")
	}

	t.Run("indexes every chunk field", func(t *testing.T) {
		_, _, child := buildChildNote(t, d)
		insertUpdate(t, d, child, "Body text.", "")
		addNoteTag(t, d, child, "go", false)

		doc, err := LoadDocument(d.DB, child)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}

		embedder := &mockEmbedder{}
		n, err := ReplaceNoteIndex(d.DB, embedder, doc)
		if err != nil {
			t.Fatalf("ReplaceNoteIndex: %v", err)
		}
		// title + path + tags + one body paragraph
		if n != 4 {
			t.Errorf("indexed = %d chunks, want 4", n)
		}

		wantRows := []chunkRow{
			{Field: ChunkFieldTitle, Ordinal: 0, Text: "Child"},
			{Field: ChunkFieldPath, Ordinal: 0, Text: "Root / Parent / Child"},
			{Field: ChunkFieldTags, Ordinal: 0, Text: "go"},
			{Field: ChunkFieldBody, Ordinal: 0, Text: "Body text."},
		}
		if got := readChunks(t, d, child); !reflect.DeepEqual(got, wantRows) {
			t.Errorf("chunks = %+v, want %+v", got, wantRows)
		}

		// every non-empty chunk was embedded exactly once, in chunk order
		wantCalls := []string{"Child", "Root / Parent / Child", "go", "Body text."}
		if got := embedder.recordedCalls(); !reflect.DeepEqual(got, wantCalls) {
			t.Errorf("embedder calls = %q, want %q", got, wantCalls)
		}

		// every chunk row has a matching vector row
		if got := vectorRowCount(t, d, child); got != 4 {
			t.Errorf("vector rows = %d, want 4", got)
		}
		if got := orphanVectorCount(t, d); got != 0 {
			t.Errorf("orphan vectors = %d, want 0", got)
		}
	})

	t.Run("reindex replaces the previous index", func(t *testing.T) {
		id := insertNote(t, d, "Reindex", nil)
		insertUpdate(t, d, id, "one", "")

		embedder := &mockEmbedder{}
		doc, err := LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		if _, err := ReplaceNoteIndex(d.DB, embedder, doc); err != nil {
			t.Fatalf("first ReplaceNoteIndex: %v", err)
		}
		// root note: path equals title, so title + one body chunk
		if got := len(readChunks(t, d, id)); got != 2 {
			t.Fatalf("chunks after first index = %d, want 2", got)
		}

		// grow the note body, then re-index: the old chunks must be gone
		insertUpdate(t, d, id, "one\n\ntwo\n\nthree", "")
		doc, err = LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		n, err := ReplaceNoteIndex(d.DB, embedder, doc)
		if err != nil {
			t.Fatalf("second ReplaceNoteIndex: %v", err)
		}
		if n != 4 {
			t.Errorf("indexed = %d, want 4 (title + 3 paragraphs)", n)
		}
		wantRows := []chunkRow{
			{Field: ChunkFieldTitle, Ordinal: 0, Text: "Reindex"},
			{Field: ChunkFieldBody, Ordinal: 0, Text: "one"},
			{Field: ChunkFieldBody, Ordinal: 1, Text: "two"},
			{Field: ChunkFieldBody, Ordinal: 2, Text: "three"},
		}
		if got := readChunks(t, d, id); !reflect.DeepEqual(got, wantRows) {
			t.Errorf("chunks = %+v, want %+v", got, wantRows)
		}
		if got := vectorRowCount(t, d, id); got != 4 {
			t.Errorf("vector rows = %d, want 4 (no stale vectors)", got)
		}
		if got := orphanVectorCount(t, d); got != 0 {
			t.Errorf("orphan vectors = %d, want 0", got)
		}
	})

	t.Run("empty document clears the index", func(t *testing.T) {
		id := insertNote(t, d, "Vanishing", nil)
		insertUpdate(t, d, id, "some body", "")

		doc, err := LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		if _, err := ReplaceNoteIndex(d.DB, &mockEmbedder{}, doc); err != nil {
			t.Fatalf("initial ReplaceNoteIndex: %v", err)
		}
		if got := len(readChunks(t, d, id)); got != 2 {
			t.Fatalf("chunks before clear = %d, want 2", got)
		}

		// a document with no indexable text indexes nothing — which must
		// also wipe the previous index (delete-then-insert semantics)
		n, err := ReplaceNoteIndex(d.DB, &mockEmbedder{}, Document{NoteID: id})
		if err != nil {
			t.Fatalf("ReplaceNoteIndex with empty doc: %v", err)
		}
		if n != 0 {
			t.Errorf("indexed = %d, want 0", n)
		}
		if got := readChunks(t, d, id); len(got) != 0 {
			t.Errorf("chunks after clear = %+v, want none", got)
		}
		if got := vectorRowCount(t, d, id); got != 0 {
			t.Errorf("vector rows after clear = %d, want 0", got)
		}
		if got := orphanVectorCount(t, d); got != 0 {
			t.Errorf("orphan vectors = %d, want 0", got)
		}
	})

	t.Run("embedder failure keeps the previous index", func(t *testing.T) {
		id := insertNote(t, d, "Keeper", nil)
		insertUpdate(t, d, id, "body", "")

		doc, err := LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		if _, err := ReplaceNoteIndex(d.DB, &mockEmbedder{}, doc); err != nil {
			t.Fatalf("initial ReplaceNoteIndex: %v", err)
		}
		before := readChunks(t, d, id)

		// embeddings are generated BEFORE the transaction, so a failing
		// embedder must abort without touching the stored index
		_, err = ReplaceNoteIndex(d.DB, &mockEmbedder{fail: true}, doc)
		if !errors.Is(err, errMockEmbedding) {
			t.Fatalf("error = %v, want wrapped errMockEmbedding", err)
		}
		if got := readChunks(t, d, id); !reflect.DeepEqual(got, before) {
			t.Errorf("chunks changed after failed index: %+v, want %+v", got, before)
		}
		if got := vectorRowCount(t, d, id); got != len(before) {
			t.Errorf("vector rows = %d, want %d (previous index intact)", got, len(before))
		}
	})

	t.Run("vector insert failure rolls back the chunks", func(t *testing.T) {
		// A wrong-dimension vector fails at the vec0 INSERT: the whole
		// transaction must roll back so no chunk rows linger without
		// vectors.
		id := insertNote(t, d, "Rolled", nil)
		insertUpdate(t, d, id, "body", "")

		doc, err := LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		_, err = ReplaceNoteIndex(d.DB, &mockEmbedder{dim: mockEmbeddingDim - 1}, doc)
		if err == nil {
			t.Fatal("expected dimension-mismatch error")
		}
		if got := readChunks(t, d, id); len(got) != 0 {
			t.Errorf("chunks after failed insert = %+v, want none (rollback)", got)
		}
		if got := vectorRowCount(t, d, id); got != 0 {
			t.Errorf("vector rows after failed insert = %d, want 0", got)
		}
		if got := orphanVectorCount(t, d); got != 0 {
			t.Errorf("orphan vectors = %d, want 0", got)
		}
	})
}

func TestDeleteNoteIndex(t *testing.T) {
	// Deletion also touches the vec0 virtual table (vectors are deleted by
	// chunk id), so it needs the extension like indexing does.
	d := openTestDB(t)
	if !d.VSSAvailable() {
		t.Skip("sqlite-vec extension not available (vec0 missing)")
	}

	t.Run("removes chunks and vectors", func(t *testing.T) {
		_, _, child := buildChildNote(t, d)
		insertUpdate(t, d, child, "Body text.", "")
		addNoteTag(t, d, child, "go", false)

		doc, err := LoadDocument(d.DB, child)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		if _, err := ReplaceNoteIndex(d.DB, &mockEmbedder{}, doc); err != nil {
			t.Fatalf("ReplaceNoteIndex: %v", err)
		}
		if got := len(readChunks(t, d, child)); got != 4 {
			t.Fatalf("chunks before delete = %d, want 4", got)
		}

		if err := DeleteNoteIndex(d.DB, child); err != nil {
			t.Fatalf("DeleteNoteIndex: %v", err)
		}
		if got := readChunks(t, d, child); len(got) != 0 {
			t.Errorf("chunks after delete = %+v, want none", got)
		}
		if got := vectorRowCount(t, d, child); got != 0 {
			t.Errorf("vector rows after delete = %d, want 0", got)
		}
		if got := orphanVectorCount(t, d); got != 0 {
			t.Errorf("orphan vectors = %d, want 0", got)
		}
	})

	t.Run("never indexed note is a no-op", func(t *testing.T) {
		id := insertNote(t, d, "Never Indexed", nil)
		if err := DeleteNoteIndex(d.DB, id); err != nil {
			t.Errorf("DeleteNoteIndex on unindexed note = %v, want nil", err)
		}
		if got := readChunks(t, d, id); len(got) != 0 {
			t.Errorf("chunks = %+v, want none", got)
		}
	})

	t.Run("delete is idempotent", func(t *testing.T) {
		id := insertNote(t, d, "Twice", nil)
		insertUpdate(t, d, id, "body", "")
		doc, err := LoadDocument(d.DB, id)
		if err != nil {
			t.Fatalf("LoadDocument: %v", err)
		}
		if _, err := ReplaceNoteIndex(d.DB, &mockEmbedder{}, doc); err != nil {
			t.Fatalf("ReplaceNoteIndex: %v", err)
		}
		for i := 0; i < 2; i++ {
			if err := DeleteNoteIndex(d.DB, id); err != nil {
				t.Fatalf("delete #%d: %v", i+1, err)
			}
		}
		if got := orphanVectorCount(t, d); got != 0 {
			t.Errorf("orphan vectors = %d, want 0", got)
		}
	})
}
