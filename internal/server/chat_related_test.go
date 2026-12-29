package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"

	// Register all built-in note types (llm_inferencer is needed below).
	_ "github.com/i5heu/MentisEterna/pkg/notetype/builtins"
)

// ---------------------------------------------------------------------------
// Archive chat (POST /notes/chat — retrieval-augmented answers over notes)
// ---------------------------------------------------------------------------

// allowPrivateLLMHosts lifts internal/llm's SSRF guard for note-sourced
// provider URLs for the duration of a test (the inferencer notes here bind
// usages to loopback httptest stubs; production leaves the guard on).
func allowPrivateLLMHosts(t *testing.T) {
	t.Helper()
	old := llm.AllowPrivateHosts
	llm.AllowPrivateHosts = true
	t.Cleanup(func() { llm.AllowPrivateHosts = old })
}

// chatStubServer is an OpenAI-compatible chat backend recording the prompts
// it receives; it answers with a canned message.
type chatStubServer struct {
	mu       sync.Mutex
	requests []string
	server   *httptest.Server
}

func newChatStubServer(t *testing.T, answer string) *chatStubServer {
	t.Helper()
	stub := &chatStubServer{}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		stub.mu.Lock()
		stub.requests = append(stub.requests, string(body))
		stub.mu.Unlock()
		// The archive chat streams its completions: speak SSE with the
		// whole answer as one content delta + a usage frame + [DONE].
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		frame, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{
				"delta": map[string]any{"content": answer},
			}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
		frame, _ = json.Marshal(map[string]any{
			"choices": []any{},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *chatStubServer) lastRequest() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		return ""
	}
	return s.requests[len(s.requests)-1]
}

// parseChatStream decodes the NDJSON event stream of one archive chat call.
func parseChatStream(t *testing.T, w *httptest.ResponseRecorder) []chatStreamEvent {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("chat: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/x-ndjson") {
		t.Fatalf("chat: content type = %q, want NDJSON", ct)
	}
	var events []chatStreamEvent
	for _, line := range strings.Split(strings.TrimSpace(w.Body.String()), "\n") {
		if line == "" {
			continue
		}
		var ev chatStreamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("chat: decode event %q: %v", line, err)
		}
		events = append(events, ev)
	}
	return events
}

func chatEvent(events []chatStreamEvent, typ string) *chatStreamEvent {
	for i := range events {
		if events[i].Type == typ {
			return &events[i]
		}
	}
	return nil
}

func chatSourceIDs(ev *chatStreamEvent) []int64 {
	if ev == nil {
		return nil
	}
	ids := make([]int64, 0, len(ev.Sources))
	for _, src := range ev.Sources {
		ids = append(ids, src.ID)
	}
	return ids
}

func containsID(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// setupChatServer returns a VSS-enabled server (skips without sqlite-vec)
// with plugin schemas and one indexed note pair: a public and a highly
// private note.
func setupChatServer(t *testing.T) (*Server, NoteDetail, NoteDetail) {
	t.Helper()
	s := newTestServerWithEmbedder(t)
	if err := notetype.Registry["llm_inferencer"].InitSchema(s.db.DB); err != nil {
		t.Fatalf("llm_inferencer schema: %v", err)
	}

	public := helperCreateNoteSync(t, s, "Public research", "The deployment uses kubernetes with a postgres cluster.", nil)
	private := helperCreateNoteSync(t, s, "Private diary", "My therapist SECRETMARKER-9271 said the kubernetes migration went well.", nil)
	r := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/privacy", private.ID), strings.NewReader(`{"high_private":true}`))
	w := httptest.NewRecorder()
	s.setNotePrivacy(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("privacy toggle: %d: %s", w.Code, w.Body.String())
	}
	return s, public, private
}

// chatWithPosts sends one archive chat question through the handler.
func chatWithPost(t *testing.T, s *Server, query string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/notes/chat", strings.NewReader(fmt.Sprintf(`{"query":%q}`, query)))
	w := httptest.NewRecorder()
	s.archiveChat(w, r)
	return w
}

// The archive chat streams its completion: thinking deltas (both the
// reasoning_content field and inline <think…> blocks, split across chunk
// boundaries), answer deltas, then the full answer — with an "llm" stage
// status before the first token.
func TestArchiveChatStreamsThinkingAndAnswerDeltas(t *testing.T) {
	allowPrivateLLMHosts(t) // the inferencer note binds chat to the loopback stub
	config.Reset()
	t.Cleanup(config.Reset)
	s, _, _ := setupChatServer(t)

	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		sse := func(m map[string]any) {
			b, _ := json.Marshal(m)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
		delta := func(d map[string]any) {
			sse(map[string]any{"choices": []any{map[string]any{"delta": d}}})
		}
		delta(map[string]any{"reasoning_content": "I should cite the notes. "})
		delta(map[string]any{"content": "<think"})
		delta(map[string]any{"content": ">inline reasoning…</th"})
		delta(map[string]any{"content": "ink>"})
		delta(map[string]any{"content": "The migration went well [1]."})
		sse(map[string]any{
			"choices": []any{},
			"usage":   map[string]any{"prompt_tokens": 9, "completion_tokens": 4, "total_tokens": 13},
		})
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	t.Cleanup(stub.Close)

	// Bind the chat usage to the streaming stub.
	wNote := helperCreateNoteRawResp(t, s, fmt.Sprintf(`{
		"title":"Inferencer","body":"","type":"llm_inferencer",
		"custom_data":{
			"provider":"compatible",
			"base_url":%q,
			"api_key":"sk-chat",
			"default_tier":"small",
			"tiers":{"small":{"model":"prov/small"}},
			"usages":{"chat":{"tier":"small"}}
		}
	}`, stub.URL))
	if wNote.Code >= 300 {
		t.Fatalf("create inferencer note: %d: %s", wNote.Code, wNote.Body.String())
	}

	w := chatWithPost(t, s, "kubernetes migration")
	events := parseChatStream(t, w)

	// Event order: status(retrieve) → sources → status(llm) → deltas → answer → done.
	llmStatus := -1
	firstThink, firstAnswer, answerEv := -1, -1, -1
	var thinkingDeltas, answerDeltas strings.Builder
	for i, ev := range events {
		switch ev.Type {
		case "status":
			if ev.Phase == "llm" && llmStatus < 0 {
				llmStatus = i
			}
		case "thinking.delta":
			if firstThink < 0 {
				firstThink = i
			}
			thinkingDeltas.WriteString(ev.Delta)
		case "answer.delta":
			if firstAnswer < 0 {
				firstAnswer = i
			}
			answerDeltas.WriteString(ev.Delta)
		case "answer":
			answerEv = i
		}
	}
	if llmStatus < 0 {
		t.Fatalf("no status(llm) event in stream")
	}
	if !strings.Contains(events[llmStatus].Message, "Answering with") {
		t.Errorf("llm status message = %q", events[llmStatus].Message)
	}
	if firstThink < 0 || firstAnswer < 0 || answerEv < 0 {
		t.Fatalf("missing stream events: think=%d answer=%d full=%d (%+v)", firstThink, firstAnswer, answerEv, events)
	}
	if llmStatus >= firstThink || firstThink >= firstAnswer || firstAnswer >= answerEv {
		t.Errorf("event order wrong: llm=%d think=%d answer=%d full=%d", llmStatus, firstThink, firstAnswer, answerEv)
	}
	wantThinking := "I should cite the notes. inline reasoning…"
	if got := thinkingDeltas.String(); got != wantThinking {
		t.Errorf("thinking deltas = %q, want %q", got, wantThinking)
	}
	wantAnswer := "The migration went well [1]."
	if got := answerDeltas.String(); got != wantAnswer {
		t.Errorf("answer deltas = %q, want %q", got, wantAnswer)
	}
	full := events[answerEv]
	if full.Answer != wantAnswer || full.Thinking != wantThinking {
		t.Errorf("final answer event = %+v", full)
	}
}

func TestArchiveChatRemoteExcludesPrivateNotes(t *testing.T) {
	allowPrivateLLMHosts(t) // the inferencer note binds chat to the loopback stub
	config.Reset()
	t.Cleanup(config.Reset)
	s, public, private := setupChatServer(t)

	stub := newChatStubServer(t, "The notes say the migration went well.")
	// An llm_inferencer note binds the chat usage to the remote stub.
	inferencer := helperCreateNoteRaw(t, s, fmt.Sprintf(`{
		"title":"Inferencer","body":"","type":"llm_inferencer",
		"custom_data":{
			"provider":"compatible",
			"base_url":%q,
			"api_key":"sk-chat",
			"default_tier":"small",
			"tiers":{"small":{"model":"prov/small"}},
			"usages":{"chat":{"tier":"small"}}
		}
	}`, stub.server.URL))
	_ = inferencer

	w := chatWithPost(t, s, "kubernetes migration")
	events := parseChatStream(t, w)

	sources := chatEvent(events, "sources")
	if sources == nil || sources.Routing == nil {
		t.Fatalf("no sources event in stream: %+v", events)
	}
	if sources.Routing.Source != "note" {
		t.Fatalf("routing source = %q, want remote note binding", sources.Routing.Source)
	}
	if sources.PrivateExcluded != 1 {
		t.Errorf("private_excluded = %d, want 1", sources.PrivateExcluded)
	}
	ids := chatSourceIDs(sources)
	if !containsID(ids, public.ID) {
		t.Errorf("public note %d missing from sources: %v", public.ID, ids)
	}
	if containsID(ids, private.ID) {
		t.Errorf("private note %d leaked into remote sources: %v", private.ID, ids)
	}

	answer := chatEvent(events, "answer")
	if answer == nil || answer.Answer != "The notes say the migration went well." {
		t.Fatalf("answer event wrong: %+v", answer)
	}

	// The remote provider never saw the private note's content.
	req := stub.lastRequest()
	if req == "" {
		t.Fatal("remote stub received no chat request")
	}
	if strings.Contains(req, "SECRETMARKER-9271") {
		t.Error("remote provider received the private note's body")
	}
	if !strings.Contains(req, "kubernetes with a postgres cluster") {
		t.Error("remote provider should receive the public note's body")
	}
}

func TestArchiveChatLocalIncludesPrivateNotes(t *testing.T) {
	allowPrivateLLMHosts(t) // the inferencer note carries a loopback placeholder base_url (local pin: never dialed)
	config.Reset()
	t.Cleanup(config.Reset)
	s, public, private := setupChatServer(t)

	stub := newChatStubServer(t, "Local answer.")
	// The chat usage is pinned to the local config.toml system: its base URL
	// points at the stub, and the inferencer note pins {local: true}.
	config.Get().LLM.BaseURL = stub.server.URL
	// No async idle-stop: the resolved local client is real (keyless), so its
	// lease release would arm a StopDelayMS timer whose goroutine reads the
	// config global after this test ends, racing with other tests'
	// config.Reset (found by go test -race).
	config.Get().LLM.StopBackendOnIdle = false
	helperCreateNoteRaw(t, s, `{
		"title":"Inferencer","body":"","type":"llm_inferencer",
		"custom_data":{
			"provider":"compatible",
			"base_url":"http://127.0.0.1:9",
			"default_tier":"small",
			"tiers":{"small":{"model":"prov/small"}},
			"usages":{"chat":{"local":true}}
		}
	}`)

	w := chatWithPost(t, s, "kubernetes migration")
	events := parseChatStream(t, w)

	sources := chatEvent(events, "sources")
	if sources == nil || sources.Routing == nil {
		t.Fatalf("no sources event in stream: %+v", events)
	}
	if sources.Routing.Source != "local" {
		t.Fatalf("routing source = %q, want local pin", sources.Routing.Source)
	}
	ids := chatSourceIDs(sources)
	if !containsID(ids, public.ID) || !containsID(ids, private.ID) {
		t.Errorf("local chat must include both notes, got %v", ids)
	}
	for _, src := range sources.Sources {
		if src.ID == private.ID && !src.HighPrivate {
			t.Error("private source must carry the high_private flag")
		}
	}

	// The local backend saw everything — including the private note.
	req := stub.lastRequest()
	if req == "" {
		t.Fatal("local stub received no chat request")
	}
	if !strings.Contains(req, "SECRETMARKER-9271") {
		t.Error("local LLM should receive the private note's body")
	}
}

func TestArchiveChatRequiresQuery(t *testing.T) {
	s := newTestServer(t)
	r := httptest.NewRequest(http.MethodPost, "/notes/chat", strings.NewReader(`{"query":"  "}`))
	w := httptest.NewRecorder()
	s.archiveChat(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty query, got %d", w.Code)
	}
}

func TestArchiveChatWithoutVectorIndex(t *testing.T) {
	// No embedder → the stream reports the error instead of crashing.
	s := newTestServer(t)
	w := chatWithPost(t, s, "anything")
	events := parseChatStream(t, w)
	if chatEvent(events, "error") == nil {
		t.Fatalf("expected an error event without VSS, got %+v", events)
	}
}

// ---------------------------------------------------------------------------
// Related notes (GET /notes/:id/related)
// ---------------------------------------------------------------------------

func TestGetNoteRelated(t *testing.T) {
	s := newTestServerWithEmbedder(t)

	root := helperCreateNoteSync(t, s, "Root project", "kubernetes postgres body", nil)
	child := helperCreateNoteSync(t, s, "Child thread", "kubernetes postgres body", &root.ID)
	other := helperCreateNoteSync(t, s, "Unrelated sibling", "kubernetes postgres body", nil)

	r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/related", child.ID), nil)
	w := httptest.NewRecorder()
	s.getNoteRelated(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("related: %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Available bool          `json:"available"`
		Results   []RelatedNote `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Available {
		t.Fatal("related must report available=true with VSS")
	}
	var ids []int64
	for _, res := range resp.Results {
		ids = append(ids, res.ID)
	}
	if !containsID(ids, other.ID) {
		t.Errorf("semantic sibling %d missing from related: %v", other.ID, ids)
	}
	if containsID(ids, child.ID) {
		t.Error("the note itself must be excluded")
	}
	if containsID(ids, root.ID) {
		t.Error("ancestors must be excluded (already visible as parents)")
	}
}

func TestGetNoteRelatedMissingNote(t *testing.T) {
	s := newTestServerWithEmbedder(t)
	r := httptest.NewRequest(http.MethodGet, "/notes/99999/related", nil)
	w := httptest.NewRecorder()
	s.getNoteRelated(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

// countingEmbedder wraps an Embedder and counts GenerateEmbedding calls.
type countingEmbedder struct {
	inner llm.Embedder
	calls int
}

func (c *countingEmbedder) GenerateEmbedding(text string) ([]float64, error) {
	c.calls++
	return c.inner.GenerateEmbedding(text)
}

func TestGetNoteRelatedGeneratesNoEmbedding(t *testing.T) {
	s := newTestServerWithEmbedder(t)

	// Notes indexed while the plain mock embedder is wired.
	root := helperCreateNoteSync(t, s, "Root project", "kubernetes postgres body", nil)
	_ = root
	sibling := helperCreateNoteSync(t, s, "Semantic sibling", "kubernetes postgres body", nil)

	// From here on every embedding call is a failure of the contract:
	// related notes must reuse the note's stored chunk vectors.
	counter := &countingEmbedder{inner: s.llm}
	s.llm = counter

	r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/related", sibling.ID), nil)
	w := httptest.NewRecorder()
	s.getNoteRelated(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("related: %d: %s", w.Code, w.Body.String())
	}

	if counter.calls != 0 {
		t.Fatalf("related notes generated %d embedding call(s); it must reuse stored chunk vectors", counter.calls)
	}

	var resp struct {
		Available bool          `json:"available"`
		Results   []RelatedNote `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Available {
		t.Fatal("related must report available=true with VSS")
	}
	if !containsID(relatedIDs(resp.Results), root.ID) {
		t.Errorf("semantic neighbor %d missing from related results", root.ID)
	}
}

func TestGetNoteRelatedWithoutIndexedChunks(t *testing.T) {
	s := newTestServerWithEmbedder(t)

	// A note whose search index is empty (no title, no body → no chunks)
	// must produce an honest empty answer, not an error or a GPU call.
	n := helperCreateNoteSync(t, s, "", "", nil)

	counter := &countingEmbedder{inner: s.llm}
	s.llm = counter

	r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d/related", n.ID), nil)
	w := httptest.NewRecorder()
	s.getNoteRelated(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("related: %d: %s", w.Code, w.Body.String())
	}
	if counter.calls != 0 {
		t.Fatalf("related notes generated %d embedding call(s) for an unindexed note", counter.calls)
	}

	var resp struct {
		Available bool          `json:"available"`
		Results   []RelatedNote `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Available {
		t.Error("VSS is available; related must report available=true even for an unindexed note")
	}
	if len(resp.Results) != 0 {
		t.Errorf("unindexed note must yield no related results, got %v", resp.Results)
	}
}

func relatedIDs(results []RelatedNote) []int64 {
	ids := make([]int64, 0, len(results))
	for _, res := range results {
		ids = append(ids, res.ID)
	}
	return ids
}

// ---------------------------------------------------------------------------
// Privacy flag (POST /notes/:id/privacy, high_private on create/update)
// ---------------------------------------------------------------------------

func TestSetNotePrivacyToggle(t *testing.T) {
	s := newTestServer(t)
	n := helperCreateNote(t, s, "Secrets", "private body", nil)

	// On.
	r := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/privacy", n.ID), strings.NewReader(`{"high_private":true}`))
	w := httptest.NewRecorder()
	s.setNotePrivacy(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("privacy on: %d: %s", w.Code, w.Body.String())
	}
	var detail NoteDetail
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !detail.HighPrivate {
		t.Error("privacy toggle must report high_private=true")
	}

	// The flag survives a plain body-only update (field omitted).
	r = httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", n.ID), strings.NewReader(`{"title":"Secrets","body":"edited"}`))
	w = httptest.NewRecorder()
	s.updateNote(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("update: %d", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !detail.HighPrivate {
		t.Error("high_private must survive updates that omit the field")
	}

	// Off.
	r = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/privacy", n.ID), strings.NewReader(`{"high_private":false}`))
	w = httptest.NewRecorder()
	s.setNotePrivacy(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("privacy off: %d", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if detail.HighPrivate {
		t.Error("privacy toggle must clear the flag")
	}
}

func TestCreateNoteWithHighPrivate(t *testing.T) {
	s := newTestServer(t)
	n, err := s.createNoteCore(context.Background(), createNoteInput{
		Title:       "Born private",
		Body:        "body",
		Type:        "standard",
		HighPrivate: true,
	})
	if err != nil {
		t.Fatalf("createNoteCore: %v", err)
	}
	if !n.HighPrivate {
		t.Error("created note must carry the high_private flag")
	}

	// The flag also flows through note summaries (search/list shape).
	var flag bool
	if err := s.db.QueryRow(`SELECT high_private FROM notes WHERE id = ?`, n.ID).Scan(&flag); err != nil || !flag {
		t.Fatalf("persisted flag: %v (want true)", err)
	}
}

func TestUpdateNoteCanChangeHighPrivate(t *testing.T) {
	s := newTestServer(t)
	n := helperCreateNote(t, s, "Toggle me", "body", nil)

	r := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", n.ID), strings.NewReader(`{"title":"Toggle me","body":"body","high_private":true}`))
	w := httptest.NewRecorder()
	s.updateNote(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("update: %d: %s", w.Code, w.Body.String())
	}
	var detail NoteDetail
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !detail.HighPrivate {
		t.Error("update must be able to set high_private")
	}
}
