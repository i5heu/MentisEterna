package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// M-12/B.13: the FTS MATCH expression must not amplify a hostile query into
// hundreds of OR'd prefix scans.
func TestFTSColumnQueryTokenCap(t *testing.T) {
	tokens := make([]string, 0, 100)
	for i := 0; i < 100; i++ {
		tokens = append(tokens, fmt.Sprintf("tok%d", i))
	}
	match := ftsColumnQuery(strings.Join(tokens, " "), "title")
	terms := strings.Split(match, " OR ")
	if len(terms) != maxFTSQueryTokens {
		t.Fatalf("terms = %d, want cap %d", len(terms), maxFTSQueryTokens)
	}
	for _, term := range terms {
		if !strings.HasPrefix(term, "title:") || !strings.HasSuffix(term, "*") {
			t.Errorf("term %q not column-scoped prefix", term)
		}
	}
	// Within the cap the expression is unchanged.
	small := ftsColumnQuery("alpha beta gamma", "body")
	if small != "body:alpha* OR body:beta* OR body:gamma*" {
		t.Errorf("small query = %q", small)
	}
}

// The LIMIT placeholder must stay aligned with the bound args when a type
// filter is present — a misalignment either errors or filters the wrong
// column.
func TestSearchTypeFilterWithCandidateLimit(t *testing.T) {
	s := newTestServer(t)
	standard := helperCreateNoteRaw(t, s, `{"title":"Needle standard","body":"b"}`)
	other := helperCreateNoteRaw(t, s, `{"title":"Needle other","body":"b"}`)
	if _, err := s.db.Exec(`UPDATE notes SET type = 'recipe' WHERE id = ?`, other.ID); err != nil {
		t.Fatal(err)
	}

	results, err := s.searchTitleResults("needle", []string{"standard"}, nil, 10)
	if err != nil {
		t.Fatalf("searchTitleResults: %v", err)
	}
	if len(results) != 1 || results[0].ID != standard.ID {
		t.Fatalf("filtered results = %v, want only note %d", covnotesResultIDs(results), standard.ID)
	}

	tagged := helperCreateNoteRaw(t, s, `{"title":"Other","body":"b","tags":["needletag"]}`)
	tagResults, err := s.searchTagResults("needletag", []string{"standard"}, nil, 10)
	if err != nil {
		t.Fatalf("searchTagResults: %v", err)
	}
	if !contentResultHas(tagResults, tagged.ID) {
		t.Fatalf("tag search lost the hit: %v", covnotesResultIDs(tagResults))
	}
	for _, res := range tagResults {
		if res.Type != "standard" {
			t.Errorf("tag search returned type %q under a standard filter", res.Type)
		}
	}

	bodyResults, err := s.searchContentResults("needle", []string{"standard"}, nil, 10)
	if err != nil {
		t.Fatalf("searchContentResults: %v", err)
	}
	for _, res := range bodyResults {
		if res.Type != "standard" {
			t.Errorf("content search returned type %q under a standard filter", res.Type)
		}
	}
}

// A megabyte-sized query must be capped at the handler and still answered.
func TestSearchNotesHugeQueryBounded(t *testing.T) {
	s := newTestServerWithEmbedder(t)
	helperCreateNoteRaw(t, s, `{"title":"Needle note","body":"needle in body"}`)

	huge := strings.Repeat("needle+", 20000) // ~140 KB, 20k tokens
	w := httptest.NewRecorder()
	s.searchNotes(w, covnotesSearchGET("/notes/search?q="+huge))
	if w.Code != http.StatusOK {
		t.Fatalf("huge query status = %d, want 200 (body %.200s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "Needle note") {
		t.Fatalf("huge query lost the obvious hit: %.200s", w.Body.String())
	}
}

// More matching rows than the candidate cap must not blow up the scan; the
// search still answers within the result limit.
func TestSearchCandidateLimitSmoke(t *testing.T) {
	s := newTestServer(t)
	for i := 0; i < ftsCandidateLimit+25; i++ {
		helperCreateNoteRaw(t, s, fmt.Sprintf(`{"title":"needle %d","body":"b"}`, i))
	}
	results, err := s.searchTitleResults("needle", nil, nil, 10)
	if err != nil {
		t.Fatalf("searchTitleResults over cap: %v", err)
	}
	if len(results) > 10 {
		t.Fatalf("results = %d, want <= 10", len(results))
	}
	if len(results) == 0 {
		t.Fatal("no results over cap")
	}
}
