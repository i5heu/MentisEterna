package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Tests for related.go: the related-notes endpoint guards, the seed
// embedding loader, and the exclusion set (self + ancestors + children).
// Existing chat_related_test.go covers the happy path and the
// zero-embedding contract; these pin the remaining branches.

// covnotesRelatedResp decodes the related-notes response envelope.
func covnotesRelatedResp(t *testing.T, w *httptest.ResponseRecorder) struct {
	Available bool          `json:"available"`
	Results   []RelatedNote `json:"results"`
} {
	t.Helper()
	var resp struct {
		Available bool          `json:"available"`
		Results   []RelatedNote `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode related response: %v (body %q)", err, w.Body.String())
	}
	return resp
}

func TestCovnotesGetNoteRelatedGuards(t *testing.T) {
	// Why: the related endpoint must reject wrong methods and malformed
	// ids before touching the vector index.
	s := newTestServerWithEmbedder(t)
	n := helperCreateNoteSync(t, s, "N", "body", nil)

	// Wrong method → 405.
	r := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/related", n.ID), nil)
	w := httptest.NewRecorder()
	s.getNoteRelated(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST related = %d, want 405", w.Code)
	}

	// Invalid id → 400.
	r = httptest.NewRequest(http.MethodGet, "/notes/abc/related", nil)
	w = httptest.NewRecorder()
	s.getNoteRelated(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid id = %d, want 400", w.Code)
	}

	// Zero id → 400.
	r = httptest.NewRequest(http.MethodGet, "/notes/0/related", nil)
	w = httptest.NewRecorder()
	s.getNoteRelated(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("zero id = %d, want 400", w.Code)
	}
}

func TestCovnotesGetNoteRelatedExcludesChildren(t *testing.T) {
	// Why: direct children are already visible in the thread panel; the
	// related panel must not resurface them (existing tests cover self
	// and ancestors — this pins the children branch).
	s := newTestServerWithEmbedder(t)
	parent := helperCreateNoteSync(t, s, "Parent", "shared topic body", nil)
	child := helperCreateNoteSync(t, s, "Child", "shared topic body", &parent.ID)
	other := helperCreateNoteSync(t, s, "Other", "shared topic body", nil)

	r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/related", parent.ID), nil)
	w := httptest.NewRecorder()
	s.getNoteRelated(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("related: %d: %s", w.Code, w.Body.String())
	}
	resp := covnotesRelatedResp(t, w)
	if !resp.Available {
		t.Fatal("available must be true with VSS")
	}
	ids := relatedIDs(resp.Results)
	if containsID(ids, parent.ID) {
		t.Errorf("self %d must be excluded", parent.ID)
	}
	if containsID(ids, child.ID) {
		t.Errorf("direct child %d must be excluded, got %v", child.ID, ids)
	}
	if !containsID(ids, other.ID) {
		t.Errorf("unrelated note %d missing from results: %v", other.ID, ids)
	}
	// Result shape: slim fields only, distance present.
	for _, res := range resp.Results {
		if res.ID == other.ID {
			if res.Title != "Other" {
				t.Errorf("title = %q, want Other", res.Title)
			}
			if res.UpdatedAt == "" {
				t.Errorf("updated_at must be populated")
			}
		}
	}
}

func TestCovnotesRelatedExclusionSet(t *testing.T) {
	// Why: relatedExclusionSet walks the ancestor chain and collects
	// children; cycles and dangling parents must terminate, not hang.
	s := newTestServer(t)
	root := helperCreateNoteRaw(t, s, `{"title":"Root","body":"b"}`)
	mid := helperCreateNote(t, s, "Mid", "b", &root.ID)
	leaf := helperCreateNote(t, s, "Leaf", "b", &mid.ID)
	childOfLeaf := helperCreateNote(t, s, "LeafChild", "b", &leaf.ID)

	// Leaf's exclusion set: leaf + mid + root (ancestors) + leaf's children.
	exclude, err := s.relatedExclusionSet(leaf.ID)
	if err != nil {
		t.Fatalf("relatedExclusionSet: %v", err)
	}
	for _, id := range []int64{leaf.ID, mid.ID, root.ID, childOfLeaf.ID} {
		if !exclude[id] {
			t.Errorf("exclusion set missing %d: %v", id, exclude)
		}
	}
	if len(exclude) != 4 {
		t.Errorf("exclusion set has %d entries, want 4: %v", len(exclude), exclude)
	}

	// Root's set: root + its direct children (mid), no ancestors.
	exclude, err = s.relatedExclusionSet(root.ID)
	if err != nil {
		t.Fatalf("root exclusion: %v", err)
	}
	if !exclude[root.ID] || !exclude[mid.ID] {
		t.Errorf("root set = %v, want root+mid", exclude)
	}
	if exclude[leaf.ID] {
		t.Errorf("grandchild %d must NOT be in root's exclusion set", leaf.ID)
	}

	// A cycle in stored data terminates via the seen-guard.
	if _, err := s.db.Exec(`UPDATE notes SET parent_id = ? WHERE id = ?`, leaf.ID, root.ID); err != nil {
		t.Fatalf("create cycle: %v", err)
	}
	// root → leaf → mid → root is now a cycle; walking from mid must stop.
	if _, err := s.relatedExclusionSet(mid.ID); err != nil {
		t.Fatalf("cycle exclusion: %v", err)
	}
}

func TestCovnotesRelatedExclusionSetDanglingParent(t *testing.T) {
	// Why: a parent id pointing at a deleted note must terminate the
	// ancestor walk instead of hanging or erroring the endpoint.
	s := newTestServer(t)
	// FK enforcement rejects a dangling parent_id on INSERT, so build the
	// reference legitimately and then break it with FK checks off on a
	// dedicated connection.
	parent := helperCreateNoteRaw(t, s, `{"title":"P","body":"b"}`)
	child := helperCreateNote(t, s, "C", "b", &parent.ID)

	conn, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(context.Background(), `PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("disable FK: %v", err)
	}
	if _, err := conn.ExecContext(context.Background(), `UPDATE notes SET parent_id = 999999 WHERE id = ?`, child.ID); err != nil {
		t.Fatalf("dangle parent: %v", err)
	}
	if _, err := conn.ExecContext(context.Background(), `PRAGMA foreign_keys=ON`); err != nil {
		t.Fatalf("re-enable FK: %v", err)
	}
	_ = parent

	// Why: the walk hits ErrNoRows on the missing parent and stops cleanly.
	exclude, err := s.relatedExclusionSet(child.ID)
	if err != nil {
		t.Fatalf("dangling parent exclusion: %v", err)
	}
	if !exclude[child.ID] {
		t.Fatalf("self must be excluded: %v", exclude)
	}
}

func TestCovnotesNoteSeedEmbeddings(t *testing.T) {
	// Why: the seed loader feeds the related search; title chunk first,
	// then body chunks in order, capped — ordering affects result quality.
	s := newTestServerWithEmbedder(t)
	n := helperCreateNoteSync(t, s, "Seed Title", "first body paragraph\n\nsecond body paragraph", nil)

	vecs, err := s.noteSeedEmbeddings(n.ID)
	if err != nil {
		t.Fatalf("noteSeedEmbeddings: %v", err)
	}
	if len(vecs) < 2 {
		t.Fatalf("got %d seed vectors, want at least title + one body chunk", len(vecs))
	}
	// Each seed is a JSON vector array of the embedding dimension.
	for i, v := range vecs {
		if !strings.HasPrefix(v, "[") {
			t.Fatalf("seed %d is not a JSON vector: %.40s", i, v)
		}
	}
	// The first seed must be the TITLE chunk: its vector equals the
	// embedding of the title text under the deterministic mock embedder.
	// Compare decoded floats (SQLite's vec_to_json formatting differs from
	// Go's, so string equality would be fragile).
	titleVec, err := s.llm.GenerateEmbedding("Seed Title")
	if err != nil {
		t.Fatalf("embed title: %v", err)
	}
	var firstSeed []float64
	if err := json.Unmarshal([]byte(vecs[0]), &firstSeed); err != nil {
		t.Fatalf("decode first seed: %v", err)
	}
	if len(firstSeed) != len(titleVec) {
		t.Fatalf("first seed dim = %d, want %d", len(firstSeed), len(titleVec))
	}
	for i := range titleVec {
		diff := firstSeed[i] - titleVec[i]
		if diff < 0 {
			diff = -diff
		}
		if diff > 1e-6 {
			t.Fatalf("first seed dim %d = %v, want ~%v (title chunk must come first)", i, firstSeed[i], titleVec[i])
		}
	}

	// A note with no indexed chunks yields no seeds.
	empty := helperCreateNoteRaw(t, s, `{"title":"","body":""}`)
	vecs, err = s.noteSeedEmbeddings(empty.ID)
	if err != nil {
		t.Fatalf("empty note seeds: %v", err)
	}
	if len(vecs) != 0 {
		t.Fatalf("unindexed note has %d seeds, want 0", len(vecs))
	}

	// Missing note → no seeds, no error.
	vecs, err = s.noteSeedEmbeddings(999999)
	if err != nil {
		t.Fatalf("missing note seeds: %v", err)
	}
	if len(vecs) != 0 {
		t.Fatalf("missing note has %d seeds, want 0", len(vecs))
	}
}

func TestCovnotesNoteSeedEmbeddingsCap(t *testing.T) {
	// Why: the seed cap (24) bounds the number of vector searches per
	// related request — a regression would multiply backend load.
	s := newTestServerWithEmbedder(t)
	// Build a body with many paragraphs → many body chunks.
	var b strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&b, "paragraph number %d with some words\n\n", i)
	}
	n := helperCreateNoteSync(t, s, "Many Chunks", b.String(), nil)

	vecs, err := s.noteSeedEmbeddings(n.ID)
	if err != nil {
		t.Fatalf("noteSeedEmbeddings: %v", err)
	}
	if len(vecs) > relatedSeedChunkCap {
		t.Fatalf("got %d seeds, cap is %d", len(vecs), relatedSeedChunkCap)
	}
	if len(vecs) == 0 {
		t.Fatal("expected seeds for a multi-paragraph note")
	}
}
