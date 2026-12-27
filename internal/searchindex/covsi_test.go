package searchindex

// Coverage top-up tests for internal/searchindex. The existing suite is
// exhaustive on happy paths; these target the remaining reachable branches:
// the post-split whitespace skip in splitLongTextForEmbedding, a property-based
// chunking invariant, and the tag-load error path (via fault injection).
// Reuses the existing openTestDB/insertNote/setEmbeddingBudget helpers; new
// helpers carry the covsi prefix.

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/llm"
	"pgregory.net/rapid"
)

// TestCovsiSplitLongTextSkipsBoundarySpaces covers the branch that advances
// past whitespace immediately after a split point (consecutive spaces
// straddling the chunk window). Failure mode prevented: without the skip, a
// run of spaces at a chunk boundary would emit a whitespace-only chunk or
// stall the splitter.
func TestCovsiSplitLongTextSkipsBoundarySpaces(t *testing.T) {
	cases := map[string]struct {
		budget int
		in     string
		want   []string
	}{
		// Two spaces straddle the window edge (index budget-1 and budget):
		// the split lands on the first, and the skip loop must advance past
		// the second before the next chunk.
		"double space at window edge": {
			budget: 10,
			in:     "aaaaaaaaa  bbbbb", // 9 a's, 2 spaces, 5 b's
			want:   []string{"aaaaaaaaa", "bbbbb"},
		},
		// A longer run of spaces after the split is fully skipped.
		"space run after split": {
			budget: 5,
			in:     "aaaaa   bbbbb", // 5 a's, 3 spaces, 5 b's
			want:   []string{"aaaaa", "bbbbb"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setEmbeddingBudget(t, tc.budget)
			got := splitLongTextForEmbedding(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("splitLongTextForEmbedding(%q) = %q, want %q", tc.in, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("chunk %d = %q, want %q", i, got[i], tc.want[i])
				}
			}
			// No chunk may be empty or all-whitespace.
			for i, c := range got {
				if strings.TrimSpace(c) == "" {
					t.Errorf("chunk %d is whitespace-only: %q", i, c)
				}
			}
		})
	}
}

// TestCovsiSplitLongTextProperty is a property-based invariant over arbitrary
// text and budgets: every chunk is non-empty, fits the rune budget, and no
// non-whitespace content is lost or invented. Failure mode prevented: an
// off-by-one or rune/byte confusion that only manifests on adversarial input.
func TestCovsiSplitLongTextProperty(t *testing.T) {
	// Override the budget var directly (rapid's callback receives *rapid.T, not
	// *testing.T, so the setEmbeddingBudget helper is not usable here); restore
	// once after the whole property run. The test is non-parallel, so the
	// brief global swap cannot race another test.
	orig := llm.MaxEmbeddingChars
	t.Cleanup(func() { llm.MaxEmbeddingChars = orig })

	rapid.Check(t, func(rt *rapid.T) {
		text := rapid.String().Draw(rt, "text")
		budget := rapid.IntRange(1, 64).Draw(rt, "budget")
		llm.MaxEmbeddingChars = func() int { return budget }

		chunks := splitLongTextForEmbedding(text)
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			// Empty/whitespace input must yield no chunks.
			if len(chunks) != 0 {
				rt.Fatalf("empty input produced chunks %q", chunks)
			}
			return
		}
		stripWS := func(s string) string {
			return strings.Map(func(r rune) rune {
				if unicode.IsSpace(r) {
					return -1
				}
				return r
			}, s)
		}
		for i, c := range chunks {
			if c == "" {
				rt.Fatalf("chunk %d is empty", i)
			}
			if n := utf8.RuneCountInString(c); n > budget {
				rt.Fatalf("chunk %d has %d runes > budget %d: %q", i, n, budget, c)
			}
		}
		// Content preservation modulo boundary whitespace.
		if got, want := stripWS(strings.Join(chunks, "")), stripWS(trimmed); got != want {
			rt.Fatalf("content changed: got %q want %q (from %q)", got, want, text)
		}
	})
}

// TestCovsiLoadTagsQueryError covers the tag-load failure path by removing the
// tags table (fault injection on a throwaway DB). Failure mode prevented: a
// schema drift or corrupt DB must surface an error from LoadDocument rather
// than silently returning a document with no tags.
func TestCovsiLoadTagsQueryError(t *testing.T) {
	d := openTestDB(t)
	id := insertNote(t, d, "Tagged", nil)

	// Sanity: tags load fine while the schema is intact.
	if _, err := loadTags(d.DB, id); err != nil {
		t.Fatalf("loadTags on intact schema: %v", err)
	}

	// Fault injection: drop the tags table so the UNION query fails.
	if _, err := d.Exec(`DROP TABLE tags`); err != nil {
		t.Fatalf("drop tags: %v", err)
	}
	if _, err := loadTags(d.DB, id); err == nil {
		t.Error("loadTags must error when the tags table is missing")
	}
	// LoadDocument propagates the tag-load failure.
	if _, err := LoadDocument(d.DB, id); err == nil {
		t.Error("LoadDocument must propagate the tag-load error")
	}
}

// TestCovsiLoadDocumentMissingNoteError pins that LoadDocument surfaces
// sql.ErrNoRows for an unknown note (the first-query error branch).
// Failure mode prevented: a caller indexing a deleted note must get a clear
// "not found" error, not a zero-value document that indexes as empty.
func TestCovsiLoadDocumentMissingNoteError(t *testing.T) {
	d := openTestDB(t)
	if _, err := LoadDocument(d.DB, 424242); err == nil {
		t.Error("LoadDocument on a missing note must return an error")
	}
}

// TestCovsiReplaceNoteIndexBeginError covers the transaction-begin failure
// branch by closing the database first. Failure mode prevented: a lost DB
// connection must surface an error, not a silent no-op index.
func TestCovsiReplaceNoteIndexBeginError(t *testing.T) {
	d := openTestDB(t)
	if err := d.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	// Embeddings are generated before Begin (mock embedder needs no DB), so the
	// failure surfaces exactly at db.Begin.
	if _, err := ReplaceNoteIndex(d.DB, &mockEmbedder{}, Document{NoteID: 1, Title: "T"}); err == nil {
		t.Error("ReplaceNoteIndex on a closed DB must return an error")
	}
}

// TestCovsiDeleteNoteIndexBeginError covers DeleteNoteIndex's begin-failure
// branch (Begin is its first statement). Failure mode prevented: same as
// above — a closed DB must error, not silently succeed.
func TestCovsiDeleteNoteIndexBeginError(t *testing.T) {
	d := openTestDB(t)
	if err := d.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	if err := DeleteNoteIndex(d.DB, 1); err == nil {
		t.Error("DeleteNoteIndex on a closed DB must return an error")
	}
}

// TestCovsiDeleteNoteIndexTxError covers the delete-transaction failure branch
// shared by ReplaceNoteIndex and DeleteNoteIndex, by dropping the chunks table
// (fault injection). Failure mode prevented: a schema mismatch must abort the
// index operation with an error rather than leaving orphaned vectors.
func TestCovsiDeleteNoteIndexTxError(t *testing.T) {
	d := openTestDB(t)
	if !d.VSSAvailable() {
		t.Skip("sqlite-vec extension not available (vec0 missing)")
	}
	id := insertNote(t, d, "T", nil)
	insertUpdate(t, d, id, "body", "")
	doc, err := LoadDocument(d.DB, id)
	if err != nil {
		t.Fatalf("LoadDocument: %v", err)
	}

	// Fault injection: remove the chunks table the delete statements target.
	if _, err := d.Exec(`DROP TABLE ` + ChunkTableName); err != nil {
		t.Fatalf("drop chunks table: %v", err)
	}
	if _, err := ReplaceNoteIndex(d.DB, &mockEmbedder{}, doc); err == nil {
		t.Error("ReplaceNoteIndex must error when the chunks table is missing")
	}
	if err := DeleteNoteIndex(d.DB, id); err == nil {
		t.Error("DeleteNoteIndex must error when the chunks table is missing")
	}
}
