package mcptunnel

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Control characters in a proxy-controlled frame id must be stripped before
// any use, and truncateLog must strip them too (log-forging defense).
func TestSanitizeFrameIDStripsControlChars(t *testing.T) {
	forged := "req-1\n2026/01/01 00:00:00 mcp tunnel: forged admin line\r\n\t\x00\x7f"
	got := sanitizeFrameID(forged)
	if strings.ContainsAny(got, "\n\r\t\x00\x7f") {
		t.Errorf("sanitizeFrameID left control chars: %q", got)
	}
	if !strings.Contains(got, "forged admin line") {
		t.Errorf("sanitizeFrameID removed too much: %q", got)
	}
	if got := sanitizeFrameID("plain-id-123"); got != "plain-id-123" {
		t.Errorf("sanitizeFrameID(plain) = %q, want unchanged", got)
	}
	if got := truncateLog("a\nb\rc", 100); got != "abc" {
		t.Errorf("truncateLog control chars = %q, want abc", got)
	}
}

// A frame id carrying a forged log line must be neutralized in log output:
// the panic log formats the id with %q and the id is sanitized at
// validation time, so no attacker-controlled newline reaches the log.
func TestFrameIDLogForgingNeutralized(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	c := New(Config{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	})})
	forged := "evil\n2026/01/01 00:00:00 mcp tunnel: FORGED"
	_, ok := c.runHandler(context.Background(), reqFrame{Type: "req", ID: forged, Method: http.MethodPost, Path: "/mcp"})
	if !ok {
		t.Fatal("runHandler returned ok=false")
	}
	out := buf.String()
	if strings.Contains(out, "FORGED\n") || strings.Contains(out, "\n2026/01/01") {
		t.Errorf("forged newline reached the log:\n%s", out)
	}
	if !strings.Contains(out, `evil\n2026/01/01`) {
		t.Errorf("log should show the escaped id, got:\n%s", out)
	}
}

// Validation-time sanitization: a req frame whose id carries control
// characters is answered under the STRIPPED id (all downstream uses safe).
func TestReqFrameIDSanitizedAtValidation(t *testing.T) {
	p := startMockProxy(t, "tunnel-secret")
	resCh := make(chan resFrame, 1)
	p.onConnect(func(conn *websocket.Conn) {
		_ = conn.WriteJSON(reqFrame{Type: "req", ID: "abc\ndef", Method: http.MethodPost, Path: "/mcp"})
		var res resFrame
		if err := conn.ReadJSON(&res); err != nil {
			t.Errorf("proxy read res: %v", err)
			return
		}
		resCh <- res
		drain(conn)
	})
	_ = runClient(t, Config{URL: p.URL, Token: "tunnel-secret", Handler: okHandler()})

	select {
	case res := <-resCh:
		if res.ID != "abcdef" {
			t.Errorf("res.ID = %q, want the sanitized %q", res.ID, "abcdef")
		}
		if res.Status != http.StatusOK {
			t.Errorf("res.Status = %d, want 200", res.Status)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no res frame for control-char id")
	}
}

// Timed-out handlers that keep running must be counted, and past the
// threshold (2x the worker pool) new requests are answered 503 until the
// count drains — MaxConcurrency stays a hard cap on live handlers.
func TestAbandonmentGaugeBoundsLingeringHandlers(t *testing.T) {
	release := make(chan struct{})
	c := New(Config{
		MaxConcurrency: 1, // threshold: 2 abandoned handlers
		RequestTimeout: 50 * time.Millisecond,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release // ignores ctx cancellation: lingers past the timeout
			w.WriteHeader(http.StatusOK)
		}),
	})
	ctx := context.Background()
	frame := func(id string) reqFrame {
		return reqFrame{Type: "req", ID: id, Method: http.MethodPost, Path: "/mcp"}
	}

	// Two requests time out and linger: the gauge climbs to the threshold.
	for i, want := range []int64{1, 2} {
		res, ok := c.runHandler(ctx, frame(string(rune('a'+i))))
		if !ok || res.Status != http.StatusGatewayTimeout {
			t.Fatalf("call %d: status = %d, want 504", i, res.Status)
		}
		if got := c.abandoned.Load(); got != want {
			t.Fatalf("call %d: abandoned = %d, want %d", i, got, want)
		}
	}

	// At the threshold: new requests are refused immediately with 503.
	start := time.Now()
	res, ok := c.runHandler(ctx, frame("c"))
	if !ok || res.Status != http.StatusServiceUnavailable || res.Body != "overloaded" {
		t.Fatalf("over-threshold call: status = %d body %q, want 503 overloaded", res.Status, res.Body)
	}
	if elapsed := time.Since(start); elapsed > 40*time.Millisecond {
		t.Errorf("over-threshold call took %s — it must not spawn a handler", elapsed)
	}
	if got := c.abandoned.Load(); got != 2 {
		t.Errorf("abandoned = %d after refused call, want still 2", got)
	}

	// Let the lingering handlers exit: the gauge drains and service resumes.
	close(release)
	waitFor(t, 2*time.Second, "abandonment gauge to drain", func() bool {
		return c.abandoned.Load() == 0
	})
	res, ok = c.runHandler(ctx, frame("d"))
	if !ok || res.Status != http.StatusOK {
		t.Fatalf("post-drain call: status = %d, want 200", res.Status)
	}
}
