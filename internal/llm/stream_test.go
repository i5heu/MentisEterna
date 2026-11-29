package llm

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// streamFrame is one SSE data payload of a streaming chat completion.
func streamFrame(delta chatStreamChoiceDelta) string {
	chunk := fmt.Sprintf(`{"choices":[{"delta":{"content":%q,"reasoning_content":%q,"reasoning":%q}}]}`,
		delta.Content, delta.ReasoningContent, delta.Reasoning)
	return "data: " + chunk + "\n\n"
}

// newStreamStub serves an SSE chat completion from the given frames (raw
// strings; each is written as one SSE event line) plus the final usage frame
// and [DONE].
func newStreamStub(t *testing.T, frames []string, usageFrame string, done bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, f := range frames {
			_, _ = fmt.Fprint(w, f)
			flusher.Flush()
		}
		if usageFrame != "" {
			_, _ = fmt.Fprint(w, usageFrame)
			flusher.Flush()
		}
		if done {
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCompleteStreamContentAndThinkingFields(t *testing.T) {
	frames := []string{
		streamFrame(chatStreamChoiceDelta{ReasoningContent: "let me "}),
		streamFrame(chatStreamChoiceDelta{ReasoningContent: "check the notes"}),
		streamFrame(chatStreamChoiceDelta{Content: "Answer part one. "}),
		streamFrame(chatStreamChoiceDelta{Content: "Answer part two [1]."}),
	}
	srv := newStreamStub(t, frames, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n", true)

	c := NewChatClient(srv.URL, "m")
	var deltas []ChatDelta
	answer, thinking, err := c.CompleteStream([]ChatMessage{{Role: "user", Content: "q"}}, func(d ChatDelta) error {
		deltas = append(deltas, d)
		return nil
	})
	if err != nil {
		t.Fatalf("CompleteStream: %v", err)
	}
	if answer != "Answer part one. Answer part two [1]." {
		t.Errorf("answer = %q", answer)
	}
	if thinking != "let me check the notes" {
		t.Errorf("thinking = %q", thinking)
	}
	var contents, thinks []string
	for _, d := range deltas {
		if d.Content != "" {
			contents = append(contents, d.Content)
		}
		if d.Thinking != "" {
			thinks = append(thinks, d.Thinking)
		}
	}
	if strings.Join(thinks, "") != thinking || strings.Join(contents, "") != answer {
		t.Errorf("deltas do not reassemble the full text: %+v", deltas)
	}
}

// Reasoning models behind OpenRouter use `reasoning` instead of
// `reasoning_content`; both must count as thinking.
func TestCompleteStreamReasoningFieldVariant(t *testing.T) {
	frames := []string{
		streamFrame(chatStreamChoiceDelta{Reasoning: "variant thinking"}),
		streamFrame(chatStreamChoiceDelta{Content: "ok"}),
	}
	srv := newStreamStub(t, frames, "", false)
	c := NewChatClient(srv.URL, "m")
	answer, thinking, err := c.CompleteStream(nil, nil)
	if err != nil {
		t.Fatalf("CompleteStream: %v", err)
	}
	if thinking != "variant thinking" || answer != "ok" {
		t.Errorf("answer=%q thinking=%q", answer, thinking)
	}
}

// <think …> blocks inside the content itself must be split out of the answer
// — including tags that straddle chunk boundaries.
func TestCompleteStreamSplitsInlineThinkTags(t *testing.T) {
	frames := []string{
		streamFrame(chatStreamChoiceDelta{Content: "<think"}),
		streamFrame(chatStreamChoiceDelta{Content: ">step one. step two"}),
		streamFrame(chatStreamChoiceDelta{Content: "…</thi"}),
		streamFrame(chatStreamChoiceDelta{Content: "nk>"}),
		streamFrame(chatStreamChoiceDelta{Content: "The visible answer"}),
	}
	srv := newStreamStub(t, frames, "", true)
	c := NewChatClient(srv.URL, "m")
	answer, thinking, err := c.CompleteStream(nil, func(ChatDelta) error { return nil })
	if err != nil {
		t.Fatalf("CompleteStream: %v", err)
	}
	if thinking != "step one. step two…" {
		t.Errorf("thinking = %q", thinking)
	}
	if answer != "The visible answer" {
		t.Errorf("answer = %q", answer)
	}
}

func TestCompleteStreamNoTrailingDone(t *testing.T) {
	frames := []string{
		streamFrame(chatStreamChoiceDelta{Content: "no done marker"}),
	}
	srv := newStreamStub(t, frames, "", false)
	c := NewChatClient(srv.URL, "m")
	answer, _, err := c.CompleteStream(nil, nil)
	if err != nil {
		t.Fatalf("CompleteStream: %v", err)
	}
	if answer != "no done marker" {
		t.Errorf("answer = %q", answer)
	}
}

func TestCompleteStreamHTTPErr(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no key", http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	c := NewChatClient(srv.URL, "m")
	_, _, err := c.CompleteStream(nil, nil)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 error, got %v", err)
	}
}

// onDelta returning an error must abort the stream read.
func TestCompleteStreamDeltaAbort(t *testing.T) {
	frames := []string{
		streamFrame(chatStreamChoiceDelta{Content: "one "}),
		streamFrame(chatStreamChoiceDelta{Content: "two"}),
	}
	srv := newStreamStub(t, frames, "", true)
	c := NewChatClient(srv.URL, "m")
	calls := 0
	answer, _, err := c.CompleteStream(nil, func(ChatDelta) error {
		calls++
		return fmt.Errorf("client gone")
	})
	if err == nil || !strings.Contains(err.Error(), "client gone") {
		t.Fatalf("expected abort error, got %v", err)
	}
	if calls != 1 {
		t.Errorf("abort after first delta, got %d delta callbacks", calls)
	}
	if answer != "one " {
		t.Errorf("partial answer = %q", answer)
	}
}

// Every completion (streaming included) must land in the call-stats ledger
// with the backend-reported usage and the outcome.
func TestCompleteStreamEmitsCallStats(t *testing.T) {
	frames := []string{
		streamFrame(chatStreamChoiceDelta{Content: "tracked"}),
	}
	usageFrame := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\n"
	srv := newStreamStub(t, frames, usageFrame, true)

	var mu sync.Mutex
	var got []CallStats
	SetCallStatsSink(func(s CallStats) {
		mu.Lock()
		got = append(got, s)
		mu.Unlock()
	})
	t.Cleanup(func() { SetCallStatsSink(nil) })

	c := NewChatClient(srv.URL, "m")
	if _, _, err := c.CompleteStream(nil, nil); err != nil {
		t.Fatalf("CompleteStream: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("stats records = %d, want 1", len(got))
	}
	s := got[0]
	if !s.OK || s.PromptTokens != 3 || s.CompletionTokens != 2 || s.TotalTokens != 5 {
		t.Errorf("stats = %+v", s)
	}
	if s.Model != "m" || s.DurationMS < 0 {
		t.Errorf("stats model/duration = %+v", s)
	}
}

func TestPartialTagLen(t *testing.T) {
	cases := []struct {
		buf, tag string
		want     int
	}{
		{"abc", "<think", 0},
		{"abc<", "<think", 1},
		{"abc<thi", "<think", 4},
		{"abc</thin", "</think", 6},
		{"abc<xyz", "<think", 0},
		{"", "<think", 0},
		{"<thin", "<think", 5},
	}
	for _, c := range cases {
		if got := partialTagLen(c.buf, c.tag); got != c.want {
			t.Errorf("partialTagLen(%q, %q) = %d, want %d", c.buf, c.tag, got, c.want)
		}
	}
}
