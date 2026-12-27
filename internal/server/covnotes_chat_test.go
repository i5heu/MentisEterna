package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// Tests for chat.go: the archive-chat NDJSON stream's guard and error
// branches, the privacy partition, and the context builder. Existing
// chat_related_test.go covers the happy-path stream and the remote/private
// split; these pin everything around them. All LLM traffic goes to
// loopback httptest stubs.

// covnotesChatPost sends one archive-chat request and returns the recorder.
func covnotesChatPost(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/notes/chat", strings.NewReader(body))
	w := httptest.NewRecorder()
	s.archiveChat(w, r)
	return w
}

// covnotesChatEvents decodes the NDJSON stream (status 200 expected).
func covnotesChatEvents(t *testing.T, w *httptest.ResponseRecorder) []chatStreamEvent {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("chat status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var events []chatStreamEvent
	for _, line := range strings.Split(strings.TrimSpace(w.Body.String()), "\n") {
		if line == "" {
			continue
		}
		var ev chatStreamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("decode event %q: %v", line, err)
		}
		events = append(events, ev)
	}
	return events
}

// covnotesBindInferencer creates the singleton llm_inferencer note binding
// the chat usage to the given stub URL (remote routing).
func covnotesBindInferencer(t *testing.T, s *Server, stubURL string) {
	t.Helper()
	if err := notetype.Registry["llm_inferencer"].InitSchema(s.db.DB); err != nil {
		t.Fatalf("llm_inferencer schema: %v", err)
	}
	w := helperCreateNoteRawResp(t, s, fmt.Sprintf(`{
		"title":"Inferencer","body":"","type":"llm_inferencer",
		"custom_data":{
			"provider":"compatible",
			"base_url":%q,
			"api_key":"sk-chat",
			"default_tier":"small",
			"tiers":{"small":{"model":"prov/small"}},
			"usages":{"chat":{"tier":"small"}}
		}
	}`, stubURL))
	if w.Code >= 300 {
		t.Fatalf("create inferencer note: %d: %s", w.Code, w.Body.String())
	}
}

func TestCovnotesArchiveChatGuards(t *testing.T) {
	// Why: the chat endpoint must reject wrong methods, malformed bodies,
	// and empty queries before any retrieval or LLM work starts.
	s := newTestServerWithEmbedder(t)

	// Wrong method → 405.
	r := httptest.NewRequest(http.MethodGet, "/notes/chat", nil)
	w := httptest.NewRecorder()
	s.archiveChat(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET chat = %d, want 405", w.Code)
	}

	// Malformed JSON → 400.
	w = covnotesChatPost(t, s, `{bad`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON = %d, want 400", w.Code)
	}

	// Empty and whitespace-only queries → 400.
	for _, body := range []string{`{"query":""}`, `{"query":"   "}`, `{}`} {
		// Why: each empty-query variant must hit the same 400 guard.
		w = covnotesChatPost(t, s, body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s = %d, want 400", body, w.Code)
		}
	}
}

func TestCovnotesArchiveChatUnavailableBackend(t *testing.T) {
	// Why: without an embedding backend the stream must carry an honest
	// error event + done(phase=error) so the UI stops spinning.
	s := newTestServer(t) // no embedder configured
	w := covnotesChatPost(t, s, `{"query":"anything"}`)
	events := covnotesChatEvents(t, w)

	errEv := chatEvent(events, "error")
	if errEv == nil {
		t.Fatalf("no error event in stream: %+v", events)
	}
	if !strings.Contains(errEv.Message, "unavailable") {
		t.Fatalf("error message = %q, want unavailability", errEv.Message)
	}
	done := chatEvent(events, "done")
	if done == nil || done.Phase != "error" {
		t.Fatalf("done event = %+v, want phase error", done)
	}
	// The retrieve status precedes the error.
	if events[0].Type != "status" || events[0].Phase != "retrieve" {
		t.Fatalf("first event = %+v, want status/retrieve", events[0])
	}
}

func TestCovnotesArchiveChatEmbeddingFailure(t *testing.T) {
	// Why: a backend embedding error must surface as a stream error
	// event, not a hang or a 500 after headers were sent.
	s := newTestServerWithEmbedder(t)
	s.llm = covnotesFailEmbedder{err: errors.New("embedder down")}

	w := covnotesChatPost(t, s, `{"query":"anything"}`)
	events := covnotesChatEvents(t, w)
	errEv := chatEvent(events, "error")
	if errEv == nil {
		t.Fatalf("no error event: %+v", events)
	}
	if !strings.Contains(errEv.Message, "embedding the question") {
		t.Fatalf("error message = %q, want the embedding failure text", errEv.Message)
	}
	if done := chatEvent(events, "done"); done == nil || done.Phase != "error" {
		t.Fatalf("done = %+v, want phase error", done)
	}
}

func TestCovnotesArchiveChatRetrievalFailure(t *testing.T) {
	// Why: a broken index (query failure after the embedding succeeded)
	// must produce the retrieval error event — a distinct branch from the
	// embedding failure.
	s := newTestServerWithEmbedder(t)
	helperCreateNoteSync(t, s, "N", "body", nil)
	// Break the database after setup: VSSAvailable() is cached true and
	// the embedder still works, but every query fails.
	_ = s.db.Close()

	w := covnotesChatPost(t, s, `{"query":"anything"}`)
	events := covnotesChatEvents(t, w)
	errEv := chatEvent(events, "error")
	if errEv == nil {
		t.Fatalf("no error event: %+v", events)
	}
	if !strings.Contains(errEv.Message, "Retrieving matching notes failed") {
		t.Fatalf("error message = %q, want the retrieval failure text", errEv.Message)
	}
}

func TestCovnotesArchiveChatNoMatchingNotes(t *testing.T) {
	// Why: an empty archive must answer honestly ("no matching notes")
	// with a complete done event — and never call the LLM.
	s := newTestServerWithEmbedder(t) // no notes at all
	w := covnotesChatPost(t, s, `{"query":"anything"}`)
	events := covnotesChatEvents(t, w)

	sources := chatEvent(events, "sources")
	if sources == nil {
		t.Fatalf("no sources event: %+v", events)
	}
	if len(sources.Sources) != 0 {
		t.Fatalf("sources = %v, want empty", sources.Sources)
	}
	if sources.PrivateExcluded != 0 {
		t.Fatalf("private_excluded = %d, want 0", sources.PrivateExcluded)
	}
	answer := chatEvent(events, "answer")
	if answer == nil || answer.Answer != "No matching notes found in your archive." {
		t.Fatalf("answer = %+v, want the no-matches text", answer)
	}
	done := chatEvent(events, "done")
	if done == nil || done.Phase != "complete" {
		t.Fatalf("done = %+v, want phase complete", done)
	}
	// No status(llm) event: the model was never invoked.
	for _, ev := range events {
		if ev.Type == "status" && ev.Phase == "llm" {
			t.Fatalf("LLM must not be called when there are no sources")
		}
	}
}

func TestCovnotesArchiveChatAllPrivateExcludedRemotely(t *testing.T) {
	// Why: when EVERY match is high_private and routing is remote, the
	// answer must explain the exclusion so the user understands the gap.
	allowPrivateLLMHosts(t) // inferencer note binds chat to a loopback stub
	config.Reset()
	t.Cleanup(config.Reset)
	s := newTestServerWithEmbedder(t)

	// The stub is never called (no sources survive the privacy filter),
	// but binding must succeed for remote routing.
	stub := newChatStubServer(t, "should never be used")
	covnotesBindInferencer(t, s, stub.server.URL)

	// Only a high_private note exists, and it matches the query.
	priv := helperCreateNoteRaw(t, s, `{"title":"Private","body":"kubernetes secret notes","high_private":true}`)
	helperSyncSearchIndex(t, s, priv.ID)

	w := covnotesChatPost(t, s, `{"query":"kubernetes"}`)
	events := covnotesChatEvents(t, w)

	sources := chatEvent(events, "sources")
	if sources == nil {
		t.Fatalf("no sources event: %+v", events)
	}
	if sources.Routing == nil || sources.Routing.Source != "note" {
		t.Fatalf("routing = %+v, want remote note binding", sources.Routing)
	}
	if sources.PrivateExcluded != 1 {
		t.Fatalf("private_excluded = %d, want 1", sources.PrivateExcluded)
	}
	if len(sources.Sources) != 0 {
		t.Fatalf("private note leaked into sources: %+v", sources.Sources)
	}
	answer := chatEvent(events, "answer")
	if answer == nil {
		t.Fatalf("no answer event: %+v", events)
	}
	if !strings.Contains(answer.Answer, "highly private") || !strings.Contains(answer.Answer, "1") {
		t.Fatalf("answer = %q, want the private-exclusion explanation", answer.Answer)
	}
	done := chatEvent(events, "done")
	if done == nil || done.Phase != "complete" || done.PrivateExcluded != 1 {
		t.Fatalf("done = %+v, want complete with private_excluded=1", done)
	}
}

func TestCovnotesArchiveChatCompletionFailure(t *testing.T) {
	// Why: a model failure mid-stream must end with an error event +
	// done(phase=error) after the sources were already delivered.
	allowPrivateLLMHosts(t)
	config.Reset()
	t.Cleanup(config.Reset)
	// No retries/cooldowns: the 500 must fail fast instead of backing off.
	config.Get().LLM.RetryAttempts = 0
	config.Get().LLM.RetryDelayMS = 0
	config.Get().LLM.RequestCooldownMS = 0
	s := newTestServerWithEmbedder(t)

	// Stub that fails every completion with HTTP 500.
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "model exploded", http.StatusInternalServerError)
	}))
	t.Cleanup(stub.Close)
	covnotesBindInferencer(t, s, stub.URL)

	helperCreateNoteSync(t, s, "Public", "kubernetes migration notes", nil)

	w := covnotesChatPost(t, s, `{"query":"kubernetes"}`)
	events := covnotesChatEvents(t, w)

	// Sources were delivered before the failure.
	if sources := chatEvent(events, "sources"); sources == nil || len(sources.Sources) == 0 {
		t.Fatalf("sources must arrive before the completion failure: %+v", events)
	}
	// The llm status announces the model before the call.
	foundLLMStatus := false
	for _, ev := range events {
		if ev.Type == "status" && ev.Phase == "llm" {
			foundLLMStatus = true
		}
	}
	if !foundLLMStatus {
		t.Fatalf("no status(llm) event: %+v", events)
	}
	errEv := chatEvent(events, "error")
	if errEv == nil {
		t.Fatalf("no error event: %+v", events)
	}
	if !strings.Contains(errEv.Message, "chat model failed to answer") {
		t.Fatalf("error message = %q, want the completion failure text", errEv.Message)
	}
	if done := chatEvent(events, "done"); done == nil || done.Phase != "error" {
		t.Fatalf("done = %+v, want phase error", done)
	}
}

func TestCovnotesArchiveChatTypesFilter(t *testing.T) {
	// Why: the request's types array must restrict retrieval to those
	// note types — a leak here sends the wrong notes to the model.
	allowPrivateLLMHosts(t)
	config.Reset()
	t.Cleanup(config.Reset)
	s := newTestServerWithEmbedder(t)
	stub := newChatStubServer(t, "answer from recipe [1]")
	covnotesBindInferencer(t, s, stub.server.URL)

	recipe := helperCreateNoteSync(t, s, "Soup Recipe", "kubernetes cooking notes", nil)
	if _, err := s.db.Exec(`UPDATE notes SET type = 'recipe' WHERE id = ?`, recipe.ID); err != nil {
		t.Fatalf("set type: %v", err)
	}
	helperSyncSearchIndex(t, s, recipe.ID)
	standard := helperCreateNoteSync(t, s, "Plain Note", "kubernetes cooking notes", nil)

	w := covnotesChatPost(t, s, `{"query":"kubernetes","types":["recipe"]}`)
	events := covnotesChatEvents(t, w)
	sources := chatEvent(events, "sources")
	if sources == nil {
		t.Fatalf("no sources event: %+v", events)
	}
	ids := chatSourceIDs(sources)
	if !containsID(ids, recipe.ID) {
		t.Fatalf("recipe note %d missing from filtered sources: %v", recipe.ID, ids)
	}
	if containsID(ids, standard.ID) {
		t.Fatalf("standard note %d leaked through types=[recipe]: %v", standard.ID, ids)
	}
	// The stream completes with the stub's answer.
	answer := chatEvent(events, "answer")
	if answer == nil || answer.Answer != "answer from recipe [1]" {
		t.Fatalf("answer = %+v", answer)
	}
}

func TestCovnotesBuildChatContext(t *testing.T) {
	// Why: buildChatContext renders the RAG prompt; caps and formatting
	// decide what the model sees — and what it costs.
	cases := map[string]struct {
		sources []chatSource
		bodies  map[int64]string
		want    string
	}{
		"single source": {
			[]chatSource{{ID: 1, Title: "Title"}},
			map[int64]string{1: "body text"},
			"[1] Title\nbody text",
		},
		"path suffix when different from title": {
			[]chatSource{{ID: 1, Title: "Title", Path: "Root/Title"}},
			map[int64]string{1: "body"},
			"[1] Title (Root/Title)\nbody",
		},
		"path equal to title adds no suffix": {
			[]chatSource{{ID: 1, Title: "Title", Path: "Title"}},
			map[int64]string{1: "body"},
			"[1] Title\nbody",
		},
		"empty path adds no suffix": {
			[]chatSource{{ID: 1, Title: "Title", Path: ""}},
			map[int64]string{1: "body"},
			"[1] Title\nbody",
		},
		"two sources separated by blank line": {
			[]chatSource{{ID: 1, Title: "A"}, {ID: 2, Title: "B"}},
			map[int64]string{1: "a", 2: "b"},
			"[1] A\na\n\n[2] B\nb",
		},
		"empty body yields bare header": {
			[]chatSource{{ID: 1, Title: "Title"}},
			map[int64]string{1: ""},
			"[1] Title",
		},
		"missing body entry yields bare header": {
			[]chatSource{{ID: 1, Title: "Title"}},
			map[int64]string{},
			"[1] Title",
		},
		"body is trimmed": {
			[]chatSource{{ID: 1, Title: "Title"}},
			map[int64]string{1: "  padded  "},
			"[1] Title\npadded",
		},
		"no sources yields empty string": {
			nil,
			nil,
			"",
		},
	}
	for name, tc := range cases {
		// Why: each row pins one formatting rule of the prompt builder.
		t.Run(name, func(t *testing.T) {
			if got := buildChatContext(tc.sources, tc.bodies); got != tc.want {
				t.Fatalf("buildChatContext() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCovnotesBuildChatContextPerNoteCap(t *testing.T) {
	// Why: a single huge note must be truncated to chatPerNoteRunes so
	// one note cannot blow the whole context budget.
	body := strings.Repeat("x", chatPerNoteRunes+2000)
	out := buildChatContext(
		[]chatSource{{ID: 1, Title: "T"}},
		map[int64]string{1: body},
	)
	if !strings.HasSuffix(out, "…") {
		t.Fatalf("truncated body must end with an ellipsis, got suffix %q", out[len(out)-20:])
	}
	// Header "[1] T\n" (6 runes) + capped body (chatPerNoteRunes + ellipsis).
	wantRunes := len("[1] T\n") + chatPerNoteRunes + 1
	if got := utf8.RuneCountInString(out); got != wantRunes {
		t.Fatalf("rune count = %d, want %d (header + capped body + ellipsis)", got, wantRunes)
	}
}

func TestCovnotesBuildChatContextTotalCap(t *testing.T) {
	// Why: the total budget (chatContextRunes) bounds prompt size across
	// many sources; the builder must stop and mark the truncation.
	sources := make([]chatSource, 0, 10)
	bodies := map[int64]string{}
	for i := 0; i < 10; i++ {
		sources = append(sources, chatSource{ID: int64(i + 1), Title: fmt.Sprintf("T%d", i+1)})
		bodies[int64(i+1)] = strings.Repeat("y", chatPerNoteRunes) // at the per-note cap
	}
	out := buildChatContext(sources, bodies)
	if !strings.Contains(out, "…") {
		t.Fatal("total-cap truncation must be marked with an ellipsis")
	}
	if strings.Contains(out, "[5]") {
		t.Fatalf("builder must stop before the 5th source under the total cap, got:\n%.200s", out)
	}
	if got := utf8.RuneCountInString(out); got > chatContextRunes {
		t.Fatalf("output runes = %d, exceeds the %d budget", got, chatContextRunes)
	}
}
