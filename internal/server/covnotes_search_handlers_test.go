package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/llm"
)

// Handler-level tests for search.go: the non-streamed and streamed search
// endpoints, the FTS-backed literal searches, result building, and the
// attachment-embedding merge. VSS-backed cases skip automatically when
// sqlite-vec is unavailable (newTestServerWithEmbedder).

// covnotesFailEmbedder always fails: it exercises the embedding-error
// branches without any network.
type covnotesFailEmbedder struct{ err error }

func (f covnotesFailEmbedder) GenerateEmbedding(string) ([]float64, error) { return nil, f.err }

// covnotesSearchGET builds a GET request for the search endpoint.
func covnotesSearchGET(target string) *http.Request {
	return httptest.NewRequest(http.MethodGet, target, nil)
}

// covnotesDecodeResults decodes a JSON search response body.
func covnotesDecodeResults(t *testing.T, w *httptest.ResponseRecorder) []SearchResult {
	t.Helper()
	var results []SearchResult
	if err := json.NewDecoder(w.Body).Decode(&results); err != nil {
		t.Fatalf("decode search results: %v (body %q)", err, w.Body.String())
	}
	return results
}

// covnotesDecodeStream decodes an NDJSON search stream into events.
func covnotesDecodeStream(t *testing.T, w *httptest.ResponseRecorder) []searchStreamEvent {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/x-ndjson") {
		t.Fatalf("content type = %q, want NDJSON", ct)
	}
	var events []searchStreamEvent
	for _, line := range strings.Split(strings.TrimSpace(w.Body.String()), "\n") {
		if line == "" {
			continue
		}
		var ev searchStreamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("decode stream line %q: %v", line, err)
		}
		events = append(events, ev)
	}
	return events
}

// covnotesStreamEventOfType returns the first event of the given type, or nil.
func covnotesStreamEventOfType(events []searchStreamEvent, typ string) *searchStreamEvent {
	for i := range events {
		if events[i].Type == typ {
			return &events[i]
		}
	}
	return nil
}

// covnotesResultIDs extracts the note IDs of a result list.
func covnotesResultIDs(results []SearchResult) []int64 {
	ids := make([]int64, 0, len(results))
	for _, r := range results {
		ids = append(ids, r.ID)
	}
	return ids
}

// covnotesInsertFileRow inserts a minimal files row plus an attachment ref
// for the note, returning the file ID. The NOT NULL columns carry dummy
// values — these tests never read file content, only search metadata.
func covnotesInsertFileRow(t *testing.T, s *Server, noteID int64, storageKey string) int64 {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO files (storage_key, filename, mime_type, size_bytes, ciphertext_sha256, aes_key, aes_nonce)
		VALUES (?, 'f.png', 'image/png', 10, 'sha', x'00', x'00')`, storageKey)
	if err != nil {
		t.Fatalf("insert file row: %v", err)
	}
	fileID, _ := res.LastInsertId()
	if _, err := s.db.Exec(`INSERT INTO files_refs (note_id, file_id, ref_kind) VALUES (?, ?, 'attachment')`, noteID, fileID); err != nil {
		t.Fatalf("insert file ref: %v", err)
	}
	return fileID
}

func TestCovnotesSearchNotesRequiresQuery(t *testing.T) {
	// Why: an empty query must be rejected with 400 before any embedding
	// work happens — otherwise every keystroke in the UI would trigger a
	// backend call.
	s := newTestServerWithEmbedder(t)
	cases := map[string]string{
		"missing q param":    "/notes/search",
		"empty q param":      "/notes/search?q=",
		"whitespace q param": "/notes/search?q=%20%20",
	}
	for name, target := range cases {
		// Why: each variant of "no query" must hit the same 400 guard.
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.searchNotes(w, covnotesSearchGET(target))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %q)", w.Code, w.Body.String())
			}
		})
	}
}

func TestCovnotesSearchNotesTagOnlyNeedsNoEmbedder(t *testing.T) {
	// Why: tag_only search is pure FTS — it must keep working when the
	// embedding backend is down, or the UI's tag filter breaks entirely.
	s := newTestServer(t) // no embedder configured
	n := helperCreateNoteRaw(t, s, `{"title":"Tagged Note","body":"b","tags":["project"]}`)

	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q=project&tag_only=1"))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	results := covnotesDecodeResults(t, w)
	found := false
	for _, r := range results {
		if r.ID == n.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("tag-only search did not find note %d: %v", n.ID, covnotesResultIDs(results))
	}
}

func TestCovnotesSearchNotesWithoutEmbedderFails(t *testing.T) {
	// Why: semantic search without an embedding client must answer 500
	// (not 200 with empty results) so the UI can show an honest error.
	s := newTestServer(t) // VSS may exist, but s.llm is nil
	helperCreateNoteRaw(t, s, `{"title":"N","body":"b"}`)

	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q=anything"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
}

func TestCovnotesSearchNotesEmbeddingFailureFails(t *testing.T) {
	// Why: a backend embedding error must surface as 500, not as a silent
	// empty result set that looks like "no matches".
	s := newTestServerWithEmbedder(t)
	helperCreateNoteSync(t, s, "N", "body text", nil)
	s.llm = covnotesFailEmbedder{err: errors.New("backend down")} // swap AFTER indexing

	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q=body"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
}

func TestCovnotesSearchNotesSemanticSuccess(t *testing.T) {
	// Why: the happy path must return the note whose indexed chunk text
	// equals the query (identical text → identical mock vector → distance
	// ~0), with path/tags/distance fields populated.
	s := newTestServerWithEmbedder(t)
	target := helperCreateNoteSync(t, s, "Target Note", "unique phrase alpha", nil)
	helperCreateNoteSync(t, s, "Other Note", "completely different words", nil)

	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q=unique+phrase+alpha"))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	results := covnotesDecodeResults(t, w)
	if len(results) == 0 {
		t.Fatal("expected at least one result")
	}
	if results[0].ID != target.ID {
		t.Fatalf("top result = %d, want %d (all: %v)", results[0].ID, target.ID, covnotesResultIDs(results))
	}
	top := results[0]
	if top.Title != "Target Note" {
		t.Errorf("title = %q, want %q", top.Title, "Target Note")
	}
	if top.Distance < 0 {
		t.Errorf("distance = %v, must be >= 0", top.Distance)
	}
}

func TestCovnotesSearchNotesTypeFilter(t *testing.T) {
	// Why: the types filter must restrict semantic results to the requested
	// note types — a leak here shows users notes of the wrong type.
	s := newTestServerWithEmbedder(t)
	recipe := helperCreateNoteSync(t, s, "Soup", "shared phrase here", nil)
	if _, err := s.db.Exec(`UPDATE notes SET type = 'recipe' WHERE id = ?`, recipe.ID); err != nil {
		t.Fatalf("set type: %v", err)
	}
	helperSyncSearchIndex(t, s, recipe.ID)
	standard := helperCreateNoteSync(t, s, "Plain", "shared phrase here", nil)

	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q=shared+phrase+here&types=recipe"))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	results := covnotesDecodeResults(t, w)
	for _, r := range results {
		if r.ID == standard.ID {
			t.Fatalf("standard note %d leaked into types=recipe results", standard.ID)
		}
		if r.Type != "recipe" {
			t.Errorf("result type = %q, want recipe", r.Type)
		}
	}
	if len(results) == 0 || results[0].ID != recipe.ID {
		t.Fatalf("expected recipe note %d in filtered results, got %v", recipe.ID, covnotesResultIDs(results))
	}
}

func TestCovnotesSearchNotesStreamViaAcceptHeader(t *testing.T) {
	// Why: the frontend requests streaming via the Accept header; without
	// it the endpoint would return a JSON array the stream parser chokes on.
	s := newTestServerWithEmbedder(t)
	helperCreateNoteSync(t, s, "Stream Note", "streamable body", nil)

	r := covnotesSearchGET("/notes/search?q=streamable")
	r.Header.Set("Accept", "application/x-ndjson")
	w := httptest.NewRecorder()
	s.searchNotes(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	events := covnotesDecodeStream(t, w)
	if covnotesStreamEventOfType(events, "done") == nil {
		t.Fatalf("stream via Accept header produced no done event: %+v", events)
	}
}

func TestCovnotesStreamSearchNotesLiteralThenSemantic(t *testing.T) {
	// Why: the stream must emit literal sections before the semantic
	// section so early hits never move — the UI renders sections as they
	// arrive and a reordering would make results jump.
	s := newTestServerWithEmbedder(t)
	n := helperCreateNoteSync(t, s, "Alpha Title", "semantic body text", nil)
	helperCreateNoteRaw(t, s, `{"title":"Other","body":"b","tags":["alphatag"]}`)

	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q=alpha&stream=1"))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	events := covnotesDecodeStream(t, w)

	// First event is the literal-phase status.
	if len(events) == 0 || events[0].Type != "status" || events[0].Phase != "literal" {
		t.Fatalf("first event = %+v, want status/literal", events[0])
	}
	// A titles section carrying our note must appear before any semantic section.
	titleIdx, semanticIdx := -1, -1
	for i, ev := range events {
		if ev.Type == "section" && ev.Section != nil {
			if ev.Section.Key == "titles" {
				titleIdx = i
				found := false
				for _, r := range ev.Section.Results {
					if r.ID == n.ID {
						found = true
					}
				}
				if !found {
					t.Errorf("titles section missing note %d: %v", n.ID, covnotesResultIDs(ev.Section.Results))
				}
			}
			if ev.Section.Key == "semantic" {
				semanticIdx = i
			}
		}
	}
	if titleIdx < 0 {
		t.Fatalf("no titles section in stream: %+v", events)
	}
	if semanticIdx >= 0 && semanticIdx < titleIdx {
		t.Fatalf("semantic section (idx %d) arrived before titles (idx %d)", semanticIdx, titleIdx)
	}
	done := covnotesStreamEventOfType(events, "done")
	if done == nil {
		t.Fatalf("no done event: %+v", events)
	}
	if done.Phase != "complete" {
		t.Errorf("done phase = %q, want complete", done.Phase)
	}
}

func TestCovnotesStreamSearchNotesTagOnly(t *testing.T) {
	// Why: tag_only streaming must skip the titles and semantic phases
	// entirely — the UI shows a tags-only popup for this mode.
	cases := map[string]struct {
		withTag     bool
		wantMessage string
	}{
		"with matching tag completes":  {true, "Search complete."},
		"without matches reports none": {false, "No tag matches found."},
	}
	for name, tc := range cases {
		// Why: both done messages are user-facing; a swapped message
		// misleads the user about why the list is empty.
		t.Run(name, func(t *testing.T) {
			s := newTestServerWithEmbedder(t)
			if tc.withTag {
				helperCreateNoteRaw(t, s, `{"title":"T","body":"b","tags":["zzzunique"]}`)
			}
			w := httptest.NewRecorder()
			s.searchNotes(w, covnotesSearchGET("/notes/search?q=zzzunique&stream=1&tag_only=1"))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", w.Code)
			}
			events := covnotesDecodeStream(t, w)
			for _, ev := range events {
				if ev.Type == "section" && ev.Section != nil && ev.Section.Key == "titles" {
					t.Fatalf("tag_only stream must not emit a titles section")
				}
				if ev.Type == "section" && ev.Section != nil && ev.Section.Key == "semantic" {
					t.Fatalf("tag_only stream must not emit a semantic section")
				}
			}
			done := covnotesStreamEventOfType(events, "done")
			if done == nil {
				t.Fatalf("no done event: %+v", events)
			}
			if done.Message != tc.wantMessage {
				t.Fatalf("done message = %q, want %q", done.Message, tc.wantMessage)
			}
		})
	}
}

func TestCovnotesStreamSearchNotesSemanticUnavailable(t *testing.T) {
	// Why: when the embedding backend is missing, the stream must still
	// deliver exact matches and end with an honest "unavailable" done
	// event instead of hanging or erroring.
	s := newTestServer(t) // no embedder
	n := helperCreateNoteRaw(t, s, `{"title":"Exact Title Match","body":"b"}`)

	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q=exact&stream=1"))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	events := covnotesDecodeStream(t, w)

	// The literal section still arrives.
	found := false
	for _, ev := range events {
		if ev.Type == "section" && ev.Section != nil && ev.Section.Key == "titles" {
			for _, r := range ev.Section.Results {
				if r.ID == n.ID {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatalf("exact match missing from stream: %+v", events)
	}
	done := covnotesStreamEventOfType(events, "done")
	if done == nil {
		t.Fatalf("no done event: %+v", events)
	}
	if done.Phase != "semantic" {
		t.Errorf("done phase = %q, want semantic (unavailable)", done.Phase)
	}
	if !strings.Contains(done.Message, "unavailable") {
		t.Errorf("done message = %q, want it to mention unavailability", done.Message)
	}
}

func TestCovnotesStreamSearchNotesSemanticUnavailableNoMatches(t *testing.T) {
	// Why: with no exact matches AND no semantic backend, the done
	// message must say both — a different branch than when matches exist.
	s := newTestServer(t)
	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q=zzznope&stream=1"))
	events := covnotesDecodeStream(t, w)
	done := covnotesStreamEventOfType(events, "done")
	if done == nil {
		t.Fatalf("no done event: %+v", events)
	}
	if !strings.Contains(done.Message, "No exact matches") {
		t.Fatalf("done message = %q, want the no-exact-matches variant", done.Message)
	}
	if done.Total != 0 {
		t.Errorf("done total = %d, want 0", done.Total)
	}
}

func TestCovnotesStreamSearchNotesEmbeddingFailure(t *testing.T) {
	// Why: an embedding failure mid-stream must end the stream with a
	// done event (phase semantic) rather than leaving the UI spinner
	// running forever.
	cases := map[string]struct {
		withExact   bool
		wantMessage string
	}{
		"with exact matches":    {true, "Exact matches loaded, but semantic results failed."},
		"without exact matches": {false, "Semantic search failed."},
	}
	for name, tc := range cases {
		// Why: the two messages correspond to distinct branches; both
		// must keep their wording for the UI to explain the failure.
		t.Run(name, func(t *testing.T) {
			s := newTestServerWithEmbedder(t)
			if tc.withExact {
				helperCreateNoteSync(t, s, "Failcase Title", "body", nil)
			}
			s.llm = covnotesFailEmbedder{err: errors.New("embedder exploded")}
			w := httptest.NewRecorder()
			s.searchNotes(w, covnotesSearchGET("/notes/search?q=failcase&stream=1"))
			events := covnotesDecodeStream(t, w)
			done := covnotesStreamEventOfType(events, "done")
			if done == nil {
				t.Fatalf("no done event: %+v", events)
			}
			if done.Message != tc.wantMessage {
				t.Fatalf("done message = %q, want %q", done.Message, tc.wantMessage)
			}
			if done.Phase != "semantic" {
				t.Errorf("done phase = %q, want semantic", done.Phase)
			}
		})
	}
}

func TestCovnotesStreamSearchNotesCancelledContext(t *testing.T) {
	// Why: a client disconnect cancels the request context; the handler
	// must stop writing events instead of burning an embedding call for
	// a client that is gone.
	s := newTestServerWithEmbedder(t)
	helperCreateNoteSync(t, s, "Ctx Note", "ctx body", nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancelled before the handler runs
	r := covnotesSearchGET("/notes/search?q=ctx&stream=1").WithContext(ctx)
	w := httptest.NewRecorder()
	s.searchNotes(w, r)

	events := covnotesDecodeStream(t, w)
	if done := covnotesStreamEventOfType(events, "done"); done != nil {
		t.Fatalf("cancelled stream must not emit done, got %+v", done)
	}
	for _, ev := range events {
		if ev.Type == "section" {
			t.Fatalf("cancelled stream must not emit sections, got %+v", ev)
		}
	}
}

func TestCovnotesSearchTitleResultsDirect(t *testing.T) {
	// Why: searchTitleResults is the FTS title path; exclusion, limits,
	// and the weak-score fallback all live here.
	s := newTestServer(t)
	n1 := helperCreateNoteRaw(t, s, `{"title":"Recipe Collection","body":"b"}`)
	n2 := helperCreateNoteRaw(t, s, `{"title":"Recipe Box","body":"b"}`)
	helperCreateNoteRaw(t, s, `{"title":"Unrelated","body":"b"}`)

	// Plain query finds both recipe titles, best fuzzy score first.
	results, err := s.searchTitleResults("recipe", nil, nil, 10)
	if err != nil {
		t.Fatalf("searchTitleResults: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2: %v", len(results), covnotesResultIDs(results))
	}

	// Exclusion removes a note from the candidate set.
	results, err = s.searchTitleResults("recipe", nil, map[int64]bool{n1.ID: true}, 10)
	if err != nil {
		t.Fatalf("searchTitleResults with exclude: %v", err)
	}
	for _, r := range results {
		if r.ID == n1.ID {
			t.Fatalf("excluded note %d still returned", n1.ID)
		}
	}
	if len(results) != 1 || results[0].ID != n2.ID {
		t.Fatalf("after exclusion got %v, want only %d", covnotesResultIDs(results), n2.ID)
	}

	// Limit truncates the result list.
	results, err = s.searchTitleResults("recipe", nil, nil, 1)
	if err != nil {
		t.Fatalf("searchTitleResults with limit: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("limit=1 returned %d results", len(results))
	}

	// Type filter restricts to the requested type.
	if _, err := s.db.Exec(`UPDATE notes SET type = 'recipe' WHERE id = ?`, n2.ID); err != nil {
		t.Fatalf("set type: %v", err)
	}
	results, err = s.searchTitleResults("recipe", []string{"recipe"}, nil, 10)
	if err != nil {
		t.Fatalf("searchTitleResults with types: %v", err)
	}
	if len(results) != 1 || results[0].ID != n2.ID {
		t.Fatalf("type-filtered results = %v, want only %d", covnotesResultIDs(results), n2.ID)
	}

	// A query that normalizes to nothing returns an empty list, not an error.
	results, err = s.searchTitleResults("!!!", nil, nil, 10)
	if err != nil {
		t.Fatalf("searchTitleResults empty-match: %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("empty-match query returned %v, want none", covnotesResultIDs(results))
	}
}

func TestCovnotesSearchTitleResultsWeakScoreFallback(t *testing.T) {
	// Why: FTS prefix matching is looser than the fuzzy scorer; hits the
	// scorer rejects must still surface with the weak 0.5 score instead
	// of disappearing (the UI relies on prefix hits appearing).
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"Recipe","body":"b"}`)

	// "recipe zzz": FTS matches the "recipe" token, but the fuzzy scorer
	// rejects the multi-token query (zzz has no relation) → weak 0.5.
	results, err := s.searchTitleResults("recipe zzz", nil, nil, 10)
	if err != nil {
		t.Fatalf("searchTitleResults: %v", err)
	}
	if len(results) != 1 || results[0].ID != n.ID {
		t.Fatalf("weak-fallback results = %v, want [%d]", covnotesResultIDs(results), n.ID)
	}
	if results[0].Distance != 0.5 {
		t.Fatalf("weak fallback distance = %v, want 0.5", results[0].Distance)
	}
}

func TestCovnotesSearchTagResultsDirect(t *testing.T) {
	// Why: searchTagResults powers tag search; exclusion, type filters,
	// and the per-tag re-ranking must all behave.
	s := newTestServer(t)
	n1 := helperCreateNoteRaw(t, s, `{"title":"A","body":"b","tags":["golang"]}`)
	n2 := helperCreateNoteRaw(t, s, `{"title":"B","body":"b","tags":["golang","web"]}`)
	helperCreateNoteRaw(t, s, `{"title":"C","body":"b","tags":["other"]}`)

	results, err := s.searchTagResults("golang", nil, nil, 10)
	if err != nil {
		t.Fatalf("searchTagResults: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2: %v", len(results), covnotesResultIDs(results))
	}

	// Exclusion drops a note.
	results, err = s.searchTagResults("golang", nil, map[int64]bool{n1.ID: true}, 10)
	if err != nil {
		t.Fatalf("searchTagResults exclude: %v", err)
	}
	if len(results) != 1 || results[0].ID != n2.ID {
		t.Fatalf("after exclusion = %v, want [%d]", covnotesResultIDs(results), n2.ID)
	}

	// Type filter restricts results.
	if _, err := s.db.Exec(`UPDATE notes SET type = 'task' WHERE id = ?`, n2.ID); err != nil {
		t.Fatalf("set type: %v", err)
	}
	results, err = s.searchTagResults("golang", []string{"task"}, nil, 10)
	if err != nil {
		t.Fatalf("searchTagResults types: %v", err)
	}
	if len(results) != 1 || results[0].ID != n2.ID {
		t.Fatalf("type-filtered = %v, want [%d]", covnotesResultIDs(results), n2.ID)
	}

	// Empty-match query returns empty without error.
	results, err = s.searchTagResults("!!!", nil, nil, 10)
	if err != nil {
		t.Fatalf("searchTagResults empty: %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("empty-match returned %v", covnotesResultIDs(results))
	}
}

func TestCovnotesSearchTagResultsWeakScoreFallback(t *testing.T) {
	// Why: like titles, tag FTS hits the fuzzy scorer rejects must surface
	// with the weak score rather than vanish.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"T","body":"b","tags":["recipe"]}`)

	results, err := s.searchTagResults("recipe zzz", nil, nil, 10)
	if err != nil {
		t.Fatalf("searchTagResults: %v", err)
	}
	if len(results) != 1 || results[0].ID != n.ID {
		t.Fatalf("results = %v, want [%d]", covnotesResultIDs(results), n.ID)
	}
	if results[0].Distance != 0.5 {
		t.Fatalf("weak fallback distance = %v, want 0.5", results[0].Distance)
	}
}

func TestCovnotesBuildLiteralResults(t *testing.T) {
	// Why: buildLiteralResults sorts and truncates FTS candidates; the
	// sort must be stable by (score, order, id) so ties don't flicker.
	s := newTestServer(t)
	n1 := helperCreateNoteRaw(t, s, `{"title":"One","body":"b"}`)
	n2 := helperCreateNoteRaw(t, s, `{"title":"Two","body":"b"}`)
	n3 := helperCreateNoteRaw(t, s, `{"title":"Three","body":"b"}`)

	// Empty matches → empty (non-nil) result list.
	results, err := s.buildLiteralResults(nil, 10)
	if err != nil {
		t.Fatalf("buildLiteralResults nil: %v", err)
	}
	if results == nil || len(results) != 0 {
		t.Fatalf("nil matches → %v, want empty non-nil slice", results)
	}

	// limit <= 0 means "no limit".
	matches := []literalMatch{
		{ID: n1.ID, Score: 0.3, Order: 0},
		{ID: n2.ID, Score: 0.1, Order: 1},
		{ID: n3.ID, Score: 0.2, Order: 2},
	}
	results, err = s.buildLiteralResults(matches, 0)
	if err != nil {
		t.Fatalf("buildLiteralResults limit=0: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("limit=0 returned %d, want all 3", len(results))
	}
	// Sorted ascending by score: n2 (0.1), n3 (0.2), n1 (0.3).
	wantOrder := []int64{n2.ID, n3.ID, n1.ID}
	scoreByID := make(map[int64]float64, len(matches))
	for _, m := range matches {
		scoreByID[m.ID] = m.Score
	}
	for i, r := range results {
		if r.ID != wantOrder[i] {
			t.Fatalf("result %d = %d, want %d (score order)", i, r.ID, wantOrder[i])
		}
		// Why: Distance must carry the candidate's own literal score (not
		// another candidate's) so the UI can rank and display it.
		if want := scoreByID[r.ID]; r.Distance != want {
			t.Fatalf("result %d (note %d) distance = %v, want its literal score %v", i, r.ID, r.Distance, want)
		}
	}

	// Limit truncates after sorting.
	results, err = s.buildLiteralResults(matches, 2)
	if err != nil {
		t.Fatalf("buildLiteralResults limit=2: %v", err)
	}
	if len(results) != 2 || results[0].ID != n2.ID || results[1].ID != n3.ID {
		t.Fatalf("limit=2 returned %v, want [%d %d]", covnotesResultIDs(results), n2.ID, n3.ID)
	}

	// Equal scores fall back to insertion order, then id.
	tie := []literalMatch{
		{ID: n3.ID, Score: 0.1, Order: 5},
		{ID: n1.ID, Score: 0.1, Order: 5},
		{ID: n2.ID, Score: 0.1, Order: 3},
	}
	results, err = s.buildLiteralResults(tie, 10)
	if err != nil {
		t.Fatalf("buildLiteralResults ties: %v", err)
	}
	// n2 has the lowest order (3); n1 and n3 share order 5 → lower id first.
	wantTie := []int64{n2.ID, n1.ID, n3.ID}
	if n1.ID > n3.ID {
		wantTie = []int64{n2.ID, n3.ID, n1.ID}
	}
	for i, r := range results {
		if r.ID != wantTie[i] {
			t.Fatalf("tie result %d = %d, want %d", i, r.ID, wantTie[i])
		}
	}

	// A match whose note no longer exists is skipped, not fatal.
	ghost := []literalMatch{{ID: 999999, Score: 0.1, Order: 0}, {ID: n1.ID, Score: 0.2, Order: 1}}
	results, err = s.buildLiteralResults(ghost, 10)
	if err != nil {
		t.Fatalf("buildLiteralResults ghost: %v", err)
	}
	if len(results) != 1 || results[0].ID != n1.ID {
		t.Fatalf("ghost match handling = %v, want [%d]", covnotesResultIDs(results), n1.ID)
	}
}

func TestCovnotesBuildSearchResultsFiltered(t *testing.T) {
	// Why: buildSearchResultsFiltered merges vector scores with literal
	// boosts and exclusions — the semantic ranking core.
	s := newTestServer(t)
	n1 := helperCreateNoteRaw(t, s, `{"title":"Boosted Title","body":"b"}`)
	n2 := helperCreateNoteRaw(t, s, `{"title":"Other","body":"b"}`)

	// Empty scores → empty non-nil list.
	results, err := s.buildSearchResultsFiltered(map[int64]*noteSearchScore{}, "q", nil, 10)
	if err != nil {
		t.Fatalf("empty scores: %v", err)
	}
	if results == nil || len(results) != 0 {
		t.Fatalf("empty scores → %v, want empty non-nil", results)
	}

	// Exclusion removes candidates; excluding everything yields empty.
	scores := map[int64]*noteSearchScore{
		n1.ID: {sum: 0.4, count: 1},
		n2.ID: {sum: 0.2, count: 1},
	}
	results, err = s.buildSearchResultsFiltered(scores, "q", map[int64]bool{n1.ID: true, n2.ID: true}, 10)
	if err != nil {
		t.Fatalf("exclude all: %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("exclude-all returned %v", covnotesResultIDs(results))
	}

	// Lower average distance ranks first.
	results, err = s.buildSearchResultsFiltered(scores, "q", nil, 10)
	if err != nil {
		t.Fatalf("rank: %v", err)
	}
	if len(results) != 2 || results[0].ID != n2.ID || results[1].ID != n1.ID {
		t.Fatalf("ranking = %v, want [%d %d]", covnotesResultIDs(results), n2.ID, n1.ID)
	}

	// The literal boost lowers the distance of a title-matching note.
	boosted, err := s.buildSearchResultsFiltered(scores, "boosted title", map[int64]bool{n2.ID: true}, 10)
	if err != nil {
		t.Fatalf("boost: %v", err)
	}
	if len(boosted) != 1 {
		t.Fatalf("boosted results = %v", covnotesResultIDs(boosted))
	}
	if boosted[0].Distance >= 0.4 {
		t.Fatalf("boosted distance = %v, want below the raw 0.4 (boost applied)", boosted[0].Distance)
	}

	// Distance is clamped at 0 even when the boost exceeds the distance.
	clamped, err := s.buildSearchResultsFiltered(
		map[int64]*noteSearchScore{n1.ID: {sum: 0.01, count: 1}}, "boosted title", nil, 10)
	if err != nil {
		t.Fatalf("clamp: %v", err)
	}
	if len(clamped) != 1 || clamped[0].Distance != 0 {
		t.Fatalf("clamped distance = %v, want exactly 0", clamped[0].Distance)
	}

	// limit <= 0 falls back to the default limit (10): 12 candidates → 10 results.
	many := map[int64]*noteSearchScore{}
	var ids []int64
	for i := 0; i < 12; i++ {
		n := helperCreateNoteRaw(t, s, fmt.Sprintf(`{"title":"Many %d","body":"b"}`, i))
		ids = append(ids, n.ID)
		many[n.ID] = &noteSearchScore{sum: float64(i) * 0.01, count: 1}
	}
	results, err = s.buildSearchResultsFiltered(many, "zzz", nil, 0)
	if err != nil {
		t.Fatalf("default limit: %v", err)
	}
	if len(results) != 10 {
		t.Fatalf("default limit returned %d, want 10", len(results))
	}
	// Why: the default limit must select only from the scored candidates —
	// every returned result has to be one of the 12 created notes.
	created := make(map[int64]bool, len(ids))
	for _, id := range ids {
		created[id] = true
	}
	for _, r := range results {
		if !created[r.ID] {
			t.Fatalf("result %d is not one of the %d created candidates", r.ID, len(ids))
		}
	}

	// Scores for deleted notes are skipped silently.
	withGhost := map[int64]*noteSearchScore{999999: {sum: 0.1, count: 1}, n1.ID: {sum: 0.2, count: 1}}
	results, err = s.buildSearchResultsFiltered(withGhost, "q", nil, 10)
	if err != nil {
		t.Fatalf("ghost: %v", err)
	}
	if len(results) != 1 || results[0].ID != n1.ID {
		t.Fatalf("ghost handling = %v, want [%d]", covnotesResultIDs(results), n1.ID)
	}
}

func TestCovnotesBuildSearchResultsFilteredCandidateCap(t *testing.T) {
	// Why: the candidate cap (30) bounds the summary query size; more
	// scores than the cap must not blow up the IN (...) clause.
	s := newTestServer(t)
	scores := map[int64]*noteSearchScore{}
	for i := 0; i < 35; i++ {
		n := helperCreateNoteRaw(t, s, fmt.Sprintf(`{"title":"Cap %d","body":"b"}`, i))
		scores[n.ID] = &noteSearchScore{sum: float64(i) * 0.001, count: 1}
	}
	results, err := s.buildSearchResultsFiltered(scores, "zzz", nil, 50)
	if err != nil {
		t.Fatalf("candidate cap: %v", err)
	}
	// 35 scores → capped to 30 candidates → at most 30 results even with limit 50.
	if len(results) > 30 {
		t.Fatalf("got %d results, candidate cap is 30", len(results))
	}
	if len(results) == 0 {
		t.Fatal("expected results within the cap")
	}
}

func TestCovnotesLoadSearchSummaries(t *testing.T) {
	// Why: loadSearchSummaries batches note loads; empty input must not
	// produce invalid SQL (IN ()) and unknown IDs must be absent.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"Sum","body":"body text"}`)

	empty, err := s.loadSearchSummaries(nil)
	if err != nil {
		t.Fatalf("empty ids: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("empty ids → %v, want empty map", empty)
	}

	sums, err := s.loadSearchSummaries([]int64{n.ID, 999999})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(sums) != 1 {
		t.Fatalf("got %d summaries, want 1 (ghost skipped)", len(sums))
	}
	sum, ok := sums[n.ID]
	if !ok {
		t.Fatalf("note %d missing from summaries", n.ID)
	}
	if sum.Title != "Sum" || sum.Body != "body text" {
		t.Fatalf("summary = %+v, want title/body loaded", sum)
	}
}

func TestCovnotesMergeAttachmentSearchHits(t *testing.T) {
	// Why: attachment OCR/STT embeddings widen search beyond note bodies;
	// the merge must tolerate missing/empty tables and respect filters.
	s := newTestServerWithEmbedder(t)
	n := helperCreateNoteSync(t, s, "Attach Note", "body", nil)

	// An allowlisted but missing table → no-op, no error.
	covnotesExec(t, s, `DROP TABLE vss_files_stt`)
	scores := map[int64]*noteSearchScore{}
	if err := s.mergeAttachmentSearchHits(scores, "[]", "vss_files_stt", "stt_embedding", nil); err != nil {
		t.Fatalf("missing allowlisted table: %v", err)
	}
	if len(scores) != 0 {
		t.Fatalf("missing table changed scores: %v", scores)
	}
	// Arbitrary interpolated identifiers are rejected before touching SQL.
	if err := s.mergeAttachmentSearchHits(scores, "[]", "vss_nonexistent_table", "embedding", nil); !errors.Is(err, errInvalidAttachmentSearchIdentifier) {
		t.Fatalf("arbitrary identifier error = %v, want errInvalidAttachmentSearchIdentifier", err)
	}

	// Existing but empty table → no-op.
	if err := s.mergeAttachmentSearchHits(scores, "[]", "vss_files_ocr", "ocr_embedding", nil); err != nil {
		t.Fatalf("empty table: %v", err)
	}
	if len(scores) != 0 {
		t.Fatalf("empty table changed scores: %v", scores)
	}

	// A stored OCR embedding whose file is attached to the note merges a
	// hit into that note's score.
	vec, err := s.llm.GenerateEmbedding("ocr text content")
	if err != nil {
		t.Fatalf("embed: %v", err)
	}
	vecJSON := llm.EmbeddingToJSON(vec)
	fileID := covnotesInsertFileRow(t, s, n.ID, "ocr-key-1")
	if _, err := s.db.Exec(`INSERT INTO vss_files_ocr(rowid, ocr_embedding) VALUES (?, ?)`, fileID, vecJSON); err != nil {
		t.Fatalf("insert ocr embedding: %v", err)
	}
	if err := s.mergeAttachmentSearchHits(scores, vecJSON, "vss_files_ocr", "ocr_embedding", nil); err != nil {
		t.Fatalf("merge with hit: %v", err)
	}
	score, ok := scores[n.ID]
	if !ok {
		t.Fatalf("note %d got no score from its attachment: %v", n.ID, scores)
	}
	if score.count != 1 {
		t.Fatalf("score count = %d, want 1 hit", score.count)
	}

	// A soft-deleted file must not contribute hits.
	scores2 := map[int64]*noteSearchScore{}
	if _, err := s.db.Exec(`UPDATE files SET deleted_at = datetime('now') WHERE id = ?`, fileID); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	if err := s.mergeAttachmentSearchHits(scores2, vecJSON, "vss_files_ocr", "ocr_embedding", nil); err != nil {
		t.Fatalf("merge deleted: %v", err)
	}
	if len(scores2) != 0 {
		t.Fatalf("deleted file contributed hits: %v", scores2)
	}
}

func TestCovnotesMergeAttachmentSearchHitsTypeFilter(t *testing.T) {
	// Why: attachment hits must honor the note-type filter — otherwise a
	// types=recipe search leaks attachments of other types.
	s := newTestServerWithEmbedder(t)
	recipeNote := helperCreateNoteSync(t, s, "R", "body", nil)
	if _, err := s.db.Exec(`UPDATE notes SET type = 'recipe' WHERE id = ?`, recipeNote.ID); err != nil {
		t.Fatalf("set type: %v", err)
	}
	otherNote := helperCreateNoteSync(t, s, "O", "body", nil)

	vec, err := s.llm.GenerateEmbedding("filter text")
	if err != nil {
		t.Fatalf("embed: %v", err)
	}
	vecJSON := llm.EmbeddingToJSON(vec)
	f1 := covnotesInsertFileRow(t, s, recipeNote.ID, "filter-key-1")
	f2 := covnotesInsertFileRow(t, s, otherNote.ID, "filter-key-2")
	for _, fid := range []int64{f1, f2} {
		if _, err := s.db.Exec(`INSERT INTO vss_files_ocr(rowid, ocr_embedding) VALUES (?, ?)`, fid, vecJSON); err != nil {
			t.Fatalf("insert embedding: %v", err)
		}
	}

	scores := map[int64]*noteSearchScore{}
	if err := s.mergeAttachmentSearchHits(scores, vecJSON, "vss_files_ocr", "ocr_embedding", []string{"recipe"}); err != nil {
		t.Fatalf("merge filtered: %v", err)
	}
	if _, ok := scores[otherNote.ID]; ok {
		t.Fatalf("standard note %d leaked through types=recipe filter", otherNote.ID)
	}
	if _, ok := scores[recipeNote.ID]; !ok {
		t.Fatalf("recipe note %d missing from filtered merge: %v", recipeNote.ID, scores)
	}
}

func TestCovnotesSearchNoteChunkHits(t *testing.T) {
	// Why: searchNoteChunkHits aggregates per-chunk distances into
	// per-note scores; multiple chunks of one note must accumulate.
	s := newTestServerWithEmbedder(t)
	n := helperCreateNoteSync(t, s, "Chunked", "first paragraph\n\nsecond paragraph", nil)

	vec, err := s.llm.GenerateEmbedding("first paragraph")
	if err != nil {
		t.Fatalf("embed: %v", err)
	}
	scores, err := s.searchNoteChunkHits(llm.EmbeddingToJSON(vec), nil)
	if err != nil {
		t.Fatalf("searchNoteChunkHits: %v", err)
	}
	score, ok := scores[n.ID]
	if !ok {
		t.Fatalf("note %d missing from chunk hits: %v", n.ID, scores)
	}
	if score.count < 1 {
		t.Fatalf("score count = %d, want >= 1 chunk hit", score.count)
	}

	// The type filter excludes non-matching notes.
	filtered, err := s.searchNoteChunkHits(llm.EmbeddingToJSON(vec), []string{"recipe"})
	if err != nil {
		t.Fatalf("searchNoteChunkHits filtered: %v", err)
	}
	if _, ok := filtered[n.ID]; ok {
		t.Fatalf("standard note %d leaked through types=recipe filter", n.ID)
	}
}
