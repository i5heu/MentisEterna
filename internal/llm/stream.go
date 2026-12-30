package llm

// Streaming chat completions (OpenAI-compatible SSE): used by the archive
// chat so the user sees reasoning ("thinking") and answer text as the model
// produces it instead of waiting for one blocking response.
//
// Thinking is captured from both places backends put it:
//   - `delta.reasoning_content` / `delta.reasoning` fields (DeepSeek-R1-style
//     and OpenRouter reasoning models),
//   - inline <think …> blocks inside the content itself (llama.cpp-style local
//     reasoning models) — split out by an incremental state machine that
//     survives tags split across chunk boundaries.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ChatDelta is one streamed piece of a chat completion. At most one of the
// two fields is populated per call; a chunk containing both thinking and
// answer text yields two deltas.
type ChatDelta struct {
	Thinking string
	Content  string
}

const (
	thinkOpenTag  = "<think"
	thinkCloseTag = "</think"
)

// thinkSplitter routes a stream of content chunks into thinking (inside
// <think …> … </think …>) and answer text, holding back partial tag
// sequences that straddle chunk boundaries.
type thinkSplitter struct {
	inThink  bool
	expectGt bool
	pending  strings.Builder
}

// feed consumes one content chunk and returns the newly-classified
// thinking and answer text (either may be empty).
func (ts *thinkSplitter) feed(s string) (thinking, content string) {
	if ts.expectGt {
		// A tag just matched and its ">" had not arrived yet: the canonical
		// forms are <think…> / </think…>, so consume exactly one ">".
		ts.expectGt = false
		if strings.HasPrefix(s, ">") {
			s = s[1:]
			if s == "" {
				return "", ""
			}
		}
	}
	ts.pending.WriteString(s)
	for {
		buf := ts.pending.String()
		tag := thinkCloseTag
		if !ts.inThink {
			tag = thinkOpenTag
		}
		if idx := strings.Index(buf, tag); idx >= 0 {
			ts.emit(buf[:idx], &thinking, &content)
			rest := buf[idx+len(tag):]
			// The canonical tag forms are <think…> and </think…>: consume
			// the closing ">" so it does not leak into the text that
			// follows — even when it only arrives in the NEXT chunk.
			if strings.HasPrefix(rest, ">") {
				rest = rest[1:]
			} else if rest == "" {
				ts.expectGt = true
			}
			ts.pending.Reset()
			ts.pending.WriteString(rest)
			ts.inThink = !ts.inThink
			continue
		}
		// No full tag: emit everything except a possible partial tag at the
		// very end (e.g. "<thi" — the rest arrives in a later chunk).
		keep := partialTagLen(buf, tag)
		cut := len(buf) - keep
		ts.emit(buf[:cut], &thinking, &content)
		rest := buf[cut:]
		ts.pending.Reset()
		ts.pending.WriteString(rest)
		return thinking, content
	}
}

// flush emits whatever a trailing partial tag was holding back.
func (ts *thinkSplitter) flush() (thinking, content string) {
	ts.emit(ts.pending.String(), &thinking, &content)
	ts.pending.Reset()
	return thinking, content
}

func (ts *thinkSplitter) emit(s string, thinking, content *string) {
	if s == "" {
		return
	}
	if ts.inThink {
		*thinking += s
	} else {
		*content += s
	}
}

// partialTagLen returns the length of the longest suffix of buf that is a
// strict prefix of tag (0 if none) — the part that must wait for more data.
func partialTagLen(buf, tag string) int {
	max := len(tag) - 1
	if max > len(buf) {
		max = len(buf)
	}
	for n := max; n > 0; n-- {
		if buf[len(buf)-n:] == tag[:n] {
			return n
		}
	}
	return 0
}

type chatStreamChoiceDelta struct {
	// Content is a flexString: providers that answer non-streaming content
	// as a parts array (see flexString) may stream deltas the same way,
	// and a non-flexible decode would silently drop those chunks (the
	// stream reader tolerates unmarshal errors).
	Content          flexString `json:"content"`
	ReasoningContent string     `json:"reasoning_content"`
	Reasoning        string     `json:"reasoning"`
}

type chatStreamChunk struct {
	Choices []struct {
		Delta chatStreamChoiceDelta `json:"delta"`
	} `json:"choices"`
	Usage *chatUsage `json:"usage"`
}

// CompleteStream sends a streaming chat completion. onDelta is called per
// classified piece (thinking or answer text) as it arrives; returning an
// error from onDelta aborts the stream read (used for "client went away").
// Returns the full answer and full thinking text (the inline <think …> tags
// stripped from the answer). Stats accounting mirrors Complete: usage is
// taken from the backend's final usage chunk when it sends one
// (stream_options.include_usage), else the call is counted with zero tokens.
//
// It is the pre-context compatibility wrapper; callers that hold a context
// (request handlers, job runs) should use CompleteStreamContext so a canceled
// ctx aborts the in-flight stream instead of pinning the backend's
// concurrency slot until the request timeout.
func (c *ChatClient) CompleteStream(messages []ChatMessage, onDelta func(ChatDelta) error) (string, string, error) {
	return c.CompleteStreamContext(context.Background(), messages, onDelta)
}

// CompleteStreamContext is the context-aware variant of CompleteStream: the
// request is built with http.NewRequestWithContext, so canceling ctx aborts
// the in-flight stream. The throttled transport honors req.Context() for
// cooldown waits, concurrency-slot waits, and retries, so a canceled run
// releases the backend's semaphore slot promptly rather than wedging it.
func (c *ChatClient) CompleteStreamContext(ctx context.Context, messages []ChatMessage, onDelta func(ChatDelta) error) (string, string, error) {
	internal := make([]chatMessage, len(messages))
	for i, m := range messages {
		internal[i] = chatMessage(m)
	}
	start := time.Now()
	answer, thinking, usage, err := c.doCompleteStream(ctx, internal, onDelta)
	stats := CallStats{
		Usage:            c.Usage,
		Source:           c.Source,
		Provider:         c.Provider,
		BaseURL:          c.BaseURL,
		Model:            c.Model,
		OK:               err == nil,
		PromptTokens:     usage.promptTokens(),
		CompletionTokens: usage.completionTokens(),
		TotalTokens:      usage.totalTokens(),
		DurationMS:       time.Since(start).Milliseconds(),
	}
	if err != nil {
		stats.Error = err.Error()
	}
	c.emitCallStats(stats)
	return answer, thinking, err
}

func (c *ChatClient) doCompleteStream(ctx context.Context, messages []chatMessage, onDelta func(ChatDelta) error) (string, string, *chatUsage, error) {
	reqBody := chatCompletionRequest{
		Model:         c.Model,
		Messages:      messages,
		Stream:        true,
		StreamOptions: &chatStreamOptions{IncludeUsage: true},
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", "", nil, fmt.Errorf("marshal request: %w", err)
	}

	url := OpenAIEndpoint(c.BaseURL, "chat/completions")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return "", "", nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", nil, fmt.Errorf("llm request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		// Bounded preview: a hostile provider must not be able to force an
		// unbounded error-body read (M-14). ReadString(0) previously read to
		// EOF — a multi-GB error page would OOM the server.
		body := readErrorPreview(resp.Body)
		return "", "", nil, fmt.Errorf("llm request to %s returned %d: %s", url, resp.StatusCode, body)
	}

	var (
		answer   strings.Builder
		thinking strings.Builder
		splitter thinkSplitter
		usage    *chatUsage
	)
	emit := func(d ChatDelta) error {
		if d.Thinking == "" && d.Content == "" {
			return nil
		}
		if onDelta != nil {
			return onDelta(d)
		}
		return nil
	}

	// The total stream is bounded as well as the per-line buffer: a hostile
	// provider cannot stream unbounded bytes into memory (M-14).
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, maxChatResponseBytes))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue // SSE comment / separator
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue // not an SSE data line
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}
		var chunk chatStreamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue // tolerate keep-alives/unknown frames
		}
		if chunk.Usage != nil {
			usage = chunk.Usage
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.ReasoningContent != "" {
				thinking.WriteString(ch.Delta.ReasoningContent)
				if err := emit(ChatDelta{Thinking: ch.Delta.ReasoningContent}); err != nil {
					return answer.String(), thinking.String(), usage, err
				}
			}
			if ch.Delta.Reasoning != "" {
				thinking.WriteString(ch.Delta.Reasoning)
				if err := emit(ChatDelta{Thinking: ch.Delta.Reasoning}); err != nil {
					return answer.String(), thinking.String(), usage, err
				}
			}
			if ch.Delta.Content != "" {
				t, a := splitter.feed(string(ch.Delta.Content))
				if t != "" {
					thinking.WriteString(t)
					if err := emit(ChatDelta{Thinking: t}); err != nil {
						return answer.String(), thinking.String(), usage, err
					}
				}
				if a != "" {
					answer.WriteString(a)
					if err := emit(ChatDelta{Content: a}); err != nil {
						return answer.String(), thinking.String(), usage, err
					}
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return answer.String(), thinking.String(), usage, fmt.Errorf("llm stream read: %w", err)
	}
	// Stream ended without [DONE] (some backends omit it): flush whatever
	// a partial tag was holding back.
	t, a := splitter.flush()
	thinking.WriteString(t)
	answer.WriteString(a)
	if err := emit(ChatDelta{Thinking: t, Content: a}); err != nil {
		return answer.String(), thinking.String(), usage, err
	}
	return answer.String(), thinking.String(), usage, nil
}
